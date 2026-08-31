package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type staticPolicyProvider struct{ policy Policy }

func (p staticPolicyProvider) ResolveDependencyPolicy(context.Context, string) (Policy, error) {
	return p.policy, nil
}

func TestIndexStoreSourceDeterministicAcrossInsertionOrder(t *testing.T) {
	policy := mustPolicy(t)
	first, _ := seededGraphStore(t, "generation-1", false, "Task A", "")
	second, _ := seededGraphStore(t, "generation-1", true, "Task A", "")
	left, err := NewIndexStoreSource(first, staticPolicyProvider{policy}).Load(context.Background(), testRepository)
	if err != nil {
		t.Fatal(err)
	}
	right, err := NewIndexStoreSource(second, staticPolicyProvider{policy}).Load(context.Background(), testRepository)
	if err != nil {
		t.Fatal(err)
	}
	leftJSON, err := CanonicalSnapshotJSON(left)
	if err != nil {
		t.Fatal(err)
	}
	rightJSON, err := CanonicalSnapshotJSON(right)
	if err != nil {
		t.Fatal(err)
	}
	if string(leftJSON) != string(rightJSON) || left.SnapshotToken != right.SnapshotToken {
		t.Fatalf("permuted snapshots differ:\n%s\n%s", leftJSON, rightJSON)
	}
	if len(left.Tasks) != 2 || len(left.Edges) != 2 || left.Edges[0].TargetKind != TargetExternalCapability {
		t.Fatalf("unexpected graph: %#v", left)
	}
}

func TestIndexStoreSourceTokenSemantics(t *testing.T) {
	ctx := context.Background()
	policy := mustPolicy(t)
	store, records := seededGraphStore(t, "generation-1", false, "Task A", "")
	source := NewIndexStoreSource(store, staticPolicyProvider{policy})
	before, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}

	coverage := completeCoverage(time.Unix(1_900_000_100, 0).UTC())
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutCoverage(ctx, coverage); err != nil {
			return err
		}
		_, err := tx.ReplaceTaskProjection(ctx, records["task-a"], 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterBookkeeping, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if before.SnapshotToken != afterBookkeeping.SnapshotToken {
		t.Fatalf("bookkeeping changed snapshot token: %s vs %s", before.SnapshotToken, afterBookkeeping.SnapshotToken)
	}

	changed := taskRecord(t, "generation-1", "task-a", "Changed title", taskAEdges())
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(ctx, changed, 2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterSemanticChange, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if before.SnapshotToken == afterSemanticChange.SnapshotToken {
		t.Fatal("semantic task change did not change snapshot token")
	}

	changedPolicy := policy
	changedPolicy.CanceledTargetSatisfies = true
	changedPolicy.Revision = ""
	changedPolicy.Revision, err = policyRevision(changedPolicy)
	if err != nil {
		t.Fatal(err)
	}
	policyBound, err := NewIndexStoreSource(store, staticPolicyProvider{changedPolicy}).Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if afterSemanticChange.SnapshotToken == policyBound.SnapshotToken {
		t.Fatal("policy change did not change snapshot token")
	}
}

func TestIndexStoreSourceCompletenessAndActiveGeneration(t *testing.T) {
	ctx := context.Background()
	policy := mustPolicy(t)
	empty, err := indexsqlite.Open(ctx, t.TempDir()+"/empty.db", indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = empty.Close() })
	missing, err := NewIndexStoreSource(empty, staticPolicyProvider{policy}).Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if missing.Completeness != indexstore.CompletenessStale || missing.CompletenessReason != indexstore.ReasonProjectionUnavailable || missing.Tasks == nil || missing.Edges == nil {
		t.Fatalf("missing active generation snapshot = %#v", missing)
	}

	store, _ := seededGraphStore(t, "generation-1", false, "Task A", "")
	source := NewIndexStoreSource(store, staticPolicyProvider{policy})
	first, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	gap := indexstore.CoverageGap{
		ID: "gap-auth", Key: coverageKey(), Reason: indexstore.ReasonAuthorizationUnresolved,
		DetailsJSON: json.RawMessage(`{"event_id":"event-1"}`), ScanGeneration: "scan-1", OpenedAt: time.Unix(1_900_000_000, 0).UTC(),
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.OpenGap(ctx, gap) }); err != nil {
		t.Fatal(err)
	}
	incomplete, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if incomplete.Completeness != indexstore.CompletenessBoundedIncomplete || incomplete.CompletenessReason != gap.Reason || len(incomplete.Gaps) != 1 || incomplete.SnapshotToken == first.SnapshotToken {
		t.Fatalf("gap snapshot = %#v", incomplete)
	}

	if _, err := seedGeneration(t, store, "generation-2", true, "Task A generation 2", "generation-1"); err != nil {
		t.Fatal(err)
	}
	second, err := source.Load(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if second.GenerationID != "generation-2" || second.Tasks[0].State.Title != "Task A generation 2" || second.SnapshotToken == incomplete.SnapshotToken {
		t.Fatalf("active generation did not switch atomically: %#v", second)
	}
}

