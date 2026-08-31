package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestEpicCloseRechecksStaleDescendantBeforePreparingOrPublishing(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/index.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := epicCloseState("epic", "", "epic", protocol.StatusUnstarted, "open")
	child := epicCloseState("child", "epic", "task", protocol.StatusCompleted, "closed")
	seedEpicCloseStore(t, store, root, child)
	initial, err := indexer.ReadEpicCloseEligibility(ctx, store, indexer.EpicEligibilityQuery{Repository: "repo", RootTaskID: "epic"})
	if err != nil || !initial.Eligible {
		t.Fatalf("initial eligibility=%#v err=%v", initial, err)
	}
	child.Status, child.StatusCategory = "in_progress", protocol.StatusStarted
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(ctx, epicCloseRecord(t, "generation", child, 2), 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	guard := IndexStoreEpicCloseService{Store: store}
	_, err = guard.RecheckEpicClose(ctx, EpicCloseRequest{Repository: "repo", EpicTaskID: "epic",
		ExpectedGeneration: initial.GenerationID, ExpectedHierarchyDigest: initial.Proof.HierarchyDigest,
		ExpectedProjectionRevision: initial.Root.ProjectionRevision})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "hierarchy_stale" {
		t.Fatalf("stale recheck error=%v", err)
	}

	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"epic": {
		Id: "epic", Title: "epic", IssueType: "epic", Status: beadspb.Status_STATUS_OPEN,
		Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": "repo"}},
	}}, taskEventIDs: map[string]string{"epic": initial.Root.CompatibilityRevision}, queues: map[string][]string{}}
	handler := testHandler(ledger)
	handler.EpicClose = guard
	command, err := nip34.BuildContextVMCommand("epic/close-eligible", "server", map[string]any{
		"repo_addr": "repo", "epic_task_id": "epic", "expected_generation": initial.GenerationID,
		"expected_hierarchy_digest": initial.Proof.HierarchyDigest, "expected_projection_revision": initial.Root.ProjectionRevision,
	}, time.Unix(10, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	command.ID, command.PubKey = testID(91), testPubKey(1)
	publisher := &countingOrderedPublisher{}
	executor := &MutationExecutor{Handler: handler, Publisher: publisher}
	_, err = executor.prepareAndPersist(ctx, &CommandRecord{EventID: command.ID.Hex(), Command: *command, Phase: CommandReceived})
	if !errors.As(err, &conflict) || publisher.calls != 0 || ledger.tasks["epic"].Status == beadspb.Status_STATUS_CLOSED {
		t.Fatalf("prepare error=%v publisher calls=%d task=%#v", err, publisher.calls, ledger.tasks["epic"])
	}
}

type staticEpicCloseGuard struct{ result indexer.EpicEligibilityResult }

func (g staticEpicCloseGuard) RecheckEpicClose(context.Context, EpicCloseRequest) (indexer.EpicEligibilityResult, error) {
	return g.result, nil
}

type epicClosePreparingLedger struct {
	*memoryLedger
	prepareCalls int
}

func (l *epicClosePreparingLedger) PrepareTaskMutation(_ context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	current := &TaskRecord{Issue: cloneIssue(l.tasks[request.TaskID]), EventID: l.taskEventIDs[request.TaskID]}
	decision, err := mutate(current)
	if err != nil {
		return nil, err
	}
	l.prepareCalls++
	compatibility := &gonostr.Event{ID: testID(93)}
	return &MutationBundle{BundleID: "epic-close", Repository: request.Repository, ResourceKind: ResourceKindTask,
		ResourceID: request.TaskID, TaskID: request.TaskID, ResultIssue: cloneIssue(decision.Issue), CompatibilityEvent: compatibility}, nil
}

func (l *epicClosePreparingLedger) PrepareQueueMutation(context.Context, QueueMutationRequest, QueueMutation) (*MutationBundle, error) {
	return nil, errors.New("unexpected queue mutation")
}

func TestEpicCloseIntentRoutesThroughProtectedTaskClose(t *testing.T) {
	base := testID(92).Hex()
	ledger := &epicClosePreparingLedger{memoryLedger: &memoryLedger{tasks: map[string]*beadspb.Issue{"epic": {
		Id: "epic", Title: "epic", IssueType: "epic", Status: beadspb.Status_STATUS_OPEN,
		Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": "repo"}},
	}}, taskEventIDs: map[string]string{"epic": base}, queues: map[string][]string{}}}
	eligibility := indexer.EpicEligibilityResult{Repository: "repo", GenerationID: "generation", Eligible: true,
		Root:  indexer.TaskHierarchyNode{Key: indexstore.TaskKey{Repository: "repo", TaskID: "epic"}, CompatibilityRevision: base, ProjectionRevision: "projection"},
		Proof: indexstore.HierarchyProof{HierarchyDigest: "hierarchy"}, Evidence: indexer.TaskReadEvidence{Authoritative: true}}
	handler := testHandler(ledger)
	handler.EpicClose = staticEpicCloseGuard{result: eligibility}
	command, err := nip34.BuildContextVMCommand("epic/close-eligible", "server", map[string]any{
		"repo_addr": "repo", "epic_task_id": "epic", "expected_generation": "generation",
		"expected_hierarchy_digest": "hierarchy", "expected_projection_revision": "projection",
	}, time.Unix(10, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	command.ID, command.PubKey = testID(94), testPubKey(1)
	prepared, err := handler.PrepareIntent(context.Background(), command, time.Unix(11, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if ledger.prepareCalls != 1 || prepared.Bundle == nil || prepared.Bundle.ResultIssue.GetStatus() != beadspb.Status_STATUS_CLOSED || prepared.Request.Method != "epic/close-eligible" {
		t.Fatalf("prepared=%#v calls=%d", prepared, ledger.prepareCalls)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(prepared.LegacyResult, &legacy); err != nil || len(legacy["eligibility"]) == 0 {
		t.Fatalf("legacy result=%s err=%v", prepared.LegacyResult, err)
	}

	blocked := testHandler(ledger)
	blocked.EpicClose = staticEpicCloseGuard{result: eligibility}
	blocked.ClosePolicy.RequireQuality = true
	if _, err := blocked.PrepareIntent(context.Background(), command, time.Unix(12, 0).UTC()); err == nil || !strings.Contains(err.Error(), "quality_required") {
		t.Fatalf("protected quality policy error=%v", err)
	}
}

func TestEpicCloseServiceAcceptsExactAuthoritativeProof(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/index.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seedEpicCloseStore(t, store,
		epicCloseState("epic", "", "epic", protocol.StatusUnstarted, "open"),
		epicCloseState("child", "epic", "task", protocol.StatusCompleted, "closed"))
	proof, err := indexer.ReadEpicCloseEligibility(ctx, store, indexer.EpicEligibilityQuery{Repository: "repo", RootTaskID: "epic"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := (IndexStoreEpicCloseService{Store: store}).RecheckEpicClose(ctx, EpicCloseRequest{
		Repository: "repo", EpicTaskID: "epic", ExpectedGeneration: proof.GenerationID,
		ExpectedHierarchyDigest: proof.Proof.HierarchyDigest, ExpectedProjectionRevision: proof.Root.ProjectionRevision,
	})
	if err != nil || !got.Eligible || got.Root.CompatibilityRevision == "" {
		t.Fatalf("recheck=%#v err=%v", got, err)
	}
}

func seedEpicCloseStore(t *testing.T, store indexstore.Store, states ...protocol.TaskStateV3) {
	t.Helper()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: "repo", GenerationID: "generation",
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for i, state := range states {
			if _, err := tx.ReplaceTaskProjection(ctx, epicCloseRecord(t, "generation", state, i+1), 0); err != nil {
				return err
			}
		}
		key := indexstore.CursorKey{Repository: "repo", Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: "generation", ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, "repo", "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
}

func epicCloseState(id, parent, issueType string, category protocol.StatusCategory, status string) protocol.TaskStateV3 {
	return protocol.TaskStateV3{ID: id, Title: id, Repository: "repo", ParentID: parent, Epic: parent,
		IssueType: issueType, StatusCategory: category, Status: status}
}

func epicCloseRecord(t *testing.T, generation string, state protocol.TaskStateV3, revision int) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
		ProtocolVersion: "3", MaterializerVersion: "test", CompatibilityRevision: testID(byte(revision)).Hex(), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID},
		ProjectionGeneration: generation, CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}
