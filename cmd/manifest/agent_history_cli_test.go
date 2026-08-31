package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

var cliHistoryRepository = "30617:" + strings.Repeat("a", 64) + ":manifest/cli-history"

type cliHistoryFixture struct {
	path       string
	events     []*gonostr.Event
	firstEvent string
}

func TestIndexedTaskCLIEnvelopesTextAndQueryCountParity(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)

	showOutput, err := runHistoryCLI(t, "task", "show", "task-one", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	var show taskShowEnvelope
	if err := json.Unmarshal([]byte(showOutput), &show); err != nil {
		t.Fatal(err)
	}
	if show.Schema != "nostrig.task-show.v1" || show.Task.ID != "task-one" || !show.Evidence.Authoritative ||
		len(show.Dependencies) != 1 || len(show.Comments) != 1 || show.ProjectionRevision == "" || show.Compatibility.Task.ID != "task-one" {
		t.Fatalf("show envelope=%#v", show)
	}
	showText, err := runHistoryCLI(t, "task", "show", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.Contains(showText, "task\ttask-one\topen") || !strings.Contains(showText, "dependency\tedge-one") || !strings.Contains(showText, "comment\t") {
		t.Fatalf("show text=%q err=%v", showText, err)
	}

	listOutput, err := runHistoryCLI(t, "task", "list", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository,
		"--status", "open", "--label", "blue", "--sort", "title", "--limit", "1")
	if err != nil {
		t.Fatal(err)
	}
	var list taskListEnvelope
	if err := json.Unmarshal([]byte(listOutput), &list); err != nil {
		t.Fatal(err)
	}
	if list.Schema != "nostrig.task-list.v1" || list.Count != 1 || len(list.Tasks) != 1 || list.Tasks[0].Task.ID != "task-one" || !list.Evidence.Authoritative {
		t.Fatalf("list=%#v", list)
	}
	countOutput, err := runHistoryCLI(t, "task", "list", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository,
		"--status", "open", "--label", "blue", "--count")
	if err != nil {
		t.Fatal(err)
	}
	var count taskCountEnvelope
	if err := json.Unmarshal([]byte(countOutput), &count); err != nil {
		t.Fatal(err)
	}
	if count.Schema != "nostrig.task-count.v1" || count.Count != uint64(list.Count) || !count.Evidence.Authoritative {
		t.Fatalf("count=%#v list=%#v", count, list)
	}
	countText, err := runHistoryCLI(t, "task", "list", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--label", "blue", "--count")
	if err != nil || countText != "1\n" {
		t.Fatalf("count text=%q err=%v", countText, err)
	}

	searchOutput, err := runHistoryCLI(t, "task", "search", "needle", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--label", "blue")
	if err != nil {
		t.Fatal(err)
	}
	var search taskSearchEnvelope
	if err := json.Unmarshal([]byte(searchOutput), &search); err != nil {
		t.Fatal(err)
	}
	if search.Schema != "nostrig.task-search.v1" || !search.Evidence.Authoritative || len(search.Hits) != 1 ||
		search.Hits[0].Task.Task.ID != "task-one" || search.Hits[0].Score <= 0 || len(search.Hits[0].MatchedFields) == 0 {
		t.Fatalf("search=%#v", search)
	}
	searchText, err := runHistoryCLI(t, "task", "search", "needle", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.HasPrefix(searchText, "score\ttask_id\tstatus\tprojection_revision\ttitle\tsnippet\n") || !strings.Contains(searchText, "task-one") {
		t.Fatalf("search text=%q err=%v", searchText, err)
	}
}

func TestIndexedTaskCLIUsesWorkspaceDefaultsAndExplicitOverrides(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)
	root := filepath.Dir(fixture.path)
	_, err := workspace.Initialize(root, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: cliHistoryRepository,
		Relays: []string{"wss://relay.example"}, IndexPath: filepath.Base(fixture.path),
	}, workspace.InitOptions{InitializeIndex: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	t.Setenv("MANIFEST_REPO_ADDR", "")
	t.Setenv("MANIFEST_INDEX_DB", "")

	output, err := runHistoryCLI(t, "task", "list", "--json", "--status", "open")
	if err != nil {
		t.Fatal(err)
	}
	var list taskListEnvelope
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count == 0 || !list.Evidence.Authoritative || list.Evidence.Repository != cliHistoryRepository {
		t.Fatalf("workspace list=%#v", list)
	}

	override := seedCLIHistoryIndex(t, true)
	output, err = runHistoryCLI(t, "task", "show", "task-one", "--json", "--index-db", override.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.Contains(output, `"authoritative":true`) {
		t.Fatalf("explicit override output=%q err=%v", output, err)
	}
}

func TestIndexedTaskCLIIncompleteTextIsQualified(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, false)
	list, err := runHistoryCLI(t, "task", "list", "--allow-incomplete", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.HasPrefix(list, "# generation=") || !strings.Contains(list, "authoritative=false\n") {
		t.Fatalf("incomplete list=%q err=%v", list, err)
	}
	count, err := runHistoryCLI(t, "task", "list", "--count", "--allow-incomplete", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.HasPrefix(count, "# generation=") || !strings.HasSuffix(count, "4\n") {
		t.Fatalf("incomplete count=%q err=%v", count, err)
	}
}

func TestIndexedTaskCLIDuplicateReadsAndThresholdValidation(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)

	reverseOutput, err := runHistoryCLI(t, "task", "duplicates", "task-one", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	var reverse taskDuplicatesEnvelope
	if err := json.Unmarshal([]byte(reverseOutput), &reverse); err != nil {
		t.Fatal(err)
	}
	if reverse.Schema != "nostrig.task-duplicates.v1" || !reverse.Evidence.Authoritative || reverse.Key.TaskID != "task-one" ||
		len(reverse.Duplicates) != 1 || reverse.Duplicates[0].Mode != indexer.DuplicateLinkMark || reverse.Duplicates[0].SourceTaskID != "task-three" {
		t.Fatalf("reverse=%#v", reverse)
	}
	reverseText, err := runHistoryCLI(t, "task", "duplicates", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.HasPrefix(reverseText, "mode\tsource_task_id\ttarget_task_id\tstatus\tprojection_revision\ttitle\n") || !strings.Contains(reverseText, "mark\ttask-three\ttask-one") {
		t.Fatalf("reverse text=%q err=%v", reverseText, err)
	}

	findOutput, err := runHistoryCLI(t, "task", "find-duplicates", "--threshold", "1", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	var found taskFindDuplicatesEnvelope
	if err := json.Unmarshal([]byte(findOutput), &found); err != nil {
		t.Fatal(err)
	}
	if found.Schema != "nostrig.task-find-duplicates.v1" || found.ScoringVersion == "" || found.ThresholdPPM != 1_000_000 || !found.Evidence.Authoritative ||
		len(found.Pairs) != 1 || found.Pairs[0].Left.Task.ID != "task-four" || found.Pairs[0].Right.Task.ID != "task-one" || found.Pairs[0].Classification != "exact_title" {
		t.Fatalf("find=%#v", found)
	}
	findText, err := runHistoryCLI(t, "task", "find-duplicates", "--threshold", "1.000000", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.HasPrefix(findText, "score_ppm\tclassification\tleft_task_id\tright_task_id\tleft_title\tright_title\n") || !strings.Contains(findText, "1000000\texact_title\ttask-four\ttask-one") {
		t.Fatalf("find text=%q err=%v", findText, err)
	}

	for _, threshold := range []string{"", "0", "1.000001", ".75", "0.", "0.1234567", "1e-1", "NaN", "75%", "+0.5", "-0.5"} {
		_, err := runHistoryCLI(t, "task", "find-duplicates", "--threshold", threshold, "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
		if commandErrorExitCode(err) != exitUsage {
			t.Errorf("threshold %q exit=%d err=%v", threshold, commandErrorExitCode(err), err)
		}
	}
	_, err = runHistoryCLI(t, "task", "find-duplicates", "--cursor", "not-a-cursor", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("find cursor exit=%d err=%v", commandErrorExitCode(err), err)
	}
	if commandErrorExitCode(indexstore.ErrDuplicateScanLimit) != exitIncomplete {
		t.Fatalf("scan-limit exit=%d", commandErrorExitCode(indexstore.ErrDuplicateScanLimit))
	}

	incomplete := seedCLIHistoryIndex(t, false)
	_, err = runHistoryCLI(t, "task", "find-duplicates", "--index-db", incomplete.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitIncomplete || !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("incomplete find exit=%d err=%v", commandErrorExitCode(err), err)
	}
	allowed, err := runHistoryCLI(t, "task", "find-duplicates", "--json", "--allow-incomplete", "--index-db", incomplete.path, "--repo-addr", cliHistoryRepository)
	if err != nil || !strings.Contains(allowed, `"authoritative":false`) {
		t.Fatalf("allowed incomplete find=%q err=%v", allowed, err)
	}
}

func TestIndexedTaskCLIHistoryRevisionDiffAndStableErrors(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)

	historyOutput, err := runHistoryCLI(t, "task", "history", "task-one", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--limit", "50")
	if err != nil {
		t.Fatal(err)
	}
	var timeline taskHistoryEnvelope
	if err := json.Unmarshal([]byte(historyOutput), &timeline); err != nil {
		t.Fatal(err)
	}
	foundConflict := false
	for _, entry := range timeline.Entries {
		foundConflict = foundConflict || len(entry.Conflicts) != 0
	}
	if timeline.Schema != "nostrig.task-history.v1" || !timeline.ReadEvidence.Authoritative || len(timeline.Entries) < 6 || !foundConflict {
		t.Fatalf("history=%#v", timeline)
	}
	historyText, err := runHistoryCLI(t, "task", "history", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--limit", "50")
	if err != nil || !strings.HasPrefix(historyText, "created_at\tevent_id\tactor\toperation\tdisposition\teffect\tchanged_paths\n") || !strings.Contains(historyText, "conflict\t") {
		t.Fatalf("history text=%q err=%v", historyText, err)
	}

	diffOutput, err := runHistoryCLI(t, "task", "diff", "task-one", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository,
		"--from-rev", fixture.firstEvent, "--to-rev", "active")
	if err != nil {
		t.Fatal(err)
	}
	var diff taskDiffEnvelope
	if err := json.Unmarshal([]byte(diffOutput), &diff); err != nil {
		t.Fatal(err)
	}
	if diff.Schema != "nostrig.task-diff.v1" || len(diff.Diffs) == 0 || !diff.From.Evidence.Exact || !diff.To.Evidence.Exact {
		t.Fatalf("diff=%#v", diff)
	}
	diffText, err := runHistoryCLI(t, "task", "diff", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository,
		"--from-rev", "event:"+fixture.firstEvent, "--to-rev", "active")
	if err != nil || !(strings.Contains(diffText, "+\t") || strings.Contains(diffText, "~\t") || strings.Contains(diffText, "!\t")) {
		t.Fatalf("diff text=%q err=%v", diffText, err)
	}

	_, err = runHistoryCLI(t, "task", "diff", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--from-rev", "active")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("invalid selector combination exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "diff", "task-one", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--local-vs-relay", "--from-rev", "")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("relay selector exclusion exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "show", "absent", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitNotFound {
		t.Fatalf("not-found exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "list", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository, "--cursor", "not-a-cursor")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("cursor exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "list", "--repo-addr", cliHistoryRepository, "--count")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("legacy rich flag exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "search", "!!!", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("empty lexical query exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHistoryCLI(t, "task", "history", "task-one", "--limit", "501", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("history limit exit=%d err=%v", commandErrorExitCode(err), err)
	}

	incomplete := seedCLIHistoryIndex(t, false)
	_, err = runHistoryCLI(t, "task", "show", "task-one", "--index-db", incomplete.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitIncomplete || !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("incomplete exit=%d err=%v", commandErrorExitCode(err), err)
	}
	allowed, err := runHistoryCLI(t, "task", "show", "task-one", "--json", "--index-db", incomplete.path, "--repo-addr", cliHistoryRepository, "--allow-incomplete")
	if err != nil || !strings.Contains(allowed, `"authoritative":false`) {
		t.Fatalf("allowed incomplete=%q err=%v", allowed, err)
	}
}

func TestIndexedTaskFilterAndSelectorParsing(t *testing.T) {
	query, err := buildIndexedTaskQuery(cliHistoryRepository, []string{"task-one"}, indexedTaskFilterOptions{
		statuses: []string{"open"}, statusCategories: []string{"unstarted"}, assignee: "alice", priorities: []int32{2},
		issueTypes: []string{"bug"}, queue: "backlog", parents: []string{"root"}, labels: []string{"blue", "urgent"}, labelAny: []string{"p1", "p2"},
		createdAfter: "1970-01-01T00:00:10Z", createdBefore: "20", updatedAfter: "30", updatedBefore: "40",
		dueAfter: "50", dueBefore: "60", includeDeleted: true, limit: 25, cursor: "opaque", sort: "priority", desc: true,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if query.Repository != cliHistoryRepository || len(query.TaskIDs) != 1 || len(query.StatusCategories) != 1 || query.StatusCategories[0] != protocol.StatusUnstarted ||
		len(query.Priorities) != 1 || query.Priorities[0] != 2 || query.CreatedAt.Min == nil || *query.CreatedAt.Min != 10 || query.DueAt.Max == nil || *query.DueAt.Max != 60 ||
		query.Sort != indexstore.TaskSortPriority || query.Direction != indexstore.SortDescending || !query.IncludeDeleted || query.Limit != 25 || query.Cursor != "opaque" {
		t.Fatalf("query=%#v", query)
	}
	frontierID, projectionID := strings.Repeat("1", 64), strings.Repeat("2", 64)
	frontier, err := parseRevisionSelector("frontier:" + frontierID)
	if err != nil || frontier.Kind != "frontier" || len(frontier.Frontier) != 1 {
		t.Fatalf("frontier=%#v err=%v", frontier, err)
	}
	projection, err := parseRevisionSelector("projection:" + projectionID)
	if err != nil || projection.Kind != "projection" || projection.ProjectionRevision != projectionID {
		t.Fatalf("projection=%#v err=%v", projection, err)
	}
}

func TestTaskCLILocalRelayDiffIsQualifiedAndDoesNotMutateIndex(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)
	before, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	oldSource, oldNow := newTaskRelaySource, taskCommandNow
	newTaskRelaySource = func() indexer.RelaySource { return &cliHistoryRelaySource{events: fixture.events} }
	taskCommandNow = func() time.Time { return time.Unix(1000, 0).UTC() }
	t.Cleanup(func() { newTaskRelaySource, taskCommandNow = oldSource, oldNow })

	output, err := runHistoryCLI(t, "task", "diff", "task-one", "--json", "--index-db", fixture.path, "--repo-addr", cliHistoryRepository,
		"--local-vs-relay", "--relay", "wss://relay.example")
	if err != nil {
		t.Fatal(err)
	}
	var envelope taskDiffEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.task-diff.v1" || envelope.RelayEvidence == nil || !envelope.RelayEvidence.Authoritative || len(envelope.Diffs) != 0 {
		t.Fatalf("relay diff=%#v", envelope)
	}
	after, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("local-vs-relay CLI mutated the local index")
	}
}

func runHistoryCLI(t testing.TB, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return output.String(), err
}

func seedCLIHistoryIndex(t testing.TB, complete bool) cliHistoryFixture {
	t.Helper()
	path := t.TempDir() + "/history.db"
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := indexer.New(store, cliHistoryAuthorizer{}, nil, indexer.Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "cli-history-test"}})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}

	title := cliHistoryOperation(t, "task-one", 10, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Needle task"`)})
	lifecycle := cliHistoryOperation(t, "task-one", 20, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}), Parents: []string{title.ID.Hex()}})
	descriptionWinner := cliHistoryOperation(t, "task-one", 40, protocol.Operation{Op: protocol.OpFieldSet, Field: "description", Value: json.RawMessage(`"needle authoritative description"`), Parents: []string{lifecycle.ID.Hex()}})
	descriptionLoser := cliHistoryOperation(t, "task-one", 30, protocol.Operation{Op: protocol.OpFieldSet, Field: "description", Value: json.RawMessage(`"losing description"`), Parents: []string{lifecycle.ID.Hex()}})
	label := cliHistoryOperation(t, "task-one", 50, protocol.Operation{Op: protocol.OpSetAdd, Field: "labels", ElementID: "blue", Value: json.RawMessage(`"blue"`), Parents: []string{descriptionWinner.ID.Hex()}})
	edge := protocol.DependencyEdge{ID: "edge-one", Source: "task-one", Target: "task-two", Type: "blocks"}
	dependency := cliHistoryOperation(t, "task-one", 60, protocol.Operation{Op: protocol.OpDependencyAdd, Edge: &edge, Parents: []string{label.ID.Hex()}})
	comment := cliHistoryOperation(t, "task-one", 70, protocol.Operation{Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
		Value: mustCLIJSON(t, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "needle comment", Format: protocol.CommentFormatPlain}), Parents: []string{dependency.ID.Hex()}})
	otherTitle := cliHistoryOperation(t, "task-two", 15, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Other task"`)})
	otherLifecycle := cliHistoryOperation(t, "task-two", 25, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "closed", StatusCategory: protocol.StatusCompleted}), Parents: []string{otherTitle.ID.Hex()}})
	duplicateTitle := cliHistoryOperation(t, "task-three", 12, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Marked duplicate task"`)})
	duplicateLifecycle := cliHistoryOperation(t, "task-three", 22, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}), Parents: []string{duplicateTitle.ID.Hex()}})
	duplicateMark := cliHistoryOperation(t, "task-three", 32, protocol.Operation{Op: protocol.OpFieldSet, Field: "duplicate_of", Value: json.RawMessage(`"task-one"`), Parents: []string{duplicateLifecycle.ID.Hex()}})
	exactTitle := cliHistoryOperation(t, "task-four", 14, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Needle task"`)})
	exactLifecycle := cliHistoryOperation(t, "task-four", 24, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}), Parents: []string{exactTitle.ID.Hex()}})
	events := []*gonostr.Event{title, lifecycle, descriptionWinner, descriptionLoser, label, dependency, comment, otherTitle, otherLifecycle,
		duplicateTitle, duplicateLifecycle, duplicateMark, exactTitle, exactLifecycle}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			store.Close()
			t.Fatal(err)
		}
		_, err = idx.Ingest(context.Background(), indexer.SourceEnvelope{Relay: "wss://relay.example", Event: event, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: indexstore.RelayStreamOperations, FilterDigest: "cli-history", ScanGeneration: "cli-history", ReceivedAt: time.Unix(100, 0).UTC()})
		if err != nil {
			store.Close()
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
	}
	if complete {
		key := indexstore.CursorKey{Relay: "wss://relay.example", Repository: cliHistoryRepository, Stream: indexstore.RelayStreamOperations, FilterDigest: "cli-history"}
		if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
			return tx.PutCoverage(context.Background(), indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
				SemanticState: indexstore.CompletenessComplete, ScanGeneration: "cli-history", LowerBound: 0, UpperBound: 1000,
				Cursor: indexstore.RelayCursor{Key: key, ScanGeneration: "cli-history", LowerBound: 0, UpperBound: 1000, LastSuccessAt: time.Unix(1000, 0).UTC()}, ObservedAt: time.Unix(1000, 0).UTC()})
		}); err != nil {
			store.Close()
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return cliHistoryFixture{path: path, events: events[:7], firstEvent: title.ID.Hex()}
}

