package taskfabric

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func TestMutationExecutorDoesNotACKBeforeOperationQuorumAndResumes(t *testing.T) {
	bundle, config, authorization := testPlannedMutationBundle(t)
	now := time.Now().UTC().Truncate(time.Second)
	journal, state, record := testMutationRecoveryState(t, bundle, now)
	publisher := newFakeOrderedPublisher()
	publisher.blockStage = nip34.PublicationStageOperation
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: state, Handler: &Handler{}, Config: config,
		Authorization: authorization, Now: func() time.Time { return now },
	}
	stopped, response, err := executor.Run(context.Background(), record)
	if err == nil || response != nil {
		t.Fatalf("below-quorum mutation ACKed: response=%#v err=%v", response, err)
	}
	if stopped.Phase != CommandBundlePrepared || len(publisher.published) != 0 {
		t.Fatalf("below-quorum state=%s published=%v", stopped.Phase, publisher.published)
	}
	if _, err := state.Load(context.Background(), bundle.Repository, bundle.TaskID); !errors.Is(err, ErrMaterializerStateNotFound) {
		t.Fatalf("materializer advanced before operation quorum: %v", err)
	}

	publisher.blockStage = ""
	advanced, response, err := executor.Run(context.Background(), stopped)
	if err != nil || response == nil || advanced.Phase != CommandAuxiliaryQuorum {
		t.Fatalf("resume phase=%v response=%#v err=%v", advanced.Phase, response, err)
	}
	operationPublishes := 0
	for _, stage := range publisher.published {
		if stage == nip34.PublicationStageOperation {
			operationPublishes++
		}
	}
	if operationPublishes != len(bundle.Operations) {
		t.Fatalf("operation publishes=%d want=%d", operationPublishes, len(bundle.Operations))
	}
}

func TestMutationExecutorRecordsReconciliationStopBeforeCheckpoint(t *testing.T) {
	bundle, config, authorization := testPlannedMutationBundle(t)
	bundle.ExpectedSnapshotDigest = "prepared-checkpoint-does-not-match"
	now := time.Now().UTC().Truncate(time.Second)
	journal, state, record := testMutationRecoveryState(t, bundle, now)
	publisher := newFakeOrderedPublisher()
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: state, Handler: &Handler{}, Config: config,
		Authorization: authorization, Now: func() time.Time { return now },
	}
	stopped, response, err := executor.Run(context.Background(), record)
	var reconcile *ReconciliationRequiredError
	if !errors.As(err, &reconcile) || response != nil {
		t.Fatalf("mismatch response=%#v err=%v", response, err)
	}
	if stopped.Phase != CommandOperationsQuorum {
		t.Fatalf("mismatch stopped at %s", stopped.Phase)
	}
	pending, err := journal.Pending()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%#v err=%v", pending, err)
	}
	if pending[0].WorkflowError == nil || pending[0].WorkflowError.Code != reconciliationRequiredCode {
		t.Fatalf("workflow error=%#v", pending[0].WorkflowError)
	}
	if publisher.quorum[nip34.PublicationStageCheckpoint] || publisher.quorum[nip34.PublicationStageCompatibility] {
		t.Fatalf("later stage published after reconciliation stop: %#v", publisher.quorum)
	}
	if _, err := state.Load(context.Background(), bundle.Repository, bundle.TaskID); !errors.Is(err, ErrMaterializerStateNotFound) {
		t.Fatalf("mismatched state was persisted: %v", err)
	}
}

func testMutationRecoveryState(t *testing.T, bundle *MutationBundle, now time.Time) (*CommandJournal, MaterializerStateRepository, *CommandRecord) {
	t.Helper()
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "journal.json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	command := testMutationCommand(t, now)
	record, _, err := journal.Begin(command, command, false, now)
	if err != nil {
		t.Fatal(err)
	}
	record, err = journal.SaveBundle(record.EventID, bundle, now)
	if err != nil {
		t.Fatal(err)
	}
	return journal, state, record
}
