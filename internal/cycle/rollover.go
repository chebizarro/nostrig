package cycle

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// RolloverPlan is one decided rollover: which tasks move, the successor that
// receives them, the terminal revision that closes the source, and the manifest
// digest that identifies the whole transition.
//
// It is computed from evidence, not chosen. Two clients reading the same
// generation produce the same plan and therefore the same digest, which is what
// lets the service verify a caller-signed rollover instead of trusting it.
type RolloverPlan struct {
	Source        protocol.CycleV1
	SourceEventID string
	// Successor is the new cycle the moved work lands in, ready to be signed.
	Successor protocol.CycleV1
	// Closing is the terminal revision of the source, carrying both the velocity
	// facts and the rollover result.
	Closing protocol.CycleV1
	// MovedTaskIDs is sorted and duplicate-free: it is the order the group's
	// task bundles are built in, so two clients produce the same group.
	MovedTaskIDs []string
	// SkippedTaskIDs are members left behind for a reason of their own: finished,
	// abandoned, deleted, archived, or opted out. Under policy none the cycle
	// moves nothing at all, so its live members appear in neither list -- the
	// empty moved set is the whole answer.
	SkippedTaskIDs []string
	Skipped        map[string]protocol.CycleTaskExclusionReason
	ManifestDigest string
	Snapshot       Snapshot
}

// RolloverRequest describes the successor a rollover creates.
type RolloverRequest struct {
	// SuccessorID is the new cycle's identifier in the same scope.
	SuccessorID string
	// SuccessorName is its display name; it defaults to the identifier.
	SuccessorName string
	// SuccessorAuthor is the public key whose root coordinate the successor
	// claims. It is the signer's own key: a create fixes the coordinate.
	SuccessorAuthor string
	// StartDate and EndDate override the successor's schedule. Both empty means
	// the successor mirrors the source's duration, starting after its cooldown.
	StartDate string
	EndDate   string
	ClosedAt  time.Time
	// At is the instant the source's phase is evaluated at.
	At time.Time
}

// PlanRollover derives the complete rollover of one cycle from authoritative
// evidence.
//
// Eligibility is fixed and workflow-aware: triage, backlog, unstarted, and
// started work moves; deleted, archived, completed, and canceled work does not.
// The policy decides only whether anything moves at all and whether a task's own
// signed opt-out is honoured, so two readers of one generation always agree on
// which tasks are in the manifest.
func PlanRollover(ctx context.Context, source TaskSnapshotSource, current protocol.CycleV1, currentEventID string, request RolloverRequest) (RolloverPlan, error) {
	closePlan, err := PlanClose(ctx, source, current, currentEventID, request.ClosedAt, request.At)
	if err != nil {
		return RolloverPlan{}, err
	}
	successor, err := rolloverSuccessor(current, currentEventID, request)
	if err != nil {
		return RolloverPlan{}, err
	}

	moved := make([]string, 0, len(closePlan.Snapshot.Members))
	skipped := map[string]protocol.CycleTaskExclusionReason{}
	for _, member := range closePlan.Snapshot.Members {
		if reason := member.ExclusionReason(); reason != "" {
			skipped[member.TaskID] = reason
			continue
		}
		if current.RolloverPolicy == protocol.CycleRolloverNone {
			continue
		}
		if current.RolloverPolicy == protocol.CycleRolloverUnfinishedExceptOptOut && member.OptedOut() {
			skipped[member.TaskID] = protocol.CycleExclusionRolloverOptOut
			continue
		}
		moved = append(moved, member.TaskID)
	}
	sort.Strings(moved)
	if len(moved) > protocol.MaxCycleRolloverGroupTasks {
		return RolloverPlan{}, fmt.Errorf("cycle %s would move %d tasks, more than the %d one rollover can carry",
			current.CycleCoordinate, len(moved), protocol.MaxCycleRolloverGroupTasks)
	}

	digest := protocol.CycleRolloverManifestDigest(
		current.CycleCoordinate, currentEventID, successor.CycleCoordinate, current.RolloverPolicy, moved)
	successor.Action = protocol.CycleActionRolloverSuccessor
	successor.RolloverIntent = &protocol.CycleRolloverIntentV1{
		PredecessorCycle: current.CycleCoordinate, PredecessorEventID: currentEventID,
		Policy: current.RolloverPolicy, ManifestDigest: digest,
	}
	canonicalSuccessor, err := protocol.CanonicalCycleV1(successor)
	if err != nil {
		return RolloverPlan{}, err
	}

	closing := closePlan.Revision
	closing.Action = protocol.CycleActionRolloverClose
	facts := *closing.CloseSnapshot
	facts.RolloverResult = &protocol.CycleRolloverResultV1{
		SuccessorCycle: canonicalSuccessor.CycleCoordinate,
		// The successor's event ID is filled in by whoever signs it, because it
		// is the identity of bytes that do not exist yet.
		Policy: current.RolloverPolicy, MovedTaskIDs: append([]string(nil), moved...),
		ManifestDigest: digest,
	}
	closing.CloseSnapshot = &facts

	skippedIDs := make([]string, 0, len(skipped))
	for id := range skipped {
		skippedIDs = append(skippedIDs, id)
	}
	sort.Strings(skippedIDs)

	return RolloverPlan{
		Source: current, SourceEventID: currentEventID, Successor: canonicalSuccessor,
		Closing: closing, MovedTaskIDs: moved, SkippedTaskIDs: skippedIDs, Skipped: skipped,
		ManifestDigest: digest, Snapshot: closePlan.Snapshot,
	}, nil
}

