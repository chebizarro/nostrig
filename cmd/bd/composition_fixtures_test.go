package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// Representative composition fixtures for the frozen contract.

// prime --no-memory is the deterministic half of prime: guidance only, with no
// relay query, so it pins the frozen guidance text itself.
func TestPrimeGuidanceFixture(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	clearRelayEnv(t)
	for _, key := range []string{"MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB"} {
		t.Setenv(key, "placeholder")
		os.Unsetenv(key)
	}
	index := seedIndex(t, true)
	result := index.run(t, "prime", "--no-memory")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	fixture(t, "prime.txt", result.stdout)
}

func TestBondErrorFixture(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	result := run(t, "--json", "mol", "bond")
	if result.exit != bdcompat.ExitNotImplemented {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitNotImplemented)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
	fixture(t, "bond-error.json", result.stderr)
}

func TestSetupJSONFixture(t *testing.T) {
	root := bdWorkspaceDir(t)
	chdir(t, root)
	clearRelayEnv(t)
	result := run(t, "--json", "setup",
		"--repo-addr", bdTestRepository, "--relay", "wss://relay.example")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	// The workspace root is a temp path, so it is normalized out; everything
	// else in the setup result is deterministic.
	fixture(t, "setup-json.json", normalizeSetupPaths(result.stdout, root))
}

// normalizeSetupPaths replaces the per-run temporary root so the fixture pins
// the result's shape rather than a path that changes every run.
func normalizeSetupPaths(payload, root string) string {
	resolved := root
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		resolved = canonical
	}
	payload = strings.ReplaceAll(payload, resolved, "<workspace-root>")
	return strings.ReplaceAll(payload, root, "<workspace-root>")
}
