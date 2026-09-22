package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	SchemaFormulaV1      = "manifest.formula.v1"
	MaxFormulaVariables  = 64
	MaxFormulaSteps      = 256
	MaxFormulaComponents = 32
	MaxFormulaEdges      = 2048
	MaxFormulaKeyBytes   = 128
	MaxFormulaFieldBytes = 16 << 10
)

// FormulaCategory is the closed formula category vocabulary. Patrol formulas
// are valid declarative artifacts, although recurring execution is not part of
// the Phase 1 runtime.
type FormulaCategory string

const (
	FormulaCategoryWork   FormulaCategory = "work"
	FormulaCategorySwarm  FormulaCategory = "swarm"
	FormulaCategoryPatrol FormulaCategory = "patrol"
)

func (category FormulaCategory) Valid() bool {
	return category == FormulaCategoryWork || category == FormulaCategorySwarm || category == FormulaCategoryPatrol
}

type FormulaVariableType string

const (
	FormulaVariableString     FormulaVariableType = "string"
	FormulaVariableInteger    FormulaVariableType = "integer"
	FormulaVariableBoolean    FormulaVariableType = "boolean"
	FormulaVariableStringList FormulaVariableType = "string-list"
)

func (variableType FormulaVariableType) Valid() bool {
	switch variableType {
	case FormulaVariableString, FormulaVariableInteger, FormulaVariableBoolean, FormulaVariableStringList:
		return true
	default:
		return false
	}
}

type FormulaGateMode string

const (
	FormulaGateHuman        FormulaGateMode = "human"
	FormulaGateTimer        FormulaGateMode = "timer"
	FormulaGateCI           FormulaGateMode = "ci"
	FormulaGateForge        FormulaGateMode = "forge"
	FormulaGateCrossProject FormulaGateMode = "cross-project"
)

func (mode FormulaGateMode) Valid() bool {
	switch mode {
	case FormulaGateHuman, FormulaGateTimer, FormulaGateCI, FormulaGateForge, FormulaGateCrossProject:
		return true
	default:
		return false
	}
}

// FormulaV1 is the publishable, declarative kind-30910 formula payload. Local
// component paths deliberately do not appear in this type.
type FormulaV1 struct {
	Schema       string                `json:"schema"`
	FormulaID    string                `json:"formula_id"`
	Revision     string                `json:"revision"`
	Name         string                `json:"name"`
	Description  string                `json:"description,omitempty"`
	Category     FormulaCategory       `json:"category"`
	Variables    []FormulaVariableV1   `json:"variables,omitempty"`
	Steps        []FormulaStepV1       `json:"steps"`
	Dependencies []FormulaDependencyV1 `json:"dependencies,omitempty"`
	Components   []FormulaComponentV1  `json:"components,omitempty"`
}

type FormulaVariableV1 struct {
	Name     string              `json:"name"`
	Type     FormulaVariableType `json:"type"`
	Required bool                `json:"required"`
	Default  json.RawMessage     `json:"default,omitempty"`
}

type FormulaStepV1 struct {
	Key                string   `json:"key"`
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	AcceptanceCriteria string   `json:"acceptance_criteria,omitempty"`
	Design             string   `json:"design,omitempty"`
	Queue              string   `json:"queue,omitempty"`
	IssueType          string   `json:"issue_type,omitempty"`
	TemplateID         string   `json:"template_id,omitempty"`
	Labels             []string `json:"labels,omitempty"`
	Skills             []string `json:"skills,omitempty"`
	SpecIDs            []string `json:"spec_ids,omitempty"`
}

type FormulaDependencyV1 struct {
	Step     string         `json:"step"`
	Requires string         `json:"requires"`
	Relation string         `json:"relation"`
	Gate     *FormulaGateV1 `json:"gate,omitempty"`
}

type FormulaGateV1 struct {
	Key           string                     `json:"key"`
	Mode          FormulaGateMode            `json:"mode"`
	NotBefore     json.RawMessage            `json:"not_before,omitempty"`
	Configuration map[string]json.RawMessage `json:"configuration,omitempty"`
}

type FormulaComponentV1 struct {
	Alias             string                     `json:"alias"`
	FormulaCoordinate string                     `json:"formula_coordinate"`
	Revision          string                     `json:"revision"`
	Bindings          map[string]json.RawMessage `json:"bindings,omitempty"`
}

