package dailyjourney

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/importbatch"
	"github.com/chebizarro/nostrig/internal/importinterchange"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Extra -- the team brings its history with it, and can put it back.
//
// A replacement nobody can leave is not a replacement, so this phase runs the
// two directions that make the claim real: work imported from Linear arrives as
// ordinary signed operations that remember where they came from, and the whole
// batch can be undone through signed inverse operations that leave everything
// else exactly as it was.
//
// The last step exports the week at its final frontier, which is the artifact a
// team would walk away with.
func (w *week) extraImportAndExport(t *testing.T) {
	w.phase("extra: a Linear batch is imported, reversed, and the week is exported")
	w.advanceTo(dayAt(6, 9*time.Hour))

	before := w.liveTaskDigests(t)
	batchID := w.importTheLinearBatch(t)
	w.assertTheBatchRemembersWhereItCameFrom(t, batchID)
	w.reverseTheBatch(t, batchID)
	w.assertTheWeekIsUnchangedByTheRoundTrip(t, before)
	w.exportTheWeek(t)
}

// linearItem is one row of the fixture, in the shape a Linear export gives.
type linearItem struct {
	identifier  string
	title       string
	description string
}

func linearFixture() []linearItem {
	return []linearItem{
		{"LIN-118", "Retry webhook delivery on 5xx", "Imported from the old tracker."},
		{"LIN-204", "Document the relay failover runbook", "Imported from the old tracker."},
	}
}

// importTheLinearBatch creates each item through the ORDINARY signed task path
// carrying import provenance. There is no second creation path for imported
// work: an imported task is a task, and the only difference is that it says
// where it came from.
func (w *week) importTheLinearBatch(t *testing.T) string {
	t.Helper()
	batchID := "imp-" + strings.Repeat("d", 60)
	for index, item := range linearFixture() {
		at := w.moment(6, 9*time.Hour+time.Duration(index)*time.Minute)
		taskID := "task-imported-" + strings.ToLower(item.identifier)
		desired := &beadspb.Issue{
			Id: taskID, Repository: w.repository, Title: item.title,
			Description: item.description, Status: beadspb.Status_STATUS_OPEN,
			Priority: 2, IssueType: "task", CreatedBy: w.owner.pub,
		}
		bundle, err := taskfabric.PlanTaskMutation(w.ctx, taskfabric.TaskMutationPlanRequest{
			Intent: taskfabric.TaskMutationIntent{
				CommandID:  commandID(w.owner.pub, taskID, at),
				Repository: w.repository, Desired: desired,
				Policy: taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
				At:     at,
				// The original identifier travels as data on the operation, so
				// the batch can be reconstructed from history alone later.
				Import: &protocol.ImportMetadata{
					BatchID: batchID, Source: "linear", SourceID: item.identifier,
				},
			},
			Config: materializerConfigFor(), Signer: w.owner.signer, Authorization: allowMutation(),
		})
		if err != nil {
			t.Fatalf("import %s: %v", item.identifier, err)
		}
		w.publishBundle(t, bundle)
		w.facts.tasks[taskID] = &taskState{
			id: taskID, checkpointEvent: bundle.CheckpointEvent,
			replayBasis: bundle.ResultReplayBasis, surface: w.owner.surface,
			authorization: allowMutation(),
		}
	}
	return batchID
}

// assertTheBatchRemembersWhereItCameFrom reconstructs the batch from canonical
// history through the production deriver.
//
// Nothing about the batch is stored as a batch: it is re-derived from the import
// metadata each operation carries. That is what makes a reversal possible on a
// machine that never ran the import.
func (w *week) assertTheBatchRemembersWhereItCameFrom(t *testing.T, batchID string) {
	t.Helper()
	manifest, err := importbatch.DeriveManifest(w.ctx, w.store, w.repository, batchID)
	if err != nil {
		t.Fatalf("derive batch manifest: %v", err)
	}
	// A batch item is one OPERATION, not one task: creating a task is several
	// operations, and the manifest reconstructs each of them. What has to be
	// preserved is the original identifier on every one, and the set of
	// resources the batch touched.
	originals := map[string]bool{}
	resources := map[string]bool{}
	for _, item := range manifest.Items {
		originals[item.SourceID] = true
		resources[item.ResourceID] = true
	}
	for _, item := range linearFixture() {
		if !originals[item.identifier] {
			t.Fatalf("the batch lost the original identifier %s: %+v", item.identifier, manifest.Items)
		}
	}
	if len(resources) != len(linearFixture()) {
		t.Fatalf("the batch touched %d resources, want %d: %v", len(resources), len(linearFixture()), resources)
	}
	if manifest.RevertBatchID == "" {
		t.Fatal("the batch names no reversal batch, so nothing could address its undo")
	}
}

