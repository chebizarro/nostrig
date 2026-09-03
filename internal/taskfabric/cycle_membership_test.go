package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubCycleTasks struct {
	states map[string]protocol.TaskStateV3
	// incomplete names tasks whose materialization has not settled.
	incomplete map[string]bool
}

func (s *stubCycleTasks) TaskCycle(_ context.Context, _, taskID string) (protocol.TaskStateV3, bool, bool, error) {
	state, found := s.states[taskID]
	if !found {
		return protocol.TaskStateV3{}, false, false, nil
	}
	return state, !s.incomplete[taskID], true, nil
}

func (f *cycleMutationFixture) membershipFixture(t *testing.T, team string, phase protocol.CyclePhase) (*CycleMembershipPreparer, *stubCycleTasks, indexstore.CycleRecord) {
	t.Helper()
	start, end := "2026-01-05", "2026-01-19"
	evaluated := time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC)
	switch phase {
	case protocol.CyclePhaseUpcoming:
		start, end = "2026-02-05", "2026-02-19"
	case protocol.CyclePhasePast:
		start, end = "2025-11-05", "2025-11-19"
	}
	record := f.record(t, team, "c-2026-01", 1, start, end, strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	tasks := &stubCycleTasks{states: map[string]protocol.TaskStateV3{}, incomplete: map[string]bool{}}
	preparer := &CycleMembershipPreparer{
		State: &stubCycleState{revision: cycleRevisionFromRecord(record, "gen-1"), found: true},
		Tasks: tasks, Now: func() time.Time { return evaluated },
	}
	return preparer, tasks, record
}

// Membership is one signed scalar write. A task already in another cycle is
// moved by that single write rather than by a remove and an add, which is the
// whole reason the field is a scalar: a task cannot be in two cycles even for
// the instant between two operations.
func TestCycleMembershipIsOneScalarWrite(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	preparer, tasks, record := f.membershipFixture(t, "", protocol.CyclePhaseCurrent)
	other, err := protocol.CycleCoordinate(f.lead, f.repository, "c-2025-52")
	if err != nil {
		t.Fatal(err)
	}
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1", CycleID: other}

	plan, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Unchanged || plan.PreviousCycle != other {
		t.Fatalf("plan=%#v", plan)
	}
	if len(plan.Delta.Scalars) != 1 || len(plan.Delta.Sets) != 0 {
		t.Fatalf("a move produced %d scalars and %d sets", len(plan.Delta.Scalars), len(plan.Delta.Sets))
	}
	scalar := plan.Delta.Scalars[0]
	if scalar.Field != protocol.TaskFieldCycleID || scalar.Action != protocol.TaskScalarSet {
		t.Fatalf("scalar=%#v", scalar)
	}
	var value string
	if err := json.Unmarshal(scalar.Value, &value); err != nil || value != record.Coordinate {
		t.Fatalf("value=%q err=%v", value, err)
	}

	// Adding a membership the task already holds is the same statement, so a
	// retried command is idempotent rather than a second identical revision.
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1", CycleID: record.Coordinate}
	repeat, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !repeat.Unchanged {
		t.Fatal("a repeated assignment was not idempotent")
	}

	// Removing clears the scalar and names the cycle being left.
	removal, err := preparer.PrepareRemoveTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(removal.Delta.Scalars) != 1 || removal.Delta.Scalars[0].Action != protocol.TaskScalarClear {
		t.Fatalf("removal=%#v", removal.Delta)
	}
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1"}
	empty, err := preparer.PrepareRemoveTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !empty.Unchanged {
		t.Fatal("removing an absent membership was not idempotent")
	}
}

