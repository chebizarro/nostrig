package indexer

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestDuplicateQueryDigestDifferenceFailsRebuildComparison(t *testing.T) {
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task"}
	active := indexstore.TaskRecord{Key: key, QueryDigest: "duplicate-link-a", ProjectionRevision: "same"}
	staging := active
	staging.QueryDigest = "duplicate-link-b"
	comparison := compareTaskProjection(key, active, true, staging, true)
	if comparison.Equivalent || comparison.Active.QueryDigest != active.QueryDigest || comparison.Staging.QueryDigest != staging.QueryDigest {
		t.Fatalf("duplicate query digest comparison=%#v", comparison)
	}
}

type corruptProjectionStore struct {
	indexstore.Store
	generation string
}

func (s corruptProjectionStore) View(ctx context.Context, fn func(indexstore.ReadTx) error) error {
	return s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		return fn(corruptProjectionReadTx{ReadTx: tx, generation: s.generation})
	})
}

type corruptProjectionReadTx struct {
	indexstore.ReadTx
	generation string
}

func (tx corruptProjectionReadTx) Task(ctx context.Context, key indexstore.TaskKey, generation string) (indexstore.TaskRecord, bool, error) {
	record, found, err := tx.ReadTx.Task(ctx, key, generation)
	if err == nil && found && generation == tx.generation {
		record.ProjectionRevision = "injected-corruption"
	}
	return record, found, err
}

func TestIdenticalInputDigestRejectsProjectionNondeterminism(t *testing.T) {
	indexer, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, indexer, "task-integrity")
	first, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !first.Activated {
		t.Fatalf("first rebuild activated=%v err=%v", first.Activated, err)
	}
	wrapped, err := New(corruptProjectionStore{Store: store, generation: first.Generation}, &testAuthorizer{result: allowAuthorization()}, nil,
		Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := wrapped.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) || second.Activated {
		t.Fatalf("second activated=%v err=%v", second.Activated, err)
	}
	var active string
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		active, found, err = tx.ActiveGeneration(context.Background(), testRepository)
		if err == nil && !found {
			t.Error("active generation missing")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active != first.Generation {
		t.Fatalf("active=%s want=%s", active, first.Generation)
	}
}

func TestRebuildInterruptionPreservesActiveGeneration(t *testing.T) {
	indexer, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, _, before := seedPublishableTask(t, indexer, "task-crash")
	var activeBefore string
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		activeBefore, found, err = tx.ActiveGeneration(context.Background(), testRepository)
		if err == nil && !found {
			t.Fatal("active generation missing")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{
		Mode:             indexstore.RebuildFullHistory,
		BeforeActivation: func(context.Context, string) error { return context.Canceled },
	})
	if !errors.Is(err, context.Canceled) || result.Activated {
		t.Fatalf("activated=%v err=%v", result.Activated, err)
	}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(context.Background(), testRepository)
		if err != nil {
			return err
		}
		if !found || active != activeBefore {
			t.Errorf("active=%s want=%s", active, activeBefore)
		}
		staging, found, err := tx.Generation(context.Background(), testRepository, result.Generation)
		if err == nil && (!found || staging.Status != indexstore.GenerationStaging) {
			t.Errorf("staging=%#v found=%v", staging, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after, found, err := indexer.Task(context.Background(), before.Key)
	if err != nil || !found || after.ProjectionRevision != before.ProjectionRevision {
		t.Fatalf("active projection changed: found=%v err=%v before=%s after=%s", found, err, before.ProjectionRevision, after.ProjectionRevision)
	}
}

func TestRebuildTailCatchUpIncludesConcurrentLiveIngestion(t *testing.T) {
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, lifecycle, _ := seedPublishableTask(t, indexer, "task-tail")
	later := signedOperation(t, 30, "task-tail", protocol.OpFieldSet, "description", "tail", lifecycle.ID.Hex())
	var expected indexstore.TaskRecord
	result, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
		BeforeActivation: func(ctx context.Context, _ string) error {
			if _, err := indexer.Ingest(ctx, envelope(t, later, "wss://relay.example")); err != nil {
				return err
			}
			var found bool
			var err error
			expected, found, err = indexer.Task(ctx, indexstore.TaskKey{Repository: testRepository, TaskID: "task-tail"})
			if err == nil && !found {
				return errors.New("tail projection missing")
			}
			return err
		},
	})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v", result.Activated, err)
	}
	if result.InputWatermark == 0 {
		t.Fatal("final watermark is zero")
	}
	actual, found, err := indexer.Task(context.Background(), expected.Key)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	assertProjectionBytesEqual(t, expected, actual)
}

