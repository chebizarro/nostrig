package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func runQueryContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("typed-query-count-search", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		generation := generation("repo", "query-generation")
		priorityOne, priorityTwo := int32(1), int32(2)
		created10, created20 := int64(10), int64(20)
		first := queryTaskRecord(t, generation.GenerationID, protocol.TaskStateV3{
			ID: "task-a", Repository: "repo", Title: "Needle needle", Description: "details",
			Status: "Open", StatusCategory: protocol.StatusUnstarted, Assignee: "bob", Priority: &priorityTwo,
			IssueType: "bug", Labels: []string{"red", "blue", "green"}, CreatedAt: &created10,
		}, "")
		second := queryTaskRecord(t, generation.GenerationID, protocol.TaskStateV3{
			ID: "task-b", Repository: "repo", Title: "Second", Status: "done",
			StatusCategory: protocol.StatusCompleted, Assignee: "alice", Priority: &priorityOne,
			IssueType: "task", Labels: []string{"blue", "green"}, CreatedAt: &created20,
		}, "needle in a comment")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			for _, record := range []indexstore.TaskRecord{second, first} {
				if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		query := indexstore.TaskQuery{Repository: "repo", Statuses: []string{"OPEN"}, Assignees: []string{"bob"}, Priorities: []int32{2},
			IssueTypes: []string{"bug"}, Labels: indexstore.StringSetPredicate{All: []string{"red", "blue"}, Any: []string{"green"}}, Limit: 1}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.QueryTasks(ctx, generation.GenerationID, query)
			if err != nil || len(page.Tasks) != 1 || page.Tasks[0].Key.TaskID != "task-a" {
				return fmt.Errorf("query page=%#v err=%w", page, err)
			}
			count, err := tx.CountTasks(ctx, generation.GenerationID, query)
			if err != nil || count != 1 {
				return fmt.Errorf("query count=%d err=%w", count, err)
			}
			search, err := tx.SearchTasks(ctx, generation.GenerationID, indexstore.SearchQuery{Text: "needle", Filter: indexstore.TaskQuery{Repository: "repo"}})
			if err != nil || len(search.Hits) != 2 || search.Hits[0].Task.Key.TaskID != "task-a" || search.Hits[0].Score <= search.Hits[1].Score {
				return fmt.Errorf("search=%#v err=%w", search, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("duplicate-reverse-and-candidate-scan", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		firstGeneration := generation("repo", "duplicates-one")
		secondGeneration := generation("repo", "duplicates-two")
		deletedAt := int64(99)
		records := []indexstore.TaskRecord{
			queryTaskRecord(t, firstGeneration.GenerationID, protocol.TaskStateV3{ID: "target", Repository: "repo", Title: "canonical target"}, ""),
			queryTaskRecord(t, firstGeneration.GenerationID, protocol.TaskStateV3{ID: "source-a", Repository: "repo", Title: "alpha beta", DuplicateOf: "target"}, ""),
			queryTaskRecord(t, firstGeneration.GenerationID, protocol.TaskStateV3{ID: "source-b", Repository: "repo", Title: "beta alpha", DuplicateOf: "target"}, ""),
			queryTaskRecord(t, firstGeneration.GenerationID, protocol.TaskStateV3{ID: "source-c", Repository: "repo", Title: "deleted duplicate", DuplicateOf: "target", DeletedAt: &deletedAt}, ""),
			queryTaskRecord(t, firstGeneration.GenerationID, protocol.TaskStateV3{ID: "unrelated", Repository: "repo", Title: "other task"}, ""),
		}
		isolated := queryTaskRecord(t, secondGeneration.GenerationID, protocol.TaskStateV3{ID: "generation-only", Repository: "repo", Title: "isolated"}, "")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, firstGeneration); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, secondGeneration); err != nil {
				return err
			}
			for _, record := range records {
				if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceTaskProjection(ctx, isolated, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			first, err := tx.ListDuplicates(ctx, firstGeneration.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target", Limit: 1})
			if err != nil || first.Target.Key.TaskID != "target" || len(first.Links) != 1 || first.Links[0].Source.Key.TaskID != "source-a" || first.NextCursor == "" {
				return fmt.Errorf("first duplicate page=%#v err=%w", first, err)
			}
			second, err := tx.ListDuplicates(ctx, firstGeneration.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target", Limit: 1, Cursor: first.NextCursor})
			if err != nil || len(second.Links) != 1 || second.Links[0].Source.Key.TaskID != "source-b" || second.NextCursor != "" {
				return fmt.Errorf("second duplicate page=%#v err=%w", second, err)
			}
			inclusive, err := tx.ListDuplicates(ctx, firstGeneration.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target", IncludeDeleted: true})
			if err != nil || len(inclusive.Links) != 3 || inclusive.Links[2].Source.Key.TaskID != "source-c" {
				return fmt.Errorf("inclusive duplicate page=%#v err=%w", inclusive, err)
			}
			_, err = tx.ListDuplicates(ctx, firstGeneration.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target", IncludeDeleted: true, Cursor: first.NextCursor})
			if !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
				return fmt.Errorf("changed duplicate cursor error=%v", err)
			}
			_, err = tx.ListDuplicates(ctx, firstGeneration.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "missing"})
			if !errors.Is(err, indexstore.ErrRevisionNotFound) {
				return fmt.Errorf("missing duplicate target error=%v", err)
			}

			candidates, err := tx.ScanDuplicateCandidates(ctx, firstGeneration.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo", Limit: 2})
			if err != nil || len(candidates.Candidates) != 2 || candidates.Candidates[0].Task.Key.TaskID != "source-a" ||
				candidates.Candidates[0].Document.DuplicateOf != "target" || candidates.Candidates[1].Task.Key.TaskID != "source-b" || candidates.NextCursor == "" {
				return fmt.Errorf("first candidate page=%#v err=%w", candidates, err)
			}
			next, err := tx.ScanDuplicateCandidates(ctx, firstGeneration.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo", Limit: 2, Cursor: candidates.NextCursor})
			if err != nil || len(next.Candidates) != 2 || next.Candidates[0].Task.Key.TaskID != "target" || next.Candidates[1].Task.Key.TaskID != "unrelated" || next.NextCursor != "" {
				return fmt.Errorf("second candidate page=%#v err=%w", next, err)
			}
			_, err = tx.ScanDuplicateCandidates(ctx, firstGeneration.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo", IncludeDeleted: true, Limit: 2, Cursor: candidates.NextCursor})
			if !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
				return fmt.Errorf("changed candidate cursor error=%v", err)
			}
			_, err = tx.ScanDuplicateCandidates(ctx, secondGeneration.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo", Limit: 2, Cursor: candidates.NextCursor})
			if !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
				return fmt.Errorf("cross-generation candidate cursor error=%v", err)
			}
			isolatedPage, err := tx.ScanDuplicateCandidates(ctx, secondGeneration.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo"})
			if err != nil || len(isolatedPage.Candidates) != 1 || isolatedPage.Candidates[0].Task.Key.TaskID != "generation-only" {
				return fmt.Errorf("isolated candidate page=%#v err=%w", isolatedPage, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func queryTaskRecord(t *testing.T, generationID string, state protocol.TaskStateV3, commentBody string) indexstore.TaskRecord {
	t.Helper()
	checkpoint := protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
		ProtocolVersion: "3", MaterializerVersion: "query-test", Task: state}
	body, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	record := indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID}, ProjectionGeneration: generationID,
		CheckpointJSON: body, MaterializerCompleteness: indexstore.CompletenessComplete, ProtocolVersion: "3", MaterializerVersion: "query-test"}
	if commentBody != "" {
		id := strings.Repeat("c", 63) + string(rune('a'+len(state.ID)))
		comment, err := indexstore.NewCommentRecord(record.Key, materializer.CommentRecord{ID: id, Mode: protocol.CommentModeComment,
			Creator: strings.Repeat("d", 64), CreatedAt: 1, CurrentRevisionID: id, Body: commentBody, Format: protocol.CommentFormatPlain})
		if err != nil {
			t.Fatal(err)
		}
		revision, err := indexstore.NewCommentRevisionRecord(record.Key, materializer.CommentRevision{CommentID: id, RevisionEventID: id,
			Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Signer: strings.Repeat("d", 64), CreatedAt: 1,
			Body: commentBody, Format: protocol.CommentFormatPlain})
		if err != nil {
			t.Fatal(err)
		}
		record.Comments, record.CommentRevisions = []indexstore.CommentRecord{comment}, []indexstore.CommentRevisionRecord{revision}
	}
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}