// CanonicalFormulaV1 validates and normalizes a publishable formula. When
// repository is non-empty, every component must be pinned to a formula entity
// in that repository scope. Revision is always recomputed from canonical JSON
// with the revision field cleared.
func CanonicalFormulaV1(input FormulaV1, repository string) (FormulaV1, error) {
	formula := cloneFormula(input)
	if formula.Schema != SchemaFormulaV1 {
		return FormulaV1{}, fmt.Errorf("formula schema must be %s", SchemaFormulaV1)
	}
	if !formulaIdentifier(formula.FormulaID) {
		return FormulaV1{}, fmt.Errorf("formula_id must be a canonical identifier no longer than %d bytes", MaxFormulaKeyBytes)
	}
	if strings.TrimSpace(formula.Name) == "" || formula.Name != strings.TrimSpace(formula.Name) || len(formula.Name) > MaxFormulaFieldBytes || !utf8.ValidString(formula.Name) {
		return FormulaV1{}, fmt.Errorf("formula name must be a canonical non-empty UTF-8 string")
	}
	if len(formula.Description) > MaxFormulaFieldBytes || !utf8.ValidString(formula.Description) {
		return FormulaV1{}, fmt.Errorf("formula description is invalid")
	}
	if !formula.Category.Valid() {
		return FormulaV1{}, fmt.Errorf("formula category must be work, swarm, or patrol")
	}
	if len(formula.Variables) > MaxFormulaVariables || len(formula.Steps) == 0 || len(formula.Steps) > MaxFormulaSteps || len(formula.Dependencies) > MaxFormulaEdges || len(formula.Components) > MaxFormulaComponents {
		return FormulaV1{}, fmt.Errorf("formula collection limit exceeded")
	}

	seenVariables := make(map[string]struct{}, len(formula.Variables))
	for index := range formula.Variables {
		variable := &formula.Variables[index]
		if !formulaIdentifier(variable.Name) {
			return FormulaV1{}, fmt.Errorf("variable name %q is invalid", variable.Name)
		}
		if _, duplicate := seenVariables[variable.Name]; duplicate {
			return FormulaV1{}, fmt.Errorf("duplicate variable %q", variable.Name)
		}
		seenVariables[variable.Name] = struct{}{}
		if !variable.Type.Valid() {
			return FormulaV1{}, fmt.Errorf("variable %q has invalid type %q", variable.Name, variable.Type)
		}
		if len(variable.Default) != 0 {
			canonical, err := canonicalFormulaJSON(variable.Default)
			if err != nil {
				return FormulaV1{}, fmt.Errorf("variable %q default: %w", variable.Name, err)
			}
			if err := validateFormulaValue(variable.Type, canonical); err != nil {
				return FormulaV1{}, fmt.Errorf("variable %q default: %w", variable.Name, err)
			}
			variable.Default = canonical
			variable.Required = false
		}
	}
	sort.Slice(formula.Variables, func(i, j int) bool { return formula.Variables[i].Name < formula.Variables[j].Name })

	seenSteps := make(map[string]struct{}, len(formula.Steps))
	for index := range formula.Steps {
		step := &formula.Steps[index]
		if !formulaStepKey(step.Key) {
			return FormulaV1{}, fmt.Errorf("step key %q is invalid", step.Key)
		}
		if _, duplicate := seenSteps[step.Key]; duplicate {
			return FormulaV1{}, fmt.Errorf("duplicate step %q", step.Key)
		}
		seenSteps[step.Key] = struct{}{}
		if strings.TrimSpace(step.Title) == "" {
			return FormulaV1{}, fmt.Errorf("step %q title is required", step.Key)
		}
		if strings.Contains(step.Key, "${") || strings.Contains(step.IssueType, "${") || strings.Contains(step.TemplateID, "${") {
			return FormulaV1{}, fmt.Errorf("step %q identity fields cannot contain substitutions", step.Key)
		}
		if err := validateFormulaStepFields(*step); err != nil {
			return FormulaV1{}, fmt.Errorf("step %q: %w", step.Key, err)
		}
	}
	sort.Slice(formula.Steps, func(i, j int) bool { return formula.Steps[i].Key < formula.Steps[j].Key })

	for index := range formula.Dependencies {
		dependency := &formula.Dependencies[index]
		if dependency.Relation == "" {
			dependency.Relation = "blocks"
		}
		if !formulaStepKey(dependency.Step) || !formulaStepKey(dependency.Requires) || strings.Contains(dependency.Step, "${") || strings.Contains(dependency.Requires, "${") {
			return FormulaV1{}, fmt.Errorf("dependency %d has invalid static step keys", index)
		}
		if !validFormulaRelation(dependency.Relation) {
			return FormulaV1{}, fmt.Errorf("dependency %d has invalid relation %q", index, dependency.Relation)
		}
		if dependency.Gate != nil {
			gate, err := canonicalFormulaGate(*dependency.Gate)
			if err != nil {
				return FormulaV1{}, fmt.Errorf("dependency %d gate: %w", index, err)
			}
			dependency.Gate = &gate
		}
	}
	sort.Slice(formula.Dependencies, func(i, j int) bool { return formulaDependencyLess(formula.Dependencies[i], formula.Dependencies[j]) })
	for index := 1; index < len(formula.Dependencies); index++ {
		if formulaDependencyKey(formula.Dependencies[index-1]) == formulaDependencyKey(formula.Dependencies[index]) {
			return FormulaV1{}, fmt.Errorf("duplicate dependency %q", formulaDependencyKey(formula.Dependencies[index]))
		}
	}

	seenAliases := make(map[string]struct{}, len(formula.Components))
	for index := range formula.Components {
		component := &formula.Components[index]
		if !formulaIdentifier(component.Alias) || strings.Contains(component.Alias, ".") {
			return FormulaV1{}, fmt.Errorf("component alias %q is invalid", component.Alias)
		}
		if _, duplicate := seenAliases[component.Alias]; duplicate {
			return FormulaV1{}, fmt.Errorf("duplicate component alias %q", component.Alias)
		}
		seenAliases[component.Alias] = struct{}{}
		if len(component.FormulaCoordinate) == 0 || !lowerHexDigest(component.Revision) {
			return FormulaV1{}, fmt.Errorf("component %q requires a formula coordinate and exact revision", component.Alias)
		}
		if err := validateFormulaCoordinate(component.FormulaCoordinate, repository); err != nil {
			return FormulaV1{}, fmt.Errorf("component %q: %w", component.Alias, err)
		}
		bindings, err := canonicalFormulaBindings(component.Bindings)
		if err != nil {
			return FormulaV1{}, fmt.Errorf("component %q bindings: %w", component.Alias, err)
		}
		component.Bindings = bindings
	}
	sort.Slice(formula.Components, func(i, j int) bool { return formula.Components[i].Alias < formula.Components[j].Alias })

	formula.Revision = ""
	revision, err := FormulaRevision(formula)
	if err != nil {
		return FormulaV1{}, err
	}
	formula.Revision = revision
	if input.Revision != "" && input.Revision != revision {
		return FormulaV1{}, fmt.Errorf("formula revision does not match canonical data")
	}
	return formula, nil
}

