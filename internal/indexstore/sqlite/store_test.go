package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/storetest"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestStoreConformance(t *testing.T) {
	storetest.Run(t, func(tb testing.TB) indexstore.Store {
		tb.Helper()
		store, err := Open(context.Background(), tb.TempDir()+"/index.db", Options{Synchronous: SynchronousFull})
		if err != nil {
			tb.Fatal(err)
		}
		return store
	})
}

func TestOpenReadOnlyRequiresExistingDatabaseAndRejectsWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	writer, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = reader.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: "repo", GenerationID: "generation", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("input")), StartedAt: time.Unix(1, 0).UTC(),
		})
	})
	if err == nil {
		t.Fatal("read-only store accepted a write")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	if store, err := OpenReadOnly(ctx, missing, Options{}); err == nil {
		store.Close()
		t.Fatal("read-only open created a missing database")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database was created: %v", err)
	}
}

func TestIntegrityCheck(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CheckIntegrity(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryProjectionSnapshotRejectsMismatchedEdgeJSON(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	generation := indexstore.GenerationRecord{
		Repository: "repo", GenerationID: "generation-1", Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("inputs")),
	}
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
	edge := protocol.TaskDependency{EdgeID: "edge-1", Source: key.TaskID, Target: "task-2", Type: "tracks", Metadata: json.RawMessage(`{}`)}
	edgeJSON, err := json.Marshal(edge)
	if err != nil {
		t.Fatal(err)
	}
	record := minimalTask(key, generation.GenerationID, "value")
	record.Dependencies = []indexstore.DependencyRecord{{
		Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: edgeJSON,
	}}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		_, err := tx.ReplaceTaskProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_dependencies SET edge_json=? WHERE edge_id=?`, []byte(`{"edge_id":"edge-1","source":"task-1","target":"other","type":"tracks"}`), edge.EdgeID); err != nil {
		t.Fatal(err)
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.RepositoryProjectionSnapshot(ctx, "repo", generation.GenerationID)
		return err
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("snapshot error = %v, want integrity violation", err)
	}
}

func TestIntegrityCheckWithActiveProjection(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	generation := indexstore.GenerationRecord{
		Repository: "repo", GenerationID: "generation-1", Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("inputs")),
	}
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, minimalTask(key, generation.GenerationID, "value"), 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, generation.Repository, generation.GenerationID, "")
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckIntegrity(ctx); err != nil {
		t.Fatal(err)
	}
}
