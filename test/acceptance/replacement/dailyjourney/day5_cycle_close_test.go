package dailyjourney

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/analytics"
	"github.com/chebizarro/nostrig/internal/cycle"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Day 5 -- the cycle closes.
//
// The close is where the week stops being a sequence of events and becomes a
// measurement, so it is the day with the most ways to be quietly wrong. Three
// properties are asserted, and they fail apart:
//
//  1. the close snapshot's velocity facts are DERIVED from the tasks' own
//     projected membership, not supplied by whoever signed the close;
//  2. the analytics velocity trend COPIES the signed snapshot rather than
//     recomputing it, so a later edit to a task cannot retroactively change a
//     closed cycle's history;
//  3. rollover produces a successor whose chain the next reader can verify.
func (w *week) day5CycleCloses(t *testing.T) {
	w.phase("day 5: the cycle closes, and the numbers are the tasks' own")
	w.advanceTo(dayAt(5, 9*time.Hour))

	w.assertTheCycleOwnsTheWeeksWork(t)
	snapshot := w.closeTheCycle(t)
	w.assertTheVelocityTrendCopiesTheSignedClose(t, snapshot)
}

// assertTheCycleOwnsTheWeeksWork reads the membership back through the
// production member scan.
//
// Membership was set when each task was created, and it lives only in the
// task's own scalar cycle_id -- so this is a query over tasks rather than a read
// of a list the cycle keeps. There is nothing that could disagree.
func (w *week) assertTheCycleOwnsTheWeeksWork(t *testing.T) {
	t.Helper()
	members, generation, complete, err := cycle.IndexstoreTaskSnapshotSource{Store: w.store}.
		CycleMembers(w.ctx, w.repository, w.facts.cycleCoord)
	if err != nil {
		t.Fatalf("member scan: %v", err)
	}
	if !complete || generation == "" {
		t.Fatalf("the member scan did not settle: complete=%v generation=%q", complete, generation)
	}
	if len(members) != 3 {
		t.Fatalf("the cycle scanned %d members, want the week's three tasks", len(members))
	}
}

