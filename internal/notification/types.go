// Package notification is the reference implementation of Manifest
// notification derivation.
//
// It is deliberately pure: it imports the protocol contract and the saved-view
// reference evaluator and nothing else. No index, no SQL, no store, no service,
// no clock. That is the whole point -- a notification is a conclusion drawn from
// signed state, so a relay-direct client has to be able to draw it for itself.
// If the semantics lived in the worker, "your inbox" would mean "whatever the
// server decided to tell you", and the Nostr-first claim would be a deployment
// detail rather than a property.
//
// The server-side worker exists for recipients who are offline and for push and
// email adapters. It runs this same package. Both paths produce the same
// idempotency key -- recipient, source event, rule revision, channel -- so a
// notification a client derived for itself and the delivery a worker sent it
// coalesce into one inbox entry rather than two.
//
// Nothing here reads a clock, a file, or the network. An evaluation is a pure
// function of (source event, facts, evaluation instant), which is what makes its
// evidence and its keys reproducible across processes and languages.
package notification

import (
	"errors"

	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
)

// SchemaEvaluationEvidenceV1 names the evidence envelope one evaluation emits.
// It is local proof of a run; the per-delivery evidence that travels on the
// wire is protocol.NotificationDerivationEvidenceV1.
const SchemaEvaluationEvidenceV1 = "manifest.notification-evaluation.v1"

// ErrIncompleteEvidence is returned when a run cannot prove it considered
// everything it needed to.
//
// There is no AllowIncomplete option, and that asymmetry with the saved-view
// evaluator is deliberate. A qualified view answer is still useful: a person
// reading a list can be told it may be short. A qualified notification is not:
// the output is an interruption somebody acts on, and "we think you may want to
// know, but we could not check whether you are allowed to see this" is not a
// thing worth waking anybody for. Incomplete evidence therefore produces zero
// candidates, every time.
var ErrIncompleteEvidence = errors.New("notification derivation evidence is incomplete")

// Stable omission reason codes. An omission is a decided non-delivery: the
// rule fired, and something the recipient said, or the state of the world,
// meant it goes nowhere. Callers branch on these codes, never on a message.
const (
	// OmissionSelf reports the actor and the recipient are one principal.
	OmissionSelf = "self-notification"
	// OmissionNotVisible reports the recipient may not read the source.
	OmissionNotVisible = "recipient-cannot-read-source"
	// OmissionPreferencesDisabled reports the master switch is off.
	OmissionPreferencesDisabled = "preferences-disabled"
	// OmissionMuted reports a mute matched.
	OmissionMuted = "muted"
	// OmissionRouteDisabled reports the one route covering this rule is off.
	OmissionRouteDisabled = "route-disabled"
	// OmissionNoMatchingRoute reports no route covers this rule.
	OmissionNoMatchingRoute = "no-matching-route"
	// OmissionSchedulePaused reports the route is deliberately paused.
	OmissionSchedulePaused = "schedule-paused"
	// OmissionScheduleNotSupported reports a daily or weekly route. The
	// preference is valid and frozen; no scheduler executes it in this
	// workstream, and pretending it means "immediate" would deliver the exact
	// interruption the owner asked to have batched.
	OmissionScheduleNotSupported = "schedule-not-supported"
	// OmissionUnsupportedTarget reports a subscription aimed at something other
	// than a principal -- today, a Slack channel. The intent is valid; nothing
	// in this workstream resolves it.
	OmissionUnsupportedTarget = "unsupported-subscription-target"
)

// Stable incomplete-evidence reason codes.
const (
	ReasonFactsIncomplete        = "facts-incomplete"
	ReasonSourceUnauthorized     = "source-unauthorized"
	ReasonSourceFactsIncomplete  = "source-facts-incomplete"
	ReasonRecipientFactsMissing  = "recipient-facts-missing"
	ReasonVisibilityIncomplete   = "visibility-incomplete"
	ReasonViewEvidenceMismatched = "view-evidence-mismatched"
	ReasonCandidateOverflow      = "candidate-overflow"
	ReasonSLAUnsettled           = "sla-unsettled"
)

