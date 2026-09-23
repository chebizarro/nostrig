package taskfabric

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type linkedTestLedger struct {
	*memoryLedger
	request LinkedTaskMutationRequest
	result  *LinkedTaskMutationResult
}

func (l *linkedTestLedger) ExecuteLinkedTaskMutation(_ context.Context, request LinkedTaskMutationRequest) (*LinkedTaskMutationResult, error) {
	l.request = request
	return &LinkedTaskMutationResult{BundleIDs: append([]string(nil), l.result.BundleIDs...), Bundles: cloneMutationBundles(l.result.Bundles)}, nil
}

func TestSupersedesEdgeIDIsSemanticAndCommandIndependent(t *testing.T) {
	first := supersedesEdgeID("task:new", "task:old")
	second := supersedesEdgeID("new", "old")
	if first == "" || first != second {
		t.Fatalf("semantic edge IDs differ: %q %q", first, second)
	}
	if first == supersedesEdgeID("new", "other") {
		t.Fatal("different semantic edge reused ID")
	}
}

func TestSupersedeGroupedExecutorCompletesBothChildrenBeforeACK(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	params, _ := json.Marshal(map[string]any{"task_id": "old", "base_event_id": testID(40).Hex(), "replacement_task_id": "new", "replacement_base_event_id": testID(41).Hex()})
	request := cascontextvm.Request{ID: json.RawMessage(`"group"`), Method: "task/supersede", Params: params}
	content, _ := json.Marshal(request)
	command := &gonostr.Event{ID: testID(42), PubKey: testPubKey(1), Kind: 25910, CreatedAt: gonostr.Timestamp(now.Unix()), Content: string(content)}
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "commands.json")
	journal := openTestJournal(t, journalPath, time.Hour)
	record, created, err := journal.Begin(command, command, false, now)
	if err != nil || !created {
		t.Fatalf("begin created=%v err=%v", created, err)
	}
	bundles := []*MutationBundle{
		{BundleID: "edge-first", Repository: "repo", TaskID: "new", ResultCheckpoint: protocol.TaskCheckpointV3{Task: protocol.TaskStateV3{ID: "new"}}, LegacyResult: json.RawMessage(`{"task_id":"new"}`)},
		{BundleID: "close-second", Repository: "repo", TaskID: "old", ResultCheckpoint: protocol.TaskCheckpointV3{Task: protocol.TaskStateV3{ID: "old"}}, LegacyResult: json.RawMessage(`{"task_id":"old","superseded_by":"new"}`)},
	}
	record, err = journal.SaveBundleGroup(record.EventID, bundles, now)
	if err != nil {
		t.Fatal(err)
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	executor := &MutationExecutor{Journal: journal, Publisher: newFakeOrderedPublisher(), State: state, Handler: testHandler(&memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}), Now: func() time.Time { return now }}
	executor.PhaseHook = func(phase CommandPhase) {
		if phase == CommandBundlePrepared {
			panic(crashSignal{boundary: "between_linked_children"})
		}
	}
	_, crashed := catchCrash(func() error { _, _, runErr := executor.Run(context.Background(), record); return runErr })
	if !crashed {
		t.Fatal("expected crash after durable activation of second child")
	}
	journal, err = OpenCommandJournal(journalPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.Pending()
	if err != nil || len(pending) != 1 || pending[0].ActiveBundleIndex != 1 || pending[0].Phase != CommandBundlePrepared {
		t.Fatalf("restart boundary pending=%#v err=%v", pending, err)
	}
	executor.Journal, executor.PhaseHook = journal, nil
	completed, response, err := executor.Run(context.Background(), pending[0])
	if err != nil {
		t.Fatal(err)
	}
	if response == nil || completed.ActiveBundleIndex != 1 || !completed.GroupComplete || completed.Phase != CommandAuxiliaryQuorum || len(completed.MutationReceipts) != 2 {
		t.Fatalf("completed=%#v response=%#v", completed, response)
	}
	var payload struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(response.Content), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload.Result["linked_tasks"]; !ok {
		t.Fatalf("ACK before linked proof: %#v", payload.Result)
	}
}

