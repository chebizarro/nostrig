package importbatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/importinterchange"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestDeriveManifestPinsBatchPurelyFromHistory(t *testing.T) {
	s := buildScenario(t, false)
	ctx := context.Background()
	manifest, err := DeriveManifest(ctx, s.store, s.repository, scenarioBatchID)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Schema != ManifestSchema || manifest.BatchID != scenarioBatchID ||
		manifest.RevertBatchID != taskfabric.RevertBatchID(s.repository, scenarioBatchID) {
		t.Fatalf("manifest identity=%#v", manifest)
	}
	if !manifest.Evidence.Authoritative {
		t.Fatalf("evidence=%#v", manifest.Evidence)
	}
	if len(manifest.Actors) != 1 || manifest.Actors[0] != s.signerPub {
		t.Fatalf("actors=%v want the granted principal %s", manifest.Actors, s.signerPub)
	}
	if len(manifest.Sources) != 1 || manifest.Sources[0] != scenarioSource {
		t.Fatalf("sources=%v", manifest.Sources)
	}
	pinned := map[string]bool{}
	for _, item := range manifest.Items {
		pinned[item.EventID] = true
		if item.Reverted || len(item.ReversalEventIDs) != 0 {
			t.Fatalf("nothing is reverted yet: %#v", item)
		}
	}
	total := 0
	for taskID, ids := range s.batchEventIDs {
		total += len(ids)
		for _, id := range ids {
			if !pinned[id] {
				t.Fatalf("batch event %s of %s is not pinned in the derived manifest", id, taskID)
			}
		}
	}
	if total == 0 || len(manifest.Items) != total || manifest.Counts.Task != total || manifest.Counts.Reverted != 0 {
		t.Fatalf("items=%d total=%d counts=%#v", len(manifest.Items), total, manifest.Counts)
	}

	if _, err := DeriveManifest(ctx, s.store, s.repository, "imp-"+strings.Repeat("9", 64)); err == nil {
		t.Fatal("an unknown batch must be unavailable, not empty")
	}

	// A reversal contribution in history pins the reversal event on the item.
	reverted := manifest.Items[0].EventID
	revertEvent := strings.Repeat("f", 64)
	raw := []byte(`{"id":"` + revertEvent + `"}`)
	err = s.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.PutValidEvent(ctx, indexstore.ValidEventRecord{EventID: revertEvent, Kind: protocol.KindOperation,
			PubKey: s.signerPub, CreatedAt: 1_700_000_100, Repository: s.repository, TaskID: manifest.Items[0].ResourceID,
			OperationDomain: protocol.DomainTask, OperationSelector: protocol.OpDeleteSoft,
			Import: &protocol.ImportMetadata{BatchID: manifest.RevertBatchID, Source: materializer.RevertImportSource, SourceID: scenarioBatchID + "/" + reverted},
			Raw:    raw, RawDigest: indexstore.DigestBytes(raw), Encoding: indexstore.RawEncodingCanonicalNostrJSON,
			InputSequence: 999, FirstSeenAt: time.Unix(1_700_000_100, 0).UTC()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err = DeriveManifest(ctx, s.store, s.repository, scenarioBatchID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range manifest.Items {
		if item.EventID == reverted {
			found = item.Reverted && len(item.ReversalEventIDs) == 1 && item.ReversalEventIDs[0] == revertEvent
		}
	}
	if !found || manifest.Counts.Reverted != 1 {
		t.Fatalf("reversal pin missing: %#v", manifest.Items)
	}
}

// signingRevertExecutor plays the coordinator role for the test: every apply
// derives and signs the inverse bundle through the existing compensation path
// and folds it, so the resulting checkpoints prove what the projections say
// after the reversal.
type signingRevertExecutor struct {
	s        *scenario
	prepares []string
	applies  []string
	results  map[string]*taskfabric.MutationBundle
}

func (e *signingRevertExecutor) compensate(ctx context.Context, value beads.PlannedTaskRevert) (*taskfabric.MutationBundle, error) {
	current := e.s.current[value.TaskID]
	if current == nil {
		return nil, fmt.Errorf("unknown task %s", value.TaskID)
	}
	bundle, _, err := taskfabric.PlanTaskCompensation(ctx, taskfabric.TaskCompensationPlanRequest{
		CommandID: value.CommandID, Repository: value.Repository, TaskID: value.TaskID,
		OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID, ExpectedPlanDigest: value.PlanDigest,
		At: value.At, Policy: e.s.policy, Config: e.s.config, Signer: e.s.signer, Authorization: scenarioAllow(),
		CurrentCheckpointEvent: current.CheckpointEvent, CurrentCheckpointAuthorization: scenarioAllow(),
		ReplayBasis: current.ResultReplayBasis})
	return bundle, err
}

func bundleEventIDs(bundle *taskfabric.MutationBundle) []string {
	ids := make([]string, 0, len(bundle.Operations))
	for _, prepared := range bundle.Operations {
		ids = append(ids, prepared.Event.ID.Hex())
	}
	return ids
}

func (e *signingRevertExecutor) PrepareTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.PreparedImportOperation, error) {
	bundle, err := e.compensate(ctx, value)
	if err != nil {
		return beads.PreparedImportOperation{}, err
	}
	e.prepares = append(e.prepares, value.TaskID)
	return beads.PreparedImportOperation{EventIDs: bundleEventIDs(bundle), Already: bundle.Unchanged}, nil
}

func (e *signingRevertExecutor) ApplyTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.AppliedImportOperation, error) {
	bundle, err := e.compensate(ctx, value)
	if err != nil {
		return beads.AppliedImportOperation{}, err
	}
	e.applies = append(e.applies, value.TaskID)
	if e.results == nil {
		e.results = map[string]*taskfabric.MutationBundle{}
	}
	e.results[value.TaskID] = bundle
	return beads.AppliedImportOperation{EventIDs: bundleEventIDs(bundle), Already: bundle.Unchanged}, nil
}