// PolicyPin is the exact repository policy revision one evaluation was made
// under. It is pinned into every rule revision, so a notification derived under
// a policy that has since been replaced is visibly a different statement rather
// than an indistinguishable one.
type PolicyPin struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
}

// Visibility is one reader's proven right to read one source event.
//
// Readable and Complete are separate because "you may not see this" and "I
// could not work out whether you may see this" have different consequences: the
// first is an omission somebody can explain, the second is a refusal to guess.
type Visibility struct {
	Readable bool   `json:"readable"`
	Complete bool   `json:"complete"`
	Reason   string `json:"reason,omitempty"`
}

// TaskTransition is the before/after of the one task field this workstream
// derives from. Assignees are resolved root principals, never raw delegated
// device keys and never a value read out of an untrusted payload field.
type TaskTransition struct {
	TaskID         string `json:"task_id"`
	Complete       bool   `json:"complete"`
	Reason         string `json:"reason,omitempty"`
	AssigneeBefore string `json:"assignee_before,omitempty"`
	AssigneeAfter  string `json:"assignee_after,omitempty"`
}

// CommentFact is a typed comment source, reduced to what a rule may ask about.
//
// There is no body here, and that is the settled decision about mentions: no
// canonical mention grammar is landed, so nothing in this package inspects
// comment text. A body would only be a temptation to guess at one, and the
// worker and a browser port would guess differently.
type CommentFact struct {
	TaskID string                 `json:"task_id"`
	Action protocol.CommentAction `json:"action"`
	Mode   protocol.CommentMode   `json:"mode"`
}

// ProjectHealthFact is a typed project-health source.
type ProjectHealthFact struct {
	Project        string `json:"project"`
	ProjectEventID string `json:"project_event_id"`
}

// GrantTransition is the projected before/after of one principal's authority.
//
// Principal is resolved from the grant projection, never from a payload field
// an untrusted signer chose: a security operation that could name its own
// beneficiary would be a way to make somebody else's client render an
// authoritative-looking claim about their access.
type GrantTransition struct {
	GrantID   string `json:"grant_id"`
	Team      string `json:"team"`
	Principal string `json:"principal"`
	Changed   bool   `json:"changed"`
	Complete  bool   `json:"complete"`
	Reason    string `json:"reason,omitempty"`
}

// IntakeSLATimerFact is the complete current n75 SLA standing evaluated for one
// durable timer source. Carrying SLAStatus whole keeps response and resolution
// semantics in the authoritative intake fold instead of inventing a reduced
// notification-specific reducer.
type IntakeSLATimerFact struct {
	Source protocol.NotificationTimerSourceV1 `json:"source"`
	SLA    intake.SLAStatus                   `json:"sla"`
}

// BreachedAt delegates to n75's authoritative strict-after-deadline methods.
func (f IntakeSLATimerFact) BreachedAt(instant int64) bool {
	switch f.Source.Deadline {
	case protocol.NotificationTimerResponse:
		return f.SLA.RespondBreachedAt(instant)
	case protocol.NotificationTimerResolution:
		return f.SLA.ResolveBreachedAt(instant)
	default:
		return false
	}
}

// CustomerSLATimerFact is one customer-tier deadline evaluated for one V2
// timer source. Deadlines come from the pinned signed sla-policy revision, so
// they are not n75's SLAStatus deadlines; satisfaction instants are the same
// signed triage decisions n75 credits, derived by the caller from the retained
// decision corpus, so any honest deriver reaches the same answer.
type CustomerSLATimerFact struct {
	Source protocol.NotificationTimerSourceV1 `json:"source"`
	// Settled mirrors n75's rule: a pending decision that could still answer
	// the clock suppresses any accusation until it lands.
	Settled          bool   `json:"settled"`
	RespondedAt      int64  `json:"responded_at,omitempty"`
	RespondedEventID string `json:"responded_event_id,omitempty"`
	ResolvedAt       int64  `json:"resolved_at,omitempty"`
	ResolvedEventID  string `json:"resolved_event_id,omitempty"`
}

func (f CustomerSLATimerFact) satisfiedAt() int64 {
	if f.Source.Deadline == protocol.NotificationTimerResolution {
		return f.ResolvedAt
	}
	return f.RespondedAt
}

