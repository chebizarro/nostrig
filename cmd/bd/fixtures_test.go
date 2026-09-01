package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// Representative invocation fixtures. These pin the shape of the bd read
// contract against the shared seeded index; the exhaustive golden corpus
// remains a separate, deferred workstream.

func TestShowTextFixture(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "show", "bd-a3f8")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if result.stderr != "" {
		t.Errorf("a successful read must not write stderr, got %q", result.stderr)
	}
	fixture(t, "show-text.txt", result.stdout)
}

func TestReadyExplainJSONFixture(t *testing.T) {
	index := seedIndex(t, true)
	result := index.runGraph(t, "--json", "ready", "--explain", "--at", "2026-01-01T00:00:00Z")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	fixture(t, "ready-explain.json", result.stdout)
}

// An authoritative hygiene failure publishes its report on stdout and only then
// exits 8, so the fixture captures both halves of that contract.
func TestHygieneFailFixture(t *testing.T) {
	index := seedIndex(t, true)
	result := index.runGraph(t, "stale")
	if result.exit != bdcompat.ExitHygiene {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitHygiene, result.stderr)
	}
	if result.stdout == "" {
		t.Fatal("an authoritative hygiene failure must still publish its findings")
	}
	fixture(t, "hygiene-fail.txt", result.stdout)
	fixture(t, "hygiene-fail.stderr.txt", result.stderr)
}
