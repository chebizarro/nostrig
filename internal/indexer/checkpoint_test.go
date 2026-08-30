package indexer

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func signedCheckpointFromTask(t *testing.T, task indexstore.TaskRecord, createdAt int64, secretByte byte) *gonostr.Event {
	t.Helper()
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		t.Fatal(err)
	}
	event := localCheckpointEvent(checkpoint)
	event.ID = gonostr.ZeroID
	event.PubKey = gonostr.PubKey{}
	event.Sig = [64]byte{}
	event.CreatedAt = gonostr.Timestamp(createdAt)
	secret := [32]byte{secretByte}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func seedPublishableTask(t *testing.T, indexer *Indexer, taskID string) (*gonostr.Event, *gonostr.Event, indexstore.TaskRecord) {
	t.Helper()
	title := signedOperation(t, 10, taskID, protocol.OpFieldSet, "title", "seed")
	lifecycle := signedLifecycle(t, 20, taskID, title.ID.Hex())
	for _, event := range []*gonostr.Event{title, lifecycle} {
		if _, err := indexer.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
			t.Fatal(err)
		}
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: taskID}
	task, found, err := indexer.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	return title, lifecycle, task
}

func TestCheckpointSelectionExactBasisBeatsNewerRemoteOnly(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	target, store := newTestIndexer(t, authorizer, nil, nil)
	title, lifecycle, oldTask := seedPublishableTask(t, target, "task-checkpoint-rank")
	exact := signedCheckpointFromTask(t, oldTask, 30, 4)
	if result, err := target.Ingest(context.Background(), envelope(t, exact, "wss://relay.example")); err != nil || result.Disposition != indexstore.DispositionCheckpointSelected {
		t.Fatalf("exact result=%#v err=%v", result, err)
	}

	source, _ := newTestIndexer(t, authorizer, nil, nil)
	for _, event := range []*gonostr.Event{title, lifecycle} {
		if _, err := source.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
			t.Fatal(err)
		}
	}
	later := signedOperation(t, 25, "task-checkpoint-rank", protocol.OpFieldSet, "description", "newer", lifecycle.ID.Hex())
	if _, err := source.Ingest(context.Background(), envelope(t, later, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	newerTask, _, err := source.Task(context.Background(), indexstore.TaskKey{Repository: testRepository, TaskID: "task-checkpoint-rank"})
	if err != nil {
		t.Fatal(err)
	}
	remote := signedCheckpointFromTask(t, newerTask, 40, 5)
	if _, err := target.Ingest(context.Background(), envelope(t, remote, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-checkpoint-rank"}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		candidates, err := tx.ListCheckpointCandidates(context.Background(), key)
		if err != nil {
			return err
		}
		if len(candidates) != 2 {
			t.Fatalf("candidates=%d", len(candidates))
		}
		winner := ""
		for _, candidate := range candidates {
			if candidate.SelectionReason == "" {
				winner = candidate.EventID
			}
			if candidate.EventID == exact.ID.Hex() && candidate.SeedQuality != indexstore.SeedQualityExactBasis {
				t.Errorf("exact candidate quality=%s", candidate.SeedQuality)
			}
			if candidate.EventID == remote.ID.Hex() && candidate.SeedQuality != indexstore.SeedQualityCheckpointOnly {
				t.Errorf("remote quality=%s", candidate.SeedQuality)
			}
		}
		if winner != exact.ID.Hex() {
			t.Errorf("winner=%s want=%s", winner, exact.ID.Hex())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointOnlyRestorationRemainsBoundedAndTieBreaksByID(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	source, _ := newTestIndexer(t, authorizer, nil, nil)
	_, _, task := seedPublishableTask(t, source, "task-checkpoint-only")
	left := signedCheckpointFromTask(t, task, 50, 6)
	right := signedCheckpointFromTask(t, task, 50, 7)
	target, store := newTestIndexer(t, authorizer, nil, nil)
	for _, event := range []*gonostr.Event{left, right} {
		if _, err := target.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
			t.Fatal(err)
		}
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-checkpoint-only"}
	projected, found, err := target.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	if projected.MaterializerCompleteness != indexstore.CompletenessBoundedIncomplete || !projected.MissingSeedProvenance {
		t.Fatalf("completeness=%s missing_seed=%v", projected.MaterializerCompleteness, projected.MissingSeedProvenance)
	}
	comments, commentsFound, err := target.Comments(context.Background(), key, indexstore.CommentQuery{})
	if err != nil || !commentsFound || comments.Completeness != indexstore.CompletenessBoundedIncomplete || !comments.MissingSeedProvenance || len(comments.Comments) != 0 {
		t.Fatalf("bounded comment view=%#v found=%v err=%v", comments, commentsFound, err)
	}
	ids := []string{left.ID.Hex(), right.ID.Hex()}
	sort.Strings(ids)
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		candidates, err := tx.ListCheckpointCandidates(context.Background(), key)
		if err != nil {
			return err
		}
		winner := ""
		for _, candidate := range candidates {
			if candidate.SelectionReason == "" {
				winner = candidate.EventID
			}
		}
		if winner != ids[1] {
			t.Errorf("tie winner=%s want=%s", winner, ids[1])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := target.RebuildRepository(context.Background(), testRepository, RebuildOptions{Mode: indexstore.RebuildCheckpointOnly})
	if err != nil || !result.Activated {
		t.Fatalf("rebuild activated=%v err=%v", result.Activated, err)
	}
	projected, found, err = target.Task(context.Background(), key)
	if err != nil || !found || projected.MaterializerCompleteness != indexstore.CompletenessBoundedIncomplete || !projected.MissingSeedProvenance {
		t.Fatalf("rebuilt task=%#v found=%v err=%v", projected, found, err)
	}
	coverage, err := target.Coverage(context.Background(), testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if coverage.State != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("coverage=%s", coverage.State)
	}
}
