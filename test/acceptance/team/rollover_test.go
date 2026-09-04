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

	// The boundary this walk found, stated as an executable fact rather than as
	// a caveat: the close snapshot's facts digest is NOT stable across
	// generations, because it commits to the evidence generation the facts were
	// read from, and a generation identifier is workspace-local and per-rebuild.
	//
	// Everything a rollover is *about* is stable — the manifest digest, the
	// moved and skipped sets, the successor, the counts — which is why the
	// comparison above holds. But `VerifyClosePlan` requires a submitted facts
	// digest to equal the verifier's own, so a close signed by one workspace
	// cannot be verified by another that rebuilt independently. That is a
	// finding about the landed design, and it is recorded rather than hidden.
	if f.lastPlan.ManifestDigest != planBefore.ManifestDigest {
		t.Fatal("the rollover manifest digest moved with the generation; it must not")
	}
	if f.lastPlan.Closing.CloseSnapshot == nil || planBefore.Closing.CloseSnapshot == nil {
		t.Fatal("a rollover produced no close snapshot")
	}
	if f.lastPlan.Closing.CloseSnapshot.FactsDigest == planBefore.Closing.CloseSnapshot.FactsDigest {
		t.Fatal("the close facts digest was stable across a rebuild; the ledger entry for criterion (g) is now wrong and must be corrected")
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
	// The generation identifier is deliberately normalized out, and it is worth
	// saying exactly what that concedes rather than leaving it implicit.
	//
	// A generation's name is provenance: it says which re-derivation the
	// evidence was read from, and it is expected to differ after a rebuild.
	// What must not differ is the answer — the manifest digest, the moved and
	// skipped sets, the successor's schedule, and the counts — and that is what
	// remains compared here.
	//
	// The concession is real and named in the ledger: because the close
	// snapshot's own facts digest commits to the generation, a close derived
	// before a rebuild and re-derived after one produces a different facts
	// digest. Verification of a caller-signed close is therefore coupled to the
	// generation it was derived against. That is a property of the landed
	// design, not something this suite discovered a way around.
	rendered := generationPattern.ReplaceAllString(string(body), `"<generation>"`)
	return factsDigestPattern.ReplaceAllString(rendered, `"facts_digest":"<facts-digest>"`)
}

// generationPattern matches a generation identifier in rendered evidence.
var generationPattern = regexp.MustCompile(`"(live-v1|rebuild-[0-9a-f]+-[0-9]+)"`)

// factsDigestPattern matches the close snapshot's facts digest, which commits
// to the generation and therefore moves with it. See the ledger entry for
// criterion (g): this is a named boundary, not an accident of the test.
var factsDigestPattern = regexp.MustCompile(`"facts_digest":"[0-9a-f]{64}"`)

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
