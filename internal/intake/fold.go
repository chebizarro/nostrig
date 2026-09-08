package intake

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Fold is the complete reduction of one intake: which revision is current, what
// the repository decided about admitting it, what triage did, and what happened
// to every decision that took part.
type Fold struct {
	Coordinate string `json:"coordinate"`

	HasRequest        bool     `json:"has_request"`
	CurrentEventID    string   `json:"current_event_id,omitempty"`
	Submitter         string   `json:"submitter,omitempty"`
	SubmittedAt       int64    `json:"submitted_at,omitempty"`
	RetainedRevisions []string `json:"retained_revisions,omitempty"`

	// Title and Source are the current revision's own words about itself. They
	// are carried on the fold so a reader can identify a submission without
	// refetching the request event, which is the whole point of a projection.
	//
	// Source is descriptive, never authorizing: it says where the request came
	// from, and a submitter picking a flattering value gains nothing, because
	// admission is decided from evidence rather than from this field.
	Title  string                  `json:"title,omitempty"`
	Source protocol.IntakeSourceV1 `json:"source,omitempty"`

	// Baseline is the derived admission of the current revision under the
	// policy in force. BaselineResolved is false when no policy was supplied.
	Baseline         protocol.IntakeAdmissionV1 `json:"baseline"`
	BaselineResolved bool                       `json:"baseline_resolved"`

	State              protocol.IntakeStateV1       `json:"state"`
	StateEventID       string                       `json:"state_event_id,omitempty"`
	Disposition        protocol.IntakeDispositionV1 `json:"disposition,omitempty"`
	DispositionEventID string                       `json:"disposition_event_id,omitempty"`

	LinkedTask  string                        `json:"linked_task,omitempty"`
	MergeTarget *protocol.IntakeMergeTargetV1 `json:"merge_target,omitempty"`
	SnoozeUntil int64                         `json:"snooze_until,omitempty"`
	RouteTarget *protocol.IntakeRouteTargetV1 `json:"route_target,omitempty"`

	Dispositions map[string]DecisionDisposition `json:"-"`
	Reasons      map[string]ReasonCode          `json:"-"`

	Applied  []string `json:"applied,omitempty"`
	Pending  []string `json:"pending,omitempty"`
	Rejected []string `json:"rejected,omitempty"`

	// AppliedFrontier is the causal head of what actually took effect.
	// ObservedFrontier additionally carries pending heads, because a client
	// writing the next decision must not silently step over a branch it has
	// merely failed to resolve yet.
	AppliedFrontier  []string `json:"applied_frontier,omitempty"`
	ObservedFrontier []string `json:"observed_frontier,omitempty"`
	History          []string `json:"history,omitempty"`

	SLA          SLAStatus    `json:"sla"`
	Completeness Completeness `json:"completeness"`

	// pendingOps records what each pending decision would have done, so the SLA
	// can tell a pending acceptance from a pending moderation.
	pendingOps map[string]protocol.OperationName
}

// DecisionOutcome reports what the fold did with one decision event.
func (f Fold) DecisionOutcome(eventID string) DecisionDisposition {
	if disposition, ok := f.Dispositions[eventID]; ok {
		return disposition
	}
	return DecisionRejected
}

// Reason reports why, when the fold refused or deferred a decision.
func (f Fold) Reason(eventID string) ReasonCode { return f.Reasons[eventID] }

// stateOperations are the decisions that move a request through triage.
var stateOperations = map[protocol.OperationName]struct{}{
	protocol.OpTriageAccept: {}, protocol.OpTriageDecline: {}, protocol.OpTriageMerge: {},
	protocol.OpTriageSnooze: {}, protocol.OpTriageRoute: {}, protocol.OpTriageWithdraw: {},
}

// dispositionOperations are the decisions that move a request between admitted
// and quarantined. Accepting appears in both: taking work on is a statement
// that it was admissible, and leaving the two apart would let an accepted
// request stay quarantined.
var dispositionOperations = map[protocol.OperationName]struct{}{
	protocol.OpTriageAccept: {}, protocol.OpTriageAdmissionSet: {},
}

