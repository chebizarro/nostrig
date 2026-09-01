package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// Two workers that resolve the same revision must build byte-identical claim
// requests. The coordinator then arbitrates: exactly one lease is granted and
// the loser receives a conflict. This test pins the client half of that
// contract — both workers genuinely race on the same base revision rather than
// one of them silently rebasing onto a newer one.
func TestConcurrentClaimsRaceOnTheSameRevision(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)

	firstMethod, firstParams := dryRunParams(t, index.runMutation(t, "claim", "bd-a3f8"))
	secondMethod, secondParams := dryRunParams(t, index.runMutation(t, "claim", "bd-a3f8"))

	if firstMethod != "task/claim" || secondMethod != "task/claim" {
		t.Fatalf("methods = %q and %q, want task/claim", firstMethod, secondMethod)
	}
	if firstParams["base_event_id"] != secondParams["base_event_id"] {
		t.Fatalf("competing claims must share one base revision, got %v and %v",
			firstParams["base_event_id"], secondParams["base_event_id"])
	}
	if firstParams["task_id"] != secondParams["task_id"] {
		t.Fatalf("competing claims must address one canonical task, got %v and %v",
			firstParams["task_id"], secondParams["task_id"])
	}
	if strings.TrimSpace(firstParams["base_event_id"].(string)) == "" {
		t.Fatal("a claim without a base revision cannot be arbitrated")
	}
}

// A stale revision is reported, never retried. Automatically rebasing would
// silently apply the caller's intent on top of a change they never saw.
func TestStaleRevisionIsReportedRatherThanRetried(t *testing.T) {
	index := seedIndex(t, true)
	_, current := dryRunParams(t, index.runMutation(t, "claim", "bd-a3f8"))
	stale := strings.Repeat("a", 64)
	if current["base_event_id"] == stale {
		t.Skip("fixture revision collided with the synthetic stale value")
	}

	result := index.run(t, "--json", "--dry-run", "--recipient", bdTestRecipient,
		"--revision", stale, "claim", "bd-a3f8")
	if result.exit != bdcompat.ExitConflict {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitConflict, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("a rejected mutation must publish nothing, got %q", result.stdout)
	}
	if !strings.Contains(result.stderr, "revision") {
		t.Errorf("the conflict should name the revision mismatch, got %q", result.stderr)
	}
}

// Repeating the identical command produces the identical signed request, so the
// journal can recognize an exact replay and return its cached acknowledgement
// instead of applying the mutation twice.
func TestIdenticalCommandsProduceIdenticalRequests(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)
	first := index.runMutation(t, "close", "bd-a3f8", "--reason", "done")
	second := index.runMutation(t, "close", "bd-a3f8", "--reason", "done")
	if first.exit != bdcompat.ExitSuccess || second.exit != bdcompat.ExitSuccess {
		t.Fatalf("exits %d/%d (stderr %q / %q)", first.exit, second.exit, first.stderr, second.stderr)
	}
	if first.stdout != second.stdout {
		t.Fatalf("identical commands must produce identical requests:\n%s\n---\n%s",
			first.stdout, second.stdout)
	}
}

// Different intents must never collide into the same request.
func TestDifferentIntentsProduceDifferentRequests(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)
	closed := index.runMutation(t, "close", "bd-a3f8", "--reason", "done")
	reopened := index.runMutation(t, "reopen", "bd-a3f8")
	if closed.stdout == reopened.stdout {
		t.Fatal("distinct operations must produce distinct requests")
	}
}
