package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCommentReadAndIntegrityDetectFlattenedRowCorruption(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	generation := indexstore.GenerationRecord{
		Repository: "repo", GenerationID: "comments", Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("comments")),
	}
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
	id := strings.Repeat("a", 64)
	current, err := indexstore.NewCommentRecord(key, materializer.CommentRecord{
		ID: id, Mode: protocol.CommentModeComment, Creator: strings.Repeat("b", 64), CreatedAt: 1,
		CurrentRevisionID: id, Body: "body", Format: protocol.CommentFormatPlain, SortOrdinal: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := indexstore.NewCommentRevisionRecord(key, materializer.CommentRevision{
		CommentID: id, RevisionEventID: id, Action: protocol.CommentActionCreate,
		Mode: protocol.CommentModeComment, Signer: current.Creator, CreatedAt: 1,
		Body: "body", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	record := minimalTask(key, generation.GenerationID, "comments")
	record.Comments = []indexstore.CommentRecord{current}
	record.CommentRevisions = []indexstore.CommentRevisionRecord{revision}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, key.Repository, generation.GenerationID, "")
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckIntegrity(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_comments SET mode='note' WHERE comment_id=?`, id); err != nil {
		t.Fatal(err)
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListComments(ctx, key, generation.GenerationID, indexstore.CommentQuery{IncludeDeleted: true})
		return err
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("comment read error=%v, want integrity violation", err)
	}
}
