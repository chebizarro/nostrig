package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestIndexStoreHierarchyCoordinatorValidatesAndReserves(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/index.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := protocol.TaskStateV3{ID: "root", Repository: "repo", IssueType: "epic", Aliases: []string{"bd-a1b2c3d4"}, Metadata: map[string]string{protocol.DisplayAliasMetadataKey: "bd-a1b2c3d4"}}
	child := protocol.TaskStateV3{ID: "child", Repository: "repo", IssueType: "epic", ParentID: "root"}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		generation := indexstore.GenerationRecord{Repository: "repo", GenerationID: "generation", Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation"))}
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		for _, state := range []protocol.TaskStateV3{root, child} {
			if _, err := tx.ReplaceTaskProjection(ctx, hierarchyCoordinatorRecord(t, "generation", state), 0); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, "repo", "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	coordinator := IndexStoreHierarchyCoordinator{Store: store}
	result, err := coordinator.PrepareHierarchyMutation(ctx, HierarchyMutationRequest{
		Repository: "repo", TaskID: "new", ParentIdentifier: "bd-a1b2c3d4",
		AllocateDisplayID: true, AllocationID: "command",
	})
	if err != nil || result.ParentTaskID != "root" || result.ParentRevision == "" || result.DisplayReservation == nil || result.DisplayReservation.Alias != "bd-a1b2c3d4.1" {
		t.Fatalf("coordinated hierarchy result=%#v err=%v", result, err)
	}
	retry, err := coordinator.PrepareHierarchyMutation(ctx, HierarchyMutationRequest{
		Repository: "repo", TaskID: "new", ParentIdentifier: "root", AllocateDisplayID: true, AllocationID: "command",
	})
	if err != nil || retry.DisplayReservation == nil || retry.DisplayReservation.Alias != result.DisplayReservation.Alias {
		t.Fatalf("retry result=%#v err=%v", retry, err)
	}
	if _, err := coordinator.PrepareHierarchyMutation(ctx, HierarchyMutationRequest{Repository: "repo", TaskID: "root", ParentIdentifier: "child"}); !errors.Is(err, indexstore.ErrHierarchyCycle) {
		t.Fatalf("cycle preflight error=%v", err)
	}
	if _, err := coordinator.PrepareHierarchyMutation(ctx, HierarchyMutationRequest{Repository: "repo", TaskID: "new", ParentIdentifier: "missing"}); !errors.Is(err, indexstore.ErrHierarchyInvalid) {
		t.Fatalf("missing parent preflight error=%v", err)
	}
}

func hierarchyCoordinatorRecord(t *testing.T, generation string, state protocol.TaskStateV3) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository, ProtocolVersion: "3", MaterializerVersion: "test", Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID}, ProjectionGeneration: generation,
		CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}