// BreachedAt mirrors n75's frozen rule against the tier deadline: nothing is
// missed until the deadline has passed, and after that a late answer is a
// breach that answering does not erase.
func (f CustomerSLATimerFact) BreachedAt(instant int64) bool {
	if !f.Settled || f.Source.Threshold != protocol.NotificationTimerThresholdBreach {
		return false
	}
	deadline := f.Source.DeadlineAt
	if deadline <= 0 || instant <= deadline {
		return false
	}
	if satisfied := f.satisfiedAt(); satisfied > 0 {
		return satisfied > deadline
	}
	return true
}

// ApproachingAt reports that the frozen 80% mark has passed with the clock
// still unanswered. A clock satisfied at any signed instant stops approaching:
// the late story, if there is one, belongs to the breach rule.
func (f CustomerSLATimerFact) ApproachingAt(instant int64) bool {
	if !f.Settled || f.Source.Threshold != protocol.NotificationTimerThresholdApproaching {
		return false
	}
	return f.Source.DeadlineAt > 0 && instant > f.Source.DeadlineAt && f.satisfiedAt() == 0
}

// SourceEvent is the real authoritative event a derivation is anchored to.
// For a timer rule this is still the retained intake request event; Timer is a
// separately versioned derived identity and never substitutes for EventID.
type SourceEvent struct {
	Type      protocol.NotificationSourceTypeV1 `json:"type"`
	EventID   string                            `json:"event_id"`
	CreatedAt int64                             `json:"created_at"`
	// Signer is the raw signing key; ActorRoot is the root principal it
	// resolves to. Self-suppression compares roots, so a person who acts from a
	// delegated device does not notify themselves.
	Signer    string `json:"signer"`
	ActorRoot string `json:"actor_root"`
	// Authorized reports that the source event was authorized at its own signed
	// instant. An unauthorized source has no notification at all; deriving one
	// would let a refused write still reach somebody's inbox.
	Authorized bool   `json:"authorized"`
	Team       string `json:"team,omitempty"`

	Task          *TaskTransition       `json:"task,omitempty"`
	Comment       *CommentFact          `json:"comment,omitempty"`
	ProjectHealth *ProjectHealthFact    `json:"project_health,omitempty"`
	Grant         *GrantTransition      `json:"grant,omitempty"`
	Timer         *IntakeSLATimerFact   `json:"timer,omitempty"`
	CustomerTimer *CustomerSLATimerFact `json:"customer_timer,omitempty"`
}

// RecipientFacts is everything the evaluator may know about one candidate
// recipient. A recipient the caller could not describe completely is a refusal,
// not a guess.
type RecipientFacts struct {
	Principal string `json:"principal"`
	// Preferences is the recipient's complete preference revision as of the
	// source-event cut, or nil when they have published none and the virtual
	// default applies.
	Preferences *protocol.NotificationPreferencesV1 `json:"preferences,omitempty"`
	// OpenedPreferences is router-local plaintext for a sealed Preferences
	// value. It is never serialized or hashed; evidence commits to Preferences.
	OpenedPreferences *protocol.NotificationPreferencesV1 `json:"-"`
	PreferenceEventID string                              `json:"preference_event_id,omitempty"`
	// SourceVisibility is the recipient's right to read the source at the
	// source's own instant; CurrentVisibility is that right now. Both are
	// required: the first stops a notification about something they were never
	// allowed to see, the second stops one being delivered to somebody who has
	// since been removed.
	SourceVisibility  Visibility `json:"source_visibility"`
	CurrentVisibility Visibility `json:"current_visibility"`
	// VisibilityRevision is the digest of the authorization state both
	// decisions were made against. It is pinned into the rule revision so a
	// decision made under stale grants is a different statement.
	VisibilityRevision string `json:"visibility_revision"`
}

// ViewTransitionFact is one subscribed saved view's frozen membership evidence
// for this source-event cut.
//
// The delta is r2y's manifest.view-membership-delta.v1 artifact, computed by
// savedview.EvaluateMembershipDelta and consumed here unchanged. Notification
// code never recomputes view membership: two implementations of one question
// would eventually answer it differently, and the difference would look exactly
// like a task entering a view.
type ViewTransitionFact struct {
	Owner          string                              `json:"owner"`
	IntentEventID  string                              `json:"intent_event_id"`
	ViewCoordinate string                              `json:"view_coordinate"`
	ViewEventID    string                              `json:"view_event_id"`
	TargetType     protocol.ViewSubscriptionTargetType `json:"target_type"`
	ChannelRef     string                              `json:"channel_ref,omitempty"`
	Delta          savedview.MembershipDelta           `json:"delta"`
}