func TestFullHistoryAndExactBasisRebuildAreEquivalent(t *testing.T) {
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, lifecycle, _ := seedPublishableTask(t, indexer, "task-exact-rebuild")
	create := signedCommentOperation(t, 22, "task-exact-rebuild", protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		Body: "before checkpoint", Format: protocol.CommentFormatPlain,
	}, lifecycle.ID.Hex())
	if _, err := indexer.Ingest(context.Background(), envelope(t, create, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	checkpointTask, found, err := indexer.Task(context.Background(), indexstore.TaskKey{Repository: testRepository, TaskID: "task-exact-rebuild"})
	if err != nil || !found {
		t.Fatalf("checkpoint task found=%v err=%v", found, err)
	}
	checkpoint := signedCheckpointFromTask(t, checkpointTask, 25, 8)
	if _, err := indexer.Ingest(context.Background(), envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	later := signedCommentOperation(t, 30, "task-exact-rebuild", protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "after checkpoint", Format: protocol.CommentFormatPlain,
	}, create.ID.Hex())
	if _, err := indexer.Ingest(context.Background(), envelope(t, later, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	full, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !full.Activated {
		t.Fatalf("full activated=%v err=%v", full.Activated, err)
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-exact-rebuild"}
	fullTask, _, err := indexer.Task(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	exact, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildExactCheckpointBasis})
	if err != nil || !exact.Activated {
		t.Fatalf("exact activated=%v err=%v", exact.Activated, err)
	}
	exactTask, _, err := indexer.Task(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	assertProjectionBytesEqual(t, fullTask, exactTask)
	if len(exact.Comparisons) != 1 || !exact.Comparisons[0].Equivalent {
		t.Fatalf("comparisons=%#v", exact.Comparisons)
	}
}

func TestPendingParentsSurviveStoreReopenAndRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rebuild.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	authorizer := &testAuthorizer{result: allowAuthorization()}
	options := Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"}}
	first, err := New(store, authorizer, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	_, lifecycle, _ := seedPublishableTask(t, first, "task-pending-reopen")
	missing := signedOperation(t, 30, "task-pending-reopen", protocol.OpFieldSet, "description", "missing", lifecycle.ID.Hex())
	child := signedOperation(t, 40, "task-pending-reopen", protocol.OpFieldSet, "owner", "alice", missing.ID.Hex())
	if result, err := first.Ingest(context.Background(), envelope(t, child, "wss://relay.example")); err != nil || result.Status != IngestPendingParent {
		t.Fatalf("pending status=%s err=%v", result.Status, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	reopened, err := New(store, authorizer, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	result, err := reopened.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v", result.Activated, err)
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-pending-reopen"}
	pending, err := reopened.Pending(context.Background(), key)
	if err != nil || len(pending) != 1 || pending[0].EventID != child.ID.Hex() {
		t.Fatalf("pending=%#v err=%v", pending, err)
	}
	task, found, err := reopened.Task(context.Background(), key)
	if err != nil || !found || task.MaterializerCompleteness != indexstore.CompletenessPendingParents {
		t.Fatalf("task found=%v completeness=%s err=%v", found, task.MaterializerCompleteness, err)
	}
}

func TestRebuildExcludesDeniedAndUnresolvedInputsButPreservesGaps(t *testing.T) {
	authorizer := &testAuthorizer{result: denyAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)
	denied := signedOperation(t, 10, "task-denied-rebuild", protocol.OpFieldSet, "title", "denied")
	if _, err := indexer.Ingest(context.Background(), envelope(t, denied, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	authorizer.set(unresolvedTestAuthorization(), nil)
	unresolved := signedOperation(t, 11, "task-unresolved-rebuild", protocol.OpFieldSet, "title", "unresolved")
	if _, err := indexer.Ingest(context.Background(), envelope(t, unresolved, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	result, err := indexer.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v", result.Activated, err)
	}
	for _, taskID := range []string{"task-denied-rebuild", "task-unresolved-rebuild"} {
		if _, found, err := indexer.Task(context.Background(), indexstore.TaskKey{Repository: testRepository, TaskID: taskID}); err != nil || found {
			t.Fatalf("excluded task %s found=%v err=%v", taskID, found, err)
		}
	}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		evidence, err := tx.AuthorizationEvidence(context.Background(), denied.ID.Hex())
		if err != nil {
			return err
		}
		if len(evidence) != 1 || evidence[0].Resolution != indexstore.AuthorizationDenied {
			t.Errorf("denial evidence=%#v", evidence)
		}
		gaps, err := tx.OpenGaps(context.Background(), testRepository)
		if err != nil {
			return err
		}
		found := false
		for _, gap := range gaps {
			if gap.Reason == indexstore.ReasonAuthorizationUnresolved {
				found = true
			}
		}
		if !found {
			t.Errorf("authorization gap was lost: %#v", gaps)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPhase0RelayCheckpointRebuildConvergesWithIncrementalIngestion(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	incremental, _ := newTestIndexer(t, authorizer, nil, nil)
	title := signedOperation(t, 10, "task-acceptance", protocol.OpFieldSet, "title", "acceptance")
	lifecycle := signedLifecycle(t, 20, "task-acceptance", title.ID.Hex())
	description := signedOperation(t, 30, "task-acceptance", protocol.OpFieldSet, "description", "body", lifecycle.ID.Hex())
	owner := signedOperation(t, 40, "task-acceptance", protocol.OpFieldSet, "owner", "alice", description.ID.Hex())
	for _, event := range []*gonostr.Event{title, lifecycle, description, owner} {
		if _, err := incremental.Ingest(context.Background(), envelope(t, event, "wss://relay-a.example")); err != nil {
			t.Fatal(err)
		}
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-acceptance"}
	want, found, err := incremental.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("incremental task found=%v err=%v", found, err)
	}
	checkpoint := signedCheckpointFromTask(t, want, 50, 9)

	relay := &fakeRelaySource{backfill: func(request BackfillRequest) (BackfillResult, error) {
		var events []*gonostr.Event
		if request.Query.Stream == indexstore.RelayStreamCheckpoints {
			events = []*gonostr.Event{checkpoint}
		} else {
			// Deliberately child-first and duplicated across relay observations.
			events = []*gonostr.Event{owner, lifecycle, title, description, owner}
		}
		envelopes := make([]SourceEnvelope, len(events))
		for index, event := range events {
			envelopes[index] = SourceEnvelope{Event: event}
		}
		return BackfillResult{Events: envelopes}, nil
	}}
	rebuilt, _ := newTestIndexer(t, authorizer, relay, nil)
	operations, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	checkpoints, err := CheckpointFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := rebuilt.RebuildRepository(context.Background(), testRepository, RebuildOptions{
		Mode: indexstore.RebuildAuto,
		Streams: []RepositoryStream{
			{Repository: testRepository, Relay: "wss://relay-a.example", Query: operations, LowerBound: 1, UpperBound: 100, ScanGeneration: "acceptance-ops"},
			{Repository: testRepository, Relay: "wss://relay-a.example", Query: checkpoints, LowerBound: 1, UpperBound: 100, ScanGeneration: "acceptance-checkpoints"},
		},
	})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v", result.Activated, err)
	}
	got, found, err := rebuilt.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("rebuilt task found=%v err=%v", found, err)
	}
	assertProjectionBytesEqual(t, want, got)
	coverage, err := rebuilt.Coverage(context.Background(), testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if coverage.State != indexstore.CompletenessComplete || len(coverage.OpenGaps) != 0 {
		t.Fatalf("coverage=%s gaps=%#v", coverage.State, coverage.OpenGaps)
	}
}

func assertProjectionBytesEqual(t *testing.T, expected, actual indexstore.TaskRecord) {
	t.Helper()
	for name, pair := range map[string][2][]byte{
		"checkpoint": {expected.CheckpointJSON, actual.CheckpointJSON},
		"basis":      {expected.ReplayBasisJSON, actual.ReplayBasisJSON},
	} {
		if !bytes.Equal(pair[0], pair[1]) {
			t.Errorf("%s bytes differ", name)
		}
	}
	if expected.ProjectionRevision != actual.ProjectionRevision || expected.ConflictsDigest != actual.ConflictsDigest ||
		expected.FrontierDigest != actual.FrontierDigest || expected.DependenciesDigest != actual.DependenciesDigest || expected.PendingDigest != actual.PendingDigest ||
		expected.CommentsDigest != actual.CommentsDigest || expected.CommentRevisionsDigest != actual.CommentRevisionsDigest ||
		expected.QueryDigest != actual.QueryDigest || expected.MaterializerCompleteness != actual.MaterializerCompleteness ||
		expected.MissingSeedProvenance != actual.MissingSeedProvenance {
		t.Errorf("projection digests differ:\nexpected=%#v\nactual=%#v", projectionComparison(expected, true), projectionComparison(actual, true))
	}
}