func (e *signingRevertExecutor) PrepareMemoryRevert(context.Context, beads.PlannedMemoryRevert) (beads.PreparedImportOperation, error) {
	return beads.PreparedImportOperation{}, fmt.Errorf("no memories in this batch")
}

func (e *signingRevertExecutor) ApplyMemoryRevert(context.Context, beads.PlannedMemoryRevert) (beads.AppliedImportOperation, error) {
	return beads.AppliedImportOperation{}, fmt.Errorf("no memories in this batch")
}

func TestLinearFixtureJourneyUsesSignedReversalAndNamesInterference(t *testing.T) {
	raw, err := os.ReadFile("../importinterchange/testdata/vendors/linear.json")
	if err != nil {
		t.Fatal(err)
	}
	mapping := importinterchange.Mapping{Schema: importinterchange.MappingSchema,
		States:            map[string]string{"Todo": "open", "Done": "closed"},
		Priorities:        map[string]int32{"Urgent": 0, "High": 1},
		AttachmentOrigins: []string{"https://files.linear.example"}}
	vendor, err := importinterchange.DecodeVendor("linear-json", bytes.NewReader(raw), "linear.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := importinterchange.Prepare(context.Background(), vendor.Document, mapping, "linear.json", beads.DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Scanned.Close()
	if len(prepared.Exact.Aliases) != 2 || prepared.Exact.Aliases[0].OriginalID != "LIN-123" || prepared.Exact.Aliases[1].OriginalID != "LIN-124" {
		t.Fatalf("linear aliases=%#v", prepared.Exact.Aliases)
	}
	if len(vendor.Document.Tasks) != 2 || vendor.Document.Tasks[1].Parent != "LIN-123" || len(vendor.Document.Tasks[0].Comments) != 1 {
		t.Fatalf("linear structure=%#v", vendor.Document.Tasks)
	}

	// The representative journey continues through the real signed-operation
	// materializer fixture using the same Linear source identifiers.
	clean := buildScenario(t, false)
	plan, err := PlanReversal(context.Background(), clean.store, ReversalRequest{Repository: clean.repository, BatchID: scenarioBatchID, Policy: clean.policy.Coordinate, PolicyEventID: clean.policy.EventID})
	if err != nil {
		t.Fatal(err)
	}
	executor := &signingRevertExecutor{s: clean}
	if _, err := ExecuteReversal(context.Background(), plan, executor, false); err != nil {
		t.Fatal(err)
	}
	if executor.results["task-parent"].ResultCheckpoint.Task.DeletedAt == nil || executor.results["task-child"].ResultCheckpoint.Task.DeletedAt == nil {
		t.Fatal("Linear-created tasks were not reversed by signed inverse operations")
	}
	before, err := json.Marshal(clean.preImport["task-pre"])
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(executor.results["task-pre"].ResultCheckpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("pre-existing projection differs after reversal\nbefore=%s\nafter=%s", before, after)
	}

	interfered := buildScenario(t, true)
	blocked, err := PlanReversal(context.Background(), interfered.store, ReversalRequest{Repository: interfered.repository, BatchID: scenarioBatchID, Policy: interfered.policy.Coordinate, PolicyEventID: interfered.policy.EventID})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocked.Refusals) == 0 || len(blocked.Refusals[0].InterferingEventIDs) == 0 {
		t.Fatalf("interference was not named: %#v", blocked.Refusals)
	}
}

