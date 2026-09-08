package cliapp_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// queuedParams reads back the JSON-RPC params a queued entry actually signed.
func queuedParams(t *testing.T, inner json.RawMessage) map[string]any {
	t.Helper()
	var event gonostr.Event
	if err := json.Unmarshal(inner, &event); err != nil {
		t.Fatalf("decode queued event: %v", err)
	}
	var body struct {
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(event.Content), &body); err != nil {
		t.Fatalf("decode queued request: %v", err)
	}
	return body.Params
}

// designUpdateEvent is a V3-only write that cites both concurrency tokens, the
// shape `bd update --design` produces after nostrig-gsg6.
func designUpdateEvent(t *testing.T, taskID, base, frontier string, at time.Time) *gonostr.Event {
	t.Helper()
	return buildQueueEvent(t, "task/update", map[string]any{
		"task_id": taskID, "base_event_id": base, "repo_addr": queueTestRepository,
		"expected_frontier_digest": frontier, "design": "written while disconnected",
	}, at)
}

// TestRebaseNeverInheritsAStaleFrontierDigest pins the failure mode the
// strict-V3 base introduces into the offline queue if it is handled naively.
//
// A queued V3-only write signs the frontier digest as it stood when the
// operator created the entry. Once that entry has conflicted, the digest is
// stale by definition. A rebase that replaced only base_event_id -- which is
// all a rebase did before nostrig-gsg6 -- would re-sign that stale digest, and
// the replacement entry would be refused `stale_frontier` on every flush,
// forever, with no operator action able to drain it. Failing closed is correct;
// failing closed with no exit is not.
//
// So a rebase never inherits the digest: it takes the current one, or none.
func TestRebaseNeverInheritsAStaleFrontierDigest(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "stale_frontier", ErrorCode: taskfabric.ConflictErrorCode,
	}}}
	runtime := queueRuntime(t, signer, transport, &scriptedProbe{})

	staleFrontier := revisionHex(7)
	entry := queueOne(t, runtime, root,
		designUpdateEvent(t, "task-1", revisionHex(2), staleFrontier, time.Unix(1_701_010_000, 0)))
	if got := queuedParams(t, entry.InnerEventJSON)["expected_frontier_digest"]; got != staleFrontier {
		t.Fatalf("the queued entry signed %v as its strict-V3 base, want %q", got, staleFrontier)
	}
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected the stale-frontier conflict to be reported")
	}

	// Rebasing onto the winning revision, supplying the frontier that won too.
	currentFrontier := revisionHex(9)
	result, err := runtime.RebaseQueuedMutation(context.Background(), cliapp.RebaseQueuedMutationRequest{
		WorkspaceRoot: root, QueueID: entry.QueueID, BaseEventID: revisionHex(4),
		ExpectedFrontierDigest: currentFrontier, Now: time.Unix(1_701_010_100, 0),
	})
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	params := queuedParams(t, result.Entry.InnerEventJSON)
	if got := params["expected_frontier_digest"]; got != currentFrontier {
		t.Fatalf("the rebased entry carries %v as its strict-V3 base, want the current %q; "+
			"a rebase that re-signs the stale digest can never drain", got, currentFrontier)
	}
	// The intent itself must survive the rebase untouched.
	if params["design"] != "written while disconnected" {
		t.Fatalf("the rebase changed the intent: %v", params["design"])
	}
}

// TestRebaseWithoutAFrontierDigestDropsIt is the other half.
//
// An operator who does not supply a current digest is choosing to rebase on
// base_event_id alone. That returns the entry to pre-nostrig-gsg6 behaviour --
// last-writer-wins for V3-only fields -- which is a real loss of protection,
// but it is a choice the operator made and it leaves the entry drainable. What
// must never happen is the stale digest surviving.
func TestRebaseWithoutAFrontierDigestDropsIt(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "stale_frontier", ErrorCode: taskfabric.ConflictErrorCode,
	}}}
	runtime := queueRuntime(t, signer, transport, &scriptedProbe{})

	entry := queueOne(t, runtime, root,
		designUpdateEvent(t, "task-1", revisionHex(2), revisionHex(7), time.Unix(1_701_011_000, 0)))
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected the stale-frontier conflict to be reported")
	}

	result, err := runtime.RebaseQueuedMutation(context.Background(), cliapp.RebaseQueuedMutationRequest{
		WorkspaceRoot: root, QueueID: entry.QueueID, BaseEventID: revisionHex(4),
		Now: time.Unix(1_701_011_100, 0),
	})
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	params := queuedParams(t, result.Entry.InnerEventJSON)
	if _, present := params["expected_frontier_digest"]; present {
		t.Fatalf("the rebased entry still carries a strict-V3 base it inherited from a conflicted "+
			"entry: %v; it can only ever be refused stale_frontier", params["expected_frontier_digest"])
	}
	if params["base_event_id"] != revisionHex(4) {
		t.Fatalf("the rebase did not move base_event_id: %v", params["base_event_id"])
	}
}
