package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
)

// bdTestRecipient is a syntactically valid ContextVM recipient. A dry run never
// publishes, so no key material is involved.
const bdTestRecipient = "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac"

// runMutation performs a dry run: the exact signed request shape is produced
// and printed without contacting a relay, so the parameter contract can be
// asserted offline.
func (s seededIndex) runMutation(t *testing.T, args ...string) invocation {
	t.Helper()
	return s.run(t, append([]string{"--json", "--dry-run", "--recipient", bdTestRecipient}, args...)...)
}

// dryRunParams decodes the ContextVM request parameters from a dry run.
func dryRunParams(t *testing.T, result invocation) (string, map[string]any) {
	t.Helper()
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	request, ok := data["request"].(map[string]any)
	if !ok {
		t.Fatalf("dry run must emit the request event, got %v", data)
	}
	content, _ := request["content"].(string)
	var envelope struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(content), &envelope); err != nil {
		t.Fatalf("decode request content: %v (content %q)", err, content)
	}
	var params map[string]any
	if err := json.Unmarshal(envelope.Params, &params); err != nil {
		t.Fatalf("decode request params: %v (params %s)", err, envelope.Params)
	}
	// ContextVM may nest the call arguments; unwrap them when present so the
	// assertion always inspects the operation's own parameters.
	if arguments, ok := params["arguments"].(map[string]any); ok {
		params = arguments
	}
	return envelope.Method, params
}

// Every bd mutation must address a method the unified registry exposes.
func TestMutationsResolveThroughTheMethodRegistry(t *testing.T) {
	fixture := seedIndex(t, true)
	cases := []struct {
		args   []string
		method string
	}{
		{[]string{"create", "New task"}, "task/create"},
		{[]string{"update", "bd-a3f8", "--title", "Renamed"}, "task/update"},
		{[]string{"claim", "bd-a3f8"}, "task/claim"},
		{[]string{"close", "bd-a3f8"}, "task/close"},
		{[]string{"reopen", "task-beta"}, "task/reopen"},
		{[]string{"delete", "bd-a3f8"}, "task/delete"},
		{[]string{"restore", "bd-a3f8"}, "task/restore"},
		{[]string{"purge", "bd-a3f8", "--reason", "spam"}, "task/purge"},
		{[]string{"defer", "bd-a3f8", "--until", "2027-01-01T00:00:00Z"}, "task/defer"},
		{[]string{"undefer", "bd-a3f8"}, "task/undefer"},
		{[]string{"pin", "bd-a3f8"}, "task/pin"},
		{[]string{"pin", "bd-a3f8", "--off"}, "task/unpin"},
		{[]string{"hook", "bd-a3f8"}, "task/hook"},
		{[]string{"hook", "bd-a3f8", "--off"}, "task/unhook"},
		{[]string{"supersede", "bd-a3f8", "--with", "task-beta"}, "task/supersede"},
		{[]string{"dep", "add", "bd-a3f8", "task-beta"}, "task/update"},
		{[]string{"comment", "add", "bd-a3f8", "hello"}, "task/comment-add"},
		{[]string{"note", "bd-a3f8", "a note"}, "task/note-add"},
	}
	for _, testCase := range cases {
		t.Run(strings.Join(testCase.args, " "), func(t *testing.T) {
			method, _ := dryRunParams(t, fixture.runMutation(t, testCase.args...))
			if method != testCase.method {
				t.Fatalf("method = %q, want %q", method, testCase.method)
			}
			if _, ok := taskfabric.MethodNameForCLIOperation(""); ok {
				t.Fatal("an empty operation must not resolve")
			}
		})
	}
}

// Mutations against an existing task must carry the task's current revision, so
// a competing write is detected instead of silently overwritten.
func TestMutationsCarryTheResolvedRevision(t *testing.T) {
	fixture := seedIndex(t, true)
	_, params := dryRunParams(t, fixture.runMutation(t, "update", "bd-a3f8", "--title", "Renamed"))
	if params["task_id"] != "task-alpha" {
		t.Errorf("task_id = %v, want the canonical task-alpha", params["task_id"])
	}
	base, _ := params["base_event_id"].(string)
	if strings.TrimSpace(base) == "" {
		t.Fatal("an update must be based on the task's current revision")
	}
}

// A stale --revision assertion fails locally, before anything is published.
func TestAssertedRevisionMismatchIsALocalConflict(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "--dry-run", "--recipient", bdTestRecipient,
		"--revision", "0000000000000000000000000000000000000000000000000000000000000000",
		"update", "bd-a3f8", "--title", "Renamed")
	if result.exit != bdcompat.ExitConflict {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitConflict, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("nothing may be published or printed, got %q", result.stdout)
	}
}