func TestReversalTombstonesInReverseDependencyOrder(t *testing.T) {
	s := buildScenario(t, false)
	ctx := context.Background()

	// The import preserved the original identifier as an imported alias,
	// not as a certified display alias.
	parentTask := s.current["task-parent"].ResultCheckpoint.Task
	if !strings.Contains(parentTask.Metadata["manifest.aliases"], "LIN-123") {
		t.Fatalf("imported alias missing: %#v", parentTask.Metadata)
	}
	if parentTask.Metadata[protocol.DisplayAliasMetadataKey] != "" {
		t.Fatalf("imported alias must never be certified: %#v", parentTask.Metadata)
	}

	plan, err := PlanReversal(ctx, s.store, ReversalRequest{Repository: s.repository, BatchID: scenarioBatchID,
		Policy: s.policy.Coordinate, PolicyEventID: s.policy.EventID})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Plan.Executable || plan.OrderCyclic || len(plan.Refusals) != 0 {
		t.Fatalf("plan=%#v refusals=%#v", plan.Plan.Evidence, plan.Refusals)
	}
	// Links and children run before the targets they reference: the two
	// bundles holding references to the created parent precede its tombstone,
	// and the mutation-only link removal runs before any tombstone.
	want := []string{"task/task-pre", "task/task-child", "task/task-parent"}
	if strings.Join(plan.Order, ",") != strings.Join(want, ",") {
		t.Fatalf("order=%v want=%v", plan.Order, want)
	}

	// Dry run prepares the exact plan and applies nothing.
	dry := &signingRevertExecutor{s: s}
	dryReport, err := ExecuteReversal(ctx, plan, dry, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.applies) != 0 || len(dry.prepares) != 3 || dryReport.Report.DryRun != true {
		t.Fatalf("dry run applied=%v prepared=%v", dry.applies, dry.prepares)
	}

	executor := &signingRevertExecutor{s: s}
	report, err := ExecuteReversal(ctx, plan, executor, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Schema != ReversalReportSchema || report.Report.Counts.Applied == 0 || report.Report.Counts.Rejected != 0 {
		t.Fatalf("report=%#v", report.Report.Counts)
	}
	if strings.Join(executor.applies, ",") != "task-pre,task-child,task-parent" {
		t.Fatalf("apply order=%v", executor.applies)
	}

	// Every inverse is an ordinary signed operation pinning the original batch.
	for taskID, bundle := range executor.results {
		for _, prepared := range bundle.Operations {
			event := prepared.Event
			operation, err := protocol.ValidateOperationEvent(&event)
			if err != nil {
				t.Fatal(err)
			}
			if operation.Import == nil || operation.Import.BatchID != plan.Plan.RevertBatchID ||
				operation.Import.Source != materializer.RevertImportSource ||
				!strings.HasPrefix(operation.Import.SourceID, scenarioBatchID+"/") {
				t.Fatalf("inverse of %s carries provenance %#v", taskID, operation.Import)
			}
		}
	}

	// Projections return to the pre-import state: created tasks tombstoned,
	// the pre-existing task keeps living with its imported link removed.
	if executor.results["task-parent"].ResultCheckpoint.Task.DeletedAt == nil {
		t.Fatalf("created parent not tombstoned: %#v", executor.results["task-parent"].ResultCheckpoint.Task)
	}
	if executor.results["task-child"].ResultCheckpoint.Task.DeletedAt == nil {
		t.Fatalf("created child not tombstoned: %#v", executor.results["task-child"].ResultCheckpoint.Task)
	}
	pre := executor.results["task-pre"].ResultCheckpoint.Task
	if pre.DeletedAt != nil || pre.Title != "Pre-existing" || len(pre.Dependencies) != 0 {
		t.Fatalf("pre-existing task did not return to pre-import state: %#v", pre)
	}
}

func TestThirdPartyEditIsRefusedItemWiseWithCitedEvents(t *testing.T) {
	s := buildScenario(t, true)
	ctx := context.Background()
	plan, err := PlanReversal(ctx, s.store, ReversalRequest{Repository: s.repository, BatchID: scenarioBatchID,
		Policy: s.policy.Coordinate, PolicyEventID: s.policy.EventID})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Refusals) == 0 {
		t.Fatalf("third-party edit produced no refusal: records=%#v", plan.Plan.Records)
	}
	interfering := append([]string(nil), s.thirdPartyEventIDs["task-child"]...)
	sort.Strings(interfering)
	if len(interfering) == 0 {
		t.Fatal("scenario recorded no third-party events")
	}
	sawTombstoneRefusal := false
	for _, refusal := range plan.Refusals {
		if refusal.ResourceID != "task-child" {
			t.Fatalf("refusal names the wrong resource: %#v", refusal)
		}
		if refusal.Reason == materializer.ReasonTaskCreateHasPostBatchEdits {
			sawTombstoneRefusal = true
			if strings.Join(refusal.InterferingEventIDs, ",") != strings.Join(interfering, ",") {
				t.Fatalf("citations=%v want=%v", refusal.InterferingEventIDs, interfering)
			}
		}
		if len(refusal.InterferingEventIDs) == 0 {
			t.Fatalf("refusal without named interference: %#v", refusal)
		}
	}
	if !sawTombstoneRefusal {
		t.Fatalf("tombstone refusal missing: %#v", plan.Refusals)
	}

	// The rest of the batch still reverses: both other bundles are planned and
	// still ordered before the parent tombstone.
	if len(plan.Plan.Tasks) == 0 || plan.Order[len(plan.Order)-1] != "task/task-parent" {
		t.Fatalf("order=%v", plan.Order)
	}
	executor := &signingRevertExecutor{s: s}
	if _, err := ExecuteReversal(ctx, plan, executor, false); err != nil {
		t.Fatal(err)
	}
	if executor.results["task-parent"].ResultCheckpoint.Task.DeletedAt == nil {
		t.Fatalf("parent not tombstoned: %#v", executor.results["task-parent"].ResultCheckpoint.Task)
	}
	pre := executor.results["task-pre"].ResultCheckpoint.Task
	if pre.DeletedAt != nil || len(pre.Dependencies) != 0 {
		t.Fatalf("pre-existing task not reversed: %#v", pre)
	}
	if child, ok := executor.results["task-child"]; ok {
		state := child.ResultCheckpoint.Task
		if state.DeletedAt != nil {
			t.Fatalf("interfered child must never be silently tombstoned: %#v", state)
		}
		if state.Description != "third-party work worth keeping" {
			t.Fatalf("third-party work lost: %#v", state)
		}
	}
}