// Facts is everything one evaluation is allowed to read besides its source.
type Facts struct {
	// Complete asserts that the recipient enumeration and the coverage behind
	// it are settled. A single missing preference document could mean somebody
	// who asked to be told is not told, so an unsettled enumeration produces
	// nothing at all.
	Complete        bool                 `json:"complete"`
	Reasons         []string             `json:"reasons,omitempty"`
	Recipients      []RecipientFacts     `json:"recipients,omitempty"`
	ViewTransitions []ViewTransitionFact `json:"view_transitions,omitempty"`
	SkippedSealed   int                  `json:"skipped_sealed,omitempty"`
}

// EvaluationInput is one complete, self-contained derivation question.
type EvaluationInput struct {
	Repository string      `json:"repository"`
	Policy     PolicyPin   `json:"policy"`
	Source     SourceEvent `json:"source"`
	Facts      Facts       `json:"facts"`
	// EvaluatedAt is the explicit evaluation instant in whole Unix seconds. It
	// is supplied rather than read from a clock so a replay, a rerun, and a
	// browser port all produce the same evidence.
	EvaluatedAt int64 `json:"evaluated_at"`
}

// Candidate is one notification that provably should be delivered.
type Candidate struct {
	Recipient       string                             `json:"recipient"`
	Rule            protocol.NotificationRuleV1        `json:"rule"`
	Channel         protocol.NotificationChannelV1     `json:"channel"`
	TargetRef       string                             `json:"target_ref,omitempty"`
	SubjectType     protocol.NotificationSubjectTypeV1 `json:"subject_type"`
	Subject         string                             `json:"subject"`
	Team            string                             `json:"team,omitempty"`
	SourceType      protocol.NotificationSourceTypeV1  `json:"source_type"`
	SourceEventID   string                             `json:"source_event_id"`
	SourceCreatedAt int64                              `json:"source_created_at"`
	RuleRevision    string                             `json:"rule_revision"`
	IdempotencyKey  string                             `json:"idempotency_key"`
	// Evidence is exactly the evidence a published delivery carries, so a
	// client-derived candidate and a worker-derived one are comparable field by
	// field rather than only by their key.
	Evidence protocol.NotificationDerivationEvidenceV1 `json:"evidence"`
}

// Omission is one notification that fired and deliberately goes nowhere.
type Omission struct {
	Recipient string                         `json:"recipient"`
	Rule      protocol.NotificationRuleV1    `json:"rule"`
	Subject   string                         `json:"subject"`
	Channel   protocol.NotificationChannelV1 `json:"channel,omitempty"`
	TargetRef string                         `json:"target_ref,omitempty"`
	Reason    string                         `json:"reason"`
}

// EvaluationEvidence is the reproducible proof of what was evaluated and how
// completely.
type EvaluationEvidence struct {
	Schema            string                           `json:"schema"`
	Repository        string                           `json:"repository"`
	Source            protocol.NotificationSourcePinV1 `json:"source"`
	EvaluatorRevision string                           `json:"evaluator_revision"`
	EvaluatedAt       int64                            `json:"evaluated_at"`
	RecipientCount    int                              `json:"recipient_count"`
	CandidateCount    int                              `json:"candidate_count"`
	OmissionCount     int                              `json:"omission_count"`
	Complete          bool                             `json:"complete"`
	// IncompleteReasons is the sorted unique set of stable reason codes that
	// refused this run.
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
	InputDigest       string   `json:"input_digest"`
	ResultDigest      string   `json:"result_digest"`
}

// EvaluationResult is the complete answer plus its evidence.
type EvaluationResult struct {
	Candidates []Candidate        `json:"candidates,omitempty"`
	Omissions  []Omission         `json:"omissions,omitempty"`
	Evidence   EvaluationEvidence `json:"evidence"`
}