// bd aliases resolve to canonical IDs on the mutation path too.
func TestMutationsResolveAliasIdentifiers(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, identifier := range []string{"task-alpha", "bd-a3f8", "bd-a3f8.1.1"} {
		_, params := dryRunParams(t, fixture.runMutation(t, "close", identifier))
		if params["task_id"] != "task-alpha" {
			t.Errorf("close %s task_id = %v, want task-alpha", identifier, params["task_id"])
		}
	}
}

func TestMutationAmbiguousAliasIsAConflict(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "close", "bd-dupe")
	if result.exit != bdcompat.ExitConflict {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitConflict, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

func TestMutationUnknownIdentifierIsNotFound(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "close", "bd-nope")
	if result.exit != bdcompat.ExitNotFound {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitNotFound, result.stderr)
	}
}

// bd status and priority vocabulary must be translated, not passed through.
func TestUpdateTranslatesStatusAndPriorityVocabulary(t *testing.T) {
	fixture := seedIndex(t, true)
	_, params := dryRunParams(t, fixture.runMutation(t,
		"update", "bd-a3f8", "--status", "in_progress", "--priority", "0"))
	if params["status"] != "in_progress" {
		t.Errorf("status = %v, want in_progress", params["status"])
	}
	if priority, _ := params["priority"].(float64); priority != 0 {
		t.Errorf("priority = %v, want 0", params["priority"])
	}

	// P-prefixed spelling normalizes to the same value.
	_, prefixed := dryRunParams(t, fixture.runMutation(t, "update", "bd-a3f8", "--priority", "P0"))
	if prefixed["priority"] != params["priority"] {
		t.Errorf("P0 and 0 must normalize identically, got %v and %v", prefixed["priority"], params["priority"])
	}
}

// Status transitions that carry extra required evidence must be refused so the
// evidence cannot be lost.
func TestUpdateRefusesStatusesThatRequireDedicatedCommands(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, status := range []string{"deferred", "closed"} {
		result := fixture.runMutation(t, "update", "bd-a3f8", "--status", status)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("--status %s exit = %d, want %d (stderr %q)",
				status, result.exit, bdcompat.ExitUsage, result.stderr)
		}
	}
}

func TestUpdateRejectsUnknownStatusAndPriority(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, args := range [][]string{
		{"update", "bd-a3f8", "--status", "archived"},
		{"update", "bd-a3f8", "--priority", "P9"},
		{"update", "bd-a3f8", "--priority", "9"},
	} {
		result := fixture.runMutation(t, args...)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("bd %v exit = %d, want %d", args, result.exit, bdcompat.ExitUsage)
		}
	}
}

// An update with no field to change is a usage error rather than a no-op that
// looks like a successful write.
func TestUpdateWithoutFieldsIsAUsageError(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "update", "bd-a3f8")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

// No landed method claims and edits atomically, so the combination is refused
// rather than published as two mutations.
func TestUpdateClaimCannotBeCombinedWithFieldEdits(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "update", "bd-a3f8", "--claim", "--title", "Renamed")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if !strings.Contains(result.stderr, "claim") {
		t.Errorf("stderr should explain the restriction, got %q", result.stderr)
	}
}

// update --claim and claim must take the identical coordinated path.
func TestUpdateClaimDelegatesToTheCoordinatedClaim(t *testing.T) {
	fixture := seedIndex(t, true)
	viaUpdate, updateParams := dryRunParams(t, fixture.runMutation(t, "update", "bd-a3f8", "--claim"))
	viaClaim, claimParams := dryRunParams(t, fixture.runMutation(t, "claim", "bd-a3f8"))
	if viaUpdate != "task/claim" || viaClaim != "task/claim" {
		t.Fatalf("methods = %q and %q, want task/claim", viaUpdate, viaClaim)
	}
	if updateParams["task_id"] != claimParams["task_id"] ||
		updateParams["base_event_id"] != claimParams["base_event_id"] {
		t.Errorf("claim paths differ: %v vs %v", updateParams, claimParams)
	}
}

// A bd-style --id is a requested display alias, never the canonical ID.
func TestCreateTreatsSuppliedIDAsAnAliasRequest(t *testing.T) {
	fixture := seedIndex(t, true)
	_, params := dryRunParams(t, fixture.runMutation(t, "create", "New task", "--id", "bd-9999"))
	if params["alias"] != "bd-9999" {
		t.Errorf("alias = %v, want bd-9999", params["alias"])
	}
	if _, present := params["preferred_alias"]; present {
		t.Error("the request must not carry a parameter no coordinator method reads")
	}
	if params["task_id"] == "bd-9999" {
		t.Error("a caller-supplied alias must never become the canonical ID")
	}
	if params["title"] != "New task" {
		t.Errorf("title = %v", params["title"])
	}
}

