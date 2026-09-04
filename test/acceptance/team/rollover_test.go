package team

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexer"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Criterion (g): cycle rollover and project rollups are deterministic and
// reproducible from indexed state.
//
// Two words, two separate claims, and the suite proves them separately because
// they can fail apart:
//
//   - Deterministic: computing twice over the same indexed state gives the same
//     answer. A map iteration order or a wall clock leaking into the result
//     breaks this and nothing else.
//   - Reproducible from indexed state: an independent reader that has only the
//     signed events — in a different arrival order — reaches the same answer,
//     and so does the same index after it re-derives its own history. This is
//     what makes a rollover a caller can sign something the service can verify
//     rather than something it has to trust.
func TestRolloverAndRollupsAreDeterministicAndReproducible(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishWorkflow()
	f.publishProjects()
	f.publishCycles()

	// Work: some of it finished, some still open, spread across the parent
	// project, its subproject, and the cycle. A rollover that moved everything
	// or nothing would be deterministic for uninteresting reasons.
	f.workItem("task-open-1", f.projectCoordinate, f.cycleCoordinate, false, f.at.Add(time.Minute))
	f.workItem("task-open-2", f.childProjectCoordinate, f.cycleCoordinate, false, f.at.Add(2*time.Minute))
	f.workItem("task-done-1", f.projectCoordinate, f.cycleCoordinate, true, f.at.Add(3*time.Minute))
	f.workItem("task-loose", f.childProjectCoordinate, "", false, f.at.Add(4*time.Minute))

	first := f.rolloverAndRollups(f.store)
	planBefore := f.lastPlan

	// Determinism: the same state, computed again.
	if second := f.rolloverAndRollups(f.store); second != first {
		t.Fatalf("two computations over one index disagreed:\n first %s\nsecond %s", first, second)
	}

	// The rollover must actually have moved something, or the equality above
	// would be the equality of two empty answers.
	if f.lastPlan.ManifestDigest == "" || len(f.lastPlan.MovedTaskIDs) != 2 {
		t.Fatalf("rollover moved %v with digest %q; want the two unfinished tasks",
			f.lastPlan.MovedTaskIDs, f.lastPlan.ManifestDigest)
	}
	if len(f.lastPlan.SkippedTaskIDs) != 1 || f.lastPlan.SkippedTaskIDs[0] != "task-done-1" {
		t.Fatalf("rollover skipped %v, want the finished task", f.lastPlan.SkippedTaskIDs)
	}
	// The parent's policy rolls its subproject up recursively, so its four
	// tasks are its own two plus the subproject's two, counted once each.
	if f.lastRollup.Tasks.TotalCount != 4 || f.lastRollup.Tasks.CompletedNumerator != 1 {
		t.Fatalf("parent rollup = %+v, want four tasks with one finished", f.lastRollup.Tasks)
	}
	if f.lastRollup.Subprojects.TotalCount != 1 {
		t.Fatalf("parent subproject rollup = %+v, want the one child", f.lastRollup.Subprojects)
	}

	// Reproducible from indexed state, part one: the same index, re-derived
	// from its own retained events.
	f.rebuild()
	if rebuilt := f.rolloverAndRollups(f.store); rebuilt != first {
		t.Fatalf("a rebuild changed the answers:\nbefore %s\n after %s", first, rebuilt)
	}

	// What the walk originally found here was a boundary: the close snapshot's
	// facts digest moved with the generation, so a close derived in one
	// workspace could not be verified in another. That was not a boundary, it
	// was a defect — a coordinator rebuilds its own index, so its generation
	// name never equals a caller's, and every caller-signed close was therefore
	// refused by every real coordinator. The zx0 tests missed it because one
	// workspace played both roles.
	//
	// The assertion is now the opposite, and it is the strongest statement in
	// this file: two workspaces that rebuilt independently derive the SAME
	// facts digest, and a coordinator accepts a close prepared in the other.
	if f.lastPlan.ManifestDigest != planBefore.ManifestDigest {
		t.Fatal("the rollover manifest digest moved with the generation; it must not")
	}
	if f.lastPlan.Closing.CloseSnapshot == nil || planBefore.Closing.CloseSnapshot == nil {
		t.Fatal("a rollover produced no close snapshot")
	}
	if f.lastPlan.Closing.CloseSnapshot.EvidenceGeneration == planBefore.Closing.CloseSnapshot.EvidenceGeneration {
		t.Fatal("the rebuild reused the previous generation name; the comparison below would prove nothing")
	}
	if f.lastPlan.Closing.CloseSnapshot.FactsDigest != planBefore.Closing.CloseSnapshot.FactsDigest {
		t.Fatalf("the close facts digest moved with the generation:\nbefore %s\n after %s",
			planBefore.Closing.CloseSnapshot.FactsDigest, f.lastPlan.Closing.CloseSnapshot.FactsDigest)
	}

	// Part two: independent readers holding only the signed events, in orders
	// no relay promised.
	for index, order := range permutations(f.published) {
		store, replay := f.openIndex(filepath.Join(t.TempDir(), "replay.db"))
		f.ingestInto(replay, order)
		if _, err := replay.RebuildRepository(f.ctx, f.repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
			t.Fatalf("permutation %d rebuild: %v", index, err)
		}
		if got := f.rolloverAndRollups(store); got != first {
			t.Fatalf("permutation %d disagreed:\nwant %s\n got %s", index, first, got)
		}
	}
}