// closeTheCycle plans the rollover, then closes the cycle, then creates the
// successor -- in that order, because it is the order the data forces.
//
// A rollover is planned against an OPEN cycle: it is the thing that decides
// which unfinished work carries forward, and a closed cycle has already
// answered that. So the plan is derived first and asserted, the close is
// published second, and the successor it named is created third.
func (w *week) closeTheCycle(t *testing.T) protocol.CycleCloseSnapshotV1 {
	t.Helper()
	at := w.moment(5, 17*time.Hour)
	source := cycle.IndexstoreTaskSnapshotSource{Store: w.store}
	current, eventID := w.currentCycle(t)

	// 1. What carries forward, decided while the cycle is still open.
	plan, err := cycle.PlanRollover(w.ctx, source, current, eventID, cycle.RolloverRequest{
		SuccessorID: "w-11", SuccessorName: "Week 11", SuccessorAuthor: w.owner.pub,
		// The successor starts when the predecessor's cooldown ends: 16 March
		// plus two cooldown days. The chain rule computes that date rather than
		// accepting whichever one a caller picked.
		StartDate: "2026-03-18", EndDate: "2026-04-01",
		ClosedAt: at, At: at,
	})
	if err != nil {
		t.Fatalf("plan rollover: %v", err)
	}
	if plan.Successor.PredecessorCycle != w.facts.cycleCoord {
		t.Fatalf("the successor names predecessor %q", plan.Successor.PredecessorCycle)
	}
	if plan.Successor.Sequence != current.Sequence+1 {
		t.Fatalf("the successor is sequence %d after %d", plan.Successor.Sequence, current.Sequence)
	}
	// The unfinished task rolls forward; the two that shipped do not. Rollover
	// carries work, not history.
	if len(plan.MovedTaskIDs) != 1 || plan.MovedTaskIDs[0] != "task-helpdesk-sync" {
		t.Fatalf("rollover moved %v, want only the unfinished task", plan.MovedTaskIDs)
	}

	// 2. The close the rollover carries, re-derived rather than trusted.
	//
	//    VerifyCloseFacts is the exact function the coordinator's close preparer
	//    calls, and it is called here directly because a rollover-close belongs
	//    to the two-child rollover group rather than to a standalone close
	//    publication. The durable group -- journaled whole, resumed
	//    byte-identically across a restart -- is internal/taskfabric's to prove;
	//    what this walk needs is that the numbers cannot be asserted.
	if plan.Closing.CloseSnapshot == nil {
		t.Fatal("the rollover closed the cycle without a close snapshot")
	}
	snapshot := *plan.Closing.CloseSnapshot
	w.assertTheCloseFactsAreTheTasksOwn(t, snapshot)

	derived, err := cycle.ReadSnapshot(w.ctx, source, w.repository, w.facts.cycleCoord)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := cycle.CloseSnapshot(derived, at.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := cycle.VerifyCloseFacts(reference, snapshot); err != nil {
		t.Fatalf("the close this workspace derived disagrees with the one being published: %v", err)
	}
	// Inflating the delivered count by one is the smallest possible lie about a
	// week's work. The digest is recomputed over the submitted numbers rather
	// than compared, so copying an honest digest onto dishonest figures does not
	// help either.
	inflated := snapshot
	inflated.CompletedScope.Tasks++
	if err := cycle.VerifyCloseFacts(reference, inflated); err == nil {
		t.Fatal("a close claiming one more completion than the tasks show was accepted")
	}

	// 3. Publish the successor, then the closing revision that names it. The
	//    order is forced by the data: the closing revision pins the successor's
	//    event id.
	successorEvent, err := manifestnostr.BuildCycleEntityEvent(plan.Successor, at)
	if err != nil {
		t.Fatal(err)
	}
	w.sign(successorEvent, w.owner)
	closingPayload, err := cycle.FinalizeRolloverClosing(plan, successorEvent.ID.Hex())
	if err != nil {
		t.Fatalf("finalize closing revision: %v", err)
	}
	closingEvent, err := manifestnostr.BuildCycleEntityEvent(closingPayload, at)
	if err != nil {
		t.Fatal(err)
	}
	w.sign(closingEvent, w.owner)
	// The closing revision goes in first. Both are signed before either is
	// published -- the closing revision pins the successor's event id, so it
	// cannot be built until the successor exists -- but a reader sees the source
	// cycle reach its terminal revision before it sees the cycle that claims to
	// follow it.
	w.ingest(closingEvent)
	w.ingest(successorEvent)
	w.facts.cycleEventID = closingEvent.ID.Hex()

	// The chain resolves: next week exists, and it knows what it follows.
	resolver, err := cycle.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	next, err := resolver.ResolveCurrent(w.ctx, cycle.ResolutionRequest{
		Repository: w.repository, Coordinate: plan.Successor.CycleCoordinate, RequireComplete: true,
	})
	if err != nil || !next.Found {
		t.Fatalf("the successor cycle did not project: found=%v err=%v", next.Found, err)
	}
	if next.Cycle.PredecessorEventID != eventID {
		t.Fatalf("the successor pins predecessor revision %q, want the cycle it rolled from (%s)",
			next.Cycle.PredecessorEventID, eventID)
	}
	return snapshot
}

// assertTheCloseFactsAreTheTasksOwn states all three aggregates together.
//
// They measure the same membership three ways at the close cutoff: what the
// cycle HELD, what it DELIVERED, and what it did NOT finish. Any one of them
// alone would pass for a snapshot that had merely counted something.
func (w *week) assertTheCloseFactsAreTheTasksOwn(t *testing.T, snapshot protocol.CycleCloseSnapshotV1) {
	t.Helper()
	if snapshot.InitialScope.Tasks != 3 {
		t.Fatalf("the cycle held %d tasks, want the week's three: %+v",
			snapshot.InitialScope.Tasks, snapshot.InitialScope)
	}
	if snapshot.CompletedScope.Tasks != 2 {
		t.Fatalf("the close counted %d completed tasks, want the two that shipped: %+v",
			snapshot.CompletedScope.Tasks, snapshot.CompletedScope)
	}
	if snapshot.FinalScope.Tasks != 1 {
		t.Fatalf("the close counted %d unfinished tasks, want the one that carried over: %+v",
			snapshot.FinalScope.Tasks, snapshot.FinalScope)
	}
	// And it says WHY the other two left the outstanding scope, by name, rather
	// than letting them vanish from a total.
	completed := int32(0)
	for _, exclusion := range snapshot.Exclusions {
		if exclusion.Reason == protocol.CycleExclusionCompleted {
			completed = exclusion.Tasks
		}
	}
	if completed != 2 {
		t.Fatalf("the close named %d completed exclusions: %+v", completed, snapshot.Exclusions)
	}
	if snapshot.FactsDigest == "" || snapshot.EvidenceGeneration == "" {
		t.Fatalf("the close snapshot cites no evidence: %+v", snapshot)
	}
}

// assertTheVelocityTrendCopiesTheSignedClose is the analytics half, and the
// property is tamper-immunity rather than agreement.
//
// A velocity trend is built from SIGNED close snapshots. Once a cycle is closed
// its numbers are history: editing a task afterwards must not move them, or a
// team's record of what it delivered would be rewritable after the fact.
func (w *week) assertTheVelocityTrendCopiesTheSignedClose(t *testing.T, signed protocol.CycleCloseSnapshotV1) {
	t.Helper()
	before, err := analytics.DeriveVelocityTrend(w.ctx, w.store, analytics.VelocityRequest{
		Repository: w.repository, Cycle: w.facts.cycleCoord,
	})
	if err != nil {
		t.Fatalf("derive velocity trend: %v", err)
	}
	// The trend covers the chain, so it carries the closed cycle and the
	// successor that now follows it. Only the closed one has delivered anything.
	if len(before.Points) != 2 {
		t.Fatalf("the trend has %d points for a two-cycle chain", len(before.Points))
	}
	point := closedPoint(t, before)
	if point.CloseFactsDigest != signed.FactsDigest {
		t.Fatalf("the trend cited facts digest %s, want the signed close's %s",
			point.CloseFactsDigest, signed.FactsDigest)
	}
	// The digest is the whole comparison: it is computed over the close facts,
	// so equal digests mean the trend copied the signed snapshot rather than
	// recomputing something that happened to agree today.
	if point.CompletedScope.Tasks != signed.CompletedScope.Tasks ||
		point.FinalScope.Tasks != signed.FinalScope.Tasks {
		t.Fatalf("the trend point does not match the signed close:\n point=%+v\nsigned=%+v",
			point, signed)
	}

	// Now change a task inside the closed cycle. The live projection moves; the
	// closed cycle's history does not.
	at := w.moment(5, 18*time.Hour)
	const id = "task-helpdesk-sync"
	from := w.facts.tasks[id]
	desired := w.desiredFrom(t, w.taskState(t, id))
	desired.Title = desired.Title + " (revised after the cycle closed)"
	basis := from.replayBasis
	bundle, err := taskfabric.PlanTaskMutation(w.ctx, taskfabric.TaskMutationPlanRequest{
		Intent: taskfabric.TaskMutationIntent{
			CommandID:  commandID(w.owner.pub, id+"post-close", at),
			Repository: w.repository, Desired: desired,
			Policy: taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
			At:     at, ReplayBasis: &basis,
		},
		Config: materializerConfigFor(), Signer: w.owner.signer, Authorization: allowMutation(),
		CurrentCheckpointEvent:         from.checkpointEvent,
		CurrentCheckpointAuthorization: from.authorization,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.publishBundle(t, bundle)
	w.facts.tasks[id] = &taskState{
		id: id, checkpointEvent: bundle.CheckpointEvent,
		replayBasis: bundle.ResultReplayBasis, surface: w.owner.surface,
		authorization: allowMutation(),
	}

	after, err := analytics.DeriveVelocityTrend(w.ctx, w.store, analytics.VelocityRequest{
		Repository: w.repository, Cycle: w.facts.cycleCoord,
	})
	if err != nil {
		t.Fatal(err)
	}
	later := closedPoint(t, after)
	if later.CloseFactsDigest != point.CloseFactsDigest ||
		later.CompletedScope.Tasks != point.CompletedScope.Tasks ||
		later.FinalScope.Tasks != point.FinalScope.Tasks {
		t.Fatalf("editing a task after the close moved the closed cycle's velocity:\nbefore=%+v\n after=%+v",
			point, later)
	}
}

// --- day-5 helpers ---

func (w *week) currentCycle(t *testing.T) (protocol.CycleV1, string) {
	t.Helper()
	resolver, err := cycle.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(w.ctx, cycle.ResolutionRequest{
		Repository: w.repository, Coordinate: w.facts.cycleCoord, RequireComplete: true,
	})
	if err != nil || !decision.Found {
		t.Fatalf("cycle resolution: found=%v err=%v", decision.Found, err)
	}
	return decision.Cycle, decision.EventID
}

// closedPoint returns the one point in a trend that describes a closed cycle.
func closedPoint(t *testing.T, trend analytics.VelocityTrend) analytics.VelocityPointV1 {
	t.Helper()
	found := []analytics.VelocityPointV1{}
	for _, point := range trend.Points {
		if point.Closed {
			found = append(found, point)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the trend carries %d closed points, want the one cycle that closed", len(found))
	}
	return found[0]
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