// TestShortcutFixtureJourneyUsesTheSameSignedReversal is the Shortcut half of
// the vendor journey the Linear fixture already walks.
//
// Reversibility is not a property the Shortcut mapper implements. It is a
// property it INHERITS, by producing a canonical document and nothing else: the
// mapper never touches the batch core, so the same signed inverse operations
// that undo a Linear import undo a Shortcut one. This test is what makes that
// inheritance a checked claim rather than an architectural assertion -- if the
// mapper ever grew a side path around the shared interchange, the aliases it
// pins here would stop being the ones reversal cites.
func TestShortcutFixtureJourneyUsesTheSameSignedReversal(t *testing.T) {
	raw, err := os.ReadFile("../importinterchange/testdata/vendors/shortcut.json")
	if err != nil {
		t.Fatal(err)
	}
	mapping := importinterchange.Mapping{Schema: importinterchange.MappingSchema,
		States:            map[string]string{"Todo": "open", "In Progress": "in_progress", "Done": "closed"},
		Priorities:        map[string]int32{"Urgent": 0, "High": 1},
		AttachmentOrigins: []string{"https://files.shortcut.example"}}
	vendor, err := importinterchange.DecodeVendor("shortcut-json", bytes.NewReader(raw), "shortcut.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := importinterchange.Prepare(context.Background(), vendor.Document, mapping, "shortcut.json", beads.DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Scanned.Close()
	// The aliases reversal would cite are Shortcut's own sc-N story references.
	if len(prepared.Exact.Aliases) != 3 ||
		prepared.Exact.Aliases[0].OriginalID != "sc-123" ||
		prepared.Exact.Aliases[1].OriginalID != "sc-124" ||
		prepared.Exact.Aliases[2].OriginalID != "sc-125" {
		t.Fatalf("shortcut aliases=%#v", prepared.Exact.Aliases)
	}
	if len(vendor.Document.Tasks) != 3 || vendor.Document.Tasks[1].Parent != "sc-123" || len(vendor.Document.Tasks[0].Comments) != 1 {
		t.Fatalf("shortcut structure=%#v", vendor.Document.Tasks)
	}

	// The journey continues through the same signed-operation materializer
	// fixture and the same reversal core the other vendors use.
	clean := buildScenario(t, false)
	plan, err := PlanReversal(context.Background(), clean.store, ReversalRequest{Repository: clean.repository, BatchID: scenarioBatchID, Policy: clean.policy.Coordinate, PolicyEventID: clean.policy.EventID})
	if err != nil {
		t.Fatal(err)
	}
	executor := &signingRevertExecutor{s: clean}
	if _, err := ExecuteReversal(context.Background(), plan, executor, false); err != nil {
		t.Fatal(err)
	}
	if executor.results["task-parent"].ResultCheckpoint.Task.DeletedAt == nil || executor.results["task-child"].ResultCheckpoint.Task.DeletedAt == nil {
		t.Fatal("imported tasks were not reversed by signed inverse operations")
	}
	before, err := json.Marshal(clean.preImport["task-pre"])
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(executor.results["task-pre"].ResultCheckpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("pre-existing projection differs after reversal\nbefore=%s\nafter=%s", before, after)
	}
}
