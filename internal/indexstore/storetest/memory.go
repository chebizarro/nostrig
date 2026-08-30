package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func runMemoryContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("memory-projection-contract", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		record := memoryRecord(t, "generation-memory")
		generation := indexstore.GenerationRecord{Repository: record.Key.Repository, GenerationID: record.ProjectionGeneration, Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: "memory", StartedAt: time.Unix(1, 0)}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			_, err := tx.ReplaceMemoryProjection(ctx, record, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			got, found, err := tx.Memory(ctx, record.Key, record.ProjectionGeneration)
			if err != nil || !found {
				return err
			}
			if got.ProjectionDigest != record.ProjectionDigest || got.RowRevision != 1 {
				t.Fatalf("memory read: %#v", got)
			}
			listed, err := tx.ListMemories(ctx, record.ProjectionGeneration, indexstore.MemoryQuery{Repository: record.Key.Repository, Scopes: []protocol.MemoryScope{protocol.MemoryScopePersonal}, Tags: []string{"memory", "test"}, Search: "contract"})
			if err != nil || len(listed) != 1 {
				t.Fatalf("memory list count=%d err=%v", len(listed), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		err := store.Write(ctx, func(tx indexstore.WriteTx) error { _, err := tx.ReplaceMemoryProjection(ctx, record, 0); return err })
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("memory CAS error=%v", err)
		}
	})
}

func memoryRecord(t *testing.T, generation string) indexstore.MemoryRecord {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":memory-contract"
	payload := protocol.MemoryAppendPayload{Key: "contract/key", Scope: protocol.MemoryScopePersonal, Owner: owner}
	memoryID, err := protocol.MemoryID(repository, payload)
	if err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	winner := strings.Repeat("d", 64)
	snapshot := protocol.MemorySnapshotV1{Schema: protocol.SchemaMemorySnapshotV1, Repository: repository,
		Policy: "30910:" + strings.Repeat("b", 64) + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		MemoryID: memoryID, Key: payload.Key, Scope: payload.Scope, Owner: owner, Title: "Memory contract", Body: "Store contract",
		Tags: []string{"memory", "test"}, Sensitivity: protocol.MemorySensitivityInternal,
		CreatedAt: 1, UpdatedAt: 1, WinnerEventID: winner, Frontier: []string{winner},
		Completeness: protocol.MemoryCompletenessComplete}
	snapshot.FrontierDigest = protocol.FrontierDigest(snapshot.Frontier)
	snapshot.StateDigest, err = protocol.MemorySnapshotStateDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalMemoryRecord(indexstore.MemoryRecord{Key: indexstore.MemoryKey{Repository: repository, MemoryID: memoryID}, ProjectionGeneration: generation, Snapshot: snapshot, Frontier: snapshot.Frontier, Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	return record
}
