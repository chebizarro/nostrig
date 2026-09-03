package protocol

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	// Embedded tzdata makes canonical time-zone validation a property of the
	// binary rather than of the host it runs on, exactly as cycles and saved
	// views already require. A recurrence schedule resolved against a machine
	// with no zoneinfo database would otherwise be refused on one reader and
	// accepted on another.
	_ "time/tzdata"
)

// A template is a reusable, signed prefill. It is not a second way to create
// work: an issue template supplies the parameters an ordinary `task/create`
// then travels through, a project template supplies the parameters the ordinary
// caller-signed project entity is built from, and an intake form template says
// what a submitted request's answers must look like. Nothing here materializes,
// authorizes, or publishes anything on its own.
//
// The three variants are one closed discriminated schema rather than three
// schemas, for the same reason the project family is one schema: they share
// scope, identity, policy pinning, succession, canonicalization, and discovery,
// and three copies of those rules would be three places for them to drift.
const SchemaTemplateV1 = "manifest.template.v1"

// Frozen template bounds.
//
// The aggregate cap is deliberately below MaxEntityDataBytes so a template that
// validates locally is one an entity envelope can still carry after the generic
// wrapper is added.
const (
	// MaxTemplateIdentifierBytes bounds the caller-chosen template ID. It
	// reuses the team-policy identifier rule because a template scope may nest
	// a team coordinate, so the two vocabularies must agree on what a canonical
	// name is.
	MaxTemplateIdentifierBytes = MaxTeamPolicyIdentifierBytes
	// MaxTemplateNameBytes bounds a display name.
	MaxTemplateNameBytes = 128
	// MaxTemplateDescriptionBytes bounds the long-form description.
	MaxTemplateDescriptionBytes = 16 << 10
	// MaxTemplateTitlePatternBytes bounds an issue title pattern.
	MaxTemplateTitlePatternBytes = 512
	// MaxTemplateTextBytes bounds a prefilled long-form task field.
	MaxTemplateTextBytes = 16 << 10
	// MaxTemplateLabelIDs bounds the default label set.
	MaxTemplateLabelIDs = 128
	// MaxTemplateProjectIDs bounds the default project membership set.
	MaxTemplateProjectIDs = 64
	// MaxTemplateProjectDependencies bounds a project template's depends_on
	// prefill.
	MaxTemplateProjectDependencies = 64
	// MaxTemplateFormFields bounds a form definition. It equals
	// MaxIntakeFormFields on purpose: a definition that could declare more
	// fields than a request may carry would be unsatisfiable.
	MaxTemplateFormFields = MaxIntakeFormFields
	// MaxTemplateFormEnumValues bounds one field's enumeration.
	MaxTemplateFormEnumValues = 128
	// MaxTemplateFormValueBytes bounds one string answer. It equals
	// MaxIntakeFormValueBytes for the same reason.
	MaxTemplateFormValueBytes = MaxIntakeFormValueBytes
	// MaxTemplateBytes bounds the complete canonical typed payload.
	MaxTemplateBytes = 128 << 10
)

// TemplateVariantV1 is the closed template vocabulary.
type TemplateVariantV1 string

const (
	// TemplateVariantIssue prefills ordinary task creation.
	TemplateVariantIssue TemplateVariantV1 = "issue"
	// TemplateVariantProject prefills the ordinary caller-signed project
	// entity. It never publishes a project itself: a second project mutation
	// path would be a second place project authorization is decided.
	TemplateVariantProject TemplateVariantV1 = "project"
	// TemplateVariantIntakeForm defines the answers an intake request may
	// carry. It is repository-scoped only; see CanonicalTemplateV1.
	TemplateVariantIntakeForm TemplateVariantV1 = "intake-form"
)

var templateVariants = map[TemplateVariantV1]struct{}{
	TemplateVariantIssue: {}, TemplateVariantProject: {}, TemplateVariantIntakeForm: {},
}

func (v TemplateVariantV1) Valid() bool {
	_, ok := templateVariants[v]
	return ok
}

