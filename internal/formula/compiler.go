package formula

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const syntheticOwner = "0000000000000000000000000000000000000000000000000000000000000000"

// kindRepositoryAnnouncementDecimal is the decimal wire form of
// protocol.KindRepositoryAnnouncement, computed once so coordinate construction
// does not re-render the kind number on every call.
var kindRepositoryAnnouncementDecimal = strconv.Itoa(protocol.KindRepositoryAnnouncement)

type compiledNode struct {
	formula      protocol.FormulaV1
	variables    []protocol.FormulaVariableV1
	bindings     map[string]json.RawMessage
	steps        []protocol.FormulaStepV1
	dependencies []protocol.FormulaDependencyV1
	provenance   []RevisionProvenance
	components   int
}

type compiler struct {
	resolver        Resolver
	stack           []string
	totalVariables  int
	totalSteps      int
	totalEdges      int
	totalComponents int
}

func Cook(ctx context.Context, source SourceFormula, bindings map[string]json.RawMessage, resolver Resolver) (ProtoV1, error) {
	if err := ctx.Err(); err != nil {
		return ProtoV1{}, err
	}
	compiled, err := (&compiler{resolver: resolver}).compile(ctx, source, bindings, "", 0)
	if err != nil {
		return ProtoV1{}, err
	}
	if len(compiled.steps) > protocol.MaxFormulaSteps || len(compiled.dependencies) > protocol.MaxFormulaEdges || compiled.components > protocol.MaxFormulaComponents {
		return ProtoV1{}, domainError(CodeLimitExceeded, source.Origin, "flattened formula exceeds step, dependency, or component limits")
	}
	if err := validateFlattenedGraph(compiled.steps, compiled.dependencies); err != nil {
		return ProtoV1{}, err
	}
	proto := ProtoV1{
		Schema: SchemaProtoV1, FormulaID: compiled.formula.FormulaID, FormulaRevision: compiled.formula.Revision,
		Category: compiled.formula.Category, Provenance: compiled.provenance, Variables: compiled.variables,
		Bindings: compiled.bindings, Steps: compiled.steps, Dependencies: compiled.dependencies,
	}
	canonicalizeProto(&proto)
	digest, err := ProtoDigest(proto)
	if err != nil {
		return ProtoV1{}, err
	}
	proto.ProtoDigest = digest
	if raw, err := json.Marshal(proto); err != nil {
		return ProtoV1{}, err
	} else if len(raw) > MaxProtoBytes {
		return ProtoV1{}, domainError(CodeLimitExceeded, source.Origin, "cooked proto exceeds %d bytes", MaxProtoBytes)
	}
	return proto, nil
}

// Normalize resolves and flattens a source into a publishable-shape formula.
// It is useful for validation and tests; callers must still reject local source
// paths before publication because flattening intentionally loses composition.
func Normalize(ctx context.Context, source SourceFormula, resolver Resolver) (protocol.FormulaV1, error) {
	proto, err := Cook(ctx, source, nil, resolver)
	if err != nil {
		return protocol.FormulaV1{}, err
	}
	formula := protocol.FormulaV1{
		Schema: protocol.SchemaFormulaV1, FormulaID: proto.FormulaID, Name: source.Name, Description: source.Description,
		Category: proto.Category, Variables: proto.Variables, Steps: proto.Steps, Dependencies: proto.Dependencies,
	}
	return protocol.CanonicalFormulaV1(formula, "")
}