// A create with no repository and no canonical ID is refused by any real
// coordinator, so bd must supply both. This is the regression guard for a gap
// the live tier found: task/create is the one task method with no existing
// task to resolve either value from.
func TestCreateSuppliesRepositoryAndCanonicalIdentity(t *testing.T) {
	withFixedClock(t)
	fixture := seedIndex(t, true)
	method, params := dryRunParams(t, fixture.runMutation(t, "create", "New task"))
	if method != "task/create" {
		t.Fatalf("method = %q, want task/create", method)
	}
	repository, _ := params["repo_addr"].(string)
	if repository != bdfixture.DefaultRepository {
		t.Errorf("repo_addr = %q, want the resolved workspace repository %q", repository, bdfixture.DefaultRepository)
	}
	taskID, _ := params["task_id"].(string)
	if strings.TrimSpace(taskID) == "" {
		t.Fatal("create must mint a canonical task ID")
	}
	if !strings.HasPrefix(taskID, "bd-test-") {
		t.Errorf("task_id = %q, want the repository's canonical prefix", taskID)
	}

	// The same create at the same instant is reproducible; a different title is
	// a different task.
	_, repeated := dryRunParams(t, fixture.runMutation(t, "create", "New task"))
	if repeated["task_id"] != taskID {
		t.Errorf("minting is not reproducible: %v then %v", taskID, repeated["task_id"])
	}
	_, other := dryRunParams(t, fixture.runMutation(t, "create", "Another task"))
	if other["task_id"] == taskID {
		t.Error("two different creates must not mint the same canonical ID")
	}
}

func TestCreateRejectsTwoTitleSources(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "create", "Positional", "--title", "Flag")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

// Deferring requires an explicit RFC3339 deadline; bd's loose date parsing is
// deliberately not emulated.
func TestDeferRequiresAnRFC3339Deadline(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, args := range [][]string{
		{"defer", "bd-a3f8"},
		{"defer", "bd-a3f8", "--until", "tomorrow"},
	} {
		result := fixture.runMutation(t, args...)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("bd %v exit = %d, want %d", args, result.exit, bdcompat.ExitUsage)
		}
	}
	_, params := dryRunParams(t, fixture.runMutation(t, "defer", "bd-a3f8", "--until", "2027-01-01T00:00:00Z"))
	if _, present := params["defer_until"]; !present {
		t.Errorf("defer must carry the deadline, got %v", params)
	}
}

func TestPurgeRequiresAReason(t *testing.T) {
	fixture := seedIndex(t, true)
	if result := fixture.runMutation(t, "purge", "bd-a3f8"); result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitUsage)
	}
}

// dep add normalizes the edge and resolves the target through the same alias
// machinery as the source.
func TestDepAddNormalizesTheEdge(t *testing.T) {
	fixture := seedIndex(t, true)
	_, params := dryRunParams(t, fixture.runMutation(t, "dep", "add", "bd-a3f8", "task-beta"))
	edges, ok := params["add_edges"].([]any)
	if !ok || len(edges) != 1 {
		t.Fatalf("add_edges = %v, want exactly one edge", params["add_edges"])
	}
	edge, _ := edges[0].(map[string]any)
	if edge["type"] != "blocks" {
		t.Errorf("default edge type = %v, want blocks", edge["type"])
	}
	if !strings.Contains(edge["target"].(string), "task-beta") {
		t.Errorf("target = %v, want the canonical task-beta", edge["target"])
	}
}

func TestDepRemoveRequiresASelector(t *testing.T) {
	fixture := seedIndex(t, true)
	if result := fixture.runMutation(t, "dep", "remove", "bd-a3f8"); result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

// An unmatched edge is a not-found, never a silent success.
func TestDepRemoveUnmatchedEdgeIsNotFound(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runMutation(t, "dep", "remove", "bd-a3f8", "task-beta")
	if result.exit != bdcompat.ExitNotFound {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitNotFound, result.stderr)
	}
}

// A mutation must never write the index or the compatibility projection.
func TestMutationsDoNotWriteLocalState(t *testing.T) {
	fixture := seedIndex(t, true)
	before := readFileBytes(t, fixture.path)
	result := fixture.runMutation(t, "update", "bd-a3f8", "--title", "Renamed")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if after := readFileBytes(t, fixture.path); string(after) != string(before) {
		t.Fatal("a bd mutation must not write the local index")
	}
}

func TestMutationsRequireARecipient(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "--dry-run", "close", "bd-a3f8")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

// Notes are append-only; no edit or delete grammar is exposed.
func TestNoteExposesNoEditOrDeleteGrammar(t *testing.T) {
	root, _ := newRootCmd()
	for _, command := range root.Commands() {
		if command.Name() != "note" {
			continue
		}
		for _, forbidden := range []string{"edit", "delete", "remove"} {
			if command.Flags().Lookup(forbidden) != nil {
				t.Errorf("note must not expose --%s", forbidden)
			}
		}
	}
}
