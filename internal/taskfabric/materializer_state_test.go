package taskfabric

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func TestJSONMaterializerStateRepositoryExactRoundTripCASAndCopies(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()),
		Config: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a1-test"},
		Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis, allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "legacy-revision")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.Store(context.Background(), "", state); err != nil {
		t.Fatal(err)
	}

	loaded, err := repository.Load(context.Background(), state.Repository, state.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := loaded.Restore()
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := restored.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.CompatibilityRevision != bundle.CompatibilityRevision || checkpoint.FrontierDigest != bundle.ResultCheckpoint.FrontierDigest {
		t.Fatalf("restored checkpoint differs: %#v", checkpoint)
	}

	loaded.CheckpointEvent.Tags[0][1] = "tampered"
	loaded.ReplayBasisJSON[0] = 'x'
	again, err := repository.Load(context.Background(), state.Repository, state.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if again.CheckpointEvent.Tags[0][1] == "tampered" || again.ReplayBasisJSON[0] == 'x' {
		t.Fatal("load returned aliased durable state")
	}

	err = repository.Store(context.Background(), "stale-checkpoint", state)
	var conflict *MaterializerStateConflictError
	if !errors.As(err, &conflict) || conflict.ActualCheckpointID != state.CheckpointID {
		t.Fatalf("stale CAS error=%v", err)
	}
}

func TestStoredMaterializerStateRejectsMissingOrCorruptBasis(t *testing.T) {
	state := StoredMaterializerState{Repository: "repo", TaskID: "task", CheckpointID: "checkpoint"}
	if _, err := state.Restore(); err == nil {
		t.Fatal("expected malformed state rejection")
	}

	repository, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Load(context.Background(), "missing", "task"); !errors.Is(err, ErrMaterializerStateNotFound) {
		t.Fatalf("missing state error=%v", err)
	}
}
