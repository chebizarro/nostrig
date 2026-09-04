package indexer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	dependencyRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1:manifest"
	dependencyGeneration = "generation-a"
)

// edge names one dependency the fixture writes.
type edge struct{ source, target, id string }

func newDependencyStore(t *testing.T, generation string, tasks []string, edges []edge) *indexsqlite.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	outbound := map[string][]indexstore.DependencyRecord{}
	for _, e := range edges {
		body, err := json.Marshal(map[string]string{"edge_id": e.id, "source": e.source, "target": e.target, "type": "blocks"})
		if err != nil {
			t.Fatal(err)
		}
		outbound[e.source] = append(outbound[e.source], indexstore.DependencyRecord{
			Source: indexstore.TaskKey{Repository: dependencyRepository, TaskID: e.source},
			EdgeID: e.id, TargetTaskID: e.target, Type: "blocks", CanonicalJSON: body,
		})
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: dependencyRepository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		if err := tx.ActivateGeneration(ctx, dependencyRepository, generation, ""); err != nil {
			return err
		}
		for _, id := range tasks {
			state := protocol.TaskStateV3{
				ID: id, Repository: dependencyRepository, Title: id,
				Status: "todo", StatusCategory: protocol.StatusUnstarted,
			}
			checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
				Schema: protocol.SchemaTaskCheckpointV3, Repository: dependencyRepository,
				ProtocolVersion: "3", MaterializerVersion: "dependency-test", Task: state,
			})
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
				Key:                      indexstore.TaskKey{Repository: dependencyRepository, TaskID: id},
				ProjectionGeneration:     generation,
				CheckpointJSON:           checkpoint,
				Dependencies:             outbound[id],
				MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion:          "3", MaterializerVersion: "dependency-test",
			})
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func taskIDsOf(nodes []indexer.DependencyNode) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node.Key.TaskID)
	}
	return out
}

// The traversal is breadth-first over a canonical ordering, so two processes
// reading the same generation agree on every page. Without that a cursor would
// resume a boundary the next reader never drew.
func TestDependencyTraversalIsBreadthFirstAndCanonicallyOrdered(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a", "b", "c", "d"},
		[]edge{{"a", "c", "e-ac"}, {"a", "b", "e-ab"}, {"b", "d", "e-bd"}})
	result, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Direction: indexer.DependencyOutbound, MaxDepth: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDsOf(result.Nodes)); got != "[b c d]" {
		t.Fatalf("traversal order = %s, want depth then task id", got)
	}
	if result.Nodes[0].Depth != 1 || result.Nodes[2].Depth != 2 {
		t.Fatalf("depths = %d,%d", result.Nodes[0].Depth, result.Nodes[2].Depth)
	}
	if result.Proof.Completeness != indexstore.CompletenessComplete || result.Proof.GraphDigest == "" {
		t.Fatalf("proof = %+v", result.Proof)
	}
	// A digest that changed between two identical reads would make the proof
	// worthless as an equality check.
	repeat, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Direction: indexer.DependencyOutbound, MaxDepth: 4,
	})
	if err != nil || repeat.Proof.GraphDigest != result.Proof.GraphDigest {
		t.Fatalf("repeated traversal digest = %q err=%v", repeat.Proof.GraphDigest, err)
	}
}

// A cycle is one task reachable twice, not two tasks. Emitting it twice would
// let a caller count the same work twice; dropping the edge would hide that the
// cycle exists.
func TestDependencyTraversalReportsCyclesWithoutDuplicatingNodes(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a", "b", "c"},
		[]edge{{"a", "b", "e-ab"}, {"b", "c", "e-bc"}, {"c", "a", "e-ca"}})
	result, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Direction: indexer.DependencyOutbound, MaxDepth: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDsOf(result.Nodes)); got != "[b c]" {
		t.Fatalf("cyclic traversal emitted %s, want each task once", got)
	}
	if fmt.Sprint(result.Proof.CyclicTaskIDs) != "[a]" {
		t.Fatalf("cyclic tasks = %v, want the revisited root", result.Proof.CyclicTaskIDs)
	}
	if len(result.Edges) != 3 {
		t.Fatalf("the closing edge was dropped: %d edges", len(result.Edges))
	}
}

// An edge naming a task this generation has not projected is reported with the
// gap rather than dropped. A dropped edge makes an incomplete graph look
// settled.
func TestDependencyTraversalReportsMissingTargets(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a"}, []edge{{"a", "absent", "e-missing"}})
	result, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Direction: indexer.DependencyOutbound,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Edges) != 1 || result.Edges[0].TargetPresent {
		t.Fatalf("edges = %+v", result.Edges)
	}
	if fmt.Sprint(result.Proof.MissingTargetIDs) != "[absent]" {
		t.Fatalf("missing targets = %v", result.Proof.MissingTargetIDs)
	}
	if result.Proof.Completeness == indexstore.CompletenessComplete || result.Evidence.Authoritative {
		t.Fatal("a graph with a missing target was reported as settled")
	}
}

