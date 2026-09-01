package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/dependency"
)

// writeDependencyPolicy writes the strict policy the graph commands require.
// blocks is the only acyclic readiness relation, so cycle and readiness results
// are decided by exactly one rule.
func writeDependencyPolicy(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dependency-policy.json")
	body := `{
	"schema":"manifest.dependency-policy.v1",
	"repository":"` + bdTestRepository + `",
	"relations":[{"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]}],
	"ready_status_categories":["backlog","started","triage","unstarted"],
	"canceled_target_satisfies":false,
	"require_review_gate":false,
	"require_quality_gate":false,
	"require_claim_resolver":false
}`
	if _, err := dependency.DecodePolicy([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (s seededIndex) runGraph(t *testing.T, args ...string) invocation {
	t.Helper()
	t.Setenv("MANIFEST_DEPENDENCY_POLICY", writeDependencyPolicy(t))
	return s.run(t, args...)
}

// ready --explain must account for every task: each one is either ready or
// excluded with at least one reason.
func TestReadyExplainAccountsForEveryTask(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "ready", "--explain", "--at", "2026-01-01T00:00:00Z")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	ready, _ := data["ready"].([]any)
	excluded, _ := data["excluded"].([]any)

	accounted := map[string]bool{}
	for _, entry := range ready {
		task, _ := entry.(map[string]any)
		accounted[task["canonical_id"].(string)] = true
	}
	for _, entry := range excluded {
		task, _ := entry.(map[string]any)
		id, _ := task["task_id"].(string)
		accounted[id] = true
		reasons, _ := task["reasons"].([]any)
		if len(reasons) == 0 {
			t.Errorf("excluded task %s carries no reason", id)
		}
	}
	for _, id := range []string{"task-alpha", "task-beta", "task-gamma", "task-delta"} {
		if !accounted[id] {
			t.Errorf("task %s is neither ready nor excluded", id)
		}
	}
}

// Without --explain the excluded set is absent; the ready set is unchanged.
func TestReadyWithoutExplainOmitsExclusions(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "ready", "--at", "2026-01-01T00:00:00Z")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if _, present := data["excluded"]; present {
		t.Error("excluded must only appear with --explain")
	}
	if _, present := data["ready"]; !present {
		t.Error("ready must always be present")
	}
}

// The acceptance criterion: ready --explain is byte-identical across reversed
// insertion orders once evidence identifiers are normalized away.
func TestReadyExplainIsStableAcrossInsertionOrders(t *testing.T) {
	forward := seedIndexWithOrder(t, true, false)
	reversed := seedIndexWithOrder(t, true, true)
	args := []string{"--json", "ready", "--explain", "--at", "2026-01-01T00:00:00Z"}

	forwardResult := forward.runGraph(t, args...)
	reversedResult := reversed.runGraph(t, args...)
	if forwardResult.exit != bdcompat.ExitSuccess || reversedResult.exit != bdcompat.ExitSuccess {
		t.Fatalf("exits %d/%d (stderr %q / %q)", forwardResult.exit, reversedResult.exit,
			forwardResult.stderr, reversedResult.stderr)
	}
	if normalizeGraphVolatile(forwardResult.stdout) != normalizeGraphVolatile(reversedResult.stdout) {
		t.Fatalf("ready --explain differs across insertion orders:\n%s\n---\n%s",
			forwardResult.stdout, reversedResult.stdout)
	}
}

// normalizeGraphVolatile strips the per-index evidence tokens that legitimately
// differ between two independently built indexes.
func normalizeGraphVolatile(payload string) string {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return payload
	}
	data, _ := decoded["data"].(map[string]any)
	for _, key := range []string{"snapshot_token", "generation_id", "policy_revision"} {
		delete(data, key)
	}
	normalized, err := json.Marshal(decoded)
	if err != nil {
		return payload
	}
	return string(normalized)
}

func TestDepTreeResolvesAliasRoot(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "dep", "tree", "bd-a3f8")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if data["root"] != "task-alpha" {
		t.Errorf("root = %v, want the canonical task-alpha", data["root"])
	}
	if _, ok := data["nodes"].([]any); !ok {
		t.Error("nodes must be an array")
	}
}

func TestDepTreeUnknownRootExitsNotFound(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "dep", "tree", "bd-nope")
	if result.exit != bdcompat.ExitNotFound {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitNotFound, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

func TestDepCyclesReportsCleanGraph(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "dep", "cycles")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	cycles, ok := data["cycles"].([]any)
	if !ok {
		t.Fatalf("cycles must be an array, got %T", data["cycles"])
	}
	if len(cycles) != 0 {
		t.Errorf("expected no cycles in the fixture, got %v", cycles)
	}
}

// Graph commands need a policy; without one the failure is an explicit
// incomplete outcome, never a silently empty graph.
func TestGraphCommandsRequireADependencyPolicy(t *testing.T) {
	fixture := seedIndex(t, true)
	t.Setenv("MANIFEST_DEPENDENCY_POLICY", "")
	result := fixture.run(t, "--json", "ready")
	if result.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
	if !strings.Contains(result.stderr, "dependency-policy") {
		t.Errorf("expected actionable guidance, got %q", result.stderr)
	}
}
