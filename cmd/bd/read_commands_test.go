package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const bdTestRepository = "30617:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + ":bd-tests"

// seededIndex is one deterministic on-disk index plus the environment a bd
// invocation needs to read it.
type seededIndex struct {
	path string
	env  map[string]string
}

type bdTestAuthorizer struct{}

func (bdTestAuthorizer) result() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
	}
}

func (a bdTestAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

func (a bdTestAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

func mustJSON(t testing.TB, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func bdOperation(t testing.TB, taskID string, createdAt int64, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, bdTestRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation.Schema = protocol.SchemaOperationV1
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository, operation.TaskID = bdTestRepository, taskID
	operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + policyD
	operation.PolicyEventID = strings.Repeat("c", 64)
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation),
		Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, operation.Schema},
			{protocol.TagTopic, operation.Domain.Topic()},
			{protocol.TagOp, string(operation.Op)},
			{protocol.TagAddress, operation.Repository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	secret := [32]byte{byte(createdAt), byte(len(taskID))}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

// bdTaskEvents builds the operation chain for one task: title, lifecycle, an
// optional alias set plus its certification, and an optional priority.
func bdTaskEvents(t testing.TB, taskID, title, status string, category protocol.StatusCategory,
	base int64, aliases []string, displayAlias string, priority *int32) []*gonostr.Event {
	t.Helper()

	titleEvent := bdOperation(t, taskID, base, protocol.Operation{
		Op: protocol.OpFieldSet, Field: "title", Value: mustJSON(t, title),
	})
	lifecycle := bdOperation(t, taskID, base+1, protocol.Operation{
		Op:      protocol.OpLifecycleTransition,
		Value:   mustJSON(t, materializer.LifecycleTransitionPayload{Status: status, StatusCategory: category}),
		Parents: []string{titleEvent.ID.Hex()},
	})
	events := []*gonostr.Event{titleEvent, lifecycle}
	parent := lifecycle.ID.Hex()

	if priority != nil {
		priorityEvent := bdOperation(t, taskID, base+2, protocol.Operation{
			Op: protocol.OpFieldSet, Field: "priority", Value: mustJSON(t, *priority),
			Parents: []string{parent},
		})
		events = append(events, priorityEvent)
		parent = priorityEvent.ID.Hex()
	}

	for index, alias := range aliases {
		aliasEvent := bdOperation(t, taskID, base+3+int64(index), protocol.Operation{
			Op: protocol.OpSetAdd, Field: "aliases", ElementID: alias,
			Value: mustJSON(t, alias), Parents: []string{parent},
		})
		events = append(events, aliasEvent)
		parent = aliasEvent.ID.Hex()
	}
	if displayAlias != "" {
		certify := bdOperation(t, taskID, base+20, protocol.Operation{
			Op: protocol.OpFieldSet, Field: "metadata/" + protocol.DisplayAliasMetadataKey,
			Value: mustJSON(t, displayAlias), Parents: []string{parent},
		})
		events = append(events, certify)
		parent = certify.ID.Hex()
	}
	return events
}

func int32Ptr(value int32) *int32 { return &value }

// seedIndex builds the shared fixture: one task with a certified display alias
// and a hierarchical alias, one closed task, and one pair sharing an ambiguous
// provisional alias.
func seedIndex(t testing.TB, complete bool) seededIndex {
	t.Helper()
	return seedIndexWithOrder(t, complete, false)
}

func seedIndexWithOrder(t testing.TB, complete, reversed bool) seededIndex {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := indexer.New(store, bdTestAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "bd-read-test"},
	})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}

	var events []*gonostr.Event
	events = append(events, bdTaskEvents(t, "task-alpha", "Alpha task", "open", protocol.StatusUnstarted,
		100, []string{"bd-a3f8", "bd-a3f8.1.1"}, "bd-a3f8", int32Ptr(1))...)
	events = append(events, bdTaskEvents(t, "task-beta", "Beta task", "closed", protocol.StatusCompleted,
		200, nil, "", int32Ptr(3))...)
	// Two tasks share one uncertified alias, so it must resolve ambiguously.
	events = append(events, bdTaskEvents(t, "task-gamma", "Gamma task", "open", protocol.StatusBacklog,
		300, []string{"bd-dupe"}, "", nil)...)
	events = append(events, bdTaskEvents(t, "task-delta", "Delta task", "in_progress", protocol.StatusStarted,
		400, []string{"bd-dupe"}, "", nil)...)

	if reversed {
		for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
			events[left], events[right] = events[right], events[left]
		}
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			store.Close()
			t.Fatal(err)
		}
		if _, err := idx.Ingest(context.Background(), indexer.SourceEnvelope{
			Relay: "wss://relay.example", Event: event, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: indexstore.RelayStreamOperations,
			FilterDigest: "bd-read", ScanGeneration: "bd-read", ReceivedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			store.Close()
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
	}
	if complete {
		key := indexstore.CursorKey{
			Relay: "wss://relay.example", Repository: bdTestRepository,
			Stream: indexstore.RelayStreamOperations, FilterDigest: "bd-read",
		}
		if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
			return tx.PutCoverage(context.Background(), indexstore.Coverage{
				Key: key, NetworkState: indexstore.CompletenessComplete,
				SemanticState: indexstore.CompletenessComplete, ScanGeneration: "bd-read",
				LowerBound: 0, UpperBound: 1000,
				Cursor: indexstore.RelayCursor{
					Key: key, ScanGeneration: "bd-read", LowerBound: 0, UpperBound: 1000,
					LastSuccessAt: time.Unix(1000, 0).UTC(),
				},
				ObservedAt: time.Unix(1000, 0).UTC(),
			})
		}); err != nil {
			store.Close()
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return seededIndex{path: path, env: map[string]string{
		"MANIFEST_REPO_ADDR": bdTestRepository,
		"MANIFEST_INDEX_DB":  path,
	}}
}

// runIn executes bd with the fixture's environment applied.
func (s seededIndex) run(t *testing.T, args ...string) invocation {
	t.Helper()
	for key, value := range s.env {
		t.Setenv(key, value)
	}
	// A bare temp directory keeps .manifest/.beads discovery out of the way;
	// configuration comes from the environment only.
	chdir(t, t.TempDir())
	return run(t, args...)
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
	chdir(t, t.TempDir())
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
