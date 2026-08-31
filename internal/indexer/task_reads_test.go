package indexer

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestActiveTaskReadServicesJoinAndQualifyOneSnapshot(t *testing.T) {
	ctx := context.Background()
	idx, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	taskID := "task-read-services"
	title := signedOperation(t, 10, taskID, protocol.OpFieldSet, "title", "Read service needle")
	lifecycle := signedLifecycle(t, 20, taskID, title.ID.Hex())
	edge := protocol.DependencyEdge{ID: "edge-1", Source: taskID, Target: "task-target", Type: "blocks"}
	dependency := signedReadOperation(t, 30, taskID, protocol.Operation{Op: protocol.OpDependencyAdd, Edge: &edge, Parents: []string{lifecycle.ID.Hex()}})
	commentValue, err := json.Marshal(protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "joined comment", Format: protocol.CommentFormatPlain})
	if err != nil {
		t.Fatal(err)
	}
	comment := signedReadOperation(t, 40, taskID, protocol.Operation{Domain: protocol.DomainComment, Op: protocol.OpCommentAppend, Value: commentValue, Parents: []string{dependency.ID.Hex()}})
	for _, event := range []*gonostr.Event{title, lifecycle, dependency, comment} {
		if _, err := idx.Ingest(ctx, envelope(t, event, "wss://relay.example")); err != nil {
			t.Fatal(err)
		}
	}
	putCompleteReadCoverage(t, store)

	key := indexstore.TaskKey{Repository: testRepository, TaskID: taskID}
	show, found, err := idx.ShowTask(ctx, key)
	if err != nil || !found {
		t.Fatalf("show found=%v err=%v", found, err)
	}
	if show.Task.Title != "Read service needle" || len(show.Dependencies) != 1 || show.Dependencies[0].EdgeID != "edge-1" {
		t.Fatalf("show task/dependencies = %#v", show)
	}
	if len(show.Comments) != 1 || len(show.Comments[0].Revisions) != 1 || show.Comments[0].Current.Body != "joined comment" {
		t.Fatalf("show comments = %#v", show.Comments)
	}
	if show.History.Total != 4 || show.History.Allowed != 4 || show.History.Applied != 4 || show.History.LatestEventID != comment.ID.Hex() {
		t.Fatalf("show history = %#v", show.History)
	}
	if !show.Evidence.Authoritative || show.Evidence.GenerationID == "" || show.ProjectionRevision == "" {
		t.Fatalf("show evidence = %#v", show.Evidence)
	}

	query := indexstore.TaskQuery{Repository: testRepository, Statuses: []string{"open"}}
	page, err := idx.Tasks(ctx, query)
	if err != nil || len(page.Tasks) != 1 || page.Tasks[0].Key != key || !page.Evidence.Authoritative {
		t.Fatalf("query page=%#v err=%v", page, err)
	}
	count, err := idx.CountTasks(ctx, query)
	if err != nil || count.Count != 1 {
		t.Fatalf("count=%#v err=%v", count, err)
	}
	search, err := idx.SearchTasks(ctx, indexstore.SearchQuery{Text: "needle", Filter: indexstore.TaskQuery{Repository: testRepository}})
	if err != nil || len(search.Hits) != 1 || search.Hits[0].Task.Key != key || !search.Evidence.Authoritative {
		t.Fatalf("search=%#v err=%v", search, err)
	}

	stored, ok, err := idx.Task(ctx, key)
	if err != nil || !ok {
		t.Fatalf("task found=%v err=%v", ok, err)
	}
	stored.MaterializerCompleteness = indexstore.CompletenessBoundedIncomplete
	stored.MissingSeedProvenance = true
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(ctx, stored, stored.RowRevision)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	page, err = idx.Tasks(ctx, query)
	if err != nil || page.Evidence.Completeness != indexstore.CompletenessBoundedIncomplete || page.Evidence.Authoritative || !page.Evidence.MissingSeedProvenance {
		t.Fatalf("bounded query page=%#v err=%v", page, err)
	}
}

func signedReadOperation(t *testing.T, createdAt int64, taskID string, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	if operation.Schema == "" {
		operation.Schema = protocol.SchemaOperationV1
	}
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository, operation.TaskID = testRepository, taskID
	operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + policyD
	operation.PolicyEventID = strings.Repeat("c", 64)
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content), Tags: gonostr.Tags{
		{protocol.TagSchema, operation.Schema}, {protocol.TagTopic, operation.Domain.Topic()}, {protocol.TagOp, string(operation.Op)},
		{protocol.TagAddress, testRepository}, {protocol.TagAddress, operation.Policy},
	}}
	secret := [32]byte{7}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func putCompleteReadCoverage(t *testing.T, store indexstore.Store) {
	t.Helper()
	key := indexstore.CursorKey{Relay: "wss://relay.example", Repository: testRepository, Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("read-coverage"))}
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(context.Background(), indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: "read-scan", LowerBound: 1, UpperBound: 100,
			Cursor: indexstore.RelayCursor{Key: key, ScanGeneration: "read-scan", LowerBound: 1, UpperBound: 100, LastSuccessAt: time.Unix(100, 0).UTC()}, ObservedAt: time.Unix(100, 0).UTC()})
	}); err != nil {
		t.Fatal(err)
	}
}
