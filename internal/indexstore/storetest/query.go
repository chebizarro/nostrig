package storetest

import (
	"context"
	"encoding/json"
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