func cliHistoryOperation(t testing.TB, taskID string, createdAt int64, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, cliHistoryRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation.Schema = protocol.SchemaOperationV1
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository, operation.TaskID = cliHistoryRepository, taskID
	operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + policyD
	operation.PolicyEventID = strings.Repeat("c", 64)
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content), Tags: gonostr.Tags{
		{protocol.TagSchema, operation.Schema}, {protocol.TagTopic, operation.Domain.Topic()}, {protocol.TagOp, string(operation.Op)},
		{protocol.TagAddress, operation.Repository}, {protocol.TagAddress, operation.Policy},
	}}
	secret := [32]byte{byte(createdAt)}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func mustCLIJSON(t testing.TB, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type cliHistoryAuthorizer struct{}

func (cliHistoryAuthorizer) result() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}}
}
func (a cliHistoryAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}
func (a cliHistoryAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

type cliHistoryRelaySource struct{ events []*gonostr.Event }

func (s *cliHistoryRelaySource) Backfill(_ context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	result := indexer.BackfillResult{Events: []indexer.SourceEnvelope{}, Session: indexer.RelaySessionResult{Relay: request.Relay,
		Repository: request.Repository, Stream: request.Query.Stream, FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
		LowerBound: request.LowerBound, UpperBound: request.UpperBound, CompletedAt: time.Unix(1000, 0).UTC()}}
	if request.Query.Stream != indexstore.RelayStreamOperations {
		return result, nil
	}
	for _, event := range s.events {
		if int64(event.CreatedAt) < request.LowerBound || request.UpperBound != 0 && int64(event.CreatedAt) > request.UpperBound {
			continue
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return result, err
		}
		copyEvent := *event
		result.Events = append(result.Events, indexer.SourceEnvelope{Relay: request.Relay, Event: &copyEvent, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: request.Query.Stream, FilterDigest: request.Query.Digest,
			ScanGeneration: request.ScanGeneration, ReceivedAt: time.Unix(1000, 0).UTC()})
	}
	return result, nil
}
func (*cliHistoryRelaySource) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	return nil, fmt.Errorf("subscriptions are not used by CLI history tests")
}

var _ indexer.RelaySource = (*cliHistoryRelaySource)(nil)