// FoldIntake reduces one intake coordinate.
//
// The reduction is causal, not chronological, exactly as a project's health
// stream is: a decision's parents say what it was written against, so a
// descendant supersedes an ancestor however the two are timestamped, and only
// genuinely concurrent decisions fall back to `(created_at, event_id)`.
//
// State and disposition are folded as two independent dimensions rather than as
// one "latest decision wins everything". A moderator releasing a false-positive
// quarantine must not erase the fact that a triager already declined the
// request, and an acceptance must not be undone by an unrelated admission
// override that happens to be newer by the clock.
func FoldIntake(input Input) Fold {
	fold := Fold{
		Coordinate:   input.Coordinate,
		State:        protocol.IntakeStateNew,
		Dispositions: map[string]DecisionDisposition{},
		Reasons:      map[string]ReasonCode{},
		Completeness: Completeness{DecisionsSettled: true},
	}

	revisions := selectRevisions(input.Coordinate, input.Revisions)
	fold.RetainedRevisions = revisionEventIDs(revisions)
	if len(revisions) > 0 {
		// The current revision is the one a relay serves: the replaceable
		// winner. Revisions are not interchangeable -- created_at decides the
		// SLA clock and the nonce decides the work -- so the selection is
		// stated rather than assumed, and the losers stay retained because a
		// decision may have pinned one of them.
		current := revisions[len(revisions)-1]
		fold.HasRequest = true
		fold.CurrentEventID, fold.Submitter, fold.SubmittedAt = current.EventID, current.Author, current.CreatedAt
		fold.Title, fold.Source = current.Request.Title, current.Request.Source
		fold.Completeness.RequestObserved = true
		fold.Completeness.TemplateDeferred = current.Request.Form.TemplateEventID != ""

		if input.PolicyResolved {
			admission, err := protocol.EvaluateIntakeAdmission(input.Policy, current.Evidence)
			if err == nil {
				fold.Baseline, fold.BaselineResolved = admission, true
				fold.Completeness.AdmissionResolved = true
			}
		}
	}
	if fold.BaselineResolved {
		fold.Disposition, fold.DispositionEventID = fold.Baseline.Disposition, ""
	}

	fold.Completeness.ConfigurationResolved = resolveConfigurationCompleteness(fold, revisions, input)

	classified := classifyDecisions(input, revisions, fold.Coordinate)
	for eventID, disposition := range classified.dispositions {
		fold.Dispositions[eventID] = disposition
	}
	for eventID, reason := range classified.reasons {
		fold.Reasons[eventID] = reason
	}
	fold.Applied, fold.Pending, fold.Rejected = partitionDecisions(fold.Dispositions)
	fold.pendingOps = map[string]protocol.OperationName{}
	for _, decision := range classified.all {
		if fold.Dispositions[decision.EventID] == DecisionPending {
			fold.pendingOps[decision.EventID] = decision.Op
		}
	}
	if len(fold.Pending) > 0 {
		fold.Completeness.DecisionsSettled = false
	}

	applied := appliedDecisions(classified.all, fold.Dispositions)
	ancestors := map[string]map[string]struct{}{}
	fold.History = topologicalOrder(applied, ancestors)
	fold.AppliedFrontier = frontierOf(applied, ancestors)
	fold.ObservedFrontier = observedFrontier(classified.all, fold.Dispositions)

	applyDimensions(&fold, applied, ancestors)
	fold.SLA = deriveSLA(fold, revisions, applied, input)
	return fold
}

// selectRevisions keeps the revisions genuinely at this coordinate, deduplicated
// and ordered so the last is the replaceable winner.
func selectRevisions(coordinate string, revisions []RequestRevision) []RequestRevision {
	unique := make(map[string]RequestRevision, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == "" || revision.Coordinate != coordinate {
			continue
		}
		unique[revision.EventID] = revision
	}
	out := make([]RequestRevision, 0, len(unique))
	for _, revision := range unique {
		out = append(out, revision)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].CreatedAt != out[b].CreatedAt {
			return out[a].CreatedAt < out[b].CreatedAt
		}
		return out[a].EventID < out[b].EventID
	})
	return out
}

func revisionEventIDs(revisions []RequestRevision) []string {
	out := make([]string, 0, len(revisions))
	for _, revision := range revisions {
		out = append(out, revision.EventID)
	}
	sort.Strings(out)
	return out
}