// TemplateVariants returns the complete sorted vocabulary so consumers and
// documentation are checked against it rather than a hand-kept copy.
func TemplateVariants() []TemplateVariantV1 {
	out := make([]TemplateVariantV1, 0, len(templateVariants))
	for variant := range templateVariants {
		out = append(out, variant)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TemplateFormFieldTypeV1 is the closed typed-answer vocabulary.
//
// Every answer travels as a string on the intake wire, so a type is a parse
// rule and a comparison rule, never a second encoding. That is what keeps a
// definition checkable by a relay-direct client that never saw this repository.
type TemplateFormFieldTypeV1 string

const (
	TemplateFormFieldString  TemplateFormFieldTypeV1 = "string"
	TemplateFormFieldInteger TemplateFormFieldTypeV1 = "integer"
	TemplateFormFieldBoolean TemplateFormFieldTypeV1 = "boolean"
	TemplateFormFieldDate    TemplateFormFieldTypeV1 = "date"
)

var templateFormFieldTypes = map[TemplateFormFieldTypeV1]struct{}{
	TemplateFormFieldString: {}, TemplateFormFieldInteger: {},
	TemplateFormFieldBoolean: {}, TemplateFormFieldDate: {},
}

func (t TemplateFormFieldTypeV1) Valid() bool {
	_, ok := templateFormFieldTypes[t]
	return ok
}

// TemplateFormFieldTypes returns the complete sorted type vocabulary.
func TemplateFormFieldTypes() []TemplateFormFieldTypeV1 {
	out := make([]TemplateFormFieldTypeV1, 0, len(templateFormFieldTypes))
	for fieldType := range templateFormFieldTypes {
		out = append(out, fieldType)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// The frozen title-substitution language.
//
// It is a closed list of tokens and nothing else: no expressions, no
// conditionals, no function calls, no nested lookups. A pattern language that
// could compute would have to be evaluated identically by every client and
// every port, and the first thing anyone would ask it to do is read a field it
// was not given. One pass, four names, no recursion.
const (
	TemplateTokenOccurrenceDate     = "${occurrence.date}"
	TemplateTokenOccurrenceDateTime = "${occurrence.datetime}"
	TemplateTokenOccurrenceUTC      = "${occurrence.utc}"
	TemplateTokenOccurrenceIndex    = "${occurrence.index}"
)

var templateTitleTokens = map[string]struct{}{
	TemplateTokenOccurrenceDate: {}, TemplateTokenOccurrenceDateTime: {},
	TemplateTokenOccurrenceUTC: {}, TemplateTokenOccurrenceIndex: {},
}

// TemplateTitleTokens returns the complete sorted substitution vocabulary.
func TemplateTitleTokens() []string {
	out := make([]string, 0, len(templateTitleTokens))
	for token := range templateTitleTokens {
		out = append(out, token)
	}
	sort.Strings(out)
	return out
}

// TemplateFormFieldV1 is one typed answer definition.
type TemplateFormFieldV1 struct {
	Key  string                  `json:"key"`
	Name string                  `json:"name"`
	Type TemplateFormFieldTypeV1 `json:"type"`
	// Required demands an answer. A required field must not carry a default:
	// a default always satisfies the requirement, so the pair would say two
	// different things about the same field.
	Required bool `json:"required,omitempty"`
	// Default is applied to the effective-answer view a reader computes. It is
	// never written into a signed request: the request's bytes are what the
	// requester signed, and a validator that added fields to them would be
	// asserting something the requester never said.
	Default string `json:"default,omitempty"`
	// Enum closes the accepted values of a string or integer field. It excludes
	// range constraints: two ways to say the same "no" is one way too many.
	Enum []string `json:"enum,omitempty"`
	// MinBytes and MaxBytes bound a string answer's length in bytes.
	MinBytes *int32 `json:"min_bytes,omitempty"`
	MaxBytes *int32 `json:"max_bytes,omitempty"`
	// Min and Max bound an integer or date answer inclusively, written in that
	// field type's own canonical spelling.
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

// TemplateIntakeFormV1 is the intake-form variant body.
type TemplateIntakeFormV1 struct {
	Fields []TemplateFormFieldV1 `json:"fields"`
}

// TemplateIssueV1 is the issue variant body: the defaults ordinary task
// creation starts from, plus an optional recurrence definition.
//
// Every field here is a default. A caller who states the same field replaces
// it, including with an empty value; see the override precedence in
// internal/tasktemplate.
type TemplateIssueV1 struct {
	TitlePattern       string                `json:"title_pattern"`
	Description        string                `json:"description,omitempty"`
	IssueType          string                `json:"issue_type,omitempty"`
	AcceptanceCriteria string                `json:"acceptance_criteria,omitempty"`
	WorkflowStateID    string                `json:"workflow_state_id,omitempty"`
	Priority           *int32                `json:"priority,omitempty"`
	LabelIDs           []string              `json:"label_ids,omitempty"`
	ProjectIDs         []string              `json:"project_ids,omitempty"`
	CycleID            string                `json:"cycle_id,omitempty"`
	Recurrence         *RecurrenceScheduleV1 `json:"recurrence,omitempty"`
}

// TemplateProjectV1 is the project variant body.
//
// It carries no identity, no policy pin, no predecessor, and no completion
// timestamp, and that is a rule rather than an omission: those fields belong to
// the revision a signer publishes, and a template that could supply them would
// be able to name a project that already exists.
type TemplateProjectV1 struct {
	Variant      ProjectVariant       `json:"variant"`
	Name         string               `json:"name,omitempty"`
	Description  string               `json:"description,omitempty"`
	Lead         string               `json:"lead,omitempty"`
	Status       ProjectStatus        `json:"status,omitempty"`
	Health       ProjectHealth        `json:"health,omitempty"`
	Priority     *int32               `json:"priority,omitempty"`
	Parent       string               `json:"parent,omitempty"`
	DependsOn    []string             `json:"depends_on,omitempty"`
	RollupPolicy *ProjectRollupPolicy `json:"rollup_policy,omitempty"`
	RoadmapRank  *int64               `json:"roadmap_rank,omitempty"`
}

// TemplateV1 is the typed payload of a kind-30910 template entity.
//
// Repository is the anchor repository whose policy revision authorizes the
// template. Team, when present, is the exact team coordinate the template
// belongs to; a template is scoped either to a repository or to one team, never
// merged across both, exactly as a workflow configuration is.
type TemplateV1 struct {
	Schema          string            `json:"schema"`
	Repository      string            `json:"repository"`
	Team            string            `json:"team,omitempty"`
	TemplateID      string            `json:"template_id"`
	Variant         TemplateVariantV1 `json:"variant"`
	Policy          string            `json:"policy"`
	PolicyEventID   string            `json:"policy_event_id"`
	PreviousEventID string            `json:"previous_event_id,omitempty"`
	Name            string            `json:"name"`
	Description     string            `json:"description,omitempty"`

	Issue      *TemplateIssueV1      `json:"issue,omitempty"`
	Project    *TemplateProjectV1    `json:"project,omitempty"`
	IntakeForm *TemplateIntakeFormV1 `json:"intake_form,omitempty"`
}

// TemplateScope returns the canonical entity scope for a repository/team pair.
func TemplateScope(repository, team string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("template repository: %w", err)
	}
	if strings.TrimSpace(team) == "" {
		return repository, nil
	}
	anchor, err := TeamAnchorRepository(team)
	if err != nil {
		return "", fmt.Errorf("template team: %w", err)
	}
	if anchor != repository {
		return "", fmt.Errorf("template team is not anchored in repository %s", repository)
	}
	return team, nil
}

// TemplateAnchor decomposes a template scope into the repository it is anchored
// in and the team it belongs to, if any.
func TemplateAnchor(scope string) (repository, team string, err error) {
	kind, err := coordinateKind(scope)
	if err != nil {
		return "", "", fmt.Errorf("template scope: %w", err)
	}
	switch kind {
	case 30617:
		return scope, "", nil
	case KindCollaborationEntity:
		anchor, anchorErr := TeamAnchorRepository(scope)
		if anchorErr != nil {
			return "", "", fmt.Errorf("template scope: %w", anchorErr)
		}
		return anchor, scope, nil
	default:
		return "", "", fmt.Errorf("template scope must be a repository or team coordinate")
	}
}

// TemplateDValue builds template:<encoded-scope>:<template-id>.
//
// The scope is encoded once, by the generic entity helper. A second scope token
// inside the id would be a second copy of the same fact, and the two copies
// would eventually disagree.
func TemplateDValue(scope, templateID string) (string, error) {
	if _, _, err := TemplateAnchor(scope); err != nil {
		return "", err
	}
	if !templateIdentifier(templateID) {
		return "", fmt.Errorf("template id must be a canonical lowercase identifier no longer than %d bytes", MaxTemplateIdentifierBytes)
	}
	return EntityDValue(EntityTemplate, scope, templateID)
}

// TemplateCoordinate builds the addressable kind-30910 coordinate of one
// author's template. The author participates in the coordinate, so two signers
// publishing the same template id are two templates.
func TemplateCoordinate(author, scope, templateID string) (string, error) {
	if _, err := TemplateDValue(scope, templateID); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityTemplate, author, scope, templateID)
}

// ParseTemplateCoordinate decomposes a template coordinate into its author,
// scope, anchor repository, team, and template id.
func ParseTemplateCoordinate(coordinate string) (author, scope, repository, team, templateID string, err error) {
	scope, templateID, err = parseEntityCoordinate(coordinate, EntityTemplate)
	if err != nil {
		return "", "", "", "", "", err
	}
	repository, team, err = TemplateAnchor(scope)
	if err != nil {
		return "", "", "", "", "", err
	}
	if !templateIdentifier(templateID) {
		return "", "", "", "", "", fmt.Errorf("template coordinate id must be a canonical lowercase identifier")
	}
	author = strings.SplitN(coordinate, ":", 3)[1]
	if !lowerHexID(author) {
		return "", "", "", "", "", fmt.Errorf("template coordinate author must be a lowercase public key")
	}
	return author, scope, repository, team, templateID, nil
}

// Scope returns the canonical entity scope of this template.
func (t TemplateV1) Scope() (string, error) { return TemplateScope(t.Repository, t.Team) }

// Recurring reports whether this template defines an enabled recurrence.
func (t TemplateV1) Recurring() bool {
	return t.Variant == TemplateVariantIssue && t.Issue != nil &&
		t.Issue.Recurrence != nil && t.Issue.Recurrence.Enabled
}

// FormField returns the definition of one form key.
func (f TemplateIntakeFormV1) FormField(key string) (TemplateFormFieldV1, bool) {
	for _, field := range f.Fields {
		if field.Key == key {
			return field, true
		}
	}
	return TemplateFormFieldV1{}, false
}

// CanonicalTemplateV1 validates a template and returns its canonical form:
// every collection sorted by its stable identity and every empty collection
// normalized to absent.
func CanonicalTemplateV1(input TemplateV1) (TemplateV1, error) {
	payload := input
	if payload.Schema != SchemaTemplateV1 {
		return TemplateV1{}, fmt.Errorf("template schema must be %s", SchemaTemplateV1)
	}
	if _, err := TemplateScope(payload.Repository, payload.Team); err != nil {
		return TemplateV1{}, err
	}
	if !templateIdentifier(payload.TemplateID) {
		return TemplateV1{}, fmt.Errorf("template_id must be a canonical lowercase identifier no longer than %d bytes", MaxTemplateIdentifierBytes)
	}
	if !payload.Variant.Valid() {
		return TemplateV1{}, fmt.Errorf("unknown template variant %q", payload.Variant)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return TemplateV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return TemplateV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return TemplateV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if !templateDisplayName(payload.Name) {
		return TemplateV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxTemplateNameBytes)
	}
	if payload.Description != "" && !templateText(payload.Description, MaxTemplateDescriptionBytes) {
		return TemplateV1{}, fmt.Errorf("description must be canonical UTF-8 no longer than %d bytes", MaxTemplateDescriptionBytes)
	}

	// Exactly one body, and it is the one the variant names. An unused body is
	// refused rather than dropped: silently discarding it would let a signer
	// believe they published rules nothing would ever read.
	bodies := 0
	for _, present := range []bool{payload.Issue != nil, payload.Project != nil, payload.IntakeForm != nil} {
		if present {
			bodies++
		}
	}
	if bodies != 1 {
		return TemplateV1{}, fmt.Errorf("a template must carry exactly the one body its variant names")
	}

	switch payload.Variant {
	case TemplateVariantIssue:
		if payload.Issue == nil {
			return TemplateV1{}, fmt.Errorf("an issue template must carry an issue body")
		}
		issue, err := canonicalTemplateIssue(payload.Repository, *payload.Issue)
		if err != nil {
			return TemplateV1{}, err
		}
		payload.Issue = &issue
	case TemplateVariantProject:
		if payload.Project == nil {
			return TemplateV1{}, fmt.Errorf("a project template must carry a project body")
		}
		project, err := canonicalTemplateProject(payload.Repository, *payload.Project)
		if err != nil {
			return TemplateV1{}, err
		}
		payload.Project = &project
	case TemplateVariantIntakeForm:
		if payload.IntakeForm == nil {
			return TemplateV1{}, fmt.Errorf("an intake-form template must carry an intake_form body")
		}
		// An intake request is anchored at its repository and is authored by a
		// submitter who may hold no grant at all, so nothing in a request can
		// prove that a team-scoped form was the one intended: the team is what
		// triage decides afterwards. Repository scope is therefore a structural
		// requirement, not a simplification.
		if payload.Team != "" {
			return TemplateV1{}, fmt.Errorf("an intake-form template must be repository-scoped, because an intake request cannot prove a team-scoped form was intended")
		}
		form, err := canonicalTemplateIntakeForm(*payload.IntakeForm)
		if err != nil {
			return TemplateV1{}, err
		}
		payload.IntakeForm = &form
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return TemplateV1{}, fmt.Errorf("encode template: %w", err)
	}
	if len(encoded) > MaxTemplateBytes {
		return TemplateV1{}, fmt.Errorf("template exceeds %d bytes", MaxTemplateBytes)
	}
	return payload, nil
}

// ValidateTemplate reports whether a template is valid and already canonically
// ordered. The wire form is required to be canonical so one template has one
// encoding, and so a projection digest means the same thing to every reader.
func ValidateTemplate(payload TemplateV1) error {
	canonical, err := CanonicalTemplateV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("template is not canonically ordered")
	}
	return nil
}

// ValidateTemplateRevisionSuccession enforces the cross-revision invariants a
// new template must satisfy against the revision it replaces.
//
// Only identity is immutable: scope and template id, because they are the
// coordinate, and variant, because a task's provenance and an intake request's
// pin already assert what kind of definition they resolved. Everything else may
// change freely, and that is safe rather than lax: every consumer of a template
// pins the exact revision it used, so a later revision cannot retroactively
// restate what an earlier one meant.
func ValidateTemplateRevisionSuccession(previous, next TemplateV1) error {
	if previous.Repository != next.Repository || previous.Team != next.Team {
		return fmt.Errorf("template revision changes its scope")
	}
	if previous.TemplateID != next.TemplateID {
		return fmt.Errorf("template revision changes its template_id")
	}
	if previous.Variant != next.Variant {
		return fmt.Errorf("template revision changes its variant from %q to %q", previous.Variant, next.Variant)
	}
	return nil
}

// BuildTemplateEntity constructs the kind-30910 template entity. Its generic
// scope is the repository or team coordinate and its generic id is the
// caller-chosen template id, so d is template:<encoded-scope>:<template-id>.
func BuildTemplateEntity(payload TemplateV1) (CollaborationEntity, error) {
	canonical, err := CanonicalTemplateV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	scope, err := canonical.Scope()
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityTemplate, scope, canonical.TemplateID, canonical)
}

// DecodeTemplate strictly decodes a template entity and proves that its generic
// identity agrees with its typed payload.
func DecodeTemplate(entity CollaborationEntity) (TemplateV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return TemplateV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityTemplate {
		return TemplateV1{}, fmt.Errorf("entity is not a template")
	}
	var payload TemplateV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return TemplateV1{}, fmt.Errorf("decode template: %w", err)
	}
	if err := ValidateTemplate(payload); err != nil {
		return TemplateV1{}, err
	}
	scope, err := payload.Scope()
	if err != nil {
		return TemplateV1{}, err
	}
	if entity.Scope != scope || entity.ID != payload.TemplateID {
		return TemplateV1{}, fmt.Errorf("template entity identity does not match data")
	}
	return payload, nil
}