// reverseTheBatch plans the reversal through the production planner and then
// applies it as ordinary signed deletes, in the order the plan derived.
func (w *week) reverseTheBatch(t *testing.T, batchID string) {
	t.Helper()
	plan, err := importbatch.PlanReversal(w.ctx, w.store, importbatch.ReversalRequest{
		Repository: w.repository, BatchID: batchID,
		Policy: w.policy, PolicyEventID: w.policyEventID,
	})
	if err != nil {
		t.Fatalf("plan reversal: %v", err)
	}
	if len(plan.Refusals) != 0 {
		t.Fatalf("the reversal refused items nobody had touched: %+v", plan.Refusals)
	}
	// It is a complete plan and it is NOT executable, because this workspace has
	// never proven it saw everything. That is the right answer: undoing a batch
	// against a partial view could delete work the workspace has not observed
	// yet. Asserting it here rather than arranging it away is the point.
	if plan.Plan.Executable {
		t.Fatal("a reversal was executable against a workspace with no proven relay coverage")
	}
	if plan.Plan.Evidence.Authoritative {
		t.Fatalf("unproven coverage was reported as authoritative: %+v", plan.Plan.Evidence)
	}

	// Once the workspace has the coverage evidence a sync would have left, the
	// same plan becomes executable -- and nothing else about it changes.
	w.recordRelayCoverage(t)
	proven, err := importbatch.PlanReversal(w.ctx, w.store, importbatch.ReversalRequest{
		Repository: w.repository, BatchID: batchID,
		Policy: w.policy, PolicyEventID: w.policyEventID,
	})
	if err != nil {
		t.Fatalf("re-plan reversal: %v", err)
	}
	if !proven.Plan.Executable {
		t.Fatalf("the reversal is still not executable with proven coverage: %+v", proven.Plan.Evidence)
	}
	if proven.Plan.PlanDigest != plan.Plan.PlanDigest {
		t.Fatalf("proving coverage changed the plan itself: %s -> %s",
			plan.Plan.PlanDigest, proven.Plan.PlanDigest)
	}
	plan = proven
	if len(plan.Order) != len(linearFixture()) {
		t.Fatalf("the reversal ordered %d items, want %d", len(plan.Order), len(linearFixture()))
	}

	// The plan is a plan. It becomes state only as signed inverse operations,
	// applied in the order the plan derived -- reverse dependency order, so a
	// task is never removed before something that points at it.
	for index, ordered := range plan.Order {
		// The order is resource-kind qualified, because a batch can carry
		// memories as well as tasks.
		taskID := strings.TrimPrefix(ordered, "task/")
		at := w.moment(6, 10*time.Hour+time.Duration(index)*time.Minute)
		from := w.facts.tasks[taskID]
		if from == nil {
			t.Fatalf("the reversal named a task the walk never imported: %s", taskID)
		}
		basis := from.replayBasis
		bundle, err := taskfabric.PlanTaskMutation(w.ctx, taskfabric.TaskMutationPlanRequest{
			Intent: taskfabric.TaskMutationIntent{
				CommandID:  commandID(w.owner.pub, taskID+"revert", at),
				Repository: w.repository,
				Desired:    w.desiredFrom(t, w.taskState(t, taskID)),
				Policy:     taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
				At:         at, ReplayBasis: &basis,
				Delete: true, DeleteReason: "reverting import batch",
				Import: &protocol.ImportMetadata{
					BatchID: taskfabric.RevertBatchID(w.repository, batchID),
					Source:  "linear", SourceID: taskID,
				},
			},
			Config: materializerConfigFor(), Signer: w.owner.signer, Authorization: allowMutation(),
			CurrentCheckpointEvent:         from.checkpointEvent,
			CurrentCheckpointAuthorization: from.authorization,
		})
		if err != nil {
			t.Fatalf("revert %s: %v", taskID, err)
		}
		w.publishBundle(t, bundle)
		delete(w.facts.tasks, taskID)
	}
}

