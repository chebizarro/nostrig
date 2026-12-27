package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
)

const bdTestRepository = bdfixture.DefaultRepository

// seededIndex is one deterministic on-disk index plus the environment a bd
// invocation needs to read it.
type seededIndex struct {
	path string
	env  map[string]string
}

// seedIndex builds the shared fixture: one task with a certified display alias
// and a hierarchical alias, one closed task, and one pair sharing an ambiguous
// provisional alias.
//
// The evidence itself is built by internal/testsupport/bdfixture so the
// workflow corpus certifies the same index these unit tests read.
func seedIndex(t testing.TB, complete bool) seededIndex {
	t.Helper()
	return seedIndexWithOrder(t, complete, false)
}

// seedIndexUnprivileged builds the same fixture without coordination authority,
// so the display-alias certification is refused. It is the contrast case for
// TestCertifiedDisplayAliasIsDistinctFromAliasFallback.
func seedIndexUnprivileged(t testing.TB, complete bool) seededIndex {
	t.Helper()
	spec := bdfixture.SharedSeedSpec(complete)
	spec.Capabilities = []materializer.AuthorityCapability{materializer.CapabilityMutation}
	fixture, err := bdfixture.Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec)
	if err != nil {
		t.Fatalf("seed index: %v", err)
	}
	if len(fixture.Rejected) != 1 {
		t.Fatalf("unprivileged fixture rejected %d operations, want exactly the certification", len(fixture.Rejected))
	}
	return seededIndex{path: fixture.IndexPath, env: fixture.Env}
}

func seedIndexWithOrder(t testing.TB, complete, reversed bool) seededIndex {
	t.Helper()
	spec := bdfixture.SharedSeedSpec(complete)
	spec.Reversed = reversed
	fixture, err := bdfixture.Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec)
	if err != nil {
		t.Fatalf("seed index: %v", err)
	}
	return seededIndex{path: fixture.IndexPath, env: fixture.Env}
}

// runIn executes bd with the fixture's environment applied.
func (s seededIndex) run(t *testing.T, args ...string) invocation {
	t.Helper()
	for key, value := range s.env {
		t.Setenv(key, value)
	}
	// A bare temp directory keeps .manifest/.beads discovery out of the way;
	// configuration comes from the environment only.
	chdir(t, bdWorkspaceDir(t))
	return run(t, args...)
}

// runStdin is run with piped standard input against the fixture environment.
func (s seededIndex) runStdin(t *testing.T, stdin string, args ...string) invocation {
	t.Helper()
	for key, value := range s.env {
		t.Setenv(key, value)
	}
	chdir(t, bdWorkspaceDir(t))
	return runWithStdin(t, stdin, args...)
}

