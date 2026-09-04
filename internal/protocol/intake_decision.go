package protocol

import (
	"encoding/json"
	"fmt"
	"sort"
)

// A triage decision is an immutable operation, not a revision of the request.
//
// Two arguments settle this, and the first is structural rather than a
// preference. An intake request is authored by its requester, so its
// replaceable coordinate is keyed on the requester's public key: a triager
// cannot publish a successor revision there at all, and the alternative --
// letting a triager rewrite somebody else's signed statement -- is precisely
// what a signature exists to prevent. A triager-authored replaceable record
// keyed on the triager fares no better: two triagers deciding at once would
// each hold their own coordinate with no total order between them.
//
// The second is audit. A decision is a fact about who decided what, when, and
// why, and the sequence of those facts is the thing triage is accountable for.
// A replaceable entity retains only its latest revision and relays drop the
// predecessors, so new -> snoozed -> declined -> accepted would reduce to
// "accepted" with no way to recover the rest. This is the same reasoning that
// made project health an append-only stream rather than a field.
//
// Every decision pins the exact intake revision it decided. That is what keeps
// the audit honest across a republished coordinate: a decision made about one
// set of words can never be inherited by different words later published at the
// same address.
const (
	SchemaIntakeDecisionV1 = "manifest.intake-decision.v1"
	// SchemaIntakeDecisionV2 is the deliberately versioned withdrawal payload.
	// V1 remains byte-for-byte closed; V2 is accepted only for triage/withdraw.
	SchemaIntakeDecisionV2 = "manifest.intake-decision.v2"
)

// Frozen decision bounds.
const (
	// MaxIntakeDecisionNoteBytes bounds the optional narrative. The reason code
	// is what a consumer branches on; the note is what a human reads.
	MaxIntakeDecisionNoteBytes = 4 << 10
	// MaxIntakeSnoozeHorizonSeconds bounds how far a snooze may reach, at 365
	// days. An unbounded snooze is a silent decline that no report would count.
	MaxIntakeSnoozeHorizonSeconds = int64(365 * 24 * 60 * 60)
)

// IntakeState is the version-neutral projected triage state vocabulary.
//
// These are projected states, never authored ones. Nothing a requester can sign
// carries a state -- `manifest.intake-request.v1` has no field for it -- and
// nothing a triager signs carries one either: a decision names an action, and
// the state is what folding those actions yields. That is what makes the
// proposal/accepted distinction structural rather than a rule somebody has to
// remember to enforce.
type IntakeState string

// IntakeStateV1 is retained as a source-compatible alias. Consumers that need
// the frozen revision-1 subset must use ValidV1 or IntakeStatesV1; Valid and
// IntakeStates report the latest protocol revision.
type IntakeStateV1 = IntakeState

const (
	// IntakeStateNew is the state of an admitted request no triager has
	// decided. It is the fold's identity element, not a written value.
	IntakeStateNew       IntakeState = "new"
	IntakeStateAccepted  IntakeState = "accepted"
	IntakeStateDeclined  IntakeState = "declined"
	IntakeStateMerged    IntakeState = "merged"
	IntakeStateSnoozed   IntakeState = "snoozed"
	IntakeStateRouted    IntakeState = "routed"
	IntakeStateWithdrawn IntakeState = "withdrawn"
)

var intakeStatesV1 = map[IntakeState]struct{}{
	IntakeStateNew: {}, IntakeStateAccepted: {}, IntakeStateDeclined: {},
	IntakeStateMerged: {}, IntakeStateSnoozed: {}, IntakeStateRouted: {},
}

var intakeStates = map[IntakeState]struct{}{
	IntakeStateNew: {}, IntakeStateAccepted: {}, IntakeStateDeclined: {},
	IntakeStateMerged: {}, IntakeStateSnoozed: {}, IntakeStateRouted: {},
	IntakeStateWithdrawn: {},
}

func (s IntakeState) Valid() bool {
	_, ok := intakeStates[s]
	return ok
}

// ValidV1 reports membership in the frozen revision-1 state vocabulary.
func (s IntakeState) ValidV1() bool {
	_, ok := intakeStatesV1[s]
	return ok
}

// Terminal reports whether a state settles a request. Snoozed and routed are
// not terminal: both defer a request to somebody or something else, and both
// still owe an answer.
func (s IntakeState) Terminal() bool {
	return s == IntakeStateAccepted || s == IntakeStateDeclined || s == IntakeStateMerged || s == IntakeStateWithdrawn
}