func FormulaRevision(formula FormulaV1) (string, error) {
	formula.Revision = ""
	raw, err := json.Marshal(formula)
	if err != nil {
		return "", fmt.Errorf("encode canonical formula: %w", err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func BuildFormulaEntity(formula FormulaV1, repository string) (CollaborationEntity, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return CollaborationEntity{}, fmt.Errorf("formula repository: %w", err)
	}
	canonical, err := CanonicalFormulaV1(formula, repository)
	if err != nil {
		return CollaborationEntity{}, err
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return CollaborationEntity{}, fmt.Errorf("encode formula: %w", err)
	}
	if len(raw) > MaxEntityDataBytes {
		return CollaborationEntity{}, fmt.Errorf("formula data exceeds %d bytes", MaxEntityDataBytes)
	}
	return CollaborationEntity{Schema: SchemaCollaborationEntityV1, Type: EntityFormula, Scope: repository, ID: canonical.FormulaID, Data: raw}, nil
}

func DecodeFormula(entity CollaborationEntity) (FormulaV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityFormula {
		return FormulaV1{}, fmt.Errorf("entity is not a formula")
	}
	var formula FormulaV1
	if err := strictFormulaDecode(entity.Data, &formula); err != nil {
		return FormulaV1{}, fmt.Errorf("decode formula: %w", err)
	}
	canonical, err := CanonicalFormulaV1(formula, entity.Scope)
	if err != nil {
		return FormulaV1{}, err
	}
	if entity.ID != canonical.FormulaID {
		return FormulaV1{}, fmt.Errorf("formula entity identity does not match data")
	}
	return canonical, nil
}

func canonicalFormulaGate(input FormulaGateV1) (FormulaGateV1, error) {
	gate := input
	if !formulaIdentifier(gate.Key) || !gate.Mode.Valid() {
		return FormulaGateV1{}, fmt.Errorf("gate requires a valid static key and mode")
	}
	if strings.Contains(gate.Key, "${") {
		return FormulaGateV1{}, fmt.Errorf("gate key cannot contain substitutions")
	}
	switch gate.Mode {
	case FormulaGateHuman:
		if len(gate.NotBefore) != 0 || len(gate.Configuration) != 0 {
			return FormulaGateV1{}, fmt.Errorf("human gate cannot define not_before or configuration")
		}
	case FormulaGateTimer:
		if len(gate.NotBefore) == 0 || len(gate.Configuration) != 0 {
			return FormulaGateV1{}, fmt.Errorf("timer gate requires only not_before")
		}
		canonical, err := canonicalFormulaJSON(gate.NotBefore)
		if err != nil {
			return FormulaGateV1{}, fmt.Errorf("not_before: %w", err)
		}
		var integer int64
		var template string
		if err := json.Unmarshal(canonical, &integer); err != nil {
			if err := json.Unmarshal(canonical, &template); err != nil || !strings.Contains(template, "${") {
				return FormulaGateV1{}, fmt.Errorf("not_before must be an integer or substitution template")
			}
		}
		gate.NotBefore = canonical
	default:
		if len(gate.NotBefore) != 0 {
			return FormulaGateV1{}, fmt.Errorf("adapter gate cannot define not_before")
		}
		configuration, err := canonicalFormulaBindings(gate.Configuration)
		if err != nil {
			return FormulaGateV1{}, err
		}
		if containsFormulaCredential(configuration) {
			return FormulaGateV1{}, fmt.Errorf("adapter configuration contains a prohibited credential field")
		}
		gate.Configuration = configuration
	}
	return gate, nil
}

func validateFormulaValue(variableType FormulaVariableType, raw json.RawMessage) error {
	switch variableType {
	case FormulaVariableString:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || !utf8.ValidString(value) {
			return fmt.Errorf("must be a string")
		}
	case FormulaVariableInteger:
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value json.Number
		if err := decoder.Decode(&value); err != nil {
			return fmt.Errorf("must be an integer")
		}
		if _, err := value.Int64(); err != nil {
			return fmt.Errorf("must be a signed 64-bit integer")
		}
	case FormulaVariableBoolean:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("must be a boolean")
		}
	case FormulaVariableStringList:
		var values []string
		if err := json.Unmarshal(raw, &values); err != nil {
			return fmt.Errorf("must be a string list")
		}
		for _, value := range values {
			if !utf8.ValidString(value) || len(value) > MaxFormulaFieldBytes {
				return fmt.Errorf("contains an invalid string")
			}
		}
	default:
		return fmt.Errorf("has unknown type")
	}
	return nil
}

func ValidateFormulaValue(variableType FormulaVariableType, raw json.RawMessage) (json.RawMessage, error) {
	canonical, err := canonicalFormulaJSON(raw)
	if err != nil {
		return nil, err
	}
	if err := validateFormulaValue(variableType, canonical); err != nil {
		return nil, err
	}
	return canonical, nil
}

func canonicalFormulaJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("value is empty")
	}
	if err := rejectDuplicateJSONKeys(string(raw)); err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("value must contain exactly one JSON value")
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

