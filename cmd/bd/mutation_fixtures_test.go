package main

import (
	"os"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// fixedClock makes a dry-run request reproducible. A ContextVM request embeds
// the instant it was built, so a fixture would otherwise change every run.
type fixedClock struct{ at time.Time }

func (c fixedClock) Now() time.Time { return c.at }

func withFixedClock(t *testing.T) {
	t.Helper()
	previous := mutationClock
	mutationClock = fixedClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	t.Cleanup(func() { mutationClock = previous })
}

// Representative mutation fixtures. They pin the exact request shape a bd
// mutation produces without publishing anything.

func TestClaimDryRunFixture(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)
	result := index.runMutation(t, "claim", "bd-a3f8")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if result.stderr != "" {
		t.Errorf("a dry run must not write stderr, got %q", result.stderr)
	}
	fixture(t, "claim-dry-run.json", result.stdout)
}

func TestCommentAddDryRunFixture(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)
	result := index.runMutation(t, "comment", "add", "bd-a3f8", "a representative comment")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	fixture(t, "comment-add.json", result.stdout)
}

// A dry run must never contact a relay, so it succeeds with no relay
// configured at all.
func TestDryRunNeedsNoRelay(t *testing.T) {
	withFixedClock(t)
	index := seedIndex(t, true)
	clearRelayEnv(t)
	result := index.runMutation(t, "close", "bd-a3f8")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
}

// Without --dry-run a mutation requires at least one relay, and the failure is
// a usage error rather than a silent no-op.
func TestPublishingRequiresARelay(t *testing.T) {
	index := seedIndex(t, true)
	clearRelayEnv(t)
	result := index.run(t, "--json", "--recipient", bdTestRecipient, "close", "bd-a3f8")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
}

// clearRelayEnv removes the relay variables entirely. Setting them to an empty
// string is a different state: an explicitly empty relay set is itself invalid.
func clearRelayEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"NOSTR_RELAYS", "NOSTR_RELAY", "MANIFEST_RELAYS"} {
		t.Setenv(key, "placeholder")
		os.Unsetenv(key)
	}
}