// FinalizeRolloverClosing stamps the successor's signed event ID into the
// closing revision and returns its canonical form.
//
// It is a separate step because the successor must be signed before its event ID
// exists, and the closing revision has to name it: the two signed revisions
// point at each other, which is what makes a half-published rollover
// recognisable as one transition rather than two unrelated cycles.
func FinalizeRolloverClosing(plan RolloverPlan, successorEventID string) (protocol.CycleV1, error) {
	closing := plan.Closing
	if closing.CloseSnapshot == nil || closing.CloseSnapshot.RolloverResult == nil {
		return protocol.CycleV1{}, fmt.Errorf("rollover closing revision carries no rollover result")
	}
	facts := *closing.CloseSnapshot
	result := *facts.RolloverResult
	result.SuccessorEventID = successorEventID
	facts.RolloverResult = &result
	closing.CloseSnapshot = &facts
	return protocol.CanonicalCycleV1(closing)
}

// VerifyRolloverPlan proves a submitted rollover describes the same transition
// this workspace derives from its own evidence.
//
// It compares whole canonical payloads rather than selected fields. Comparing a
// chosen subset leaves everything outside it caller-controlled, and a rollover's
// successor inherits most of its payload from the cycle it follows -- so the
// fields nobody thought to compare are exactly the ones a caller could change.
// The only inputs that are legitimately the author's are the successor's id,
// name, and schedule, and those are inputs to the derivation itself.
func VerifyRolloverPlan(derived RolloverPlan, successor, closing protocol.CycleV1) error {
	if successor.RolloverIntent == nil {
		return fmt.Errorf("rollover successor carries no intent")
	}
	if closing.CloseSnapshot == nil || closing.CloseSnapshot.RolloverResult == nil {
		return fmt.Errorf("rollover closing revision carries no rollover result")
	}
	canonicalSuccessor, err := protocol.CanonicalCycleV1(successor)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonicalSuccessor, derived.Successor) {
		return fmt.Errorf("rollover successor is not the cycle this workspace derives from the same evidence")
	}
	// The closing revision is finalized with the successor event the caller
	// actually signed, because that event ID cannot exist before the successor
	// does. Everything else about it must match.
	expected, err := FinalizeRolloverClosing(derived, closing.CloseSnapshot.RolloverResult.SuccessorEventID)
	if err != nil {
		return err
	}
	// The close facts are checked first and by name, so a mismatch in the
	// velocity record reports itself as one rather than as a generic payload
	// difference.
	if err := VerifyCloseFacts(*expected.CloseSnapshot, *closing.CloseSnapshot); err != nil {
		return err
	}
	canonicalClosing, err := protocol.CanonicalCycleV1(closing)
	if err != nil {
		return err
	}
	// The submitter's evidence_generation is normalized away on both sides for
	// the same reason VerifyCloseFacts does not compare it: it names the
	// caller's own local projection, a verifier's is always different, and
	// nothing about the transition depends on either name. Leaving it in the
	// whole-payload comparison would have re-imposed the coupling that
	// VerifyCloseFacts just stopped imposing, one line later and harder to see.
	if !reflect.DeepEqual(withoutEvidenceGeneration(canonicalClosing), withoutEvidenceGeneration(expected)) {
		return fmt.Errorf("rollover closing revision is not the terminal revision this workspace derives")
	}
	return nil
}

// withoutEvidenceGeneration returns a copy whose close snapshot carries no
// generation name. It copies rather than clearing in place because the close
// snapshot is reached through a pointer, and a verifier must not edit the
// caller's payload as a side effect of checking it.
func withoutEvidenceGeneration(payload protocol.CycleV1) protocol.CycleV1 {
	if payload.CloseSnapshot == nil {
		return payload
	}
	snapshot := *payload.CloseSnapshot
	snapshot.EvidenceGeneration = ""
	payload.CloseSnapshot = &snapshot
	return payload
}

// rolloverSuccessor derives the successor cycle a rollover creates. Its
// schedule follows the chain rule exactly -- it starts one cooldown after the
// source ends -- so a rollover cannot produce a successor the sequence fold
// would then refuse.
func rolloverSuccessor(current protocol.CycleV1, currentEventID string, request RolloverRequest) (protocol.CycleV1, error) {
	if request.SuccessorID == "" {
		return protocol.CycleV1{}, fmt.Errorf("a rollover requires the successor cycle id")
	}
	if request.SuccessorAuthor == "" {
		return protocol.CycleV1{}, fmt.Errorf("a rollover requires the successor's signing author")
	}
	scope, err := current.Scope()
	if err != nil {
		return protocol.CycleV1{}, err
	}
	coordinate, err := protocol.CycleCoordinate(request.SuccessorAuthor, scope, request.SuccessorID)
	if err != nil {
		return protocol.CycleV1{}, err
	}
	start, end := request.StartDate, request.EndDate
	if start == "" || end == "" {
		derivedStart, derivedEnd, err := protocol.NextCycleSchedule(current)
		if err != nil {
			return protocol.CycleV1{}, err
		}
		if start == "" {
			start = derivedStart
		}
		if end == "" {
			end = derivedEnd
		}
	}
	name := request.SuccessorName
	if name == "" {
		name = request.SuccessorID
	}
	successor := current
	successor.ID = request.SuccessorID
	successor.CycleCoordinate = coordinate
	successor.Name = name
	successor.PreviousEventID = ""
	successor.Sequence = current.Sequence + 1
	successor.PredecessorCycle = current.CycleCoordinate
	successor.PredecessorEventID = currentEventID
	successor.StartDate, successor.EndDate = start, end
	successor.Creator = request.SuccessorAuthor
	successor.CloseSnapshot = nil
	successor.RolloverIntent = nil
	return successor, nil
}