func canonicalFormulaBindings(input map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if len(input) == 0 {
		return nil, nil
	}
	output := make(map[string]json.RawMessage, len(input))
	for key, value := range input {
		if !formulaIdentifier(key) {
			return nil, fmt.Errorf("binding name %q is invalid", key)
		}
		canonical, err := canonicalFormulaJSON(value)
		if err != nil {
			return nil, fmt.Errorf("binding %q: %w", key, err)
		}
		output[key] = canonical
	}
	return output, nil
}

func validateFormulaStepFields(step FormulaStepV1) error {
	for name, value := range map[string]string{
		"title": step.Title, "description": step.Description, "acceptance_criteria": step.AcceptanceCriteria,
		"design": step.Design, "queue": step.Queue, "issue_type": step.IssueType, "template_id": step.TemplateID,
	} {
		if len(value) > MaxFormulaFieldBytes || !utf8.ValidString(value) {
			return fmt.Errorf("%s exceeds the bounded UTF-8 field limit", name)
		}
	}
	for name, values := range map[string][]string{"labels": step.Labels, "skills": step.Skills, "spec_ids": step.SpecIDs} {
		if len(values) > MaxFormulaVariables {
			return fmt.Errorf("%s has too many values", name)
		}
		for _, value := range values {
			if len(value) > MaxFormulaFieldBytes || !utf8.ValidString(value) {
				return fmt.Errorf("%s contains an invalid value", name)
			}
		}
	}
	return nil
}