func resolveConfigurationCompleteness(fold Fold, revisions []RequestRevision, input Input) bool {
	if !fold.HasRequest {
		return true
	}
	current := revisions[len(revisions)-1]
	if current.Request.SLAPolicy == "" {
		// No policy was named, so there is nothing to resolve and no deadline.
		return true
	}
	return input.ConfigurationResolved && input.ConfigurationEventID == current.Request.ConfigurationEventID
}

type classification struct {
	all          []Decision
	dispositions map[string]DecisionDisposition
	reasons      map[string]ReasonCode
}

// classifyDecisions decides, for every retained decision, whether it applied,
// is waiting for evidence, or is refused.
//
// Pin resolution runs first because it does not depend on any other decision;
// ancestry runs to a fixpoint afterwards, because whether a decision may apply
// depends on whether its parents did.
func classifyDecisions(input Input, revisions []RequestRevision, coordinate string) classification {
	unique := make(map[string]Decision, len(input.Decisions))
	for _, decision := range input.Decisions {
		if decision.EventID == "" || decision.Payload.Intake != coordinate {
			continue
		}
		unique[decision.EventID] = decision
	}
	ordered := make([]Decision, 0, len(unique))
	for _, decision := range unique {
		ordered = append(ordered, decision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	result := classification{
		all:          ordered,
		dispositions: map[string]DecisionDisposition{},
		reasons:      map[string]ReasonCode{},
	}
	byEvent := map[string]RequestRevision{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}

	for _, decision := range ordered {
		disposition, reason := classifyPins(decision, byEvent, coordinate, input)
		result.dispositions[decision.EventID] = disposition
		if reason != "" {
			result.reasons[decision.EventID] = reason
		}
	}

	// Ancestry, to a fixpoint. A parent that is a known decision about another
	// intake is a refusal rather than a wait: triage streams are per intake, so
	// no further discovery makes that parent belong here.
	for changed := true; changed; {
		changed = false
		for _, decision := range ordered {
			if result.dispositions[decision.EventID] == DecisionRejected {
				continue
			}
			for _, parent := range decision.Parents {
				parentDisposition, known := result.dispositions[parent]
				switch {
				case !known:
					if intake, foreign := input.KnownDecisionIntake[parent]; foreign && intake != coordinate {
						if result.dispositions[decision.EventID] != DecisionRejected {
							result.dispositions[decision.EventID] = DecisionRejected
							result.reasons[decision.EventID] = ReasonIntakeForeignParent
							changed = true
						}
					} else if result.dispositions[decision.EventID] == DecisionApplied {
						result.dispositions[decision.EventID] = DecisionPending
						result.reasons[decision.EventID] = ReasonMissingParent
						changed = true
					}
				case parentDisposition == DecisionRejected:
					if result.dispositions[decision.EventID] != DecisionRejected {
						result.dispositions[decision.EventID] = DecisionRejected
						result.reasons[decision.EventID] = ReasonIntakeInvalidAncestry
						changed = true
					}
				case parentDisposition == DecisionPending:
					if result.dispositions[decision.EventID] == DecisionApplied {
						result.dispositions[decision.EventID] = DecisionPending
						result.reasons[decision.EventID] = ReasonMissingParent
						changed = true
					}
				}
			}
		}
	}
	return result
}

// classifyPins resolves one decision's subject and survivor pins.
//
// A pin this workspace has never seen is pending: relays deliver out of order
// and the revision may still arrive. A pin it has seen at a different
// coordinate is rejected, because nothing further will make it belong here --
// keeping that pending would leave a permanently unsettled projection.
func classifyPins(decision Decision, revisions map[string]RequestRevision, coordinate string, input Input) (DecisionDisposition, ReasonCode) {
	subject, ok := revisions[decision.Payload.IntakeEventID]
	if !ok {
		if known, seen := input.KnownRevisions[decision.Payload.IntakeEventID]; seen && known.Coordinate != coordinate {
			return DecisionRejected, ReasonIntakePinMismatch
		}
		return DecisionPending, ReasonIntakeRevisionUnknown
	}
	resolved := protocol.ResolvedIntakeRevisionV1{
		Coordinate: coordinate, EventID: subject.EventID,
		CreatedAt: subject.CreatedAt, Request: subject.Request,
	}
	var survivor *protocol.ResolvedIntakeRevisionV1
	if target := decision.Payload.MergeTarget; target != nil && target.Type == protocol.IntakeMergeIntoIntake {
		known, seen := input.KnownRevisions[target.IntakeEventID]
		if !seen {
			return DecisionPending, ReasonIntakeSurvivorUnknown
		}
		if known.Coordinate != target.Intake {
			return DecisionRejected, ReasonIntakePinMismatch
		}
		survivor = &protocol.ResolvedIntakeRevisionV1{
			Coordinate: known.Coordinate, EventID: target.IntakeEventID,
			CreatedAt: known.CreatedAt, Request: known.Request,
		}
	}
	if err := protocol.ValidateIntakeDecisionPins(decision.Payload, decision.CreatedAt, resolved, survivor); err != nil {
		return DecisionRejected, ReasonIntakeDecisionIncoherent
	}
	return DecisionApplied, ""
}

func partitionDecisions(dispositions map[string]DecisionDisposition) (applied, pending, rejected []string) {
	for eventID, disposition := range dispositions {
		switch disposition {
		case DecisionApplied:
			applied = append(applied, eventID)
		case DecisionPending:
			pending = append(pending, eventID)
		default:
			rejected = append(rejected, eventID)
		}
	}
	sort.Strings(applied)
	sort.Strings(pending)
	sort.Strings(rejected)
	return applied, pending, rejected
}

func appliedDecisions(all []Decision, dispositions map[string]DecisionDisposition) []Decision {
	out := make([]Decision, 0, len(all))
	for _, decision := range all {
		if dispositions[decision.EventID] == DecisionApplied {
			out = append(out, decision)
		}
	}
	return out
}

// topologicalOrder returns the applied decisions in deterministic causal order
// and fills each one's transitive ancestor set.
//
// Ordering repeatedly selects the smallest ready decision rather than walking
// depth-first, because a depth-first walk's output depends on which root it
// starts from; selecting the smallest ready node depends only on the graph and
// the tiebreak.
func topologicalOrder(applied []Decision, ancestors map[string]map[string]struct{}) []string {
	appliedSet := make(map[string]Decision, len(applied))
	for _, decision := range applied {
		appliedSet[decision.EventID] = decision
	}
	remaining := make(map[string]Decision, len(applied))
	for _, decision := range applied {
		remaining[decision.EventID] = decision
	}
	order := make([]string, 0, len(applied))
	emitted := map[string]struct{}{}
	for len(remaining) > 0 {
		ready := make([]Decision, 0, len(remaining))
		for _, decision := range remaining {
			isReady := true
			for _, parent := range decision.Parents {
				if _, isApplied := appliedSet[parent]; !isApplied {
					continue
				}
				if _, done := emitted[parent]; !done {
					isReady = false
					break
				}
			}
			if isReady {
				ready = append(ready, decision)
			}
		}
		if len(ready) == 0 {
			// A cycle among applied decisions is impossible on signed events --
			// an event ID commits to its parents -- but emitting the remainder
			// deterministically beats looping forever if one ever appears.
			for _, decision := range remaining {
				ready = append(ready, decision)
			}
		}
		sort.Slice(ready, func(a, b int) bool {
			if ready[a].CreatedAt != ready[b].CreatedAt {
				return ready[a].CreatedAt < ready[b].CreatedAt
			}
			return ready[a].EventID < ready[b].EventID
		})
		next := ready[0]
		order = append(order, next.EventID)
		emitted[next.EventID] = struct{}{}
		delete(remaining, next.EventID)

		set := map[string]struct{}{}
		for _, parent := range next.Parents {
			if _, isApplied := appliedSet[parent]; !isApplied {
				continue
			}
			set[parent] = struct{}{}
			for ancestor := range ancestors[parent] {
				set[ancestor] = struct{}{}
			}
		}
		ancestors[next.EventID] = set
	}
	return order
}

func frontierOf(applied []Decision, ancestors map[string]map[string]struct{}) []string {
	dominated := map[string]struct{}{}
	for _, decision := range applied {
		for ancestor := range ancestors[decision.EventID] {
			dominated[ancestor] = struct{}{}
		}
	}
	frontier := make([]string, 0, len(applied))
	for _, decision := range applied {
		if _, ok := dominated[decision.EventID]; !ok {
			frontier = append(frontier, decision.EventID)
		}
	}
	sort.Strings(frontier)
	return frontier
}

// observedFrontier is the causal head of everything structurally observed,
// including decisions still waiting on evidence.
//
// A client writing the next decision needs this rather than the applied
// frontier: parenting onto the applied frontier alone would silently step over
// a branch that is merely unresolved here, and the next reader would see two
// concurrent heads where the author believed there was one.
func observedFrontier(all []Decision, dispositions map[string]DecisionDisposition) []string {
	observed := map[string]Decision{}
	for _, decision := range all {
		if dispositions[decision.EventID] == DecisionRejected {
			continue
		}
		observed[decision.EventID] = decision
	}
	dominated := map[string]struct{}{}
	for _, decision := range observed {
		for _, parent := range decision.Parents {
			if _, ok := observed[parent]; ok {
				dominated[parent] = struct{}{}
			}
		}
	}
	frontier := make([]string, 0, len(observed))
	for eventID := range observed {
		if _, ok := dominated[eventID]; !ok {
			frontier = append(frontier, eventID)
		}
	}
	sort.Strings(frontier)
	return frontier
}

// applyDimensions selects the winning state decision and the winning disposition
// decision independently.
//
// Each dimension has its own frontier: a decision is superseded for a dimension
// only by a descendant that also speaks to that dimension. Concurrent heads
// resolve by the same total order a relay uses for two replaceable events. That
// is what makes "accept, then quarantine as abuse" end quarantined while
// "quarantine, then accept" ends admitted, without either erasing the other's
// dimension.
func applyDimensions(fold *Fold, applied []Decision, ancestors map[string]map[string]struct{}) {
	byEvent := make(map[string]Decision, len(applied))
	for _, decision := range applied {
		byEvent[decision.EventID] = decision
	}
	if winner, ok := dimensionWinner(applied, ancestors, stateOperations); ok {
		state, _ := protocol.IntakeDecisionState(winner.Op)
		fold.State, fold.StateEventID = state, winner.EventID
		// Every state-specific field comes from the winning state decision and
		// nowhere else, so a superseded snooze can never leave a stale wake-up
		// beside an accepted request.
		fold.LinkedTask = winner.Payload.LinkedTask
		fold.MergeTarget = winner.Payload.MergeTarget
		fold.SnoozeUntil = winner.Payload.SnoozeUntil
		fold.RouteTarget = winner.Payload.RouteTarget
	}
	if winner, ok := dimensionWinner(applied, ancestors, dispositionOperations); ok {
		switch winner.Op {
		case protocol.OpTriageAccept:
			fold.Disposition = protocol.IntakeDispositionAdmitted
		default:
			fold.Disposition = winner.Payload.Disposition
		}
		fold.DispositionEventID = winner.EventID
	}
}

func dimensionWinner(applied []Decision, ancestors map[string]map[string]struct{}, dimension map[protocol.OperationName]struct{}) (Decision, bool) {
	members := make([]Decision, 0, len(applied))
	for _, decision := range applied {
		if _, ok := dimension[decision.Op]; ok {
			members = append(members, decision)
		}
	}
	if len(members) == 0 {
		return Decision{}, false
	}
	dominated := map[string]struct{}{}
	for _, decision := range members {
		for ancestor := range ancestors[decision.EventID] {
			dominated[ancestor] = struct{}{}
		}
	}
	var winner Decision
	found := false
	for _, decision := range members {
		if _, ok := dominated[decision.EventID]; ok {
			continue
		}
		if !found || decision.CreatedAt > winner.CreatedAt ||
			(decision.CreatedAt == winner.CreatedAt && decision.EventID > winner.EventID) {
			winner, found = decision, true
		}
	}
	if !found {
		// Every member is dominated by another member, which can only happen if
		// the dominance relation is degenerate. Falling back to the total order
		// keeps the answer deterministic rather than absent.
		winner = members[0]
		for _, decision := range members[1:] {
			if decision.CreatedAt > winner.CreatedAt ||
				(decision.CreatedAt == winner.CreatedAt && decision.EventID > winner.EventID) {
				winner = decision
			}
		}
	}
	return winner, true
}

// deriveSLA computes the deadlines and standing of one request.
//
// Nothing here is authored. The deadlines are a pure function of the current
// revision's signed instant and the owner-signed window it pinned, and breach
// is decided against the supplied evaluation instant.
func deriveSLA(fold Fold, revisions []RequestRevision, applied []Decision, input Input) SLAStatus {
	// Settlement depends only on pending decisions that could actually change
	// an SLA answer. A pending `triage/admission-set` moderates a queue; it
	// neither responds nor resolves, so leaving the SLA unsettled for it would
	// suppress a real breach for an unrelated reason.
	status := SLAStatus{Settled: !pendingAffectsSLA(fold)}
	if !fold.HasRequest {
		return status
	}
	current := revisions[len(revisions)-1]
	if current.Request.SLAPolicy == "" || !input.ConfigurationResolved {
		// A request that named no policy has no deadline, and one whose pinned
		// configuration is unobserved has an unresolved deadline rather than a
		// guessed one.
		status.Settled = status.Settled && current.Request.SLAPolicy == ""
		return status
	}
	policy, _, err := protocol.EffectiveIntakeSLAPolicy(current.Request, input.Configuration, input.ConfigurationEventID)
	if err != nil {
		status.Settled = false
		return status
	}
	deadlines, err := protocol.IntakeSLADeadlines(current.CreatedAt, policy)
	if err != nil {
		status.Settled = false
		return status
	}
	status.Applies, status.PolicyID = true, policy.ID
	status.RespondBy, status.ResolveBy = deadlines.RespondBy, deadlines.ResolveBy

	// Satisfaction is measured against the revision whose clock is running. A
	// decision that answered an earlier republication cannot answer a deadline
	// derived from a later one -- otherwise a request re-signed at 200 would
	// report itself answered at 150, before the submission it is being judged
	// against.
	respondedAt, respondedEvent := earliestQualifying(applied, protocol.IntakeSLAResponseOperations(), current.CreatedAt)
	resolvedAt, resolvedEvent := earliestQualifying(applied, protocol.IntakeSLAResolutionOperations(), current.CreatedAt)
	status.RespondedAt, status.RespondedEventID = respondedAt, respondedEvent
	status.ResolvedAt, status.ResolvedEventID = resolvedAt, resolvedEvent
	// Breach is not stored. See SLAStatus.RespondBreachedAt for why a fold that
	// recorded it would stop being rebuild-equivalent.
	return status
}

// pendingAffectsSLA reports whether any pending decision could still answer or
// resolve the request.
func pendingAffectsSLA(fold Fold) bool {
	qualifying := map[protocol.OperationName]struct{}{}
	for _, op := range protocol.IntakeSLAResponseOperations() {
		qualifying[op] = struct{}{}
	}
	for _, op := range protocol.IntakeSLAResolutionOperations() {
		qualifying[op] = struct{}{}
	}
	for _, eventID := range fold.Pending {
		if op, ok := fold.pendingOps[eventID]; ok {
			if _, affects := qualifying[op]; affects {
				return true
			}
		}
	}
	return false
}

// earliestQualifying returns the first applied decision of a qualifying kind,
// by signed instant and then by event ID so two decisions sharing a second
// still name exactly one answer.
func earliestQualifying(applied []Decision, operations []protocol.OperationName, notBefore int64) (int64, string) {
	qualifying := map[protocol.OperationName]struct{}{}
	for _, op := range operations {
		qualifying[op] = struct{}{}
	}
	var bestAt int64
	bestEvent := ""
	for _, decision := range applied {
		if _, ok := qualifying[decision.Op]; !ok {
			continue
		}
		if decision.CreatedAt < notBefore {
			continue
		}
		if bestEvent == "" || decision.CreatedAt < bestAt ||
			(decision.CreatedAt == bestAt && decision.EventID < bestEvent) {
			bestAt, bestEvent = decision.CreatedAt, decision.EventID
		}
	}
	return bestAt, bestEvent
}