func decodeResult(t *testing.T, payload string) map[string]any {
	t.Helper()
	var envelope struct {
		Schema  string         `json:"schema"`
		Command string         `json:"command"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		t.Fatalf("decode result envelope: %v (payload %q)", err, payload)
	}
	if envelope.Schema != bdcompat.ResultSchema {
		t.Fatalf("schema = %q, want %q", envelope.Schema, bdcompat.ResultSchema)
	}
	return envelope.Data
}

// A canonical ID and both alias forms must resolve to the same canonical task.
func TestShowResolvesCanonicalAndAliasIdentifiers(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, identifier := range []string{"task-alpha", "bd-a3f8", "bd-a3f8.1.1"} {
		result := fixture.run(t, "--json", "show", identifier)
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("show %s exit = %d (stderr %q)", identifier, result.exit, result.stderr)
		}
		data := decodeResult(t, result.stdout)
		task, _ := data["task"].(map[string]any)
		if task["canonical_id"] != "task-alpha" {
			t.Errorf("show %s canonical_id = %v, want task-alpha", identifier, task["canonical_id"])
		}
		// The certified display alias is preferred for presentation, whichever
		// identifier the caller typed.
		if task["display_id"] != "bd-a3f8" {
			t.Errorf("show %s display_id = %v, want bd-a3f8", identifier, task["display_id"])
		}
		if task["status"] != "open" {
			t.Errorf("show %s status = %v, want open", identifier, task["status"])
		}
	}
}

// A certified display alias and an alias fallback are different facts, and
// asserting display_id alone cannot tell them apart.
//
// `bd show <id>` supplies the resolved alias to the presentation layer whichever
// identifier was typed, so its display_id is bd-a3f8 with or without
// certification. TestShowResolvesCanonicalAndAliasIdentifiers therefore passed
// even while the certification operation was being refused for want of
// coordination authority -- it was exercising the fallback path.
//
// A listing has no resolver-supplied alias, so it shows the certified
// permanent alias if one materialized and the canonical ID otherwise. That is
// the observable that actually distinguishes the two.
func TestCertifiedDisplayAliasIsDistinctFromAliasFallback(t *testing.T) {
	alphaDisplayID := func(t *testing.T, fixture seededIndex) string {
		t.Helper()
		result := fixture.runGraph(t, "--json", "ready", "--at", "2026-01-01T00:00:00Z")
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("ready exit = %d (stderr %q)", result.exit, result.stderr)
		}
		data := decodeResult(t, result.stdout)
		ready, _ := data["ready"].([]any)
		for _, entry := range ready {
			task, _ := entry.(map[string]any)
			if task["canonical_id"] == "task-alpha" {
				display, _ := task["display_id"].(string)
				return display
			}
		}
		t.Fatal("task-alpha is absent from the ready listing")
		return ""
	}

	// Certified: the permanent alias materialized and is preferred.
	if got := alphaDisplayID(t, seedIndex(t, true)); got != "bd-a3f8" {
		t.Errorf("certified listing display_id = %q, want bd-a3f8", got)
	}
	// Uncertified: no permanent alias exists, so the canonical ID is shown.
	// If this ever reports bd-a3f8, presentation is inventing a permanent alias
	// from a provisional one and certification has stopped meaning anything.
	if got := alphaDisplayID(t, seedIndexUnprivileged(t, true)); got != "task-alpha" {
		t.Errorf("uncertified listing display_id = %q, want the canonical task-alpha", got)
	}

	// The resolver-supplied alias path is insensitive to certification, which is
	// exactly why it cannot stand in as proof of it.
	for _, fixture := range []seededIndex{seedIndex(t, true), seedIndexUnprivileged(t, true)} {
		result := fixture.run(t, "--json", "show", "bd-a3f8")
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("show exit = %d (stderr %q)", result.exit, result.stderr)
		}
		task, _ := decodeResult(t, result.stdout)["task"].(map[string]any)
		if task["display_id"] != "bd-a3f8" {
			t.Errorf("show display_id = %v, want bd-a3f8", task["display_id"])
		}
	}
}

// An alias shared by two tasks must fail closed as a conflict with no stdout,
// rather than silently picking a winner.
func TestAmbiguousAliasExitsConflictWithEmptyStdout(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "show", "bd-dupe")
	if result.exit != bdcompat.ExitConflict {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitConflict, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
	var envelope bdcompat.ErrorEnvelope
	if err := json.Unmarshal([]byte(result.stderr), &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (stderr %q)", err, result.stderr)
	}
	if !envelope.Error.Ambiguous {
		t.Error("an ambiguous alias must be reported as ambiguous")
	}
	if envelope.Error.Code != "ambiguous_alias" {
		t.Errorf("code = %q, want ambiguous_alias", envelope.Error.Code)
	}
}

func TestShowUnknownIdentifierExitsNotFound(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "show", "bd-nope")
	if result.exit != bdcompat.ExitNotFound {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitNotFound, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
}

// bd statuses must select both the raw status and its lifecycle category, so a
// repository using custom workflow states still answers correctly.
func TestListStatusVocabularyMapping(t *testing.T) {
	fixture := seedIndex(t, true)
	cases := map[string][]string{
		"open":        {"task-alpha", "task-gamma"},
		"closed":      {"task-beta"},
		"in_progress": {"task-delta"},
	}
	for status, want := range cases {
		result := fixture.run(t, "--json", "list", "--status", status)
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("list --status %s exit = %d (stderr %q)", status, result.exit, result.stderr)
		}
		data := decodeResult(t, result.stdout)
		tasks, _ := data["tasks"].([]any)
		got := make([]string, 0, len(tasks))
		for _, entry := range tasks {
			task, _ := entry.(map[string]any)
			got = append(got, task["canonical_id"].(string))
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("list --status %s = %v, want %v", status, got, want)
		}
	}
}

func TestListRejectsNonBeadsStatus(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "list", "--status", "archived")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

// Both bd priority spellings normalize to the same Manifest level.
func TestListPriorityVocabularyMapping(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, spelling := range []string{"1", "P1", "p1"} {
		result := fixture.run(t, "--json", "list", "--priority", spelling)
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("list --priority %s exit = %d (stderr %q)", spelling, result.exit, result.stderr)
		}
		data := decodeResult(t, result.stdout)
		tasks, _ := data["tasks"].([]any)
		if len(tasks) != 1 {
			t.Fatalf("list --priority %s returned %d tasks, want 1", spelling, len(tasks))
		}
		task, _ := tasks[0].(map[string]any)
		if task["canonical_id"] != "task-alpha" {
			t.Errorf("list --priority %s = %v, want task-alpha", spelling, task["canonical_id"])
		}
		if task["priority"].(float64) != 1 {
			t.Errorf("priority = %v, want 1", task["priority"])
		}
	}
}

func TestCountMatchesList(t *testing.T) {
	fixture := seedIndex(t, true)
	listResult := fixture.run(t, "--json", "list")
	countResult := fixture.run(t, "--json", "count")
	if listResult.exit != bdcompat.ExitSuccess || countResult.exit != bdcompat.ExitSuccess {
		t.Fatalf("list exit=%d count exit=%d", listResult.exit, countResult.exit)
	}
	tasks, _ := decodeResult(t, listResult.stdout)["tasks"].([]any)
	count := decodeResult(t, countResult.stdout)["count"].(float64)
	if int(count) != len(tasks) {
		t.Fatalf("count = %v, list returned %d", count, len(tasks))
	}
}

func TestSearchFindsTasksLexically(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "search", "Gamma")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	hits, _ := data["hits"].([]any)
	if len(hits) == 0 {
		t.Fatal("expected at least one hit")
	}
}

// Empty collections stay arrays so a consumer never has to distinguish null
// from empty.
func TestEmptyCollectionsAreArraysNotNull(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "list", "--status", "deferred")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if !strings.Contains(result.stdout, `"tasks":[]`) {
		t.Fatalf("expected an empty array, got %q", result.stdout)
	}
}

// Unproven evidence is withheld entirely and exits 7; with an explicit opt-in
// it is emitted and still exits 7.
func TestIncompleteEvidenceIsWithheldThenQualified(t *testing.T) {
	fixture := seedIndex(t, false)

	withheld := fixture.run(t, "--json", "list")
	if withheld.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d (stderr %q)", withheld.exit, bdcompat.ExitIncomplete, withheld.stderr)
	}
	if withheld.stdout != "" {
		t.Fatalf("unproven evidence must not be rendered, got %q", withheld.stdout)
	}

	qualified := fixture.run(t, "--json", "--allow-incomplete", "list")
	if qualified.exit != bdcompat.ExitSuccess {
		t.Fatalf("qualified exit = %d (stderr %q)", qualified.exit, qualified.stderr)
	}
	data := decodeResult(t, qualified.stdout)
	evidence, _ := data["evidence"].(map[string]any)
	if evidence["authoritative"] == true {
		t.Error("qualified output must not claim authoritative evidence")
	}
}

func TestTextOutputIsDeterministicAndTabSeparated(t *testing.T) {
	fixture := seedIndex(t, true)
	first := fixture.run(t, "list", "--sort", "id")
	second := fixture.run(t, "list", "--sort", "id")
	if first.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", first.exit, first.stderr)
	}
	if first.stdout != second.stdout {
		t.Fatalf("repeated invocations differ:\n%q\n%q", first.stdout, second.stdout)
	}
	lines := strings.Split(strings.TrimSpace(first.stdout), "\n")
	if lines[0] != taskTableHeader {
		t.Fatalf("header = %q, want %q", lines[0], taskTableHeader)
	}
}

// The item's acceptance criterion: the same seeded index must produce identical
// output regardless of the order operations were ingested.
func TestReadsAreByteIdenticalAcrossInsertionOrders(t *testing.T) {
	forward := seedIndexWithOrder(t, true, false)
	reversed := seedIndexWithOrder(t, true, true)

	for _, args := range [][]string{
		{"--json", "list", "--sort", "id"},
		{"--json", "show", "bd-a3f8"},
		{"list", "--sort", "id"},
	} {
		forwardResult := forward.run(t, args...)
		reversedResult := reversed.run(t, args...)
		if forwardResult.exit != bdcompat.ExitSuccess || reversedResult.exit != bdcompat.ExitSuccess {
			t.Fatalf("bd %v exits %d/%d (stderr %q / %q)", args,
				forwardResult.exit, reversedResult.exit, forwardResult.stderr, reversedResult.stderr)
		}
		if normalizeVolatile(forwardResult.stdout) != normalizeVolatile(reversedResult.stdout) {
			t.Fatalf("bd %v differs across insertion orders:\n%s\n---\n%s",
				args, forwardResult.stdout, reversedResult.stdout)
		}
	}
}

// normalizeVolatile removes evidence identifiers that legitimately differ
// between two independently built indexes, leaving the task-facing projection
// that must be identical.
func normalizeVolatile(payload string) string {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return payload
	}
	data, _ := decoded["data"].(map[string]any)
	delete(data, "evidence")
	if task, ok := data["task"].(map[string]any); ok {
		delete(task, "evidence")
	}
	normalized, err := json.Marshal(decoded)
	if err != nil {
		return payload
	}
	return string(normalized)
}

func TestMissingWorkspaceExitsUsageWithEmptyStdout(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	for _, key := range []string{"MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB", "NOSTRIG_REPO_ADDR"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	result := run(t, "--json", "list")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
}

// readFileBytes reads a file for byte-identity assertions.
func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return body
}