// Every refusal a client must distinguish reports its own stable reason.
func TestCycleMembershipConflictReasons(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	preparer, tasks, record := f.membershipFixture(t, "", protocol.CyclePhaseCurrent)
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1"}
	base := CycleMembershipRequest{Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1"}

	stale := base
	stale.ExpectedCycleEventID = strings.Repeat("9", 64)
	if _, err := preparer.PrepareAddTask(ctx, stale); err == nil {
		t.Fatal("a stale cycle revision was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictMembershipStaleCycle {
		t.Fatalf("stale cycle reason = %q", reason)
	}

	// A caller that believed the task was somewhere else is refused rather than
	// moving work out of a cycle it never looked at.
	unexpected := base
	unexpected.ExpectedCurrentCycle = strings.Repeat("8", 64)
	if _, err := preparer.PrepareAddTask(ctx, unexpected); err == nil {
		t.Fatal("a stale belief about the current cycle was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictMembershipUnexpectedCurrent {
		t.Fatalf("unexpected current reason = %q", reason)
	}
	// The sentinel asserts the task is in no cycle, which is true here.
	asserted := base
	asserted.ExpectedCurrentCycle = CycleMembershipNone
	if _, err := preparer.PrepareAddTask(ctx, asserted); err != nil {
		t.Fatalf("an accurate no-cycle assertion was refused: %v", err)
	}

	// Removing a task from a cycle it is not in would clear a membership the
	// caller never looked at.
	tasks.states["t-2"] = protocol.TaskStateV3{ID: "t-2", CycleID: strings.Repeat("7", 64)}
	elsewhere := base
	elsewhere.TaskID = "t-2"
	if _, err := preparer.PrepareRemoveTask(ctx, elsewhere); err == nil {
		t.Fatal("a task was removed from a cycle it is not in")
	}

	// A task whose own evidence has not settled cannot be moved.
	tasks.incomplete["t-1"] = true
	if _, err := preparer.PrepareAddTask(ctx, base); err == nil {
		t.Fatal("an unsettled task was moved")
	}
	tasks.incomplete["t-1"] = false

	// A closed cycle takes on no more work.
	closed := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	closedPayload := closed.Cycle
	closedPayload.Action = protocol.CycleActionClose
	closedPayload.PreviousEventID = strings.Repeat("d", 64)
	frontier := []string{strings.Repeat("a", 64)}
	closedPayload.CloseSnapshot = &protocol.CycleCloseSnapshotV1{
		ClosedAt: 1_767_225_600, EvidenceGeneration: "gen-1",
		InitialScope: emptyCycleAggregate(), FinalScope: emptyCycleAggregate(), CompletedScope: emptyCycleAggregate(),
		EvidenceFrontier: frontier, EvidenceFrontierDigest: protocol.FrontierDigest(frontier),
		FactsDigest: strings.Repeat("4", 64),
	}
	closedRevision := cycleRevisionFromRecord(closed, "gen-1")
	closedRevision.Cycle = closedPayload
	closedPreparer := &CycleMembershipPreparer{
		State: &stubCycleState{revision: closedRevision, found: true}, Tasks: tasks,
		Now: func() time.Time { return time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC) },
	}
	if _, err := closedPreparer.PrepareAddTask(ctx, base); err == nil {
		t.Fatal("a closed cycle accepted work")
	} else if reason := conflictReason(t, err); reason != CycleConflictClosed {
		t.Fatalf("closed reason = %q", reason)
	}
}

// A past cycle's velocity is about to be recorded, or already has been.
// Admitting work into it would change a number that describes a timebox nobody
// is working in.
func TestCycleMembershipRefusesAPastCycle(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	preparer, tasks, record := f.membershipFixture(t, "", protocol.CyclePhasePast)
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1"}
	if _, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	}); err == nil {
		t.Fatal("a past cycle accepted work")
	} else if reason := conflictReason(t, err); reason != CycleConflictMembershipNotCurrent {
		t.Fatalf("past cycle reason = %q", reason)
	}

	// An upcoming cycle does accept work: planning ahead is the point.
	upcoming, upcomingTasks, upcomingRecord := f.membershipFixture(t, "", protocol.CyclePhaseUpcoming)
	upcomingTasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1"}
	if _, err := upcoming.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: upcomingRecord.Coordinate, TaskID: "t-1",
	}); err != nil {
		t.Fatalf("an upcoming cycle refused work: %v", err)
	}
}

// A task naming a team may join only that team's cycles. Letting it cross would
// put one team's work into another team's velocity.
func TestCycleMembershipEnforcesScope(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	preparer, tasks, record := f.membershipFixture(t, f.team, protocol.CyclePhaseCurrent)

	// A teamless task cannot join a team cycle.
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1"}
	if _, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	}); err == nil {
		t.Fatal("a teamless task joined a team cycle")
	} else if reason := conflictReason(t, err); reason != CycleConflictMembershipScopeMismatch {
		t.Fatalf("scope reason = %q", reason)
	}

	// The team's own task can.
	tasks.states["t-2"] = protocol.TaskStateV3{ID: "t-2", TeamID: f.team}
	if _, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-2",
	}); err != nil {
		t.Fatalf("a team task was refused its own team's cycle: %v", err)
	}
}

