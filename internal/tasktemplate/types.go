// Package tasktemplate is the reference implementation of
// manifest.template.v1 instantiation, intake-form conformance, and recurrence
// evaluation.
//
// It is deliberately pure: it imports the protocol contract and nothing else.
// No index, no SQL, no store, no service, no clock, no network. That is the
// whole point -- a template is signed state a relay-direct client must be able
// to act on for itself, so "what does this template produce" and "is this
// request well formed" and "what is due right now" have to live somewhere a
// browser port can be proven equal to, not inside a coordinator. Every
// optimization added later is required to agree with this package; where it
// cannot, it must fall back to it.
//
// Nothing here decides authority and nothing here publishes. An instantiation
// produces the parameters an ordinary `task/create` then travels through, with
// ordinary workflow enforcement and ordinary signing unchanged. A recurrence
// plan produces the occurrences that are due at an explicit instant; who may
// act on them is settled elsewhere.
package tasktemplate

import (
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaTemplateEvaluationV1 names the evidence envelope an evaluation emits.
const SchemaTemplateEvaluationV1 = "manifest.template-evaluation.v1"

// RevisionStatus is the three-valued outcome of resolving one exact template
// revision.
//
// It is three-valued for the same reason a saved-view predicate is: "I could
// not find the revision you pinned" is not "the revision you pinned says no".
// Collapsing them would turn a coverage gap into a refusal a requester could
// never fix.
type RevisionStatus string

const (
	// RevisionResolved means the exact pinned revision was found and its
	// projection is settled.
	RevisionResolved RevisionStatus = "resolved"
	// RevisionUnresolved means the exact pinned revision is not available. It
	// never means "use the current one": a template resolved through a
	// replaceable coordinate would let a later revision retroactively change
	// whether an already-signed request was well formed.
	RevisionUnresolved RevisionStatus = "unresolved"
	// RevisionIncomplete means the revision was found under a qualified
	// projection: a predecessor is still pending, so what it means could still
	// change.
	RevisionIncomplete RevisionStatus = "incomplete"
)

func (s RevisionStatus) Valid() bool {
	switch s {
	case RevisionResolved, RevisionUnresolved, RevisionIncomplete:
		return true
	default:
		return false
	}
}

// TemplateRevision is one exact, immutable template revision.
type TemplateRevision struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
	// CreatedAt is the outer event's timestamp. A schedule cannot generate an
	// occurrence before the revision that defines it existed.
	CreatedAt int64               `json:"created_at"`
	Template  protocol.TemplateV1 `json:"template"`
}

// TemplateRevisionResult is a resolver's complete answer about one pin.
type TemplateRevisionResult struct {
	Status RevisionStatus `json:"status"`
	// Reason is a stable code explaining a non-resolved status. It is never a
	// message a caller has to parse.
	Reason   string            `json:"reason,omitempty"`
	Revision *TemplateRevision `json:"revision,omitempty"`
}

