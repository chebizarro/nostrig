package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The environment contract for the child process that dies mid-fold.
const (
	crashChildEnv  = "MANIFEST_INDEXER_CRASH_CHILD"
	crashChildPath = "MANIFEST_INDEXER_CRASH_PATH"
)

// TestMain lets one test re-execute this binary as a child that is killed in
// the middle of a fold.
//
// A real process death is the only honest model. Injecting an error and
// returning it exercises the error path, which is a different thing: it still
// runs deferred cleanup, still closes the database handle, still lets SQLite
// finish its transaction bookkeeping. A crash does none of that, and the whole
// question is what the WAL and the generation discipline guarantee when nothing
// gets to clean up.
func TestMain(m *testing.M) {
	if os.Getenv(crashChildEnv) == "1" {
		runCrashChild()
		return
	}
	os.Exit(m.Run())
}

// runCrashChild seeds a corpus, starts a rebuild, and dies partway through the
// fold without unwinding.
func runCrashChild() {
	ctx := context.Background()
	path := os.Getenv(crashChildPath)
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "child open: %v\n", err)
		os.Exit(2)
	}
	engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "child new: %v\n", err)
		os.Exit(2)
	}
	if err := seedCrashCorpus(ctx, engine); err != nil {
		fmt.Fprintf(os.Stderr, "child seed: %v\n", err)
		os.Exit(2)
	}
	// A first rebuild so there is an active generation whose survival matters.
	if _, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		fmt.Fprintf(os.Stderr, "child first rebuild: %v\n", err)
		os.Exit(2)
	}
	// Now a second rebuild that dies after the staging generation has been
	// built but before activation commits. os.Exit runs no defers and gives
	// SQLite no chance to tidy up, which is the point.
	_, _ = engine.RebuildRepository(ctx, testRepository, RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
		BeforeActivation: func(context.Context, string) error {
			os.Exit(7)
			return nil
		},
	})
	fmt.Fprintln(os.Stderr, "child survived a rebuild it should have died in")
	os.Exit(2)
}