// The compiled operation carries the cycle in its target, which is what makes a
// membership change discoverable by the cycle it names. Without it the protocol
// refuses the operation outright.
func TestCycleMembershipOperationCarriesItsTarget(t *testing.T) {
	f := newCycleMutationFixture(t)
	coordinate, err := protocol.CycleCoordinate(f.lead, f.repository, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	base := func(name protocol.OperationName) protocol.Operation {
		domain, _ := name.Domain()
		return protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: domain, Op: name,
			Repository: f.repository, TaskID: "t-1",
			Policy: f.policy, PolicyEventID: f.policyEvent,
		}
	}
	plan, err := compileRichOperationPlan(
		TaskMutationIntent{CommandID: "command-1", Repository: f.repository},
		&TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{
			Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarSet, Value: value,
		}}}, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.scalars) != 1 {
		t.Fatalf("plan=%#v", plan)
	}
	operation := plan.scalars[0]
	if len(operation.Targets) != 1 || operation.Targets[0] != coordinate {
		t.Fatalf("targets=%v", operation.Targets)
	}
	if err := protocol.ValidateCycleMembershipOperation(&operation); err != nil {
		t.Fatalf("the compiled operation is not a valid membership operation: %v", err)
	}

	// A departure names the cycle being left, which the compiler supplies from
	// the task's own current membership.
	clearPlan, err := compileRichOperationPlan(
		TaskMutationIntent{
			CommandID: "command-1", Repository: f.repository,
			Current: protocol.TaskStateV3{ID: "t-1", CycleID: coordinate},
		},
		&TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{
			Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarClear,
		}}}, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(clearPlan.scalars) != 1 {
		t.Fatalf("clear plan=%#v", clearPlan)
	}
	clear := clearPlan.scalars[0]
	if len(clear.Targets) != 1 || clear.Targets[0] != coordinate {
		t.Fatalf("clear targets=%v", clear.Targets)
	}
	if err := protocol.ValidateCycleMembershipOperation(&clear); err != nil {
		t.Fatalf("the compiled departure is not valid: %v", err)
	}
}

// cycleRevisionFromRecordForTest keeps the membership fixture honest about the
// shape the preparer actually reads.
var _ = cycle.Revision{}

// A retried no-op stays idempotent as the cycle ages. Re-adding a task the
// cycle already holds is the same statement whether the cycle is current, past,
// or closed, and refusing it would make a retry look like a failure.
func TestCycleMembershipNoOpsAreIdempotentAfterTheCycleAges(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	preparer, tasks, record := f.membershipFixture(t, "", protocol.CyclePhasePast)
	tasks.states["t-1"] = protocol.TaskStateV3{ID: "t-1", CycleID: record.Coordinate}

	plan, err := preparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: record.Coordinate, TaskID: "t-1",
	})
	if err != nil {
		t.Fatalf("a repeated assignment to a past cycle was refused: %v", err)
	}
	if !plan.Unchanged {
		t.Fatal("a repeated assignment was not idempotent")
	}

	// The same holds for a departure from a closed cycle: it changes nothing.
	closedRecord := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	closedPayload := closedRecord.Cycle
	closedPayload.Action = protocol.CycleActionClose
	closedPayload.PreviousEventID = strings.Repeat("d", 64)
	frontier := []string{strings.Repeat("a", 64)}
	closedPayload.CloseSnapshot = &protocol.CycleCloseSnapshotV1{
		ClosedAt: 1_767_225_600, EvidenceGeneration: "gen-1",
		InitialScope: emptyCycleAggregate(), FinalScope: emptyCycleAggregate(), CompletedScope: emptyCycleAggregate(),
		EvidenceFrontier: frontier, EvidenceFrontierDigest: protocol.FrontierDigest(frontier),
		FactsDigest: strings.Repeat("4", 64),
	}
	revision := cycleRevisionFromRecord(closedRecord, "gen-1")
	revision.Cycle = closedPayload
	closedTasks := &stubCycleTasks{
		states:     map[string]protocol.TaskStateV3{"t-2": {ID: "t-2"}},
		incomplete: map[string]bool{},
	}
	closedPreparer := &CycleMembershipPreparer{
		State: &stubCycleState{revision: revision, found: true}, Tasks: closedTasks,
		Now: func() time.Time { return time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC) },
	}
	removal, err := closedPreparer.PrepareRemoveTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: closedRecord.Coordinate, TaskID: "t-2",
	})
	if err != nil {
		t.Fatalf("a repeated departure from a closed cycle was refused: %v", err)
	}
	if !removal.Unchanged {
		t.Fatal("a repeated departure was not idempotent")
	}

	// A real write into a closed cycle is still refused.
	closedTasks.states["t-3"] = protocol.TaskStateV3{ID: "t-3"}
	if _, err := closedPreparer.PrepareAddTask(ctx, CycleMembershipRequest{
		Repository: f.repository, Cycle: closedRecord.Coordinate, TaskID: "t-3",
	}); err == nil {
		t.Fatal("a closed cycle accepted new work")
	}
}