// WorkflowFacts is the workflow evidence an instantiation is validated against.
//
// Workflow values are authoritative at instantiation, not at template
// publication: a template may outlive or precede a workflow revision, so a
// state that was enabled when somebody wrote the template proves nothing about
// whether it is enabled now.
type WorkflowFacts struct {
	// Required reports whether the anchor repository's pinned policy revision
	// demands workflow enforcement. When it does not, a configured value is
	// still checked if a configuration is supplied, because a template naming a
	// state nothing recognizes is a mistake in either mode.
	Required bool `json:"required"`
	// Complete is false when the workflow projection is qualified. Incomplete
	// evidence fails closed; it is never treated as "no constraint".
	Complete   bool   `json:"complete"`
	Reason     string `json:"reason,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	// Configuration is the exact revision named by EventID.
	Configuration *protocol.WorkflowConfigurationV1 `json:"configuration,omitempty"`
}

// ScopeFacts is the projection of one entity family -- projects or cycles -- as
// known to the reader performing the instantiation.
//
// Membership is never read from here. What these facts settle is whether a
// coordinate the template names still resolves: a default that points at a
// project nobody can find would create a task nothing could ever show.
type ScopeFacts struct {
	Complete    bool     `json:"complete"`
	Reason      string   `json:"reason,omitempty"`
	Coordinates []string `json:"coordinates,omitempty"`
}

// InstantiationFacts is everything one instantiation is allowed to read beyond
// the template revision itself.
type InstantiationFacts struct {
	Repository string        `json:"repository"`
	Workflow   WorkflowFacts `json:"workflow"`
	Projects   ScopeFacts    `json:"projects"`
	Cycles     ScopeFacts    `json:"cycles"`
}

// IssueOverrides is what the caller explicitly stated.
//
// Every member is a pointer because "unstated" and "stated as empty" are
// different answers: an unstated field takes the template's default, and a
// field stated as empty clears the default. Two booleans or a sentinel string
// could not express the second without making "" ambiguous.
type IssueOverrides struct {
	Title              *string   `json:"title,omitempty"`
	Description        *string   `json:"description,omitempty"`
	IssueType          *string   `json:"issue_type,omitempty"`
	AcceptanceCriteria *string   `json:"acceptance_criteria,omitempty"`
	WorkflowStateID    *string   `json:"workflow_state_id,omitempty"`
	Priority           *int32    `json:"priority,omitempty"`
	LabelIDs           *[]string `json:"label_ids,omitempty"`
	ProjectIDs         *[]string `json:"project_ids,omitempty"`
	CycleID            *string   `json:"cycle_id,omitempty"`
}

// OccurrenceContext is the recurrence instance an instantiation belongs to. It
// is supplied by the recurrence evaluator and never by a caller: the token
// values a title expands with are derived from the schedule, so a caller that
// could set them could forge an occurrence identity.
type OccurrenceContext struct {
	UTC int64 `json:"utc"`
	// Local is the resolved wall-clock instant in the schedule's zone,
	// YYYY-MM-DDTHH:MM.
	Local string `json:"local"`
	Index int32  `json:"index"`
	Key   string `json:"key"`
}

// IssueInstantiationInput is one complete, self-contained instantiation
// question.
type IssueInstantiationInput struct {
	Revision   TemplateRevisionResult `json:"revision"`
	Overrides  IssueOverrides         `json:"overrides"`
	Facts      InstantiationFacts     `json:"facts"`
	Occurrence *OccurrenceContext     `json:"occurrence,omitempty"`
}

// InstantiationEvidence is the reproducible proof of what was instantiated,
// against what, and how.
type InstantiationEvidence struct {
	Schema             string                     `json:"schema"`
	Repository         string                     `json:"repository"`
	TemplateCoordinate string                     `json:"template_coordinate"`
	TemplateEventID    string                     `json:"template_event_id"`
	TemplateDigest     string                     `json:"template_digest"`
	Variant            protocol.TemplateVariantV1 `json:"variant"`
	WorkflowEventID    string                     `json:"workflow_event_id,omitempty"`
	InputDigest        string                     `json:"input_digest"`
	ResultDigest       string                     `json:"result_digest"`
}

// IssueInstantiation is the complete set of ordinary task-creation parameters a
// template resolves to, plus its evidence.
//
// It is not a task and it is not an operation. It is what a caller then hands
// to the unchanged `task/create` path, which applies workflow enforcement,
// hierarchy, queueing, and signing exactly as it does for a hand-written
// create.
type IssueInstantiation struct {
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	IssueType          string   `json:"issue_type,omitempty"`
	AcceptanceCriteria string   `json:"acceptance_criteria,omitempty"`
	WorkflowStateID    string   `json:"workflow_state_id,omitempty"`
	Priority           *int32   `json:"priority,omitempty"`
	LabelIDs           []string `json:"label_ids,omitempty"`
	ProjectIDs         []string `json:"project_ids,omitempty"`
	CycleID            string   `json:"cycle_id,omitempty"`
	// TemplateReference is the exact provenance value the created task records
	// in template_id.
	TemplateReference string `json:"template_reference"`
	// TaskID is set only for a recurrence instance, where identity is derived
	// rather than allocated.
	TaskID string `json:"task_id,omitempty"`
	// RecurrenceRule and NextOccurrence are set only for a recurrence instance.
	RecurrenceRule string                `json:"recurrence_rule,omitempty"`
	NextOccurrence *int64                `json:"next_occurrence,omitempty"`
	Evidence       InstantiationEvidence `json:"evidence"`
}

// ProjectOverrides is what the caller explicitly stated for a project prefill.
type ProjectOverrides struct {
	Name         *string                       `json:"name,omitempty"`
	Description  *string                       `json:"description,omitempty"`
	Lead         *string                       `json:"lead,omitempty"`
	Status       *protocol.ProjectStatus       `json:"status,omitempty"`
	Health       *protocol.ProjectHealth       `json:"health,omitempty"`
	Priority     *int32                        `json:"priority,omitempty"`
	Parent       *string                       `json:"parent,omitempty"`
	DependsOn    *[]string                     `json:"depends_on,omitempty"`
	RollupPolicy *protocol.ProjectRollupPolicy `json:"rollup_policy,omitempty"`
	RoadmapRank  *int64                        `json:"roadmap_rank,omitempty"`
}

// ProjectInstantiationInput is one complete project prefill question.
type ProjectInstantiationInput struct {
	Revision  TemplateRevisionResult `json:"revision"`
	Overrides ProjectOverrides       `json:"overrides"`
	Facts     InstantiationFacts     `json:"facts"`
}

// ProjectInstantiation is the resolved project prefill.
//
// Unset members are unset rather than defaulted. A template that said nothing
// about roadmap rank has not chosen one, and inventing a value here would be
// this package deciding something no signer did.
type ProjectInstantiation struct {
	Variant      protocol.ProjectVariant       `json:"variant"`
	Name         string                        `json:"name,omitempty"`
	Description  string                        `json:"description,omitempty"`
	Lead         string                        `json:"lead,omitempty"`
	Status       protocol.ProjectStatus        `json:"status,omitempty"`
	Health       protocol.ProjectHealth        `json:"health,omitempty"`
	Priority     *int32                        `json:"priority,omitempty"`
	Parent       string                        `json:"parent,omitempty"`
	DependsOn    []string                      `json:"depends_on,omitempty"`
	RollupPolicy *protocol.ProjectRollupPolicy `json:"rollup_policy,omitempty"`
	RoadmapRank  *int64                        `json:"roadmap_rank,omitempty"`
	Evidence     InstantiationEvidence         `json:"evidence"`
}

// FormOutcome is the three-valued result of intake-form conformance.
type FormOutcome string

const (
	// FormComplete means the request conforms to the exact revision it pinned,
	// or pinned no template at all and therefore violates no definition.
	FormComplete FormOutcome = "complete"
	// FormInvalid means the revision resolved and the request contradicts it.
	// This is a settled fact about signed bytes: it does not change if the
	// reader waits.
	FormInvalid FormOutcome = "invalid"
	// FormIncomplete means the pinned revision could not be resolved. The
	// request is not wrong; the reader cannot yet tell.
	FormIncomplete FormOutcome = "incomplete"
)

func (o FormOutcome) Valid() bool {
	switch o {
	case FormComplete, FormInvalid, FormIncomplete:
		return true
	default:
		return false
	}
}

// FormAnswer is one effective answer: what the request said, or what the
// definition defaults to when the request said nothing.
type FormAnswer struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Defaulted marks an answer supplied by the definition rather than by the
	// requester. It is presentation and evidence, never a claim the requester
	// said it.
	Defaulted bool `json:"defaulted,omitempty"`
}

// FormValidation is the complete conformance answer for one intake request.
type FormValidation struct {
	Outcome FormOutcome `json:"outcome"`
	// Reason is a stable code. Detail is human-readable and never parsed.
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// FieldKey names the single field a definite failure is attributed to.
	FieldKey           string `json:"field_key,omitempty"`
	TemplateCoordinate string `json:"template_coordinate,omitempty"`
	TemplateEventID    string `json:"template_event_id,omitempty"`
	TemplateDigest     string `json:"template_digest,omitempty"`
	// EffectiveAnswers is the sorted merge of stated answers and definition
	// defaults. It is a derived view: the request's signed bytes are unchanged
	// and still carry only what the requester actually said.
	EffectiveAnswers []FormAnswer `json:"effective_answers,omitempty"`
	AnswersDigest    string       `json:"answers_digest,omitempty"`
}

// Stable refusal and outcome reason codes.
//
// They are part of the contract: a caller decides what to do about a refusal by
// reading these, never by matching a message.
const (
	ReasonTemplateUnresolved     = "template_unresolved"
	ReasonTemplateIncomplete     = "template_incomplete"
	ReasonTemplateInvalid        = "template_invalid"
	ReasonTemplateVariant        = "template_variant_mismatch"
	ReasonTemplateScope          = "template_scope_mismatch"
	ReasonTemplateBody           = "template_body_missing"
	ReasonWorkflowUnavailable    = "template_workflow_unavailable"
	ReasonWorkflowIncomplete     = "template_workflow_incomplete"
	ReasonWorkflowScope          = "template_workflow_scope_mismatch"
	ReasonStateUnknown           = "template_state_unknown"
	ReasonStateDisabled          = "template_state_disabled"
	ReasonPriorityInvalid        = "template_priority_invalid"
	ReasonLabelUnknown           = "template_label_unknown"
	ReasonLabelDisabled          = "template_label_disabled"
	ReasonLabelGroupExclusive    = "template_label_group_exclusive"
	ReasonLabelGroupRequired     = "template_label_group_required"
	ReasonProjectUnknown         = "template_project_unknown"
	ReasonProjectFactsIncomplete = "template_project_facts_incomplete"
	ReasonCycleUnknown           = "template_cycle_unknown"
	ReasonCycleFactsIncomplete   = "template_cycle_facts_incomplete"
	ReasonTitleMissing           = "template_title_missing"
	ReasonTitleContext           = "template_title_occurrence_context_missing"
	ReasonOverrideInvalid        = "template_override_invalid"
	ReasonOccurrenceInvalid      = "template_occurrence_invalid"
	ReasonRecurrenceMissing      = "template_recurrence_missing"
	ReasonRecurrenceDisabled     = "template_recurrence_disabled"
	ReasonFactsInvalid           = "template_facts_invalid"
)

// Stable intake-form conformance reason codes.
const (
	ReasonFormUnpinned       = "form_unpinned"
	ReasonFormConforms       = "form_conforms"
	ReasonFormRevisionUnseen = "form_revision_unresolved"
	ReasonFormRevisionStale  = "form_revision_incomplete"
	ReasonFormCoordinate     = "form_coordinate_mismatch"
	ReasonFormVariant        = "form_template_not_a_form"
	ReasonFormUnknownField   = "form_unknown_field"
	ReasonFormMissingField   = "form_required_field_missing"
	ReasonFormFieldInvalid   = "form_field_invalid"
)

// Stable recurrence skip reason codes.
const (
	ReasonSkipNotRecurring    = "recurrence_not_defined"
	ReasonSkipDisabled        = "recurrence_disabled"
	ReasonSkipSeriesExhausted = "recurrence_series_exhausted"
)

// Refusal is a typed evaluator refusal carrying a stable reason code.
type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string {
	if r.Detail == "" {
		return r.Reason
	}
	return r.Reason + ": " + r.Detail
}

func refuse(reason, format string, args ...any) error {
	return &Refusal{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// RefusalReason returns the stable reason code of an evaluator error, or "" for
// anything that is not one.
func RefusalReason(err error) string {
	refusal, ok := err.(*Refusal)
	if !ok {
		return ""
	}
	return refusal.Reason
}