func ProtoDigest(proto ProtoV1) (string, error) {
	copy := cloneProto(proto)
	copy.ProtoDigest = ""
	canonicalizeProto(&copy)
	raw, err := json.Marshal(copy)
	if err != nil {
		return "", fmt.Errorf("encode canonical proto: %w", err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func ValidateProto(proto ProtoV1) error {
	if proto.Schema != SchemaProtoV1 {
		return domainError(CodeProtoDigest, "schema", "proto schema must be %s", SchemaProtoV1)
	}
	digest, err := ProtoDigest(proto)
	if err != nil {
		return err
	}
	if proto.ProtoDigest != digest {
		return domainError(CodeProtoDigest, "proto_digest", "proto digest does not match canonical data")
	}
	return validateFlattenedGraph(proto.Steps, proto.Dependencies)
}

func (c *compiler) compile(ctx context.Context, source SourceFormula, supplied map[string]json.RawMessage, prefix string, depth int) (compiledNode, error) {
	if err := ctx.Err(); err != nil {
		return compiledNode{}, err
	}
	if depth > MaxCompositionDepth {
		return compiledNode{}, domainError(CodeLimitExceeded, source.Origin, "composition depth exceeds %d", MaxCompositionDepth)
	}
	identity := source.Origin
	if identity == "" {
		identity = "formula:" + source.FormulaID
	}
	for _, active := range c.stack {
		if active == identity {
			path := append(append([]string(nil), c.stack...), identity)
			return compiledNode{}, domainError(CodeCompositionCycle, source.Origin, "composition cycle: %s", strings.Join(path, " -> "))
		}
	}
	c.stack = append(c.stack, identity)
	defer func() { c.stack = c.stack[:len(c.stack)-1] }()

	if len(source.Variables) > protocol.MaxFormulaVariables || len(source.Steps) == 0 || len(source.Steps) > protocol.MaxFormulaSteps ||
		len(source.Dependencies) > protocol.MaxFormulaEdges || len(source.Components) > protocol.MaxFormulaComponents {
		return compiledNode{}, domainError(CodeLimitExceeded, source.Origin, "formula collection limit exceeded")
	}
	c.totalVariables += len(source.Variables)
	c.totalSteps += len(source.Steps)
	c.totalEdges += len(source.Dependencies)
	c.totalComponents += len(source.Components)
	if c.totalVariables > protocol.MaxFormulaVariables || c.totalSteps > protocol.MaxFormulaSteps || c.totalEdges > protocol.MaxFormulaEdges || c.totalComponents > protocol.MaxFormulaComponents {
		return compiledNode{}, domainError(CodeLimitExceeded, source.Origin, "flattened formula collection limit exceeded")
	}
	seenAliases := make(map[string]struct{}, len(source.Components))
	for index, component := range source.Components {
		if component.Alias == "" || strings.Contains(component.Alias, ".") || strings.Contains(component.Alias, "${") {
			return compiledNode{}, domainError(CodeDecode, fmt.Sprintf("components[%d].alias", index), "component alias is invalid")
		}
		if _, duplicate := seenAliases[component.Alias]; duplicate {
			return compiledNode{}, domainError(CodeDecode, fmt.Sprintf("components[%d].alias", index), "duplicate component alias %q", component.Alias)
		}
		seenAliases[component.Alias] = struct{}{}
		if (component.Path == "") == (component.FormulaCoordinate == "") {
			return compiledNode{}, domainError(CodeDecode, fmt.Sprintf("components[%d]", index), "component requires exactly one of path or formula_coordinate")
		}
	}
	variables, remaining, bound, err := prepareVariables(source.Variables, supplied, prefix)
	if err != nil {
		return compiledNode{}, err
	}
	resolvedComponents := make([]protocol.FormulaComponentV1, 0, len(source.Components))
	result := compiledNode{variables: remaining, bindings: bound, components: len(source.Components)}

	for index, component := range source.Components {
		if component.FormulaCoordinate != "" && component.Revision == "" {
			return compiledNode{}, domainError(CodeRevisionMismatch, fmt.Sprintf("components[%d].revision", index), "published component requires an exact revision")
		}
		if c.resolver == nil {
			return compiledNode{}, domainError(CodeDecode, fmt.Sprintf("components[%d]", index), "formula resolver is required for composition")
		}
		resolved, err := c.resolver.ResolveFormula(ctx, FormulaReference{Origin: source.Origin, Path: component.Path, Coordinate: component.FormulaCoordinate, Revision: component.Revision})
		if err != nil {
			return compiledNode{}, err
		}
		if component.FormulaCoordinate != "" {
			resolved.Source.Origin = component.FormulaCoordinate + "@" + component.Revision
		}
		if err := validateComponentBindingTypes(component.Bindings, resolved.Source.Variables, variables, fmt.Sprintf("components[%d].bindings", index)); err != nil {
			return compiledNode{}, err
		}
		childBindings := make(map[string]json.RawMessage, len(component.Bindings))
		for name, raw := range component.Bindings {
			transformed, err := transformBinding(raw, variables, fmt.Sprintf("components[%d].bindings.%s", index, name))
			if err != nil {
				return compiledNode{}, err
			}
			childBindings[name] = transformed
		}
		childPrefix := qualify(prefix, component.Alias)
		child, err := c.compile(ctx, resolved.Source, childBindings, childPrefix, depth+1)
		if err != nil {
			return compiledNode{}, err
		}
		for provenanceIndex := range child.provenance {
			if child.provenance[provenanceIndex].Alias == childPrefix {
				child.provenance[provenanceIndex].Coordinate = component.FormulaCoordinate
			}
		}
		if component.Revision != "" && child.formula.Revision != component.Revision {
			return compiledNode{}, domainError(CodeRevisionMismatch, fmt.Sprintf("components[%d].revision", index), "resolved revision does not match pinned revision")
		}
		coordinate := component.FormulaCoordinate
		if coordinate == "" {
			coordinate, err = syntheticFormulaCoordinate(child.formula.FormulaID)
			if err != nil {
				return compiledNode{}, err
			}
		}
		bindings, err := canonicalBindingMap(component.Bindings)
		if err != nil {
			return compiledNode{}, err
		}
		resolvedComponents = append(resolvedComponents, protocol.FormulaComponentV1{Alias: component.Alias, FormulaCoordinate: coordinate, Revision: child.formula.Revision, Bindings: bindings})
		result.variables = append(result.variables, child.variables...)
		mergeBindings(result.bindings, child.bindings)
		result.steps = append(result.steps, child.steps...)
		result.dependencies = append(result.dependencies, child.dependencies...)
		result.provenance = append(result.provenance, child.provenance...)
		result.components += child.components
	}

	wire := protocol.FormulaV1{
		Schema: source.Schema, FormulaID: source.FormulaID, Revision: source.Revision, Name: source.Name, Description: source.Description,
		Category: source.Category, Variables: source.Variables, Steps: source.Steps, Dependencies: source.Dependencies, Components: resolvedComponents,
	}
	canonical, err := protocol.CanonicalFormulaV1(wire, "")
	if err != nil {
		code := CodeDecode
		if strings.Contains(err.Error(), "revision") {
			code = CodeRevisionMismatch
		}
		return compiledNode{}, &Error{Code: code, Path: source.Origin, Detail: err.Error(), Err: err}
	}
	result.formula = canonical
	result.provenance = append(result.provenance, RevisionProvenance{Alias: prefix, FormulaID: canonical.FormulaID, Revision: canonical.Revision})

	for index, step := range canonical.Steps {
		// Cooking emits proto text, which a pour renders again.
		rendered, err := renderStep(step, variables, prefix, fmt.Sprintf("steps[%d]", index), renderIntermediate)
		if err != nil {
			return compiledNode{}, err
		}
		result.steps = append(result.steps, rendered)
	}
	for index, dependency := range canonical.Dependencies {
		rendered, err := renderDependency(dependency, variables, prefix, fmt.Sprintf("dependencies[%d]", index), renderIntermediate)
		if err != nil {
			return compiledNode{}, err
		}
		result.dependencies = append(result.dependencies, rendered)
	}
	return result, nil
}

func validateComponentBindingTypes(bindings map[string]json.RawMessage, childDefinitions []protocol.FormulaVariableV1, parentVariables map[string]variableValue, path string) error {
	definitions := make(map[string]protocol.FormulaVariableV1, len(childDefinitions))
	for _, definition := range childDefinitions {
		definitions[definition.Name] = definition
	}
	for name, raw := range bindings {
		definition, exists := definitions[name]
		if !exists {
			return domainError(CodeSubstitution, path+"."+name, "unused component binding")
		}
		var template string
		if json.Unmarshal(raw, &template) != nil {
			continue
		}
		if referenced, entire := entireVariable(template); entire {
			parent, exists := parentVariables[referenced]
			if !exists {
				return domainError(CodeSubstitution, path+"."+name, "unknown variable %q", referenced)
			}
			if parent.definition.Type != definition.Type {
				return domainError(CodeVariableType, path+"."+name, "variable %q type %s does not match child type %s", referenced, parent.definition.Type, definition.Type)
			}
		} else if strings.Contains(template, "${") && definition.Type != protocol.FormulaVariableString {
			return domainError(CodeVariableType, path+"."+name, "partial templates require a string child variable")
		}
	}
	return nil
}

func prepareVariables(definitions []protocol.FormulaVariableV1, supplied map[string]json.RawMessage, prefix string) (map[string]variableValue, []protocol.FormulaVariableV1, map[string]json.RawMessage, error) {
	variables := make(map[string]variableValue, len(definitions))
	remaining := make([]protocol.FormulaVariableV1, 0)
	bound := make(map[string]json.RawMessage)
	for _, definition := range definitions {
		if _, duplicate := variables[definition.Name]; duplicate {
			return nil, nil, nil, domainError(CodeDecode, "variables", "duplicate variable %q", definition.Name)
		}
		globalName := qualify(prefix, definition.Name)
		value := variableValue{definition: definition, globalName: globalName}
		raw, suppliedValue := supplied[definition.Name]
		if !suppliedValue && len(definition.Default) != 0 {
			raw = definition.Default
			suppliedValue = true
		}
		if suppliedValue {
			var unresolved string
			if json.Unmarshal(raw, &unresolved) == nil {
				if referenced, entire := entireVariable(unresolved); entire && prefix != "" {
					value.globalName = referenced
					variables[definition.Name] = value
					continue
				}
			}
			canonical, err := protocol.ValidateFormulaValue(definition.Type, raw)
			if err != nil {
				return nil, nil, nil, domainError(CodeVariableType, "variables."+definition.Name, "binding does not match type %s", definition.Type)
			}
			value.bound, value.raw = true, canonical
			bound[globalName] = canonical
		} else {
			if !definition.Required {
				return nil, nil, nil, domainError(CodeVariableMissing, "variables."+definition.Name, "optional variable requires a default")
			}
			remainingDefinition := definition
			remainingDefinition.Name = globalName
			remainingDefinition.Default = nil
			remaining = append(remaining, remainingDefinition)
		}
		variables[definition.Name] = value
	}
	for name := range supplied {
		if _, exists := variables[name]; !exists {
			return nil, nil, nil, domainError(CodeSubstitution, "bindings."+name, "unused supplied binding")
		}
	}
	return variables, remaining, bound, nil
}

func renderStep(step protocol.FormulaStepV1, variables map[string]variableValue, prefix, path string, pass renderPass) (protocol.FormulaStepV1, error) {
	var err error
	step.Key = qualify(prefix, step.Key)
	if step.IssueType == "" {
		step.IssueType = "task"
	}
	fields := []*string{&step.Title, &step.Description, &step.AcceptanceCriteria, &step.Design, &step.Queue}
	names := []string{"title", "description", "acceptance_criteria", "design", "queue"}
	for index := range fields {
		*fields[index], err = renderString(*fields[index], variables, path+"."+names[index], pass)
		if err != nil {
			return protocol.FormulaStepV1{}, err
		}
	}
	if step.Labels, err = renderList(step.Labels, variables, path+".labels", pass); err != nil {
		return protocol.FormulaStepV1{}, err
	}
	if step.Skills, err = renderList(step.Skills, variables, path+".skills", pass); err != nil {
		return protocol.FormulaStepV1{}, err
	}
	if step.SpecIDs, err = renderList(step.SpecIDs, variables, path+".spec_ids", pass); err != nil {
		return protocol.FormulaStepV1{}, err
	}
	return step, nil
}

func renderDependency(dependency protocol.FormulaDependencyV1, variables map[string]variableValue, prefix, path string, pass renderPass) (protocol.FormulaDependencyV1, error) {
	dependency.Step = qualify(prefix, dependency.Step)
	dependency.Requires = qualify(prefix, dependency.Requires)
	if dependency.Gate == nil {
		return dependency, nil
	}
	gate := *dependency.Gate
	gate.Key = qualify(prefix, gate.Key)
	if gate.Mode == protocol.FormulaGateTimer {
		var template string
		if json.Unmarshal(gate.NotBefore, &template) == nil {
			rendered, err := renderString(template, variables, path+".gate.not_before", pass)
			if err != nil {
				return protocol.FormulaDependencyV1{}, err
			}
			if _, unresolved := entireVariable(rendered); unresolved {
				gate.NotBefore, _ = json.Marshal(rendered)
			} else {
				var integer json.Number
				if err := json.Unmarshal([]byte(rendered), &integer); err != nil {
					return protocol.FormulaDependencyV1{}, domainError(CodeVariableType, path+".gate.not_before", "rendered timer must be an integer")
				}
				if _, err := integer.Int64(); err != nil {
					return protocol.FormulaDependencyV1{}, domainError(CodeVariableType, path+".gate.not_before", "rendered timer must be a signed 64-bit integer")
				}
				gate.NotBefore = json.RawMessage(rendered)
			}
		}
	}
	dependency.Gate = &gate
	return dependency, nil
}

func validateFlattenedGraph(steps []protocol.FormulaStepV1, dependencies []protocol.FormulaDependencyV1) error {
	stepSet := make(map[string]struct{}, len(steps))
	for _, step := range steps {
		if _, duplicate := stepSet[step.Key]; duplicate {
			return domainError(CodeDecode, "steps", "duplicate flattened step %q", step.Key)
		}
		stepSet[step.Key] = struct{}{}
	}
	adjacency := make(map[string][]string, len(steps))
	for _, dependency := range dependencies {
		if _, ok := stepSet[dependency.Step]; !ok {
			return domainError(CodeDecode, "dependencies", "unknown dependent step %q", dependency.Step)
		}
		if _, ok := stepSet[dependency.Requires]; !ok {
			return domainError(CodeDecode, "dependencies", "unknown prerequisite step %q", dependency.Requires)
		}
		adjacency[dependency.Step] = append(adjacency[dependency.Step], dependency.Requires)
	}
	for key := range adjacency {
		sort.Strings(adjacency[key])
	}
	state := make(map[string]uint8, len(steps))
	var stack []string
	var visit func(string) error
	visit = func(node string) error {
		state[node] = 1
		stack = append(stack, node)
		for _, next := range adjacency[node] {
			switch state[next] {
			case 0:
				if err := visit(next); err != nil {
					return err
				}
			case 1:
				cycle := append([]string(nil), stack...)
				cycle = append(cycle, next)
				return domainError(CodeDependencyCycle, "dependencies", "dependency cycle: %s", strings.Join(cycle, " -> "))
			}
		}
		stack = stack[:len(stack)-1]
		state[node] = 2
		return nil
	}
	keys := make([]string, 0, len(stepSet))
	for key := range stepSet {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if state[key] == 0 {
			if err := visit(key); err != nil {
				return err
			}
		}
	}
	return nil
}

func canonicalizeProto(proto *ProtoV1) {
	if proto.Provenance == nil {
		proto.Provenance = []RevisionProvenance{}
	}
	if proto.Variables == nil {
		proto.Variables = []protocol.FormulaVariableV1{}
	}
	if proto.Bindings == nil {
		proto.Bindings = map[string]json.RawMessage{}
	}
	if proto.Steps == nil {
		proto.Steps = []protocol.FormulaStepV1{}
	}
	if proto.Dependencies == nil {
		proto.Dependencies = []protocol.FormulaDependencyV1{}
	}
	sort.Slice(proto.Provenance, func(i, j int) bool { return proto.Provenance[i].Alias < proto.Provenance[j].Alias })
	sort.Slice(proto.Variables, func(i, j int) bool { return proto.Variables[i].Name < proto.Variables[j].Name })
	sort.Slice(proto.Steps, func(i, j int) bool { return proto.Steps[i].Key < proto.Steps[j].Key })
	sort.Slice(proto.Dependencies, func(i, j int) bool {
		left, right := proto.Dependencies[i], proto.Dependencies[j]
		leftGate, rightGate := "", ""
		if left.Gate != nil {
			leftGate = left.Gate.Key
		}
		if right.Gate != nil {
			rightGate = right.Gate.Key
		}
		return left.Step+"\x00"+left.Requires+"\x00"+left.Relation+"\x00"+leftGate < right.Step+"\x00"+right.Requires+"\x00"+right.Relation+"\x00"+rightGate
	})
}

func cloneProto(input ProtoV1) ProtoV1 {
	raw, _ := json.Marshal(input)
	var output ProtoV1
	_ = json.Unmarshal(raw, &output)
	return output
}

func canonicalBindingMap(input map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if len(input) == 0 {
		return nil, nil
	}
	output := make(map[string]json.RawMessage, len(input))
	for name, raw := range input {
		var value any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		canonical, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		output[name] = canonical
	}
	return output, nil
}

func mergeBindings(destination, source map[string]json.RawMessage) {
	for key, value := range source {
		destination[key] = value
	}
}

func qualify(prefix, key string) string {
	if prefix == "" {
		return key
	}
	if key == "" {
		return prefix
	}
	return prefix + "." + key
}

func syntheticFormulaCoordinate(formulaID string) (string, error) {
	repository := fmt.Sprintf("%s:%s:local", kindRepositoryAnnouncementDecimal, syntheticOwner)
	d, err := protocol.EntityDValue(protocol.EntityFormula, repository, formulaID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, syntheticOwner, d), nil
}