// TemplateDigest is the stable identity of one canonical template payload.
func TemplateDigest(payload TemplateV1) (string, error) {
	canonical, err := CanonicalTemplateV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode template: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// ---------------------------------------------------------------------------
// Exact template provenance carried on a task
// ---------------------------------------------------------------------------

// TemplateTaskReferencePrefixV1 marks a task's template_id as an exact,
// revision-pinned template reference rather than an opaque legacy string.
//
// TaskStateV3.TemplateID has always been one opaque string, and the formula
// subsystem already writes `formula@revision/step` into it. Adding a second
// task field would have meant a V3 schema change, a materializer change, and a
// migration, to carry a fact that fits inside the field that already exists --
// so the reference is a single atomic versioned token instead. A value that
// does not begin with this prefix is legacy, unpinned provenance and stays
// readable; only the versioned form proves a revision.
const TemplateTaskReferencePrefixV1 = "template-v1:"

// BuildTemplateTaskReferenceV1 encodes an exact template coordinate and event
// ID as the single atomic value a task's template_id carries.
//
// The coordinate is base64url encoded without padding because it contains
// colons: an unencoded coordinate and a delimiter would make the reference
// ambiguous the first time a scope nested another coordinate, which every
// team-scoped template does.
func BuildTemplateTaskReferenceV1(coordinate, eventID string) (string, error) {
	if _, _, _, _, _, err := ParseTemplateCoordinate(coordinate); err != nil {
		return "", fmt.Errorf("template reference coordinate: %w", err)
	}
	if !lowerHexID(eventID) {
		return "", fmt.Errorf("template reference event ID must be a lowercase event ID")
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(coordinate))
	reference := TemplateTaskReferencePrefixV1 + encoded + ":" + eventID
	if len(reference) > MaxFormulaFieldBytes {
		return "", fmt.Errorf("template reference exceeds %d bytes", MaxFormulaFieldBytes)
	}
	return reference, nil
}

// ParseTemplateTaskReferenceV1 decodes an exact template reference. It refuses
// anything that is not one, including a legacy opaque template_id: a caller
// asking for a revision is entitled to a revision or an error, never a guess.
func ParseTemplateTaskReferenceV1(value string) (coordinate, eventID string, err error) {
	if !strings.HasPrefix(value, TemplateTaskReferencePrefixV1) {
		return "", "", fmt.Errorf("value is not a %s template reference", TemplateTaskReferencePrefixV1)
	}
	body := strings.TrimPrefix(value, TemplateTaskReferencePrefixV1)
	encoded, eventID, found := strings.Cut(body, ":")
	if !found {
		return "", "", fmt.Errorf("template reference must carry an encoded coordinate and an event ID")
	}
	if strings.Contains(eventID, ":") {
		return "", "", fmt.Errorf("template reference must carry exactly one event ID")
	}
	raw, decodeErr := base64.RawURLEncoding.DecodeString(encoded)
	if decodeErr != nil {
		return "", "", fmt.Errorf("template reference coordinate is not canonical base64url: %w", decodeErr)
	}
	coordinate = string(raw)
	if _, _, _, _, _, err := ParseTemplateCoordinate(coordinate); err != nil {
		return "", "", fmt.Errorf("template reference coordinate: %w", err)
	}
	if !lowerHexID(eventID) {
		return "", "", fmt.Errorf("template reference event ID must be a lowercase event ID")
	}
	// The round trip is what makes the encoding canonical: base64url admits
	// non-minimal spellings of the same bytes, and two spellings of one
	// reference would be two provenance values for one revision.
	rebuilt, buildErr := BuildTemplateTaskReferenceV1(coordinate, eventID)
	if buildErr != nil {
		return "", "", buildErr
	}
	if rebuilt != value {
		return "", "", fmt.Errorf("template reference is not canonically encoded")
	}
	return coordinate, eventID, nil
}

// IsTemplateTaskReferenceV1 reports whether a task's template_id claims to be
// an exact template reference. It says nothing about whether it is a valid one.
func IsTemplateTaskReferenceV1(value string) bool {
	return strings.HasPrefix(value, TemplateTaskReferencePrefixV1)
}

// ---------------------------------------------------------------------------
// Title substitution
// ---------------------------------------------------------------------------

// ValidateTemplateTitlePattern reports whether a pattern is a legal member of
// the frozen substitution language.
func ValidateTemplateTitlePattern(pattern string) error {
	if !templateText(pattern, MaxTemplateTitlePatternBytes) {
		return fmt.Errorf("title_pattern must be canonical non-empty UTF-8 no longer than %d bytes", MaxTemplateTitlePatternBytes)
	}
	for index := 0; index < len(pattern); index++ {
		if pattern[index] != '$' {
			continue
		}
		if index+1 >= len(pattern) || pattern[index+1] != '{' {
			// A lone `$` is ordinary text. Only `${` opens a token.
			continue
		}
		end := strings.IndexByte(pattern[index:], '}')
		if end < 0 {
			return fmt.Errorf("title_pattern has an unclosed substitution token")
		}
		token := pattern[index : index+end+1]
		if _, known := templateTitleTokens[token]; !known {
			return fmt.Errorf("title_pattern names unknown substitution token %q", token)
		}
		index += end
	}
	return nil
}

// TemplateTitlePatternUsesOccurrence reports whether a pattern names any
// occurrence token, and therefore needs a recurrence context to expand.
func TemplateTitlePatternUsesOccurrence(pattern string) bool {
	for token := range templateTitleTokens {
		if strings.Contains(pattern, token) {
			return true
		}
	}
	return false
}

// ExpandTemplateTitlePattern performs exactly one non-recursive pass. A value
// that itself looks like a token is inserted literally and never re-scanned.
func ExpandTemplateTitlePattern(pattern string, values map[string]string) (string, error) {
	if err := ValidateTemplateTitlePattern(pattern); err != nil {
		return "", err
	}
	var builder strings.Builder
	for index := 0; index < len(pattern); index++ {
		if pattern[index] != '$' || index+1 >= len(pattern) || pattern[index+1] != '{' {
			builder.WriteByte(pattern[index])
			continue
		}
		end := strings.IndexByte(pattern[index:], '}')
		token := pattern[index : index+end+1]
		value, provided := values[token]
		if !provided {
			return "", fmt.Errorf("title_pattern names %s but no occurrence context was supplied", token)
		}
		builder.WriteString(value)
		index += end
	}
	expanded := builder.String()
	if !templateText(expanded, MaxTemplateTitlePatternBytes) {
		return "", fmt.Errorf("expanded title is not canonical non-empty UTF-8 no longer than %d bytes", MaxTemplateTitlePatternBytes)
	}
	return expanded, nil
}

// ---------------------------------------------------------------------------
// Form answers
// ---------------------------------------------------------------------------

// ValidateTemplateFormAnswer reports whether a raw string answer satisfies one
// typed field definition. Every intake answer is a string on the wire, so this
// is the one place a type becomes a rule.
func ValidateTemplateFormAnswer(field TemplateFormFieldV1, value string) error {
	switch field.Type {
	case TemplateFormFieldString:
		if !intakeText(value, MaxTemplateFormValueBytes) {
			return fmt.Errorf("must be canonical non-empty UTF-8 no longer than %d bytes", MaxTemplateFormValueBytes)
		}
		if field.MinBytes != nil && len(value) < int(*field.MinBytes) {
			return fmt.Errorf("must be at least %d bytes", *field.MinBytes)
		}
		if field.MaxBytes != nil && len(value) > int(*field.MaxBytes) {
			return fmt.Errorf("must be at most %d bytes", *field.MaxBytes)
		}
	case TemplateFormFieldInteger:
		number, ok := parseCanonicalInt64(value)
		if !ok {
			return fmt.Errorf("must be a canonical decimal integer")
		}
		if field.Min != "" {
			minimum, _ := parseCanonicalInt64(field.Min)
			if number < minimum {
				return fmt.Errorf("must be at least %s", field.Min)
			}
		}
		if field.Max != "" {
			maximum, _ := parseCanonicalInt64(field.Max)
			if number > maximum {
				return fmt.Errorf("must be at most %s", field.Max)
			}
		}
	case TemplateFormFieldBoolean:
		if value != "true" && value != "false" {
			return fmt.Errorf("must be exactly true or false")
		}
	case TemplateFormFieldDate:
		if _, err := parseTemplateDate(value); err != nil {
			return fmt.Errorf("must be a strict YYYY-MM-DD calendar date")
		}
		if field.Min != "" && value < field.Min {
			return fmt.Errorf("must not be earlier than %s", field.Min)
		}
		if field.Max != "" && value > field.Max {
			return fmt.Errorf("must not be later than %s", field.Max)
		}
	default:
		return fmt.Errorf("unknown field type %q", field.Type)
	}
	if len(field.Enum) > 0 {
		for _, candidate := range field.Enum {
			if candidate == value {
				return nil
			}
		}
		return fmt.Errorf("must be one of the %d enumerated values", len(field.Enum))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Canonicalization helpers
// ---------------------------------------------------------------------------

func canonicalTemplateIssue(repository string, input TemplateIssueV1) (TemplateIssueV1, error) {
	issue := input
	if err := ValidateTemplateTitlePattern(issue.TitlePattern); err != nil {
		return TemplateIssueV1{}, err
	}
	if issue.Description != "" && !templateText(issue.Description, MaxTemplateTextBytes) {
		return TemplateIssueV1{}, fmt.Errorf("issue.description must be canonical UTF-8 no longer than %d bytes", MaxTemplateTextBytes)
	}
	if issue.AcceptanceCriteria != "" && !templateText(issue.AcceptanceCriteria, MaxTemplateTextBytes) {
		return TemplateIssueV1{}, fmt.Errorf("issue.acceptance_criteria must be canonical UTF-8 no longer than %d bytes", MaxTemplateTextBytes)
	}
	if issue.IssueType != "" && !templateIdentifier(issue.IssueType) {
		return TemplateIssueV1{}, fmt.Errorf("issue.issue_type must be a canonical lowercase identifier")
	}
	if issue.WorkflowStateID != "" && !templateIdentifier(issue.WorkflowStateID) {
		return TemplateIssueV1{}, fmt.Errorf("issue.workflow_state_id must be a canonical lowercase identifier")
	}
	if issue.Priority != nil {
		if *issue.Priority < 0 || *issue.Priority > MaxWorkflowPriorityValue {
			return TemplateIssueV1{}, fmt.Errorf("issue.priority must be the numeric level 0..%d", MaxWorkflowPriorityValue)
		}
	}

	labels, err := canonicalTemplateIdentifierSet("issue.label_ids", issue.LabelIDs, MaxTemplateLabelIDs)
	if err != nil {
		return TemplateIssueV1{}, err
	}
	issue.LabelIDs = labels

	if len(issue.ProjectIDs) > MaxTemplateProjectIDs {
		return TemplateIssueV1{}, fmt.Errorf("issue.project_ids must contain at most %d entries", MaxTemplateProjectIDs)
	}
	if len(issue.ProjectIDs) == 0 {
		issue.ProjectIDs = nil
	} else {
		projects := append([]string(nil), issue.ProjectIDs...)
		sort.Strings(projects)
		for index, coordinate := range projects {
			_, _, projectRepository, _, parseErr := ParseProjectCoordinate(coordinate)
			if parseErr != nil {
				return TemplateIssueV1{}, fmt.Errorf("issue.project_ids: %w", parseErr)
			}
			if projectRepository != repository {
				return TemplateIssueV1{}, fmt.Errorf("issue.project_ids names a project outside repository %s", repository)
			}
			if index > 0 && projects[index-1] == coordinate {
				return TemplateIssueV1{}, fmt.Errorf("issue.project_ids repeats %q", coordinate)
			}
		}
		issue.ProjectIDs = projects
	}

	if issue.CycleID != "" {
		_, cycleRepository, _, _, cycleErr := ParseCycleCoordinate(issue.CycleID)
		if cycleErr != nil {
			return TemplateIssueV1{}, fmt.Errorf("issue.cycle_id: %w", cycleErr)
		}
		if cycleRepository != repository {
			return TemplateIssueV1{}, fmt.Errorf("issue.cycle_id names a cycle outside repository %s", repository)
		}
	}

	if issue.Recurrence != nil {
		schedule, scheduleErr := CanonicalRecurrenceScheduleV1(*issue.Recurrence)
		if scheduleErr != nil {
			return TemplateIssueV1{}, fmt.Errorf("issue.recurrence: %w", scheduleErr)
		}
		issue.Recurrence = &schedule
	}
	return issue, nil
}

func canonicalTemplateProject(repository string, input TemplateProjectV1) (TemplateProjectV1, error) {
	project := input
	if !project.Variant.Valid() {
		return TemplateProjectV1{}, fmt.Errorf("project.variant %q is not a project-family variant", project.Variant)
	}
	if project.Name != "" && !templateDisplayName(project.Name) {
		return TemplateProjectV1{}, fmt.Errorf("project.name must be canonical non-empty UTF-8 no longer than %d bytes", MaxTemplateNameBytes)
	}
	if project.Description != "" && !templateText(project.Description, MaxProjectDescriptionBytes) {
		return TemplateProjectV1{}, fmt.Errorf("project.description must be canonical UTF-8 no longer than %d bytes", MaxProjectDescriptionBytes)
	}
	if project.Lead != "" && !lowerHexID(project.Lead) {
		return TemplateProjectV1{}, fmt.Errorf("project.lead must be a lowercase public key")
	}
	if project.Status != "" && !project.Status.Valid() {
		return TemplateProjectV1{}, fmt.Errorf("project.status %q is not a project status", project.Status)
	}
	if project.Health != "" && !project.Health.Valid() {
		return TemplateProjectV1{}, fmt.Errorf("project.health %q is not a project health", project.Health)
	}
	if project.Priority != nil && (*project.Priority < 0 || *project.Priority > MaxProjectPriorityValue) {
		return TemplateProjectV1{}, fmt.Errorf("project.priority must be the numeric level 0..%d", MaxProjectPriorityValue)
	}
	if project.Parent != "" {
		_, _, parentRepository, _, err := ParseProjectCoordinate(project.Parent)
		if err != nil {
			return TemplateProjectV1{}, fmt.Errorf("project.parent: %w", err)
		}
		if parentRepository != repository {
			return TemplateProjectV1{}, fmt.Errorf("project.parent names a project outside repository %s", repository)
		}
	}
	if len(project.DependsOn) > MaxTemplateProjectDependencies {
		return TemplateProjectV1{}, fmt.Errorf("project.depends_on must contain at most %d entries", MaxTemplateProjectDependencies)
	}
	if len(project.DependsOn) == 0 {
		project.DependsOn = nil
	} else {
		dependencies := append([]string(nil), project.DependsOn...)
		sort.Strings(dependencies)
		for index, coordinate := range dependencies {
			_, _, dependencyRepository, _, err := ParseProjectCoordinate(coordinate)
			if err != nil {
				return TemplateProjectV1{}, fmt.Errorf("project.depends_on: %w", err)
			}
			if dependencyRepository != repository {
				return TemplateProjectV1{}, fmt.Errorf("project.depends_on names a project outside repository %s", repository)
			}
			if index > 0 && dependencies[index-1] == coordinate {
				return TemplateProjectV1{}, fmt.Errorf("project.depends_on repeats %q", coordinate)
			}
		}
		project.DependsOn = dependencies
	}
	if project.RollupPolicy != nil && !project.RollupPolicy.Subprojects.Valid() {
		return TemplateProjectV1{}, fmt.Errorf("project.rollup_policy.subprojects %q is unknown", project.RollupPolicy.Subprojects)
	}
	if project.RoadmapRank != nil && (*project.RoadmapRank < 0 || *project.RoadmapRank > MaxProjectRoadmapRank) {
		return TemplateProjectV1{}, fmt.Errorf("project.roadmap_rank must be 0..%d", MaxProjectRoadmapRank)
	}
	return project, nil
}

func canonicalTemplateIntakeForm(input TemplateIntakeFormV1) (TemplateIntakeFormV1, error) {
	form := input
	if len(form.Fields) == 0 {
		return TemplateIntakeFormV1{}, fmt.Errorf("intake_form.fields must not be empty")
	}
	if len(form.Fields) > MaxTemplateFormFields {
		return TemplateIntakeFormV1{}, fmt.Errorf("intake_form.fields must contain at most %d entries", MaxTemplateFormFields)
	}
	fields := append([]TemplateFormFieldV1(nil), form.Fields...)
	sort.SliceStable(fields, func(i, j int) bool { return fields[i].Key < fields[j].Key })
	for index := range fields {
		field, err := canonicalTemplateFormField(fields[index])
		if err != nil {
			return TemplateIntakeFormV1{}, err
		}
		if index > 0 && fields[index-1].Key == field.Key {
			return TemplateIntakeFormV1{}, fmt.Errorf("intake_form.fields repeats key %q", field.Key)
		}
		fields[index] = field
	}
	form.Fields = fields
	return form, nil
}

func canonicalTemplateFormField(input TemplateFormFieldV1) (TemplateFormFieldV1, error) {
	field := input
	if !intakeFormKey(field.Key) {
		return TemplateFormFieldV1{}, fmt.Errorf("form field key %q is not a canonical lowercase key no longer than %d bytes", field.Key, MaxIntakeFormKeyBytes)
	}
	if !templateDisplayName(field.Name) {
		return TemplateFormFieldV1{}, fmt.Errorf("form field %q name must be canonical non-empty UTF-8 no longer than %d bytes", field.Key, MaxTemplateNameBytes)
	}
	if !field.Type.Valid() {
		return TemplateFormFieldV1{}, fmt.Errorf("form field %q type %q is unknown", field.Key, field.Type)
	}
	if field.Required && field.Default != "" {
		return TemplateFormFieldV1{}, fmt.Errorf("form field %q is required and must not carry a default", field.Key)
	}

	// Type-inapplicable constraints are refused rather than ignored: a signer
	// who set max_bytes on a boolean believes something is being enforced.
	switch field.Type {
	case TemplateFormFieldString:
		if field.Min != "" || field.Max != "" {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q is a string and bounds its length with min_bytes/max_bytes", field.Key)
		}
		if field.MinBytes != nil && (*field.MinBytes < 0 || *field.MinBytes > MaxTemplateFormValueBytes) {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q min_bytes must be 0..%d", field.Key, MaxTemplateFormValueBytes)
		}
		if field.MaxBytes != nil && (*field.MaxBytes < 1 || *field.MaxBytes > MaxTemplateFormValueBytes) {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q max_bytes must be 1..%d", field.Key, MaxTemplateFormValueBytes)
		}
		if field.MinBytes != nil && field.MaxBytes != nil && *field.MinBytes > *field.MaxBytes {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q min_bytes exceeds max_bytes", field.Key)
		}
	case TemplateFormFieldInteger:
		if field.MinBytes != nil || field.MaxBytes != nil {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q is an integer and bounds its value with min/max", field.Key)
		}
		minimum, minimumSet := int64(0), field.Min != ""
		maximum, maximumSet := int64(0), field.Max != ""
		if minimumSet {
			value, ok := parseCanonicalInt64(field.Min)
			if !ok {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q min must be a canonical decimal integer", field.Key)
			}
			minimum = value
		}
		if maximumSet {
			value, ok := parseCanonicalInt64(field.Max)
			if !ok {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q max must be a canonical decimal integer", field.Key)
			}
			maximum = value
		}
		if minimumSet && maximumSet && minimum > maximum {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q min exceeds max", field.Key)
		}
	case TemplateFormFieldBoolean:
		if field.MinBytes != nil || field.MaxBytes != nil || field.Min != "" || field.Max != "" || len(field.Enum) > 0 {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q is a boolean and admits no enum or bounds; it already has exactly two values", field.Key)
		}
	case TemplateFormFieldDate:
		if field.MinBytes != nil || field.MaxBytes != nil {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q is a date and bounds its value with min/max", field.Key)
		}
		if field.Min != "" {
			if _, err := parseTemplateDate(field.Min); err != nil {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q min: %w", field.Key, err)
			}
		}
		if field.Max != "" {
			if _, err := parseTemplateDate(field.Max); err != nil {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q max: %w", field.Key, err)
			}
		}
		if field.Min != "" && field.Max != "" && field.Min > field.Max {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q min is later than max", field.Key)
		}
	}

	if len(field.Enum) > 0 {
		if field.Type != TemplateFormFieldString && field.Type != TemplateFormFieldInteger {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q type %q admits no enum", field.Key, field.Type)
		}
		if field.Min != "" || field.Max != "" || field.MinBytes != nil || field.MaxBytes != nil {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q closes its values with an enum and must not also carry bounds", field.Key)
		}
		if len(field.Enum) > MaxTemplateFormEnumValues {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q enum must contain at most %d values", field.Key, MaxTemplateFormEnumValues)
		}
		values := append([]string(nil), field.Enum...)
		sort.Strings(values)
		bare := TemplateFormFieldV1{Key: field.Key, Name: field.Name, Type: field.Type}
		for index, value := range values {
			if index > 0 && values[index-1] == value {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q enum repeats %q", field.Key, value)
			}
			if err := ValidateTemplateFormAnswer(bare, value); err != nil {
				return TemplateFormFieldV1{}, fmt.Errorf("form field %q enum value %q %v", field.Key, value, err)
			}
		}
		field.Enum = values
	} else {
		field.Enum = nil
	}

	if field.Default != "" {
		if err := ValidateTemplateFormAnswer(field, field.Default); err != nil {
			return TemplateFormFieldV1{}, fmt.Errorf("form field %q default %v", field.Key, err)
		}
	}
	return field, nil
}

func canonicalTemplateIdentifierSet(name string, input []string, limit int) ([]string, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > limit {
		return nil, fmt.Errorf("%s must contain at most %d entries", name, limit)
	}
	values := append([]string(nil), input...)
	sort.Strings(values)
	for index, value := range values {
		if !templateIdentifier(value) {
			return nil, fmt.Errorf("%s value %q is not a canonical lowercase identifier", name, value)
		}
		if index > 0 && values[index-1] == value {
			return nil, fmt.Errorf("%s repeats %q", name, value)
		}
	}
	return values, nil
}

// TemplateIdentifierValue reports whether value is a canonical template-family
// identifier. It is exported so the pure evaluator holds a caller's override to
// exactly the rule a template's own defaults are held to, rather than to a
// second copy of the grammar that would eventually differ.
func TemplateIdentifierValue(value string) bool { return templateIdentifier(value) }

// templateIdentifier and templateDisplayName reuse the team-policy rules
// deliberately: a template scope nests a team coordinate, so the vocabularies
// have to agree on what a canonical name is.
func templateIdentifier(value string) bool { return teamPolicyIdentifier(value) }

func templateDisplayName(value string) bool {
	return len(value) <= MaxTemplateNameBytes && teamPolicyDisplayName(value)
}

func templateText(value string, maxBytes int) bool { return intakeText(value, maxBytes) }

// parseCanonicalInt64 reads exactly one spelling of an integer: no sign on
// zero, no leading zeros, no plus, no whitespace. Two spellings of one number
// would be two enum members and two digests.
func parseCanonicalInt64(value string) (int64, bool) {
	if value == "" || len(value) > 20 {
		return 0, false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	if strconv.FormatInt(number, 10) != value {
		return 0, false
	}
	return number, true
}

const templateDateLayout = "2006-01-02"

// parseTemplateDate reads a strict calendar date. The round trip is what makes
// it strict: Go accepts one-digit months for a two-digit layout, so
// "2026-9-1" and "2026-09-01" would otherwise be two encodings of one day.
func parseTemplateDate(value string) (time.Time, error) {
	parsed, err := time.ParseInLocation(templateDateLayout, value, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("date must be a strict YYYY-MM-DD calendar date")
	}
	if parsed.Format(templateDateLayout) != value {
		return time.Time{}, fmt.Errorf("date %q is not canonically formatted", value)
	}
	return parsed, nil
}