// Inbound traversal answers the other question -- what depends on this task --
// and every edge records which direction reached it.
func TestDependencyTraversalFollowsInboundEdges(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a", "b", "c"}, []edge{{"a", "c", "e-ac"}, {"b", "c", "e-bc"}})
	result, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "c", Direction: indexer.DependencyInbound, MaxDepth: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDsOf(result.Nodes)); got != "[a b]" {
		t.Fatalf("inbound traversal = %s", got)
	}
	for _, edge := range result.Edges {
		if edge.Direction != indexer.DependencyInbound {
			t.Fatalf("edge %s reported direction %q", edge.EdgeID, edge.Direction)
		}
	}
}

// The depth ceiling is reported rather than silently applied: a caller cannot
// tell a small graph from a truncated one otherwise.
func TestDependencyTraversalReportsItsDepthBound(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a", "b", "c"}, []edge{{"a", "b", "e-ab"}, {"b", "c", "e-bc"}})
	result, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Direction: indexer.DependencyOutbound, MaxDepth: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Proof.DepthLimited || result.Proof.Completeness == indexstore.CompletenessComplete {
		t.Fatalf("proof = %+v", result.Proof)
	}
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", MaxDepth: indexer.MaxDependencyGraphDepth + 1,
	}); !errors.Is(err, indexstore.ErrHierarchyDepthLimit) {
		t.Fatalf("an over-deep request was accepted: %v", err)
	}
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a", Limit: indexer.MaxDependencyGraphNodes + 1,
	}); !errors.Is(err, indexstore.ErrHierarchyNodeLimit) {
		t.Fatalf("an over-wide page was accepted: %v", err)
	}
}

// A cursor is generation- and query-bound. Resuming one against another
// generation, repository, or query would answer from a boundary that was never
// drawn for it.
func TestDependencyCursorsPageExactlyAndFailClosed(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration,
		[]string{"a", "b", "c", "d"},
		[]edge{{"a", "b", "e-ab"}, {"a", "c", "e-ac"}, {"a", "d", "e-ad"}})
	query := indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "a",
		Direction: indexer.DependencyOutbound, MaxDepth: 2, Limit: 2,
	}
	first, err := indexer.ReadTaskDependencies(context.Background(), store, query)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDsOf(first.Nodes)); got != "[b c]" || first.NextCursor == "" {
		t.Fatalf("first page = %s cursor=%q", got, first.NextCursor)
	}
	resumed := query
	resumed.Cursor = first.NextCursor
	second, err := indexer.ReadTaskDependencies(context.Background(), store, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDsOf(second.Nodes)); got != "[d]" || second.NextCursor != "" {
		t.Fatalf("second page = %s cursor=%q", got, second.NextCursor)
	}

	// A cursor from another query identity is refused rather than reinterpreted.
	other := query
	other.Direction = indexer.DependencyBoth
	other.Cursor = first.NextCursor
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, other); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		t.Fatalf("a cursor from another query was accepted: %v", err)
	}
	// So is a malformed one.
	malformed := query
	malformed.Cursor = "not-a-cursor"
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, malformed); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		t.Fatalf("a malformed cursor was accepted: %v", err)
	}
	// And a cursor issued against a generation that is no longer active.
	stale := query
	stale.Cursor = first.NextCursor
	activateSecondGeneration(t, store)
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, stale); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		t.Fatalf("a cursor from a replaced generation was accepted: %v", err)
	}
}

func activateSecondGeneration(t *testing.T, store *indexsqlite.Store) {
	t.Helper()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: dependencyRepository, GenerationID: "generation-b", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation-b")),
			StartedAt: time.Unix(2, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, dependencyRepository, "generation-b", dependencyGeneration)
	}); err != nil {
		t.Fatal(err)
	}
}

// An unresolvable root is not-found rather than an empty graph.
func TestDependencyTraversalRefusesAnUnknownRoot(t *testing.T) {
	store := newDependencyStore(t, dependencyGeneration, []string{"a"}, nil)
	if _, err := indexer.ReadTaskDependencies(context.Background(), store, indexer.DependencyGraphQuery{
		Repository: dependencyRepository, RootTaskID: "nonexistent",
	}); !errors.Is(err, indexstore.ErrRevisionNotFound) {
		t.Fatalf("an unknown root produced %v", err)
	}
}
