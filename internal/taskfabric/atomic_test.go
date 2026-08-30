package taskfabric

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type atomicRPCResponse struct {
	Result map[string]any      `json:"result"`
	Error  *cascontextvm.Error `json:"error"`
}

func decodeAtomicResponse(t *testing.T, ev *gonostr.Event) atomicRPCResponse {
	t.Helper()
	var response atomicRPCResponse
	if ev == nil {
		t.Fatal("nil response event")
	}
	if err := json.Unmarshal([]byte(ev.Content), &response); err != nil {
		t.Fatalf("decode response %q: %v", ev.Content, err)
	}
	return response
}

func TestAtomicClaimCannotReachLegacyTaskMutationWithoutCoordinator(t *testing.T) {
	ledger := &memoryLedger{
		tasks:  map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "claim me", Status: beadspb.Status_STATUS_OPEN}},
		queues: map[string][]string{},
	}
	request, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]string{"task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
	request.ID, request.PubKey = testID(1), testPubKey(1)
	response, err := testHandler(ledger).HandleIntent(context.Background(), request, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	decoded := decodeAtomicResponse(t, response)
	if decoded.Error == nil || decoded.Error.Message != "claim coordinator is not configured" {
		t.Fatalf("claim did not fail closed: %s", response.Content)
	}
	if issue := ledger.tasks["task-1"]; issue.Assignee != "" || issue.Status != beadspb.Status_STATUS_OPEN {
		t.Fatalf("legacy task mutation path was reached: %#v", issue)
	}
}

func TestStaleTaskRevisionReturnsStructuredConflict(t *testing.T) {
	ledger := &memoryLedger{
		tasks:        map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "base", Status: beadspb.Status_STATUS_OPEN}},
		taskEventIDs: map[string]string{"task-1": "base-event"},
		queues:       map[string][]string{},
	}
	handler := testHandler(ledger)
	first, _ := nip34.BuildContextVMCommand("task/update", "server", map[string]string{
		"task_id": "task-1", "base_event_id": "base-event", "title": "first",
	}, time.Unix(1, 0))
	first.ID, first.PubKey = testID(1), testPubKey(1)
	firstResponse, err := handler.HandleIntent(context.Background(), first, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	firstBody := decodeAtomicResponse(t, firstResponse)
	if firstBody.Error != nil {
		t.Fatalf("first update failed: %s", firstResponse.Content)
	}
	winnerEventID, _ := firstBody.Result["event_id"].(string)

	stale, _ := nip34.BuildContextVMCommand("task/update", "server", map[string]string{
		"task_id": "task-1", "base_event_id": "base-event", "title": "stale",
	}, time.Unix(3, 0))
	stale.ID, stale.PubKey = testID(2), testPubKey(1)
	staleEvent, err := handler.HandleIntent(context.Background(), stale, time.Unix(4, 0))
	if err != nil {
		t.Fatal(err)
	}
	staleBody := decodeAtomicResponse(t, staleEvent)
	if staleBody.Error == nil || staleBody.Error.Code != conflictErrorCode {
		t.Fatalf("expected explicit conflict, got %s", staleEvent.Content)
	}
	var data ConflictError
	if err := json.Unmarshal(staleBody.Error.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Reason != "stale_revision" || data.ActualEventID != winnerEventID || data.ExpectedEventID != "base-event" {
		t.Fatalf("unexpected conflict data: %#v", data)
	}
	if got := ledger.tasks["task-1"].Title; got != "first" {
		t.Fatalf("stale update overwrote winner: %q", got)
	}
}

func TestQueueClaimCannotReachLegacyQueueMutationWithoutCoordinator(t *testing.T) {
	const repo = "30617:owner:repo"
	ledger := &memoryLedger{
		tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{repo + "|backlog": {"task-1"}},
		queueRecords: map[string]*QueueRecord{repo + "|backlog": {TaskIDs: []string{"task-1"}, EventID: "queue-base"}},
	}
	handler := testHandler(ledger)
	request, _ := nip34.BuildContextVMCommand("queue/dequeue", "server", map[string]string{"repo_addr": repo, "queue": "backlog", "base_event_id": "queue-base"}, time.Unix(1, 0))
	request.ID, request.PubKey = testID(2), testPubKey(1)
	response, err := handler.HandleIntent(context.Background(), request, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	decoded := decodeAtomicResponse(t, response)
	if decoded.Error == nil || decoded.Error.Message != "claim coordinator is not configured" {
		t.Fatalf("claim-next alias did not fail closed: %s", response.Content)
	}
	if leases := ledger.queueRecords[repo+"|backlog"].Leases; len(leases) != 0 {
		t.Fatalf("legacy queue reservation path was reached: %#v", leases)
	}
}

func TestConfirmedClaimConflictDataNamesWinner(t *testing.T) {
	winner := &ConflictError{
		Resource: "task", Reason: "active_claim", GrantEventID: testID(40).Hex(),
		Worker: "worker-1", LeaseID: testID(41).Hex(), ExpiresAt: time.Unix(100, 0).UTC().Format(time.RFC3339Nano),
	}
	var roundTrip ConflictError
	if err := json.Unmarshal(winner.responseData(), &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip.Resource != winner.Resource || roundTrip.Reason != winner.Reason || roundTrip.GrantEventID != winner.GrantEventID ||
		roundTrip.Worker != winner.Worker || roundTrip.LeaseID != winner.LeaseID || roundTrip.ExpiresAt != winner.ExpiresAt {
		t.Fatalf("structured claim conflict lost winner evidence: %#v", roundTrip)
	}
}

func TestEventAfterUsesEventIDForEqualTimestamp(t *testing.T) {
	at := gonostr.Timestamp(time.Unix(10, 0).Unix())
	first := &gonostr.Event{ID: testID(1), CreatedAt: at}
	second := &gonostr.Event{ID: testID(2), CreatedAt: at}
	if !eventAfter(second, first) || eventAfter(first, second) {
		t.Fatal("equal-timestamp events were not ordered by event ID")
	}
}