func TestTaskSupersedeRPCPreparesOrderedGroupAndLinkedACK(t *testing.T) {
	repository := "30617:owner:repo"
	oldBase, replacementBase := testID(31).Hex(), testID(32).Hex()
	memory := &memoryLedger{
		tasks: map[string]*beadspb.Issue{
			"old": {Id: "old", Repository: repository, Status: beadspb.Status_STATUS_OPEN, Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}}},
			"new": {Id: "new", Repository: repository, Status: beadspb.Status_STATUS_OPEN, Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}}},
		},
		taskEventIDs: map[string]string{"old": oldBase, "new": replacementBase},
		queues:       map[string][]string{}, queueRecords: map[string]*QueueRecord{},
	}
	replacement := &MutationBundle{BundleID: "replacement-bundle", Repository: repository, TaskID: "new", ResultCheckpoint: protocol.TaskCheckpointV3{Task: protocol.TaskStateV3{ID: "new"}}, LegacyResult: json.RawMessage(`{"task_id":"new"}`)}
	old := &MutationBundle{BundleID: "old-bundle", Repository: repository, TaskID: "old", ResultCheckpoint: protocol.TaskCheckpointV3{Task: protocol.TaskStateV3{ID: "old"}}, LegacyResult: json.RawMessage(`{"task_id":"old","superseded_by":"new"}`)}
	ledger := &linkedTestLedger{memoryLedger: memory, result: &LinkedTaskMutationResult{BundleIDs: []string{replacement.BundleID, old.BundleID}, Bundles: []*MutationBundle{replacement, old}}}
	handler := testHandler(ledger)
	handler.DualWrite = &DualWriteConfig{Mode: ModeDualWrite, PolicyReferences: map[string]PolicyReference{repository: {Coordinate: "policy", EventID: testID(33).Hex()}}}
	params, _ := json.Marshal(map[string]any{"task_id": "old", "base_event_id": oldBase, "replacement_task_id": "new", "replacement_base_event_id": replacementBase, "reason": "redesign", "repo_addr": repository})
	request := cascontextvm.Request{ID: json.RawMessage(`"supersede"`), Method: "task/supersede", Params: params}
	content, _ := json.Marshal(request)
	event := &gonostr.Event{ID: testID(34), PubKey: testPubKey(1), Kind: 25910, CreatedAt: 100, Content: string(content)}
	prepared, err := handler.PrepareIntent(context.Background(), event, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.Bundles) != 2 || prepared.Bundles[0].TaskID != "new" || prepared.Bundles[1].TaskID != "old" || prepared.Bundle.TaskID != "old" {
		t.Fatalf("prepared group=%#v", prepared)
	}
	if ledger.request.OldBaseEventID != oldBase || ledger.request.ReplacementBaseEventID != replacementBase || ledger.request.Repository != repository {
		t.Fatalf("linked request=%#v", ledger.request)
	}
	receipts := []*MutationReceipt{
		{BundleID: replacement.BundleID, TaskID: "new", OperationEventIDs: []string{"edge-op"}, CheckpointEventID: "new-v3", CompatibilityRevision: "new-v2", Frontier: []string{"edge-op"}, ResultJSON: replacement.LegacyResult},
		{BundleID: old.BundleID, TaskID: "old", OperationEventIDs: []string{"close-op"}, CheckpointEventID: "old-v3", CompatibilityRevision: "old-v2", Frontier: []string{"close-op"}, ResultJSON: old.LegacyResult},
	}
	response, err := handler.ResponseForGroup(prepared, receipts, time.Unix(101, 0))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(response.Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Result["task_id"] != "old" || payload.Result["superseded_by"] != "new" {
		t.Fatalf("primary result=%#v", payload.Result)
	}
	linked, ok := payload.Result["linked_tasks"].(map[string]any)
	if !ok || len(linked) != 2 || linked["old"] == nil || linked["new"] == nil {
		t.Fatalf("linked proofs=%#v", payload.Result["linked_tasks"])
	}
}
