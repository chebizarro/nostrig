package sqlite

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/storetest"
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