// rolloverAndRollups computes one rollover plan and both project rollups from
// one index, and renders them as a comparable string.
func (f *teamFixture) rolloverAndRollups(store indexstore.Store) string {
	f.t.Helper()

	current, err := cycle.NewResolver(store)
	if err != nil {
		f.t.Fatal(err)
	}
	decision, err := current.ResolveCurrent(f.ctx, cycle.ResolutionRequest{
		Repository: f.repository, Coordinate: f.cycleCoordinate,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if !decision.Found {
		f.t.Fatal("the cycle under rollover did not resolve")
	}
	plan, err := cycle.PlanRollover(f.ctx,
		cycle.IndexstoreTaskSnapshotSource{Store: store},
		decision.Cycle, decision.EventID,
		cycle.RolloverRequest{
			SuccessorID: "c-02", SuccessorName: "Cycle c-02", SuccessorAuthor: f.ownerPub,
			// After the cycle's signed end date: a rollover is a decision about
			// a cycle that has run, and the resolver refuses one that has not.
			ClosedAt: cycleRolloverInstant, At: cycleRolloverInstant,
		})
	if err != nil {
		f.t.Fatalf("plan rollover: %v", err)
	}
	f.lastPlan = plan

	input, err := project.IndexStoreSnapshotSource{Store: store}.Snapshot(f.ctx, f.repository)
	if err != nil {
		f.t.Fatal(err)
	}
	graph := project.BuildGraph(input)
	parent := project.ComputeRollup(graph, f.projectCoordinate)
	child := project.ComputeRollup(graph, f.childProjectCoordinate)
	f.lastRollup = parent

	// The digest, the moved and skipped sets, the successor's whole canonical
	// payload, and both rollups. Comparing the rendered whole rather than a
	// chosen field is what makes an unnoticed difference a failure.
	body, err := json.Marshal(struct {
		Digest    string               `json:"digest"`
		Moved     []string             `json:"moved"`
		Skipped   []string             `json:"skipped"`
		Successor any                  `json:"successor"`
		Closing   any                  `json:"closing"`
		Parent    project.RollupResult `json:"parent"`
		Child     project.RollupResult `json:"child"`
	}{
		Digest: plan.ManifestDigest, Moved: plan.MovedTaskIDs, Skipped: plan.SkippedTaskIDs,
		Successor: plan.Successor, Closing: plan.Closing, Parent: parent, Child: child,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	// The generation identifier is normalized out, and nothing else is.
	//
	// A generation's name is provenance: it says which local re-derivation the
	// evidence was read from, it is workspace-local by construction, and it is
	// expected to differ after every rebuild. Everything else — the manifest
	// digest, the moved and skipped sets, the successor's schedule, the counts,
	// and now the close snapshot's own facts digest — is content, and content
	// must not move. The facts digest was normalized here until the fix in
	// item 2; it no longer is, because a digest that moved would now be a
	// regression rather than a documented boundary.
	return generationPattern.ReplaceAllString(string(body), `"<generation>"`)
}

// generationPattern matches a generation identifier in rendered evidence.
var generationPattern = regexp.MustCompile(`"(live-v1|rebuild-[0-9a-f]+-[0-9]+)"`)

// projectMembership signs and indexes one project membership add. Membership is
// an OR-set element on the task rather than a list on the project, which is why
// it is a set/add naming the coordinate rather than a scalar field.
func (f *teamFixture) projectMembership(taskID, coordinate string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	value, err := json.Marshal(coordinate)
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetAdd,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Field: protocol.ProjectMembershipField, ElementID: coordinate, Value: value,
		Targets: []string{coordinate}, Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// cycleRolloverInstant is a moment after the walk's cycle has ended.
var cycleRolloverInstant = time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)

// workItem creates one task, places it in a project and optionally a cycle, and
// optionally finishes it.
func (f *teamFixture) workItem(taskID, projectCoordinate, cycleCoordinate string, finished bool, at time.Time) {
	f.t.Helper()
	last := f.taskFieldOperation(taskID, "title", "Work "+taskID, at)
	last = f.taskLifecycleOperation(taskID, at.Add(time.Second), last.ID.Hex())
	if projectCoordinate != "" {
		last = f.projectMembership(taskID, projectCoordinate, at.Add(2*time.Second), last.ID.Hex())
	}
	if cycleCoordinate != "" {
		last = f.taskFieldOperationTargeting(taskID, "cycle_id", cycleCoordinate, []string{cycleCoordinate}, at.Add(3*time.Second), last.ID.Hex())
	}
	if finished {
		f.taskCompletion(taskID, at.Add(4*time.Second), last.ID.Hex())
	}
}

// A coordinator accepts a close prepared in somebody else's workspace.
//
// This is the production shape of criterion (g), and it is the case the
// original zx0 suite could not see: there, one workspace derived the close and
// the same workspace verified it, so a verification rule that depended on the
// workspace's own identity looked correct. Here the caller and the coordinator
// are two separate SQLite indexes that ingested the same signed events and
// rebuilt independently — which is what a coordinator and a contributor always
// are — and the close travels between them through the real service seam
// (`taskfabric.CycleClosePreparer`), not through a helper.
//
// Before the item-2 fix this test could not pass at all: the coordinator's
// generation name never equals the caller's, so every caller-signed close was
// refused with a rollover-plan mismatch.
func TestACoordinatorAcceptsACloseDerivedInAnotherWorkspace(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishWorkflow()
	f.publishCycles()
	f.workItem("task-close-1", "", f.cycleCoordinate, false, f.at.Add(time.Minute))
	f.workItem("task-close-2", "", f.cycleCoordinate, true, f.at.Add(2*time.Minute))

	// The caller's workspace is the fixture's own index, rebuilt once so its
	// generation is a rebuild rather than the live projection.
	f.rebuild()
	callerGeneration := f.activeGeneration(f.store)

	// The coordinator's workspace: the same signed events, its own index, its
	// own independent rebuild.
	coordinatorStore, coordinatorIndex := f.openIndex(filepath.Join(t.TempDir(), "coordinator.db"))
	f.ingestInto(coordinatorIndex, f.published)
	if _, err := coordinatorIndex.RebuildRepository(f.ctx, f.repository, indexer.RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
	}); err != nil {
		t.Fatalf("coordinator rebuild: %v", err)
	}
	coordinatorGeneration := f.activeGeneration(coordinatorStore)

	// Without this the test could pass by accident on two identical names.
	if callerGeneration == coordinatorGeneration {
		t.Fatal("both workspaces named their generation identically; the test would prove nothing")
	}

	// The caller derives and signs a close from its own evidence.
	resolver, err := cycle.NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(f.ctx, cycle.ResolutionRequest{
		Repository: f.repository, Coordinate: f.cycleCoordinate,
	})
	if err != nil || !decision.Found {
		t.Fatalf("resolve cycle: found=%v err=%v", decision.Found, err)
	}
	plan, err := cycle.PlanClose(f.ctx, cycle.IndexstoreTaskSnapshotSource{Store: f.store},
		decision.Cycle, decision.EventID, cycleRolloverInstant, cycleRolloverInstant)
	if err != nil {
		t.Fatalf("caller close plan: %v", err)
	}
	if plan.Revision.CloseSnapshot.EvidenceGeneration != callerGeneration {
		t.Fatalf("the close names generation %q, want the caller's %q",
			plan.Revision.CloseSnapshot.EvidenceGeneration, callerGeneration)
	}
	event, err := nip34.BuildCycleEntityEvent(plan.Revision, cycleRolloverInstant)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(event, f.ownerKey)

	// The coordinator re-derives from its own index and accepts.
	preparer := &taskfabric.CycleClosePreparer{
		State:     taskfabric.IndexstoreCycleStateRepository{Store: coordinatorStore},
		Snapshots: cycle.IndexstoreTaskSnapshotSource{Store: coordinatorStore},
	}
	bundle, err := preparer.PrepareClose(f.ctx, taskfabric.CycleClosePublishRequest{
		Repository: f.repository, ExpectedEventID: decision.EventID, SignedEntity: *event,
		CommandID: "close-" + event.ID.Hex()[:8], CommandSigner: f.ownerPub,
		At: cycleRolloverInstant,
	})
	if err != nil {
		t.Fatalf("a coordinator refused a close derived in the caller's workspace: %v", err)
	}
	// And it publishes the caller's exact bytes rather than a rewrite.
	if bundle.EntityEvent.ID != event.ID || bundle.EntityEvent.Sig != event.Sig {
		t.Fatal("the coordinator did not carry the caller's signed close")
	}

	// The velocity facts really did cross the boundary: one finished task, one
	// unfinished, agreed by both workspaces.
	facts := plan.Revision.CloseSnapshot
	if facts.CompletedScope.Tasks != 1 || facts.InitialScope.Tasks != 2 {
		t.Fatalf("close facts = initial %d completed %d, want 2 and 1",
			facts.InitialScope.Tasks, facts.CompletedScope.Tasks)
	}

	// A tampered figure is still refused, so acceptance above is verification
	// rather than the coordinator having stopped checking.
	forged := plan.Revision
	snapshot := *forged.CloseSnapshot
	snapshot.CompletedScope.Points = 999
	forged.CloseSnapshot = &snapshot
	forgedEvent, err := nip34.BuildCycleEntityEvent(forged, cycleRolloverInstant)
	if err == nil {
		f.sign(forgedEvent, f.ownerKey)
		if _, err := preparer.PrepareClose(f.ctx, taskfabric.CycleClosePublishRequest{
			Repository: f.repository, ExpectedEventID: decision.EventID, SignedEntity: *forgedEvent,
			CommandID: "forged-" + forgedEvent.ID.Hex()[:8], CommandSigner: f.ownerPub,
			At: cycleRolloverInstant,
		}); err == nil {
			t.Fatal("a coordinator accepted inflated velocity figures")
		}
	}
}

// activeGeneration reads one index's current generation identifier.
func (f *teamFixture) activeGeneration(store indexstore.Store) string {
	f.t.Helper()
	var generation string
	if err := store.View(f.ctx, func(tx indexstore.ReadTx) error {
		id, ok, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil || !ok {
			f.t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		generation = id
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return generation
}