// seedCrashCorpus builds a corpus without any testing.T, because the child is a
// plain process rather than a test.
func seedCrashCorpus(ctx context.Context, engine *Indexer) error {
	for _, taskID := range []string{"task-crash-1", "task-crash-2", "task-crash-3"} {
		title, err := buildSignedOperation(10, taskID, protocol.OpFieldSet, "title", "seed")
		if err != nil {
			return err
		}
		lifecycle, err := buildSignedOperation(20, taskID, protocol.OpLifecycleTransition, "",
			materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted},
			title.ID.Hex())
		if err != nil {
			return err
		}
		for _, event := range []*gonostr.Event{title, lifecycle} {
			raw, marshalErr := json.Marshal(event)
			if marshalErr != nil {
				return marshalErr
			}
			if _, err := engine.Ingest(ctx, SourceEnvelope{
				Relay: "wss://relay.example", Event: event, Raw: raw,
				Encoding:       indexstore.RawEncodingCanonicalNostrJSON,
				Stream:         indexstore.RelayStreamOperations,
				FilterDigest:   indexstore.DigestBytes([]byte("crash-filter")),
				ScanGeneration: "scan-crash", ReceivedAt: time.Unix(1000, 0).UTC(),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildSignedOperation is signedOperation without the testing.T dependency.
func buildSignedOperation(createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) (*gonostr.Event, error) {
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		return nil, err
	}
	rawValue, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: testRepository, TaskID: taskID,
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), Parents: append([]string(nil), parents...),
		Field: field, Value: rawValue,
	}
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		return nil, err
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainTask.Topic()},
			{protocol.TagOp, string(op)},
			{protocol.TagAddress, testRepository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	if err := event.Sign([32]byte{1}); err != nil {
		return nil, err
	}
	return event, nil
}

// replayEnvelope re-presents a retained event to a fresh index.
func replayEnvelope(t *testing.T, record indexstore.ValidEventRecord) SourceEnvelope {
	t.Helper()
	var event gonostr.Event
	if err := json.Unmarshal(record.Raw, &event); err != nil {
		t.Fatal(err)
	}
	return SourceEnvelope{
		Relay: "wss://relay.example", Event: &event, Raw: record.Raw, Encoding: record.Encoding,
		Stream:         indexstore.RelayStreamOperations,
		FilterDigest:   indexstore.DigestBytes([]byte("crash-filter")),
		ScanGeneration: "scan-replay", ReceivedAt: time.Unix(1000, 0).UTC(),
	}
}

func sortStrings(values []string) { sort.Strings(values) }

// A process killed mid-fold leaves the previously active generation serving,
// and the next clean rebuild produces byte-identical projections to a fresh
// index built from the same events.
//
// This is the "silent drift is a real defect" test at the crash boundary: the
// only acceptable outcomes are "the fold committed atomically" and "the fold
// did not happen and rebuilds identically". A third outcome -- a partially
// applied fold that still serves -- is the defect.
func TestProcessKilledMidFoldRecoversWithoutDrift(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	path := filepath.Join(directory, "index.db")

	command := exec.Command(os.Args[0], "-test.run", "TestProcessKilledMidFoldRecoversWithoutDrift")
	command.Env = append(os.Environ(), crashChildEnv+"=1", crashChildPath+"="+path)
	output, err := command.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("child exit=%v (want 7)\n%s", err, output)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("the child left no index behind: %v", statErr)
	}

	// Reopen the file the child abandoned. This is the startup path after a
	// crash: WAL recovery happens here, inside Open.
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	defer store.Close()
	engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// What must have survived: every retained event and its evidence. The
	// crash-recovery contract calls these durable inputs, and losing one would
	// mean losing history that no rebuild could recover.
	survivors := retainedEventIDs(t, ctx, store, testRepository)
	if len(survivors) == 0 {
		t.Fatal("the crash lost every retained event")
	}
	// What must be serving: a complete generation, never a partial one.
	active := activeGenerationOf(t, ctx, engine, testRepository)
	if strings.TrimSpace(active) == "" {
		t.Fatal("no generation is active after the crash")
	}

	// A deep verification is the direct assertion: whatever is being served must
	// be exactly what the surviving corpus produces.
	report, err := engine.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify after crash: %v", err)
	}
	if !report.Clean() {
		t.Fatalf("the crash left drift between the served index and the corpus: %#v", report.Drift)
	}

	// And the stronger form: a fresh index built from the same events reaches
	// byte-identical projections.
	fresh := freshIndexFrom(t, ctx, store, testRepository)
	crashed := projectionFingerprint(t, ctx, store, testRepository, active)
	if crashed != fresh {
		t.Fatalf("post-crash projections differ from a fresh build:\n crashed %s\n fresh   %s", crashed, fresh)
	}
	if _, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatalf("a clean rebuild after the crash failed: %v", err)
	}
	after := projectionFingerprint(t, ctx, store, testRepository, activeGenerationOf(t, ctx, engine, testRepository))
	if after != fresh {
		t.Fatalf("rebuild after crash produced different projections:\n after %s\n fresh %s", after, fresh)
	}
}

// A failure between staging construction and activation must leave the previous
// generation serving, which is the same guarantee the crash relies on but
// asserted without a subprocess so it runs under -race cheaply.
func TestFailureBeforeActivationLeavesThePreviousGenerationServing(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-preactivation")
	first, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !first.Activated {
		t.Fatalf("first rebuild activated=%v err=%v", first.Activated, err)
	}
	before := projectionFingerprint(t, ctx, store, testRepository, first.Generation)

	abandoned := errors.New("abandoned before activation")
	second, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{
		Mode:             indexstore.RebuildFullHistory,
		BeforeActivation: func(context.Context, string) error { return abandoned },
	})
	if !errors.Is(err, abandoned) || second.Activated {
		t.Fatalf("second rebuild activated=%v err=%v", second.Activated, err)
	}
	if active := activeGenerationOf(t, ctx, engine, testRepository); active != first.Generation {
		t.Fatalf("active generation moved to %s, want the previous %s", active, first.Generation)
	}
	if after := projectionFingerprint(t, ctx, store, testRepository, first.Generation); after != before {
		t.Fatal("the abandoned rebuild changed what the previous generation serves")
	}
	// The abandoned staging generation is retained for inspection, not silently
	// swept: an operator investigating a crash needs to see what it built.
	var staging indexstore.GenerationRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		staging, found, e = tx.Generation(ctx, testRepository, second.Generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found || staging.Status != indexstore.GenerationStaging {
		t.Fatalf("staging generation=%+v found=%v, want it retained as staging", staging, found)
	}
}