// IntakeStates returns the complete sorted state vocabulary so consumers and
// documentation are checked against it rather than a hand-maintained copy.
func IntakeStates() []IntakeState {
	out := make([]IntakeState, 0, len(intakeStates))
	for state := range intakeStates {
		out = append(out, state)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IntakeStatesV1 returns exactly the frozen revision-1 projected states.
func IntakeStatesV1() []IntakeState {
	out := make([]IntakeState, 0, len(intakeStatesV1))
	for state := range intakeStatesV1 {
		out = append(out, state)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// intakeDecisionStates is the frozen operation/state pairing. `admission-set`
// is absent on purpose: moderating a queue does not decide the request, and
// giving it a state would make a released false positive read as an answer.
var intakeDecisionStates = map[OperationName]IntakeState{
	OpTriageAccept:   IntakeStateAccepted,
	OpTriageDecline:  IntakeStateDeclined,
	OpTriageMerge:    IntakeStateMerged,
	OpTriageSnooze:   IntakeStateSnoozed,
	OpTriageRoute:    IntakeStateRouted,
	OpTriageWithdraw: IntakeStateWithdrawn,
}

// IntakeDecisionState returns the state one triage operation establishes.
func IntakeDecisionState(op OperationName) (IntakeState, bool) {
	state, ok := intakeDecisionStates[op]
	return state, ok
}

// TriageOperations lists every triage operation, sorted, so a consumer of the
// vocabulary is checked against it rather than against a copy of it.
func TriageOperations() []OperationName {
	return DomainOperations(DomainTriage)
}

// intakeDecisionSchemaForOperation keeps the V1/V2 wire boundary exact. The
// new schema is not a general upgrade token: only withdrawal may use it, and
// every operation frozen in V1 continues to require V1 bytes.
func intakeDecisionSchemaForOperation(op OperationName) string {
	if op == OpTriageWithdraw {
		return SchemaIntakeDecisionV2
	}
	return SchemaIntakeDecisionV1
}

// IntakeDecisionReasonV1 is the closed vocabulary of why a decision was made.
//
// It is a code rather than prose because a triage report counts these, a
// requester is shown them, and a localization has to translate them. The note
// beside it carries whatever the code cannot.
type IntakeDecisionReasonV1 string

const (
	IntakeReasonActionable       IntakeDecisionReasonV1 = "actionable"
	IntakeReasonDuplicate        IntakeDecisionReasonV1 = "duplicate"
	IntakeReasonOutOfScope       IntakeDecisionReasonV1 = "out-of-scope"
	IntakeReasonNotReproducible  IntakeDecisionReasonV1 = "not-reproducible"
	IntakeReasonNeedsInformation IntakeDecisionReasonV1 = "needs-more-information"
	IntakeReasonDeferred         IntakeDecisionReasonV1 = "deferred"
	IntakeReasonCapacity         IntakeDecisionReasonV1 = "capacity"
	IntakeReasonOwnedElsewhere   IntakeDecisionReasonV1 = "owned-elsewhere"
	IntakeReasonSpam             IntakeDecisionReasonV1 = "spam"
	IntakeReasonAbuse            IntakeDecisionReasonV1 = "abuse"
	IntakeReasonFalsePositive    IntakeDecisionReasonV1 = "false-positive"
	// IntakeReasonRequesterWithdrawal is V2's fixed value, deliberately not a
	// member of IntakeDecisionReasonV1.Valid or IntakeDecisionReasons.
	IntakeReasonRequesterWithdrawal = "requester-withdrawal"
)

// intakeDecisionReasonOperations is the frozen reason/operation table. A reason
// that could accompany any decision would make a triage report meaningless:
// "spam" beside an acceptance and "actionable" beside a decline are not
// statements anybody meant to make.
var intakeDecisionReasonOperations = map[IntakeDecisionReasonV1][]OperationName{
	IntakeReasonActionable:       {OpTriageAccept},
	IntakeReasonDuplicate:        {OpTriageMerge, OpTriageDecline},
	IntakeReasonOutOfScope:       {OpTriageDecline, OpTriageRoute},
	IntakeReasonNotReproducible:  {OpTriageDecline},
	IntakeReasonNeedsInformation: {OpTriageSnooze, OpTriageDecline},
	IntakeReasonDeferred:         {OpTriageSnooze},
	IntakeReasonCapacity:         {OpTriageSnooze, OpTriageRoute},
	IntakeReasonOwnedElsewhere:   {OpTriageRoute},
	IntakeReasonSpam:             {OpTriageDecline, OpTriageAdmissionSet},
	IntakeReasonAbuse:            {OpTriageDecline, OpTriageAdmissionSet},
	IntakeReasonFalsePositive:    {OpTriageAdmissionSet},
}

func (r IntakeDecisionReasonV1) Valid() bool {
	_, ok := intakeDecisionReasonOperations[r]
	return ok
}

// IntakeDecisionReasons returns the complete sorted reason vocabulary.
func IntakeDecisionReasons() []IntakeDecisionReasonV1 {
	out := make([]IntakeDecisionReasonV1, 0, len(intakeDecisionReasonOperations))
	for reason := range intakeDecisionReasonOperations {
		out = append(out, reason)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IntakeDecisionReasonOperations returns the sorted operations one reason may
// accompany.
func IntakeDecisionReasonOperations(reason IntakeDecisionReasonV1) []OperationName {
	operations := intakeDecisionReasonOperations[reason]
	out := append([]OperationName(nil), operations...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IntakeMergeTargetTypeV1 is the closed vocabulary of what a request was merged
// into.
//
// It is a discriminated union rather than one string that might hold either,
// because an intake coordinate and a task identifier are validated by different
// rules and a single field would eventually be handed the wrong one.
type IntakeMergeTargetTypeV1 string

const (
	// IntakeMergeIntoIntake names the surviving intake request, pinned to the
	// exact revision that survived.
	IntakeMergeIntoIntake IntakeMergeTargetTypeV1 = "intake"
	// IntakeMergeIntoTask names an existing canonical task.
	IntakeMergeIntoTask IntakeMergeTargetTypeV1 = "task"
)

func (t IntakeMergeTargetTypeV1) Valid() bool {
	return t == IntakeMergeIntoIntake || t == IntakeMergeIntoTask
}

// IntakeMergeTargetTypes returns the complete sorted merge-target vocabulary.
func IntakeMergeTargetTypes() []IntakeMergeTargetTypeV1 {
	return []IntakeMergeTargetTypeV1{IntakeMergeIntoIntake, IntakeMergeIntoTask}
}

// IntakeMergeTargetV1 is what survives a merge.
type IntakeMergeTargetV1 struct {
	Type IntakeMergeTargetTypeV1 `json:"type"`
	// Intake and IntakeEventID are set exactly for an intake target.
	Intake        string `json:"intake,omitempty"`
	IntakeEventID string `json:"intake_event_id,omitempty"`
	// Task is set exactly for a task target.
	Task string `json:"task,omitempty"`
}

// IntakeRouteTargetTypeV1 is the closed vocabulary of where a request was
// routed.
//
// Only a queue exists in this revision, and that is the boundary the plan
// draws: a queue is an ordered work container, so routing hands a request to
// one. Queues are not overloaded to represent the triage lifecycle -- the
// lifecycle is this operation stream, and a routed request is still owed an
// answer.
type IntakeRouteTargetTypeV1 string

const (
	IntakeRouteToQueue IntakeRouteTargetTypeV1 = "queue"
)

func (t IntakeRouteTargetTypeV1) Valid() bool { return t == IntakeRouteToQueue }

// IntakeRouteTargetTypes returns the complete sorted route-target vocabulary.
func IntakeRouteTargetTypes() []IntakeRouteTargetTypeV1 {
	return []IntakeRouteTargetTypeV1{IntakeRouteToQueue}
}

// IntakeRouteTargetV1 is where a routed request went.
type IntakeRouteTargetV1 struct {
	Type  IntakeRouteTargetTypeV1 `json:"type"`
	Queue string                  `json:"queue,omitempty"`
}

// IntakeDecisionV1 is the shared Go representation of the V1 decisions and the
// deliberately shape-compatible V2 withdrawal. The schema/operation matrix
// below keeps their wire vocabularies disjoint; retaining this type avoids a
// second stored projection representation for the fields both revisions share.
//
// Actor identity, operation identity, repository, policy and grant evidence,
// signed instant, and causal parents all come from the outer event; nothing
// here restates them. What it does restate is the parent frontier, as a digest,
// for the same reason a project health update does: it makes a truncated or
// reordered parent list a refusal rather than a silently different position in
// the stream.
type IntakeDecisionV1 struct {
	Schema string `json:"schema"`
	// Intake is the request being decided. It equals the operation's single
	// target, so the coordinate is a public `a` tag and the decision is
	// discoverable from the request without decoding every triage event.
	Intake string `json:"intake"`
	// IntakeEventID pins the exact revision decided. A decision that named only
	// the coordinate would silently change meaning if a later event were
	// published at the same address.
	IntakeEventID string                 `json:"intake_event_id"`
	Reason        IntakeDecisionReasonV1 `json:"reason"`
	Note          string                 `json:"note,omitempty"`
	// LinkedTask is set exactly for `triage/accept`: the canonical task the
	// accepted request became. Conversion runs through the ordinary signed
	// task-creation path, so this field records a link rather than creating
	// one.
	LinkedTask string `json:"linked_task,omitempty"`
	// MergeTarget is set exactly for `triage/merge`.
	MergeTarget *IntakeMergeTargetV1 `json:"merge_target,omitempty"`
	// SnoozeUntil is set exactly for `triage/snooze`, as an absolute instant
	// strictly after the decision's own signed instant.
	SnoozeUntil int64 `json:"snooze_until,omitempty"`
	// RouteTarget is set exactly for `triage/route`.
	RouteTarget *IntakeRouteTargetV1 `json:"route_target,omitempty"`
	// Disposition is set exactly for `triage/admission-set`: the moderation
	// override of the derived baseline.
	Disposition            IntakeDispositionV1 `json:"disposition,omitempty"`
	PreviousFrontierDigest string              `json:"previous_frontier_digest"`
}

// IntakeWithdrawalV2 is the complete V2 wire payload. It repeats only the
// common causal pins because V1 is closed and withdrawal has no triager reason,
// note, or action-specific data. The index normalizes it into IntakeDecisionV1
// after strict decoding so existing projection storage need not gain a second
// representation.
type IntakeWithdrawalV2 struct {
	Schema                 string `json:"schema"`
	Intake                 string `json:"intake"`
	IntakeEventID          string `json:"intake_event_id"`
	Reason                 string `json:"reason"`
	PreviousFrontierDigest string `json:"previous_frontier_digest"`
}

func normalizedIntakeWithdrawalV2(wire IntakeWithdrawalV2) IntakeDecisionV1 {
	return IntakeDecisionV1{
		Schema: wire.Schema, Intake: wire.Intake, IntakeEventID: wire.IntakeEventID,
		Reason: IntakeDecisionReasonV1(wire.Reason), PreviousFrontierDigest: wire.PreviousFrontierDigest,
	}
}

func intakeWithdrawalV2FromDecision(decision IntakeDecisionV1) IntakeWithdrawalV2 {
	return IntakeWithdrawalV2{
		Schema: decision.Schema, Intake: decision.Intake, IntakeEventID: decision.IntakeEventID,
		Reason: string(decision.Reason), PreviousFrontierDigest: decision.PreviousFrontierDigest,
	}
}

// CanonicalIntakeDecisionPayload validates a triage envelope together with its
// typed value and returns the canonical value bytes.
func CanonicalIntakeDecisionPayload(operation *Operation, createdAt int64) (IntakeDecisionV1, json.RawMessage, error) {
	if operation == nil {
		return IntakeDecisionV1{}, nil, fmt.Errorf("operation is nil")
	}
	if operation.Domain != DomainTriage {
		return IntakeDecisionV1{}, nil, fmt.Errorf("operation domain %q is not %q", operation.Domain, DomainTriage)
	}
	_, isDecision := IntakeDecisionState(operation.Op)
	if !isDecision && operation.Op != OpTriageAdmissionSet {
		return IntakeDecisionV1{}, nil, fmt.Errorf("operation %q is not a triage decision", operation.Op)
	}
	expectedSchema := intakeDecisionSchemaForOperation(operation.Op)
	if createdAt <= 0 {
		return IntakeDecisionV1{}, nil, fmt.Errorf("triage decisions require a positive created_at")
	}
	// A decision is about a request, never about a task. Admitting a task
	// selector would create a second, unreduced meaning for fields the task
	// materializer owns -- and accepting a request creates its task through the
	// ordinary signed path, not by mutating one from here.
	if operation.TaskID != "" || operation.BaseCheckpoint != "" || operation.Field != "" ||
		operation.ElementID != "" || len(operation.ObservedAdds) != 0 || operation.EdgeID != "" ||
		operation.Edge != nil {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s forbids task-only selectors", operation.Op)
	}
	if operation.Workflow != "" || operation.WorkflowEventID != "" {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s forbids a workflow pin", operation.Op)
	}
	if len(operation.Targets) != 1 {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s requires exactly one intake target", operation.Op)
	}
	target := operation.Targets[0]
	targetRepository, err := IntakeCoordinateRepository(target)
	if err != nil {
		return IntakeDecisionV1{}, nil, fmt.Errorf("intake target: %w", err)
	}
	if targetRepository != operation.Repository {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s repository must be the intake request's anchor repository", operation.Op)
	}
	if len(operation.Value) == 0 {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s requires value", operation.Op)
	}

	var payload IntakeDecisionV1
	if operation.Op == OpTriageWithdraw {
		var wire IntakeWithdrawalV2
		if err := strictFormulaDecode(operation.Value, &wire); err != nil {
			return IntakeDecisionV1{}, nil, fmt.Errorf("decode intake withdrawal payload: %w", err)
		}
		payload = normalizedIntakeWithdrawalV2(wire)
	} else if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return IntakeDecisionV1{}, nil, fmt.Errorf("decode intake decision payload: %w", err)
	}
	if payload.Schema != expectedSchema {
		return IntakeDecisionV1{}, nil, fmt.Errorf("%s payload schema must be %s", operation.Op, expectedSchema)
	}
	if payload.Intake != target {
		return IntakeDecisionV1{}, nil, fmt.Errorf("intake must equal the single operation target")
	}
	if !lowerHexID(payload.IntakeEventID) {
		return IntakeDecisionV1{}, nil, fmt.Errorf("intake_event_id must be a lowercase event ID")
	}
	if operation.Op != OpTriageWithdraw {
		if !payload.Reason.Valid() {
			return IntakeDecisionV1{}, nil, fmt.Errorf("unknown intake decision reason %q", payload.Reason)
		}
		if !operationInList(IntakeDecisionReasonOperations(payload.Reason), operation.Op) {
			return IntakeDecisionV1{}, nil, fmt.Errorf("reason %q does not accompany %s", payload.Reason, operation.Op)
		}
	}
	if payload.Note != "" && !intakeText(payload.Note, MaxIntakeDecisionNoteBytes) {
		return IntakeDecisionV1{}, nil, fmt.Errorf("note must be canonical UTF-8 no longer than %d bytes", MaxIntakeDecisionNoteBytes)
	}
	if payload.PreviousFrontierDigest != FrontierDigest(operation.Parents) {
		return IntakeDecisionV1{}, nil, fmt.Errorf("previous_frontier_digest does not match parents")
	}
	if operation.Op == OpTriageWithdraw && (operation.Grant != "" || operation.Import != nil) {
		return IntakeDecisionV1{}, nil, fmt.Errorf("triage/withdraw forbids grant and import metadata")
	}

	// Every action-specific field is required by exactly one operation and
	// forbidden by the rest. A decision carrying a snooze horizon it never uses
	// would read as a deadline somebody set.
	if err := validateIntakeDecisionAction(&payload, operation.Op, operation.Repository, createdAt); err != nil {
		return IntakeDecisionV1{}, nil, err
	}

	var canonical json.RawMessage
	if operation.Op == OpTriageWithdraw {
		canonical, err = json.Marshal(intakeWithdrawalV2FromDecision(payload))
	} else {
		canonical, err = json.Marshal(payload)
	}
	if err != nil {
		return IntakeDecisionV1{}, nil, fmt.Errorf("encode intake decision payload: %w", err)
	}
	return payload, canonical, nil
}

// DecodeIntakeDecision strictly decodes the typed value of one triage
// operation. createdAt is the outer event's signed instant.
func DecodeIntakeDecision(operation Operation, createdAt int64) (IntakeDecisionV1, error) {
	local := operation
	payload, _, err := CanonicalIntakeDecisionPayload(&local, createdAt)
	return payload, err
}

// BuildIntakeDecisionOperation assembles the unsigned kind-1900 operation for
// one triage decision. The caller signs and submits it; nothing here publishes.
// Authorization is resolved separately: grants govern V1 triager actions while
// V2 withdrawal requires the request's exact submitter.
func BuildIntakeDecisionOperation(op OperationName, decision IntakeDecisionV1, policy, policyEventID, grantEventID string, parents []string, createdAt int64) (Operation, error) {
	repository, err := IntakeCoordinateRepository(decision.Intake)
	if err != nil {
		return Operation{}, fmt.Errorf("intake: %w", err)
	}
	if err := validatePolicyCoordinate(policy, repository); err != nil {
		return Operation{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(policyEventID) {
		return Operation{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if grantEventID != "" && !lowerHexID(grantEventID) {
		return Operation{}, fmt.Errorf("grant must be a lowercase event ID")
	}
	if !sortedUniqueHexIDs(parents) {
		return Operation{}, fmt.Errorf("parents must be sorted unique event IDs")
	}
	// The schema and the frontier digest are derived from what the builder was
	// given, so they are completed when absent and verified when stated. A
	// caller that stated a different frontier is telling the builder something
	// untrue about its own parents, and silently overwriting it would hide a
	// bug in the caller rather than surface one.
	payload := decision
	expectedSchema := intakeDecisionSchemaForOperation(op)
	switch payload.Schema {
	case "", expectedSchema:
		payload.Schema = expectedSchema
	default:
		return Operation{}, fmt.Errorf("%s payload schema must be %s", op, expectedSchema)
	}
	frontier := FrontierDigest(parents)
	switch payload.PreviousFrontierDigest {
	case "", frontier:
		payload.PreviousFrontierDigest = frontier
	default:
		return Operation{}, fmt.Errorf("previous_frontier_digest does not match the parents supplied")
	}
	operation := Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainTriage,
		Op:            op,
		Repository:    repository,
		Targets:       []string{decision.Intake},
		Policy:        policy,
		PolicyEventID: policyEventID,
		Parents:       append([]string(nil), parents...),
		Grant:         grantEventID,
	}
	var encoded json.RawMessage
	if op == OpTriageWithdraw {
		// Do not silently discard forbidden V1-only fields when converting the
		// normalized caller representation into the minimal V2 wire shape.
		if err := validateIntakeDecisionAction(&payload, op, repository, createdAt); err != nil {
			return Operation{}, err
		}
		encoded, err = json.Marshal(intakeWithdrawalV2FromDecision(payload))
	} else {
		encoded, err = json.Marshal(payload)
	}
	if err != nil {
		return Operation{}, fmt.Errorf("encode intake decision payload: %w", err)
	}
	operation.Value = encoded
	_, value, err := CanonicalIntakeDecisionPayload(&operation, createdAt)
	if err != nil {
		return Operation{}, err
	}
	operation.Value = value
	return operation, nil
}

// ResolvedIntakeRevisionV1 is one intake revision an index resolved: the
// coordinate it lives at, the exact event ID, and the decoded request.
type ResolvedIntakeRevisionV1 struct {
	Coordinate string
	EventID    string
	// CreatedAt is the revision's signed instant. It is here because a
	// decision that claims to answer a request signed after it is incoherent,
	// and refusing that is only possible where both instants are in hand.
	CreatedAt int64
	Request   IntakeRequestV1
}

// Validate proves a resolved revision is internally consistent -- that the
// coordinate, the event, and the payload are describing one thing.
func (r ResolvedIntakeRevisionV1) Validate() error {
	submitter, repository, intakeID, err := ParseIntakeRequestCoordinate(r.Coordinate)
	if err != nil {
		return fmt.Errorf("resolved intake coordinate: %w", err)
	}
	if !lowerHexID(r.EventID) {
		return fmt.Errorf("resolved intake event id must be a lowercase event ID")
	}
	if r.CreatedAt <= 0 {
		return fmt.Errorf("resolved intake revision must carry its signed instant")
	}
	if err := ValidateIntakeRequest(r.Request); err != nil {
		return fmt.Errorf("resolved intake request: %w", err)
	}
	if err := ValidateIntakeRequestSigner(r.Request, submitter); err != nil {
		return fmt.Errorf("resolved intake request: %w", err)
	}
	if r.Request.Repository != repository || r.Request.IntakeID != intakeID {
		return fmt.Errorf("resolved intake request does not match its coordinate")
	}
	return nil
}

// ValidateIntakeWithdrawalSigner proves the one exceptional triage authority:
// the outer signer must be the submitter encoded in the targeted intake's
// coordinate. Repository ownership and triager grants do not substitute.
func ValidateIntakeWithdrawalSigner(decision IntakeDecisionV1, signer string) error {
	if decision.Schema != SchemaIntakeDecisionV2 {
		return fmt.Errorf("triage/withdraw payload schema must be %s", SchemaIntakeDecisionV2)
	}
	submitter, _, _, err := ParseIntakeRequestCoordinate(decision.Intake)
	if err != nil {
		return fmt.Errorf("withdrawal intake: %w", err)
	}
	if signer != submitter {
		return fmt.Errorf("triage/withdraw signer must be the intake submitter")
	}
	return nil
}

// ValidateIntakeDecisionPins binds a decision's pinned event IDs to the
// revisions an index actually resolved.
//
// Structural validation can only prove that a pin is a well-formed event ID; it
// cannot prove that the ID belongs to the coordinate beside it, because that
// needs an index. So this is the chokepoint the fold MUST pass every decision
// through, and it exists as one function rather than as a rule spread across
// consumers because the failure it prevents is silent: a decision targeting
// intake A while pinning intake B's event would otherwise be applied to A and
// audited against B.
//
// decidedAt is the decision's own signed instant; a decision that precedes the
// request revision it claims to have read is refused rather than folded, because
// answering something before it was said is not a late answer, it is an
// incoherent one.
//
// survivor is the resolved merge destination and is required exactly when the
// decision merges into another intake. A caller that could not resolve a pin
// MUST report the decision unresolved and leave it out of the fold entirely --
// never apply it to whichever revision is current, which is the loss the
// content-bound identity exists to make impossible.
func ValidateIntakeDecisionPins(decision IntakeDecisionV1, decidedAt int64, subject ResolvedIntakeRevisionV1, survivor *ResolvedIntakeRevisionV1) error {
	if err := subject.Validate(); err != nil {
		return err
	}
	if decidedAt <= 0 {
		return fmt.Errorf("a decision must carry its signed instant")
	}
	if decidedAt < subject.CreatedAt {
		return fmt.Errorf("decision precedes the intake revision it claims to have decided")
	}
	if decision.Intake != subject.Coordinate {
		return fmt.Errorf("decision names intake %s, but the resolved revision lives at %s", decision.Intake, subject.Coordinate)
	}
	if decision.IntakeEventID != subject.EventID {
		return fmt.Errorf("decision pins intake revision %s, but the resolved revision is %s", decision.IntakeEventID, subject.EventID)
	}
	mergesIntoIntake := decision.MergeTarget != nil && decision.MergeTarget.Type == IntakeMergeIntoIntake
	switch {
	case !mergesIntoIntake:
		if survivor != nil {
			return fmt.Errorf("only a merge into another intake resolves a surviving revision")
		}
	default:
		if survivor == nil {
			return fmt.Errorf("a merge into another intake requires its surviving revision to be resolved")
		}
		if err := survivor.Validate(); err != nil {
			return fmt.Errorf("surviving intake: %w", err)
		}
		if decision.MergeTarget.Intake != survivor.Coordinate {
			return fmt.Errorf("merge target names %s, but the resolved survivor lives at %s", decision.MergeTarget.Intake, survivor.Coordinate)
		}
		if decision.MergeTarget.IntakeEventID != survivor.EventID {
			return fmt.Errorf("merge target pins %s, but the resolved survivor is %s", decision.MergeTarget.IntakeEventID, survivor.EventID)
		}
		if survivor.Coordinate == subject.Coordinate {
			return fmt.Errorf("a request cannot survive its own merge")
		}
	}
	return nil
}

func validateIntakeDecisionAction(payload *IntakeDecisionV1, op OperationName, repository string, createdAt int64) error {
	if op != OpTriageAccept && payload.LinkedTask != "" {
		return fmt.Errorf("%s forbids linked_task", op)
	}
	if op != OpTriageMerge && payload.MergeTarget != nil {
		return fmt.Errorf("%s forbids merge_target", op)
	}
	if op != OpTriageSnooze && payload.SnoozeUntil != 0 {
		return fmt.Errorf("%s forbids snooze_until", op)
	}
	if op != OpTriageRoute && payload.RouteTarget != nil {
		return fmt.Errorf("%s forbids route_target", op)
	}
	if op != OpTriageAdmissionSet && payload.Disposition != "" {
		return fmt.Errorf("%s forbids disposition", op)
	}

	switch op {
	case OpTriageAccept:
		if !validIdentifier(payload.LinkedTask) {
			return fmt.Errorf("triage/accept requires the canonical task identifier it converted to")
		}
	case OpTriageDecline:
		// A decline carries nothing beyond its reason and note: it is the
		// decision that adds no reference anywhere.
	case OpTriageWithdraw:
		if payload.Reason != IntakeReasonRequesterWithdrawal {
			return fmt.Errorf("triage/withdraw requires reason %q", IntakeReasonRequesterWithdrawal)
		}
		if payload.Note != "" {
			return fmt.Errorf("triage/withdraw forbids note")
		}
	case OpTriageMerge:
		if payload.MergeTarget == nil {
			return fmt.Errorf("triage/merge requires a merge_target")
		}
		target := *payload.MergeTarget
		if !target.Type.Valid() {
			return fmt.Errorf("merge_target.type must be intake or task")
		}
		switch target.Type {
		case IntakeMergeIntoIntake:
			if target.Task != "" {
				return fmt.Errorf("an intake merge_target must not carry a task")
			}
			survivorRepository, err := IntakeCoordinateRepository(target.Intake)
			if err != nil {
				return fmt.Errorf("merge_target.intake: %w", err)
			}
			if survivorRepository != repository {
				return fmt.Errorf("merge_target.intake is not anchored in repository %s", repository)
			}
			if target.Intake == payload.Intake {
				return fmt.Errorf("merge_target.intake must not be the request being merged")
			}
			if !lowerHexID(target.IntakeEventID) {
				return fmt.Errorf("merge_target.intake_event_id must be a lowercase event ID")
			}
		case IntakeMergeIntoTask:
			if target.Intake != "" || target.IntakeEventID != "" {
				return fmt.Errorf("a task merge_target must not carry an intake reference")
			}
			if !validIdentifier(target.Task) {
				return fmt.Errorf("merge_target.task must be a canonical task identifier")
			}
		}
		payload.MergeTarget = &target
	case OpTriageSnooze:
		if payload.SnoozeUntil <= createdAt {
			return fmt.Errorf("snooze_until must be after the decision's own signed instant")
		}
		if payload.SnoozeUntil-createdAt > MaxIntakeSnoozeHorizonSeconds {
			return fmt.Errorf("snooze_until must be within %d seconds of the decision", MaxIntakeSnoozeHorizonSeconds)
		}
	case OpTriageRoute:
		if payload.RouteTarget == nil {
			return fmt.Errorf("triage/route requires a route_target")
		}
		target := *payload.RouteTarget
		if !target.Type.Valid() {
			return fmt.Errorf("route_target.type must be queue")
		}
		if !teamPolicyIdentifier(target.Queue) {
			return fmt.Errorf("route_target.queue must be a canonical lowercase identifier no longer than %d bytes", MaxTeamPolicyIdentifierBytes)
		}
		payload.RouteTarget = &target
	case OpTriageAdmissionSet:
		if !payload.Disposition.Valid() {
			return fmt.Errorf("triage/admission-set requires a disposition of admitted or quarantined")
		}
		// A release and a quarantine are different findings, so they do not
		// share a reason. "False positive" beside a quarantine, or "spam"
		// beside a release, would each say the opposite of what was done.
		switch payload.Disposition {
		case IntakeDispositionAdmitted:
			if payload.Reason != IntakeReasonFalsePositive {
				return fmt.Errorf("admitting a quarantined request is a %q finding", IntakeReasonFalsePositive)
			}
		case IntakeDispositionQuarantined:
			if payload.Reason != IntakeReasonSpam && payload.Reason != IntakeReasonAbuse {
				return fmt.Errorf("quarantining a request is a %q or %q finding", IntakeReasonSpam, IntakeReasonAbuse)
			}
		}
	}
	return nil
}

func operationInList(operations []OperationName, op OperationName) bool {
	for _, candidate := range operations {
		if candidate == op {
			return true
		}
	}
	return false
}