// assertTheWeekIsUnchangedByTheRoundTrip is the reversibility claim, and it is
// stated as precisely as it is true.
//
// The imported tasks are gone from live state. Every task that existed before
// the import is byte-identical to what it was: same checkpoint digest, same
// frontier. The tombstones themselves remain, because a signed operation cannot
// be unsigned -- reversal is compensation, not erasure, and this walk says so
// rather than comparing a whole-projection digest that would quietly disagree.
func (w *week) assertTheWeekIsUnchangedByTheRoundTrip(t *testing.T, before map[string]string) {
	t.Helper()
	after := w.liveTaskDigests(t)

	for _, item := range linearFixture() {
		id := "task-imported-" + strings.ToLower(item.identifier)
		if _, live := after[id]; live {
			t.Fatalf("imported task %s survived the reversal", id)
		}
	}
	if len(after) != len(before) {
		t.Fatalf("the week holds %d live tasks after the round trip, want the %d it started with:\n before=%v\n after=%v",
			len(after), len(before), keysOf(before), keysOf(after))
	}
	for id, digest := range before {
		got, ok := after[id]
		if !ok {
			t.Fatalf("task %s did not survive the import round trip", id)
		}
		if got != digest {
			t.Fatalf("task %s changed across an import that never touched it:\n before=%s\n after=%s",
				id, digest, got)
		}
	}
}

// exportTheWeek renders the week at its final frontier, twice, through both
// export surfaces.
func (w *week) exportTheWeek(t *testing.T) {
	t.Helper()
	source := beads.IndexExportSource{Store: w.store}
	options := beads.ExportOptions{Repository: w.repository, EvaluatedAt: w.now, Full: true}

	var first, second bytes.Buffer
	report, err := beads.Export(w.ctx, source, &first, options)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if report.IssueCount == 0 {
		t.Fatalf("the export carried no issues: %+v", report)
	}
	if _, err := beads.Export(w.ctx, source, &second, options); err != nil {
		t.Fatal(err)
	}
	if first.String() != second.String() {
		t.Fatal("two exports of one generation differed")
	}

	// The interchange projection carries the entity families it can and declares
	// the ones it cannot, rather than implying emptiness. That declaration is
	// the Phase 2 inheritance this week runs on top of, and it is asserted here
	// so the week cannot quietly start claiming completeness it does not have.
	document, err := importinterchange.DeriveProjectedExport(w.ctx, w.store,
		importinterchange.ExportOptions{Repository: w.repository})
	if err != nil {
		t.Fatal(err)
	}
	if document.ExportManifest == nil || document.ExportManifest.Completeness != "bounded_incomplete" {
		t.Fatalf("the projected export claims completeness it does not have: %#v", document.ExportManifest)
	}
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	// The week's own configuration is in it: the cycle, the project, the view.
	for name, coordinate := range map[string]string{
		"the project":    w.facts.projectCoord,
		"the cycle":      w.facts.cycleCoord,
		"the saved view": w.facts.savedViewCoord,
	} {
		if !strings.Contains(string(body), coordinate) {
			t.Fatalf("%s is absent from the projected export", name)
		}
	}
}

// --- extra helpers ---

// liveTaskDigests is the per-task byte identity of every task that is not
// deleted, which is what a round trip has to leave alone.
func (w *week) liveTaskDigests(t *testing.T) map[string]string {
	t.Helper()
	digests := map[string]string{}
	for _, record := range w.projection(t).Tasks {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
			t.Fatalf("decode checkpoint for %s: %v", record.Key.TaskID, err)
		}
		if checkpoint.Task.DeletedAt != nil {
			continue
		}
		digests[record.Key.TaskID] = record.SnapshotDigest + ":" + record.FrontierDigest
	}
	return digests
}

func keysOf(in map[string]string) []string {
	out := make([]string, 0, len(in))
	for key := range in {
		out = append(out, key)
	}
	return out
}