// A contained fold panic must not be able to activate anything either.
func TestContainedFoldPanicLeavesTheServedGenerationIntact(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-panic")
	first, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !first.Activated {
		t.Fatalf("first rebuild activated=%v err=%v", first.Activated, err)
	}
	before := projectionFingerprint(t, ctx, store, testRepository, first.Generation)

	_, err = engine.RebuildRepository(ctx, testRepository, RebuildOptions{
		Mode:             indexstore.RebuildFullHistory,
		BeforeActivation: func(context.Context, string) error { panic("fold exploded") },
	})
	if !IsRepositoryFoldFailure(err) {
		t.Fatalf("err=%v, want a contained per-repository fold failure", err)
	}
	var foldPanic *FoldPanicError
	if !errors.As(err, &foldPanic) {
		t.Fatalf("err=%v, want a FoldPanicError", err)
	}
	if foldPanic.Repository != testRepository || len(foldPanic.Stack) == 0 {
		t.Fatalf("foldPanic=%+v, want the repository named and the stack retained", foldPanic)
	}
	if active := activeGenerationOf(t, ctx, engine, testRepository); active != first.Generation {
		t.Fatalf("a panicking rebuild activated %s over %s", active, first.Generation)
	}
	if after := projectionFingerprint(t, ctx, store, testRepository, first.Generation); after != before {
		t.Fatal("a panicking rebuild changed what the served generation holds")
	}
}

// retainedEventIDs is the durable-input survivor set.
func retainedEventIDs(t *testing.T, ctx context.Context, store indexstore.Store, repository string) []string {
	t.Helper()
	var ids []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		events, err := tx.ListValidEvents(ctx, repository, indexstore.ValidEventQuery{})
		if err != nil {
			return err
		}
		for _, event := range events {
			ids = append(ids, event.EventID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

// projectionFingerprint renders one generation's projections with
// generation-scoped metadata removed, so two generations built from the same
// corpus compare equal.
func projectionFingerprint(t *testing.T, ctx context.Context, store indexstore.Store, repository, generation string) string {
	t.Helper()
	var snapshot indexstore.RepositoryProjectionSnapshot
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		snapshot, err = tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	families, err := snapshotFamilies(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(families))
	for name := range families {
		names = append(names, name)
	}
	sortStrings(names)
	builder := strings.Builder{}
	for _, name := range names {
		builder.WriteString(name)
		builder.WriteString("=")
		builder.WriteString(indexstore.DigestBytes(families[name]))
		builder.WriteString(";")
	}
	// Tasks are compared through their own digests, which the snapshot carries.
	for _, task := range snapshot.Tasks {
		builder.WriteString("task:")
		builder.WriteString(task.Key.TaskID)
		builder.WriteString("=")
		builder.WriteString(task.SnapshotDigest)
		builder.WriteString("/")
		builder.WriteString(task.FrontierDigest)
		builder.WriteString(";")
	}
	return builder.String()
}

// freshIndexFrom replays the surviving corpus into a brand new index and
// returns its projection fingerprint.
func freshIndexFrom(t *testing.T, ctx context.Context, source indexstore.Store, repository string) string {
	t.Helper()
	var events []indexstore.ValidEventRecord
	if err := source.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		events, err = tx.ListValidEvents(ctx, repository, indexstore.ValidEventQuery{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fresh, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "fresh.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	engine, err := New(fresh, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if _, err := engine.Ingest(ctx, replayEnvelope(t, event)); err != nil {
			t.Fatalf("replay %s: %v", event.EventID, err)
		}
	}
	if _, err := engine.RebuildRepository(ctx, repository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	return projectionFingerprint(t, ctx, fresh, repository, activeGenerationOf(t, ctx, engine, repository))
}