func validateFormulaCoordinate(coordinate, repository string) error {
	parts := strings.SplitN(coordinate, ":", 3)
	kind, err := coordinateKind(coordinate)
	if err != nil || kind != KindCollaborationEntity || len(parts) != 3 {
		return fmt.Errorf("formula_coordinate must use kind %d", KindCollaborationEntity)
	}
	d, err := ParseDValue(parts[2])
	if err != nil || d.Namespace != "formula" {
		return fmt.Errorf("formula_coordinate must identify a formula entity")
	}
	if repository != "" && d.Scope != repository {
		return fmt.Errorf("formula_coordinate must use repository scope %q", repository)
	}
	return nil
}

func containsFormulaCredential(configuration map[string]json.RawMessage) bool {
	for key, raw := range configuration {
		if prohibitedFormulaCredentialKey(key) {
			return true
		}
		var value any
		if json.Unmarshal(raw, &value) == nil && containsFormulaCredentialValue(value) {
			return true
		}
	}
	return false
}

func containsFormulaCredentialValue(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if prohibitedFormulaCredentialKey(key) || containsFormulaCredentialValue(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if containsFormulaCredentialValue(child) {
				return true
			}
		}
	}
	return false
}

func prohibitedFormulaCredentialKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	switch normalized {
	case "token", "secret", "password", "private_key", "privatekey", "api_key", "apikey":
		return true
	default:
		return false
	}
}

func formulaIdentifier(value string) bool {
	if value == "" || len(value) > MaxFormulaKeyBytes || value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	for index, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || index > 0 && (r == '-' || r == '_' || r == '.') {
			continue
		}
		return false
	}
	return true
}

func validFormulaRelation(value string) bool {
	switch value {
	case "blocked-by", "blocks", "caused-by", "discovered-from", "parent-child", "related", "supersedes", "tracks", "until", "validates":
		return true
	default:
		return false
	}
}

func formulaStepKey(value string) bool { return formulaIdentifier(value) }

func formulaDependencyKey(dependency FormulaDependencyV1) string {
	gate := ""
	if dependency.Gate != nil {
		gate = dependency.Gate.Key
	}
	return dependency.Step + "\x00" + dependency.Requires + "\x00" + dependency.Relation + "\x00" + gate
}

func formulaDependencyLess(left, right FormulaDependencyV1) bool {
	return formulaDependencyKey(left) < formulaDependencyKey(right)
}

func lowerHexDigest(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func strictFormulaDecode(raw []byte, destination any) error {
	if err := rejectDuplicateJSONKeys(string(raw)); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("multiple JSON values")
	}
	return nil
}

func cloneFormula(input FormulaV1) FormulaV1 {
	output := input
	output.Variables = append([]FormulaVariableV1(nil), input.Variables...)
	for index := range output.Variables {
		output.Variables[index].Default = append(json.RawMessage(nil), input.Variables[index].Default...)
	}
	output.Steps = append([]FormulaStepV1(nil), input.Steps...)
	for index := range output.Steps {
		output.Steps[index].Labels = append([]string(nil), input.Steps[index].Labels...)
		output.Steps[index].Skills = append([]string(nil), input.Steps[index].Skills...)
		output.Steps[index].SpecIDs = append([]string(nil), input.Steps[index].SpecIDs...)
	}
	output.Dependencies = append([]FormulaDependencyV1(nil), input.Dependencies...)
	for index := range output.Dependencies {
		if input.Dependencies[index].Gate != nil {
			gate := *input.Dependencies[index].Gate
			gate.NotBefore = append(json.RawMessage(nil), gate.NotBefore...)
			gate.Configuration = cloneFormulaBindings(gate.Configuration)
			output.Dependencies[index].Gate = &gate
		}
	}
	output.Components = append([]FormulaComponentV1(nil), input.Components...)
	for index := range output.Components {
		output.Components[index].Bindings = cloneFormulaBindings(input.Components[index].Bindings)
	}
	return output
}

// cloneFormulaBindings deep-copies a bindings map without validating it. Cloning
// is not canonicalization: CanonicalFormulaV1 canonicalizes the gate
// configuration and component bindings separately, with the error checked, so a
// clone that could erase bindings on bad input would be a lie about its name.
func cloneFormulaBindings(input map[string]json.RawMessage) map[string]json.RawMessage {
	if input == nil {
		return nil
	}
	output := make(map[string]json.RawMessage, len(input))
	for key, value := range input {
		output[key] = append(json.RawMessage(nil), value...)
	}
	return output
}
