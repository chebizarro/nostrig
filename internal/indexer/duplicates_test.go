package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

func TestDuplicateReadServicesClassifyScorePaginateAndQualify(t *testing.T) {
	ctx := context.Background()
	_, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	putDuplicateTestTasks(t, store,
		duplicateTestTask{id: "a-mark", title: "Same exact title", duplicateOf: "b-target"},
		duplicateTestTask{id: "b-target", title: "Same exact title"},
		duplicateTestTask{id: "c-left", title: "Alpha beta gamma", completeness: indexstore.CompletenessBoundedIncomplete},
		duplicateTestTask{id: "d-right", title: "Alpha beta delta"},
		duplicateTestTask{id: "m-merge", title: "Merged source unique", status: "duplicate", category: protocol.StatusCanceled, duplicateOf: "b-target"},
		duplicateTestTask{id: "p-purged", title: "Same exact title", status: "purged", category: protocol.StatusCanceled},
	)
	putCompleteReadCoverage(t, store)

	first, err := ListTaskDuplicates(ctx, store, indexstore.DuplicateQuery{Repository: testRepository, TargetTaskID: "b-target", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Links) != 1 || first.Links[0].Source.Key.TaskID != "a-mark" || first.Links[0].Mode != DuplicateLinkMark || first.NextCursor == "" {
		t.Fatalf("first reverse page=%#v", first)
	}
	if !first.Evidence.Authoritative || first.Target.Key.TaskID != "b-target" {
		t.Fatalf("first reverse evidence/target=%#v", first)
	}
	second, err := ListTaskDuplicates(ctx, store, indexstore.DuplicateQuery{Repository: testRepository, TargetTaskID: "b-target", Limit: 1, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Links) != 1 || second.Links[0].Source.Key.TaskID != "m-merge" || second.Links[0].Mode != DuplicateLinkMerge || second.NextCursor != "" {
		t.Fatalf("second reverse page=%#v", second)
	}

	withoutLinked, err := FindTaskDuplicates(ctx, store, FindDuplicatesQuery{Repository: testRepository, ThresholdPPM: 1})
	if err != nil {
		t.Fatal(err)
	}
	if withoutLinked.Evidence.Authoritative || withoutLinked.Evidence.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("find evidence=%#v", withoutLinked.Evidence)
	}
	for _, pair := range withoutLinked.Pairs {
		if pair.Left.Key.TaskID == "a-mark" && pair.Right.Key.TaskID == "b-target" {
			t.Fatalf("directly linked pair was not excluded: %#v", pair)
		}
		if pair.Left.Key.TaskID == "p-purged" || pair.Right.Key.TaskID == "p-purged" {
			t.Fatalf("purged pair leaked: %#v", pair)
		}
	}

	withLinked, err := FindTaskDuplicates(ctx, store, FindDuplicatesQuery{Repository: testRepository, ThresholdPPM: 1, IncludeLinked: true, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(withLinked.Pairs) != 1 || withLinked.NextCursor == "" {
		t.Fatalf("first find page=%#v", withLinked)
	}
	firstPair := withLinked.Pairs[0]
	if firstPair.Left.Key.TaskID != "a-mark" || firstPair.Right.Key.TaskID != "b-target" || firstPair.ScorePPM != search.DuplicateScoreMaxPPM || firstPair.Classification != search.DuplicateExactTitle {
		t.Fatalf("first pair=%#v", firstPair)
	}
	next, err := FindTaskDuplicates(ctx, store, FindDuplicatesQuery{Repository: testRepository, ThresholdPPM: 1, IncludeLinked: true, Limit: 1, Cursor: withLinked.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Pairs) != 1 || next.Pairs[0].Left.Key.TaskID != "c-left" || next.Pairs[0].Right.Key.TaskID != "d-right" || next.Pairs[0].Classification != search.DuplicateLexical {
		t.Fatalf("second find page=%#v", next)
	}
	if _, err := FindTaskDuplicates(ctx, store, FindDuplicatesQuery{Repository: testRepository, ThresholdPPM: 2, IncludeLinked: true, Limit: 1, Cursor: withLinked.NextCursor}); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		t.Fatalf("changed-query cursor err=%v", err)
	}
}

func TestDuplicateScanLimitsFailWithoutPartialResults(t *testing.T) {
	ctx := context.Background()
	_, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	putDuplicateTestTasks(t, store,
		duplicateTestTask{id: "a", title: "common alpha"},
		duplicateTestTask{id: "b", title: "common beta"},
		duplicateTestTask{id: "c", title: "common gamma"},
	)
	query := FindDuplicatesQuery{Repository: testRepository, ThresholdPPM: 1, IncludeLinked: true}
	if result, err := findTaskDuplicatesWithLimits(ctx, store, query, duplicateScanLimits{Tasks: 2, Pairs: 10}); !errors.Is(err, indexstore.ErrDuplicateScanLimit) || len(result.Pairs) != 0 {
		t.Fatalf("task cap result=%#v err=%v", result, err)
	}
	if result, err := findTaskDuplicatesWithLimits(ctx, store, query, duplicateScanLimits{Tasks: 10, Pairs: 1}); !errors.Is(err, indexstore.ErrDuplicateScanLimit) || len(result.Pairs) != 0 {
		t.Fatalf("pair cap result=%#v err=%v", result, err)
	}
}

type duplicateTestTask struct {
	id           string
	title        string
	status       string
	category     protocol.StatusCategory
	duplicateOf  string
	completeness indexstore.Completeness
}

func putDuplicateTestTasks(t *testing.T, store indexstore.Store, tasks ...duplicateTestTask) {
	t.Helper()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: testRepository, GenerationID: liveGenerationID,
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory,
			InputSetDigest: indexstore.DigestBytes([]byte("duplicate-tests")), StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for _, task := range tasks {
			status, category := task.status, task.category
			if status == "" {
				status, category = "open", protocol.StatusUnstarted
			}
			completeness := task.completeness
			if completeness == "" {
				completeness = indexstore.CompletenessComplete
			}
			checkpoint := protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: testRepository,
				ProtocolVersion: "3", MaterializerVersion: "duplicate-test-v1",
				Frontier: []string{"event-" + task.id}, Task: protocol.TaskStateV3{ID: task.id, Repository: testRepository,
					Title: task.title, Status: status, StatusCategory: category, DuplicateOf: task.duplicateOf}}
			body, err := json.Marshal(checkpoint)
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: testRepository, TaskID: task.id},
				ProjectionGeneration: liveGenerationID, CheckpointJSON: body, Frontier: checkpoint.Frontier,
				MaterializerCompleteness: completeness, ProtocolVersion: "3", MaterializerVersion: "duplicate-test-v1"})
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, testRepository, liveGenerationID, "")
	}); err != nil {
		t.Fatal(err)
	}
}
