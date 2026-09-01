package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// The policy coordinate and event ID a memory mutation pins. The coordinate is
// the policy entity's own address for the fixture repository.
const (
	bdTestPolicyCoordinate = "30910:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:" +
		"policy:30617%3Aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa%3Abd-tests:current"
	bdTestPolicyEventID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// bd remember acquired a signer even under --dry-run and failed exit 1 with an
// "internal" code, so the memory workflow had no hermetic proof of what it
// would publish. Every task mutation renders its request offline; remember now
// does too.
func TestRememberDryRunNeedsNoSigner(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "--json", "--dry-run", "--recipient", bdTestRecipient,
		"remember", "a durable memory",
		"--policy", bdTestPolicyCoordinate, "--policy-event-id", bdTestPolicyEventID,
		"--owner", bdTestRecipient, "--sensitivity", "public")

	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d, want 0 (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if data["dry_run"] != true {
		t.Errorf("dry_run = %v, want true", data["dry_run"])
	}
	// The derived identity is the point of the certification: it is what the
	// published operation would carry.
	memoryID, _ := data["memory_id"].(string)
	if !strings.HasPrefix(memoryID, "mem-") {
		t.Errorf("memory_id = %q, want a derived mem- identifier", memoryID)
	}
	if key, _ := data["key"].(string); key == "" {
		t.Error("a dry run must report the derived memory key")
	}
	if data["owner"] != bdTestRecipient {
		t.Errorf("owner = %v, want the declared owner", data["owner"])
	}
	// The exact request that would be published is rendered for inspection.
	if data["request"] == nil {
		t.Error("a dry run must render the request event")
	}
	if data["acknowledged"] != false {
		t.Errorf("acknowledged = %v, want false for a dry run", data["acknowledged"])
	}
}

// The owner determines the memory key and ID, so a dry run without a signer
// cannot guess it: rendering a request under an assumed author would print
// identifiers that differ from what publishing produces. That is a usage error,
// naming the flag that fixes it.
func TestRememberDryRunWithoutSignerRequiresExplicitOwner(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "--json", "--dry-run", "--recipient", bdTestRecipient,
		"remember", "a durable memory",
		"--policy", bdTestPolicyCoordinate, "--policy-event-id", bdTestPolicyEventID,
		"--sensitivity", "public")

	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("a refusal must not write stdout, got %q", result.stdout)
	}
	if !strings.Contains(result.stderr, "owner_required") {
		t.Errorf("stderr = %q, want the owner_required code", result.stderr)
	}
}

// bd import's dry run is a preflight against the coordinator, not an offline
// render: it exchanges each planned operation to learn its base revision, so it
// genuinely needs a signer. What it must not do is call that an internal
// failure. A missing signer is configuration, and it now exits in the usage
// family with a code that names the fix -- consistent with bd forget's
// relay_required.
func TestImportDryRunReportsMissingSignerAsConfiguration(t *testing.T) {
	index := seedIndex(t, true)
	result := index.runStdin(t, "{\"id\":\"bd-import-1\",\"title\":\"Imported task\"}\n",
		"--json", "--dry-run", "--recipient", bdTestRecipient, "import", "-",
		"--policy", bdTestPolicyCoordinate, "--policy-event-id", bdTestPolicyEventID)

	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if !strings.Contains(result.stderr, "signer_required") {
		t.Errorf("stderr = %q, want the signer_required code", result.stderr)
	}
	if strings.Contains(result.stderr, `"code":"internal"`) {
		t.Errorf("a missing signer must not be classified internal: %s", result.stderr)
	}
}
