package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
)

// writeDependencyPolicy writes the strict policy the graph commands require.
// blocks is the only acyclic readiness relation, so cycle and readiness results
// are decided by exactly one rule.
func writeDependencyPolicy(t testing.TB, extraRules ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dependency-policy.json")
	body := `{
	"schema":"manifest.dependency-policy.v1",
	"repository":"` + bdTestRepository + `",
	"relations":[{"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]}` + strings.Join(extraRules, "") + `],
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

// find-duplicates was unusable: the threshold defaulted to zero, the service
// rejected zero, and the refusal was classified as an internal error, so every
// invocation exited 1. An unset threshold now means the documented default, and
// a threshold that is genuinely out of range is a usage error.
func TestFindDuplicatesDefaultsItsThresholdAndReportsPairs(t *testing.T) {
	spec := bdfixture.SharedSeedSpec(true)
	// Two tasks with the same title are an unambiguous duplicate pair, so the
	// happy path is exercised rather than merely "did not fail".
	spec.Tasks = append(spec.Tasks,
		bdfixture.TaskSeed{
			ID: "task-dup-one", Title: "Rotate the signing key", Status: "open",
			Category: protocol.StatusUnstarted, Base: 700,
		},
		bdfixture.TaskSeed{
			ID: "task-dup-two", Title: "Rotate the signing key", Status: "open",
			Category: protocol.StatusUnstarted, Base: 800,
		},
	)
	fixture, err := bdfixture.Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec)
	if err != nil {
		t.Fatalf("seed index: %v", err)
	}
	index := seededIndex{path: fixture.IndexPath, env: fixture.Env}

	// No threshold supplied: the documented default applies and the pair lands.
	result := index.runGraph(t, "--json", "find-duplicates")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d, want 0 (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if got := data["threshold_ppm"]; got != float64(indexer.DefaultDuplicateThresholdPPM) {
		t.Errorf("threshold_ppm = %v, want the documented default %d", got, indexer.DefaultDuplicateThresholdPPM)
	}
	pairs, _ := data["pairs"].([]any)
	if len(pairs) != 1 {
		t.Fatalf("pairs = %d, want the one duplicate pair: %s", len(pairs), result.stdout)
	}
	pair, _ := pairs[0].(map[string]any)
	if pair["classification"] != "exact_title" {
		t.Errorf("classification = %v, want exact_title", pair["classification"])
	}

	// An explicit threshold above every score returns no pairs, but still succeeds.
	result = index.runGraph(t, "--json", "find-duplicates", "--threshold-ppm", "1000000")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("explicit threshold exit = %d, want 0 (stderr %q)", result.exit, result.stderr)
	}
}

// A threshold outside the representable score range is a bad argument. It was
// reported as an internal error (exit 1), which the catalog row for
// find-duplicates does not list and which tells an operator nothing actionable.
func TestFindDuplicatesRejectsOutOfRangeThresholdAsUsage(t *testing.T) {
	index := seedIndex(t, true)
	for _, threshold := range []string{"-1", "1000001"} {
		result := index.runGraph(t, "--json", "find-duplicates", "--threshold-ppm", threshold)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("threshold %s exit = %d, want %d (stderr %q)",
				threshold, result.exit, bdcompat.ExitUsage, result.stderr)
		}
		if result.stdout != "" {
			t.Errorf("threshold %s wrote stdout on refusal: %q", threshold, result.stdout)
		}
		if !strings.Contains(result.stderr, "invalid_threshold") {
			t.Errorf("threshold %s stderr = %q, want the invalid_threshold code", threshold, result.stderr)
		}
	}
}

func TestReadyExcludesEpicWithOpenChild(t *testing.T) {
	spec := bdfixture.SharedSeedSpec(true)
	spec.Tasks[0].IssueType = "epic"
	spec.Tasks[2].ParentID = spec.Tasks[0].ID
	fixture, err := bdfixture.Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec)
	if err != nil {
		t.Fatal(err)
	}
	index := seededIndex{path: fixture.IndexPath, env: fixture.Env}
	result := index.run(t, "--json", "--dependency-policy", writeDependencyPolicy(t,
		`,{"relation":"parent-child","acyclic":true,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]}`),
		"ready", "--explain", "--at", "2026-01-01T00:00:00Z")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	ready := map[string]bool{}
	for _, raw := range data["ready"].([]any) {
		ready[raw.(map[string]any)["canonical_id"].(string)] = true
	}
	if ready["task-alpha"] || !ready["task-gamma"] || !ready["task-delta"] {
		t.Fatalf("unexpected ready IDs: %v", ready)
	}
	for _, raw := range data["excluded"].([]any) {
		entry := raw.(map[string]any)
		if entry["task_id"] == "task-alpha" {
			for _, rawReason := range entry["reasons"].([]any) {
				if rawReason.(map[string]any)["code"] == string(dependency.ReasonStructuralContainer) {
					return
				}
			}
		}
	}
	t.Fatal("epic excluded without a structural container reason")
}