func TestIndexStoreSourcePropagatesTaskCompleteness(t *testing.T) {
	tests := []struct {
		name        string
		state       indexstore.Completeness
		missingSeed bool
		reason      indexstore.ReasonCode
	}{
		{name: "stale", state: indexstore.CompletenessStale, reason: indexstore.ReasonProjectionUnavailable},
		{name: "pending parents", state: indexstore.CompletenessPendingParents, reason: indexstore.ReasonMissingParent},
		{name: "bounded", state: indexstore.CompletenessBoundedIncomplete, reason: indexstore.ReasonMissingSeedProvenance},
		{name: "missing seed", state: indexstore.CompletenessComplete, missingSeed: true, reason: indexstore.ReasonMissingSeedProvenance},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, records := seededGraphStore(t, "generation-1", false, "Task A", "")
			record := records["task-a"]
			record.MaterializerCompleteness = test.state
			record.MissingSeedProvenance = test.missingSeed
			if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
				_, err := tx.ReplaceTaskProjection(context.Background(), record, 1)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			snapshot, err := NewIndexStoreSource(store, staticPolicyProvider{mustPolicy(t)}).Load(context.Background(), testRepository)
			if err != nil {
				t.Fatal(err)
			}
			wantState := test.state
			if test.missingSeed {
				wantState = indexstore.CompletenessBoundedIncomplete
			}
			if snapshot.Completeness != wantState || snapshot.CompletenessReason != test.reason {
				t.Fatalf("completeness = (%q, %q), want (%q, %q)", snapshot.Completeness, snapshot.CompletenessReason, wantState, test.reason)
			}
		})
	}
}

func TestIndexStoreSourceRequiresPolicyRulesForObservedRelations(t *testing.T) {
	store, _ := seededGraphStore(t, "generation-1", false, "Task A", "")
	_, err := NewIndexStoreSource(store, staticPolicyProvider{CompatibilityPolicyV1(testRepository)}).Load(context.Background(), testRepository)
	if err == nil {
		t.Fatal("graph with tracks relation unexpectedly loaded under compatibility policy")
	}
}

func TestIndexStoreSourceRejectsCorruptCheckpoint(t *testing.T) {
	store, records := seededGraphStore(t, "generation-1", false, "Task A", "")
	ctx := context.Background()
	corrupt := records["task-a"]
	corrupt.CheckpointJSON = json.RawMessage(`{"schema":"manifest.task-checkpoint.v3"}`)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(ctx, corrupt, 1)
		return err
	}); err != nil {
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("corrupt checkpoint write error = %v", err)
		}
		return
	}
	_, err := NewIndexStoreSource(store, staticPolicyProvider{mustPolicy(t)}).Load(ctx, testRepository)
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("corrupt checkpoint error = %v", err)
	}
}

func seededGraphStore(t testing.TB, generation string, reverse bool, title, expectedActive string) (*indexsqlite.Store, map[string]indexstore.TaskRecord) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), t.TempDir()+"/index.db", indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	records, err := seedGeneration(t, store, generation, reverse, title, expectedActive)
	if err != nil {
		t.Fatal(err)
	}
	return store, records
}

func seedGeneration(t testing.TB, store *indexsqlite.Store, generation string, reverse bool, title, expectedActive string) (map[string]indexstore.TaskRecord, error) {
	t.Helper()
	records := map[string]indexstore.TaskRecord{
		"task-a": taskRecord(t, generation, "task-a", title, taskAEdges()),
		"task-b": taskRecord(t, generation, "task-b", "Task B", nil),
	}
	order := []string{"task-a", "task-b"}
	if reverse {
		order = []string{"task-b", "task-a"}
	}
	ctx := context.Background()
	err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: testRepository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(1_900_000_000, 0).UTC(),
		}); err != nil {
			return err
		}
		for _, taskID := range order {
			if _, err := tx.ReplaceTaskProjection(ctx, records[taskID], 0); err != nil {
				return err
			}
		}
		if expectedActive == "" {
			if err := tx.PutCoverage(ctx, completeCoverage(time.Unix(1_900_000_000, 0).UTC())); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, testRepository, generation, expectedActive)
	})
	return records, err
}

func taskAEdges() []protocol.TaskDependency {
	return []protocol.TaskDependency{
		{EdgeID: "edge-external", Source: "task-a", Target: "external:forge:build", Type: "blocks", Metadata: json.RawMessage(`{"gate_id":"build"}`)},
		{EdgeID: "edge-tracks", Source: "task-a", Target: "task-b", Type: "tracks", Metadata: json.RawMessage(`{}`)},
	}
}

func taskRecord(t testing.TB, generation, taskID, title string, edges []protocol.TaskDependency) indexstore.TaskRecord {
	t.Helper()
	frontier := []string{}
	checkpoint := protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: testRepository,
		Policy: "policy", PolicyEventID: "policy-event", ProtocolVersion: "v3", MaterializerVersion: "m1",
		Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), CompatibilityRevision: "compatibility",
		Task: protocol.TaskStateV3{
			ID: taskID, Title: title, Status: "open", StatusCategory: protocol.StatusUnstarted,
			Repository: testRepository, Dependencies: edges,
		},
	}
	checkpointJSON, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: taskID}
	dependencies := make([]indexstore.DependencyRecord, 0, len(edges))
	for _, edge := range edges {
		edgeJSON, err := json.Marshal(edge)
		if err != nil {
			t.Fatal(err)
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{
			Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: edgeJSON,
		})
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: key, ProjectionGeneration: generation, CheckpointJSON: checkpointJSON,
		ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`), Frontier: frontier, Dependencies: dependencies,
		MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion:          "v3", MaterializerVersion: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func coverageKey() indexstore.CursorKey {
	return indexstore.CursorKey{
		Repository: testRepository, Relay: "wss://relay.example",
		Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("filter")),
	}
}

func completeCoverage(observedAt time.Time) indexstore.Coverage {
	key := coverageKey()
	return indexstore.Coverage{
		Key: key, NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
		ScanGeneration: "scan-1", Cursor: indexstore.RelayCursor{Key: key}, ObservedAt: observedAt,
	}
}
