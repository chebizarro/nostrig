package indexer

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func signedCommentOperation(t *testing.T, createdAt int64, taskID string, payload protocol.CommentAppendPayload, parents ...string) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
		Repository: testRepository, TaskID: taskID,
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), Parents: append([]string(nil), parents...), Value: value,
	}
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainComment.Topic()},
			{protocol.TagOp, string(protocol.OpCommentAppend)},
			{protocol.TagAddress, testRepository}, {protocol.TagAddress, operation.Policy},
		},
	}
	secret := [32]byte{1}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestCommentIngestionPendingReleaseQueriesAndRebuildParity(t *testing.T) {
	ctx := context.Background()
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, lifecycle, _ := seedPublishableTask(t, indexer, "task-comments")
	missing, missingFound, err := indexer.Comments(ctx, indexstore.TaskKey{Repository: testRepository, TaskID: "missing"}, indexstore.CommentQuery{})
	if err != nil || missingFound || missing.Completeness != "" {
		t.Fatalf("missing comment view=%#v found=%v err=%v", missing, missingFound, err)
	}
	create := signedCommentOperation(t, 30, "task-comments", protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		Body: "initial", Format: protocol.CommentFormatMarkdown,
	}, lifecycle.ID.Hex())
	edit := signedCommentOperation(t, 40, "task-comments", protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "edited", Format: protocol.CommentFormatPlain,
	}, create.ID.Hex())
	pending, err := indexer.Ingest(ctx, envelope(t, edit, "wss://relay.example"))
	if err != nil || pending.Status != IngestPendingParent {
		t.Fatalf("pending status=%s err=%v", pending.Status, err)
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-comments"}
	before, found, err := indexer.Comments(ctx, key, indexstore.CommentQuery{IncludeDeleted: true})
	if err != nil || !found || len(before.Comments) != 0 || before.Completeness != indexstore.CompletenessPendingParents {
		t.Fatalf("pending comment view found=%v err=%v result=%#v", found, err, before)
	}
	released, err := indexer.Ingest(ctx, envelope(t, create, "wss://relay.example"))
	if err != nil || released.Status != IngestApplied || len(released.ReleasedPendingIDs) != 1 || released.ReleasedPendingIDs[0] != edit.ID.Hex() {
		t.Fatalf("release result=%#v err=%v", released, err)
	}
	child := signedCommentOperation(t, 50, "task-comments", protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		ParentID: create.ID.Hex(), Body: "reply", Format: protocol.CommentFormatPlain,
	}, create.ID.Hex())
	note := signedCommentOperation(t, 60, "task-comments", protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeNote,
		Body: "private operational note", Format: protocol.CommentFormatPlain,
	}, edit.ID.Hex())
	for _, event := range []*gonostr.Event{child, note} {
		if result, err := indexer.Ingest(ctx, envelope(t, event, "wss://relay.example")); err != nil || result.Status != IngestApplied {
			t.Fatalf("ingest %s status=%s err=%v", event.ID.Hex(), result.Status, err)
		}
	}
	deleted := signedCommentOperation(t, 70, "task-comments", protocol.CommentAppendPayload{
		Action: protocol.CommentActionDelete, Mode: protocol.CommentModeComment, CommentID: child.ID.Hex(),
	}, child.ID.Hex())
	if result, err := indexer.Ingest(ctx, envelope(t, deleted, "wss://relay.example")); err != nil || result.Status != IngestApplied {
		t.Fatalf("delete status=%s err=%v", result.Status, err)
	}

	visible, found, err := indexer.Comments(ctx, key, indexstore.CommentQuery{})
	if err != nil || !found || visible.Completeness != indexstore.CompletenessComplete || len(visible.Comments) != 2 {
		t.Fatalf("visible found=%v err=%v result=%#v", found, err, visible)
	}
	if visible.Comments[0].Current.ID != create.ID.Hex() || visible.Comments[0].Current.Body != "edited" ||
		len(visible.Comments[0].Revisions) != 2 || visible.Comments[1].Current.Mode != protocol.CommentModeNote {
		t.Fatalf("visible projections=%#v", visible.Comments)
	}
	thread, found, err := indexer.Comments(ctx, key, indexstore.CommentQuery{Mode: protocol.CommentModeComment, IncludeDeleted: true})
	if err != nil || !found || len(thread.Comments) != 2 || thread.Comments[1].Current.ParentID != create.ID.Hex() ||
		!thread.Comments[1].Current.Deleted || len(thread.Comments[1].Revisions) != 2 {
		t.Fatalf("thread found=%v err=%v result=%#v", found, err, thread)
	}
	beforeRebuild, _, err := indexer.Task(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	result, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("rebuild activated=%v err=%v", result.Activated, err)
	}
	afterRebuild, _, err := indexer.Task(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if beforeRebuild.CommentsDigest != afterRebuild.CommentsDigest || beforeRebuild.CommentRevisionsDigest != afterRebuild.CommentRevisionsDigest {
		t.Fatalf("comment rebuild digests differ: %#v %#v", projectionComparison(beforeRebuild, true), projectionComparison(afterRebuild, true))
	}
	rebuilt, found, err := indexer.Comments(ctx, key, indexstore.CommentQuery{IncludeDeleted: true})
	if err != nil || !found || len(rebuilt.Comments) != 3 || rebuilt.ProjectionRevision != afterRebuild.ProjectionRevision {
		t.Fatalf("rebuilt found=%v err=%v result=%#v", found, err, rebuilt)
	}
}
