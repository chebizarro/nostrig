// Package intake reduces one intake request's retained revisions and its triage
// decision stream into a projection.
//
// It is pure. It reads no clock, no file, no network, and no index: every input
// is passed in, including the evaluation instant and the policy revision in
// force. That is what lets a relay-direct client reach the same conclusion as a
// server-side projector from the same signed events, and what makes a rebuild
// reproduce a live ingest exactly.
package intake

import (
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ReasonCode is a stable machine-readable explanation.
//
// It is declared here rather than imported from the index store on purpose: a
// relay-direct client must be able to run this fold, and reaching into the
// store package for a string type would drag the whole index into a browser
// port. The indexer converts these to its own codes at its boundary.
type ReasonCode string

// ReasonMissingParent reports a decision whose causal parent has not been
// observed. It mirrors the index store's code of the same name, which is what
// the indexer converts it to.
const ReasonMissingParent ReasonCode = "missing_parent"

// Intake reason codes. Each distinguishes evidence that is missing from
// evidence that says no, because only one of the two is repaired by more
// discovery. A decision whose pinned revision has not been observed may still
// be released by that revision arriving; a decision whose pinned revision is
// observed at a different coordinate never will be.
const (
	// ReasonIntakeRevisionUnknown reports a decision pinning an intake revision
	// this workspace has not retained. It is pending, never rejected: relays
	// deliver out of order, and the revision may still arrive.
	ReasonIntakeRevisionUnknown ReasonCode = "intake_revision_unknown"
	// ReasonIntakePinMismatch reports a decision whose pinned event is known and
	// belongs to another intake. No amount of further discovery repairs it.
	ReasonIntakePinMismatch ReasonCode = "intake_pin_mismatch"
	// ReasonIntakeDecisionIncoherent reports a decision refused by the pin
	// binding itself -- most often one signed before the revision it claims to
	// have decided.
	ReasonIntakeDecisionIncoherent ReasonCode = "intake_decision_incoherent"
	// ReasonIntakeSurvivorUnknown reports a merge whose surviving intake
	// revision has not been observed.
	ReasonIntakeSurvivorUnknown ReasonCode = "intake_survivor_unknown"
	// ReasonIntakeForeignParent reports a decision whose causal parent is a
	// known decision about a different intake. Triage streams are per intake, so
	// this is a decided no rather than a wait.
	ReasonIntakeForeignParent ReasonCode = "intake_foreign_parent"
	// ReasonIntakeInvalidAncestry reports a decision descending from one that was
	// itself rejected. A successor cannot inherit authority its ancestor lacked.
	ReasonIntakeInvalidAncestry ReasonCode = "intake_invalid_ancestry"
	// ReasonIntakeAdmissionUnresolved reports a fold made without the repository
	// policy revision in force. It is not a quarantine: "I could not tell" and
	// "this is spam" are different statements.
	ReasonIntakeAdmissionUnresolved ReasonCode = "intake_admission_unresolved"
	// ReasonIntakeConfigurationUnresolved reports a request naming an SLA whose
	// pinned configuration revision has not been observed.
	ReasonIntakeConfigurationUnresolved ReasonCode = "intake_configuration_unresolved"
	// ReasonIntakeRequestAbsent reports decisions observed for an intake whose
	// request revision has not been.
	ReasonIntakeRequestAbsent ReasonCode = "intake_request_absent"
	// ReasonIntakeDecisionsPending reports a fold holding decisions that are
	// neither applied nor refused.
	ReasonIntakeDecisionsPending ReasonCode = "intake_decisions_pending"
	// ReasonIntakeTemplateDeferred reports a request pinning a template whose
	// definitions this contract revision does not evaluate. It is a deferral,
	// not an incompleteness to be repaired by discovery.
	ReasonIntakeTemplateDeferred ReasonCode = "intake_template_deferred"
)

// RequestRevision is one retained kind-30910 intake request event.
//
// Several revisions may share a coordinate, because the identity is bound to
// the request's words and not to its event: re-signing the same payload
// produces the same coordinate and a new event. They are not interchangeable,
// though -- created_at and the proof-of-work commitment differ -- so every
// revision is retained and one is selected.
type RequestRevision struct {
	EventID    string                         `json:"event_id"`
	Author     string                         `json:"author"`
	CreatedAt  int64                          `json:"created_at"`
	Coordinate string                         `json:"coordinate"`
	Request    protocol.IntakeRequestV1       `json:"request"`
	Evidence   protocol.IntakeEventEvidenceV1 `json:"evidence"`
}

// Decision is one retained kind-1900 triage operation about this intake.
type Decision struct {
	EventID   string                    `json:"event_id"`
	Author    string                    `json:"author"`
	CreatedAt int64                     `json:"created_at"`
	Op        protocol.OperationName    `json:"op"`
	Parents   []string                  `json:"parents,omitempty"`
	Payload   protocol.IntakeDecisionV1 `json:"payload"`
}

// KnownRevision is a request revision observed anywhere in the repository. It
// exists so a pin can be told apart from a pin that is merely unseen.
type KnownRevision struct {
	Coordinate string                   `json:"coordinate"`
	CreatedAt  int64                    `json:"created_at"`
	Request    protocol.IntakeRequestV1 `json:"request"`
}

// Input is everything one fold needs. Nothing is fetched.
type Input struct {
	// Coordinate is the intake this fold is about.
	Coordinate string `json:"coordinate"`
	// Revisions are the retained request revisions at that coordinate.
	Revisions []RequestRevision `json:"revisions,omitempty"`
	// Decisions are the retained triage operations targeting it.
	Decisions []Decision `json:"decisions,omitempty"`

	// Policy is the repository policy revision in force, resolved once per
	// repository per fold pass rather than per row. PolicyResolved is false when
	// it could not be resolved, which makes admission unresolved rather than
	// quarantined.
	Policy         protocol.AppliedRepositoryPolicyV1 `json:"-"`
	PolicyResolved bool                               `json:"policy_resolved"`

	// Configuration is the exact intake-configuration revision the request
	// pinned, when one was pinned and observed.
	Configuration         protocol.IntakeConfigurationV1 `json:"-"`
	ConfigurationEventID  string                         `json:"configuration_event_id,omitempty"`
	ConfigurationResolved bool                           `json:"configuration_resolved"`

	// KnownRevisions maps event ID to the revision observed at it, across every
	// intake in the repository. It answers "unseen or somebody else's" for a
	// decision pin and for a merge survivor.
	KnownRevisions map[string]KnownRevision `json:"-"`
	// KnownDecisionIntake maps a triage event ID to the intake it decided. A
	// causal parent found here under another coordinate is a foreign parent,
	// which is a refusal rather than an indefinite wait.
	KnownDecisionIntake map[string]string `json:"-"`

	// EvaluationInstant is the instant SLA breach is judged against. It is
	// supplied, never read from a clock.
	EvaluationInstant int64 `json:"evaluation_instant"`
}

// DecisionDisposition is what the fold did with one triage operation.
type DecisionDisposition string

const (
	DecisionApplied  DecisionDisposition = "applied"
	DecisionPending  DecisionDisposition = "pending"
	DecisionRejected DecisionDisposition = "rejected"
)

// Completeness reports each evidence dimension separately.
//
// One bit would conflate unrelated recovery paths: an unresolved policy is
// repaired by resolving policy, an unseen decision pin by more discovery, and a
// deferred template by a different workstream entirely. A caller that cannot
// tell them apart cannot act on any of them.
type Completeness struct {
	// RequestObserved is false when decisions exist for an intake whose request
	// revision does not.
	RequestObserved bool `json:"request_observed"`
	// AdmissionResolved is false when the policy revision in force was not
	// supplied.
	AdmissionResolved bool `json:"admission_resolved"`
	// ConfigurationResolved is false when the request pinned an intake
	// configuration revision that has not been observed.
	ConfigurationResolved bool `json:"configuration_resolved"`
	// DecisionsSettled is false while any decision is pending.
	DecisionsSettled bool `json:"decisions_settled"`
	// TemplateDeferred records that the request pinned a template whose
	// definitions this contract revision does not evaluate. It is not an
	// incompleteness discovery repairs.
	TemplateDeferred bool `json:"template_deferred"`
}

// Complete reports whether every repairable dimension is settled. A deferred
// template does not make a fold incomplete, because nothing this workspace can
// do would settle it.
func (c Completeness) Complete() bool {
	return c.RequestObserved && c.AdmissionResolved && c.ConfigurationResolved && c.DecisionsSettled
}

// Reasons lists, in a stable order, exactly why a fold is not settled.
//
// Each unsettled dimension names itself, so a caller can act on the one that
// concerns it rather than being handed a single "incomplete" it cannot route.
// The deferred-template code appears here too even though it does not make a
// fold incomplete, because a reader still needs to be told that a form was
// never checked against the template it names.
func (c Completeness) Reasons() []ReasonCode {
	var out []ReasonCode
	if !c.RequestObserved {
		out = append(out, ReasonIntakeRequestAbsent)
	}
	if !c.AdmissionResolved {
		out = append(out, ReasonIntakeAdmissionUnresolved)
	}
	if !c.ConfigurationResolved {
		out = append(out, ReasonIntakeConfigurationUnresolved)
	}
	if !c.DecisionsSettled {
		out = append(out, ReasonIntakeDecisionsPending)
	}
	if c.TemplateDeferred {
		out = append(out, ReasonIntakeTemplateDeferred)
	}
	return out
}

// Reason is the single code a caller that can only carry one should report. It
// is the first unsettled dimension in the order above, so the answer is stable.
func (c Completeness) Reason() ReasonCode {
	if reasons := c.Reasons(); len(reasons) > 0 {
		return reasons[0]
	}
	return ""
}

// SLAStatus is the derived service-level standing of one request.
//
// Satisfaction records the event as well as the instant, because two decisions
// may share a signed second and an audit has to name which one answered.
type SLAStatus struct {
	// Applies is false when the request named no policy, which per the contract
	// means no deadline exists rather than that a default is inherited.
	Applies  bool   `json:"applies"`
	PolicyID string `json:"policy_id,omitempty"`

	RespondBy int64 `json:"respond_by,omitempty"`
	ResolveBy int64 `json:"resolve_by,omitempty"`

	RespondedAt      int64  `json:"responded_at,omitempty"`
	RespondedEventID string `json:"responded_event_id,omitempty"`
	ResolvedAt       int64  `json:"resolved_at,omitempty"`
	ResolvedEventID  string `json:"resolved_event_id,omitempty"`

	// Settled is false while a pending decision could still qualify. A breach
	// reported over an unsettled stream would accuse a team of missing a
	// deadline they may have met with an event this workspace has not seen.
	Settled bool `json:"settled"`
}

// Breach is deliberately NOT a stored field.
//
// Whether a deadline has been missed depends on when you ask, and a projection
// that recorded the answer would be wrong a second later. Worse, it would not
// be rebuild-equivalent: a generation folded at 09:59 says "not breached" and a
// rebuild of the identical signed corpus at 10:01 says "breached", so an
// activation comparison would fail for no reason but the clock. What is stored
// is the deadline and the evidence that answered it; breach is derived by
// whoever is asking, at the instant they ask.

// RespondBreachedAt reports whether the response deadline was missed as of the
// supplied instant.
//
// An unsettled SLA never reports a breach. A pending decision may be the very
// acceptance that answered in time, and accusing a team of missing a deadline
// on the strength of evidence this workspace has not finished resolving is
// exactly the failure the settled flag exists to prevent.
func (s SLAStatus) RespondBreachedAt(instant int64) bool {
	if !s.Applies || !s.Settled {
		return false
	}
	return breached(s.RespondBy, s.RespondedAt, instant)
}

// ResolveBreachedAt reports whether the resolution deadline was missed as of
// the supplied instant.
func (s SLAStatus) ResolveBreachedAt(instant int64) bool {
	if !s.Applies || !s.Settled {
		return false
	}
	return breached(s.ResolveBy, s.ResolvedAt, instant)
}

// breached mirrors the protocol rule: nothing is missed until the deadline has
// passed, and after that a late answer is a breach that answering does not
// erase.
func breached(deadline, satisfiedAt, instant int64) bool {
	if deadline <= 0 || instant <= deadline {
		return false
	}
	if satisfiedAt > 0 {
		return satisfiedAt > deadline
	}
	return true
}
