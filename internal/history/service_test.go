package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const historyTaskID = "history-task"

var historyRepository = "30617:" + strings.Repeat("a", 64) + ":manifest/history"

type historyFixture struct {
	service Service
	store   indexstore.Store
	key     indexstore.TaskKey
	events  map[string]*gonostr.Event
	order   []string
	record  indexstore.TaskRecord
}

func TestTimelineDeterministicConflictAuditAttributionAndPagination(t *testing.T) {
	left := newHistoryFixture(t, false)
	right := newHistoryFixture(t, true)

	leftResult, err := left.service.Timeline(context.Background(), left.key, HistoryQuery{Limit: 500, IncludePayload: true})
	if err != nil {
		t.Fatal(err)
	}
	rightResult, err := right.service.Timeline(context.Background(), right.key, HistoryQuery{Limit: 500, IncludePayload: true})
	if err != nil {
		t.Fatal(err)
	}
	leftJSON, _ := json.Marshal(leftResult)
	rightJSON, _ := json.Marshal(rightResult)
	if string(leftJSON) != string(rightJSON) {
		t.Fatalf("shuffled insertion changed timeline\nleft=%s\nright=%s", leftJSON, rightJSON)
	}
	if len(leftResult.Entries) != len(left.order) || !leftResult.Evidence.Exact {
		t.Fatalf("timeline result = %#v", leftResult)
	}

	var loser, denied, pending, commentEdit *HistoryEntry
	for i := range leftResult.Entries {
		entry := &leftResult.Entries[i]
		switch entry.EventID {
		case left.events["title-left"].ID.Hex(), left.events["title-right"].ID.Hex():
			if entry.Effect == EffectConflictLoser {
				loser = entry
			}
		case left.events["denied"].ID.Hex():
			denied = entry
		case left.events["missing"].ID.Hex():
			pending = entry
		case left.events["comment-edit"].ID.Hex():
			commentEdit = entry
		}
	}
	if loser == nil || len(loser.Conflicts) == 0 || len(loser.Conflicts[0].LoserValue) == 0 {
		t.Fatalf("conflict loser not preserved: %#v", loser)
	}
	if loser.Actor != left.events[eventNameByID(left.events, loser.EventID)].PubKey.Hex() || loser.OccurredAt != int64(left.events[eventNameByID(left.events, loser.EventID)].CreatedAt) {
		t.Fatalf("loser attribution = %#v", loser)
	}
	if denied == nil || denied.Effect != EffectDenied || denied.Disposition != indexstore.DispositionRejectedAuthorization {
		t.Fatalf("denied entry = %#v", denied)
	}
	if pending == nil || pending.Effect != EffectPending || pending.Disposition != indexstore.DispositionPendingParent {
		t.Fatalf("pending entry = %#v", pending)
	}
	if commentEdit == nil || !hasPath(commentEdit.Changes, "/comments/"+left.events["comment-create"].ID.Hex()+"/body") {
		t.Fatalf("comment edit changes = %#v", commentEdit)
	}

	first, err := left.service.Timeline(context.Background(), left.key, HistoryQuery{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != 3 || first.NextCursor == "" {
		t.Fatalf("first page = %#v", first)
	}
	second, err := left.service.Timeline(context.Background(), left.key, HistoryQuery{Limit: 500, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries)+len(second.Entries) != len(leftResult.Entries) {
		t.Fatalf("page sizes = %d + %d", len(first.Entries), len(second.Entries))
	}
	if _, err := left.service.Timeline(context.Background(), left.key, HistoryQuery{Cursor: "not-a-cursor"}); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		t.Fatalf("invalid cursor error = %v", err)
	}
}

func TestResolveEventFrontierProjectionAndDiff(t *testing.T) {
	fixture := newHistoryFixture(t, false)
	createID := fixture.events["comment-create"].ID.Hex()
	editID := fixture.events["comment-edit"].ID.Hex()

	created, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionEvent, EventID: createID})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionEvent, EventID: editID})
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Comments) != 1 || created.Comments[0].Body != "first" || len(edited.Comments) != 1 || edited.Comments[0].Body != "edited" {
		t.Fatalf("comment revisions = %#v / %#v", created.Comments, edited.Comments)
	}
	frontier, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionFrontier, Frontier: []string{editID}})
	if err != nil {
		t.Fatal(err)
	}
	if frontier.Evidence.StateDigest != edited.Evidence.StateDigest {
		t.Fatalf("frontier/event digests = %s/%s", frontier.Evidence.StateDigest, edited.Evidence.StateDigest)
	}
	projection, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionProjection, ProjectionRevision: fixture.record.ProjectionRevision})
	if err != nil {
		t.Fatal(err)
	}
	active, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionActive})
	if err != nil {
		t.Fatal(err)
	}
	if projection.Evidence.StateDigest != active.Evidence.StateDigest {
		t.Fatal("projection alias did not resolve active state")
	}

	diff, err := fixture.service.Diff(context.Background(), fixture.key, DiffRequest{
		From: RevisionSelector{Kind: RevisionEvent, EventID: createID},
		To:   RevisionSelector{Kind: RevisionEvent, EventID: editID},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/comments/" + createID + "/body"
	if !hasPath(diff.Diffs, path) {
		t.Fatalf("diff = %#v, want %s", diff.Diffs, path)
	}
	if _, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionProjection, ProjectionRevision: strings.Repeat("0", 64)}); !errors.Is(err, indexstore.ErrRevisionNotFound) {
		t.Fatalf("unknown projection error = %v", err)
	}
	if _, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionFrontier, Frontier: []string{fixture.events["denied"].ID.Hex()}}); !errors.Is(err, indexstore.ErrRevisionUnavailable) {
		t.Fatalf("denied frontier error = %v", err)
	}
	if _, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionFrontier, Frontier: []string{createID, editID}}); !errors.Is(err, indexstore.ErrRevisionUnavailable) {
		t.Fatalf("redundant frontier error = %v", err)
	}
}

func TestIncompleteCheckpointHistoryFailsClosed(t *testing.T) {
	fixture := newHistoryFixture(t, false)
	record := fixture.record
	record.MissingSeedProvenance = true
	record.MaterializerCompleteness = indexstore.CompletenessBoundedIncomplete
	if err := fixture.store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(context.Background(), record, record.RowRevision)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.ResolveRevision(context.Background(), fixture.key, RevisionSelector{Kind: RevisionActive}); !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("ResolveRevision error = %v", err)
	}
	if _, err := fixture.service.Diff(context.Background(), fixture.key, DiffRequest{From: RevisionSelector{Kind: RevisionActive}, To: RevisionSelector{Kind: RevisionActive}, AllowIncomplete: true}); !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("Diff error = %v", err)
	}
	result, err := fixture.service.Timeline(context.Background(), fixture.key, HistoryQuery{Limit: 500, AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Evidence.Exact || result.Evidence.ProvenanceBoundary == "" {
		t.Fatalf("incomplete evidence = %#v", result.Evidence)
	}
}

func newHistoryFixture(t *testing.T, reverse bool) historyFixture {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, ":memory:", indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	key := indexstore.TaskKey{Repository: historyRepository, TaskID: historyTaskID}

	title := historyOperationEvent(t, "title", "alice", 10, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"initial"`)})
	lifecycleValue, _ := json.Marshal(materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted})
	lifecycle := historyOperationEvent(t, "lifecycle", "alice", 20, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: lifecycleValue, Parents: []string{title.ID.Hex()}})
	leftTitle := historyOperationEvent(t, "title-left", "alice", 30, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"left"`), Parents: []string{lifecycle.ID.Hex()}})
	rightTitle := historyOperationEvent(t, "title-right", "bob", 30, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"right"`), Parents: []string{lifecycle.ID.Hex()}})
	mergeParents := []string{leftTitle.ID.Hex(), rightTitle.ID.Hex()}
	description := historyOperationEvent(t, "description", "alice", 35, protocol.Operation{Op: protocol.OpFieldSet, Field: "description", Value: json.RawMessage(`"details"`), Parents: mergeParents})
	createPayload, _ := json.Marshal(protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "first"})
	commentCreate := historyOperationEvent(t, "comment-create", "alice", 40, protocol.Operation{Domain: protocol.DomainComment, Op: protocol.OpCommentAppend, Value: createPayload, Parents: []string{description.ID.Hex()}})
	editPayload, _ := json.Marshal(protocol.CommentAppendPayload{Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment, CommentID: commentCreate.ID.Hex(), Body: "edited"})
	commentEdit := historyOperationEvent(t, "comment-edit", "alice", 41, protocol.Operation{Domain: protocol.DomainComment, Op: protocol.OpCommentAppend, Value: editPayload, Parents: []string{commentCreate.ID.Hex()}})
	denied := historyOperationEvent(t, "denied", "mallory", 45, protocol.Operation{Op: protocol.OpFieldSet, Field: "priority", Value: json.RawMessage(`1`), Parents: []string{commentEdit.ID.Hex()}})
	missing := historyOperationEvent(t, "missing", "alice", 50, protocol.Operation{Op: protocol.OpFieldSet, Field: "notes", Value: json.RawMessage(`"waiting"`), Parents: []string{strings.Repeat("f", 64)}})

	events := map[string]*gonostr.Event{
		"title": title, "lifecycle": lifecycle, "title-left": leftTitle, "title-right": rightTitle,
		"description": description, "comment-create": commentCreate, "comment-edit": commentEdit,
		"denied": denied, "missing": missing,
	}
	orderedNames := []string{"title", "lifecycle", "title-left", "title-right", "description", "comment-create", "comment-edit", "denied", "missing"}
	orderedEvents := make([]*gonostr.Event, 0, len(orderedNames))
	for _, name := range orderedNames {
		orderedEvents = append(orderedEvents, events[name])
	}
	sort.Slice(orderedEvents, func(i, j int) bool {
		if orderedEvents[i].CreatedAt != orderedEvents[j].CreatedAt {
			return orderedEvents[i].CreatedAt < orderedEvents[j].CreatedAt
		}
		return orderedEvents[i].ID.Hex() < orderedEvents[j].ID.Hex()
	})

	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, materializer.Config{ProtocolVersion: "3", MaterializerVersion: "history-test"})
	if err != nil {
		t.Fatal(err)
	}
	allow := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
	dispositions := make(map[string]indexstore.EventDisposition)
	for _, event := range orderedEvents {
		name := eventNameByID(events, event.ID.Hex())
		if name == "denied" {
			dispositions[event.ID.Hex()] = indexstore.DispositionRejectedAuthorization
			continue
		}
		result := engine.Apply(event, allow)
		switch result.Status {
		case materializer.StatusApplied:
			dispositions[event.ID.Hex()] = indexstore.DispositionApplied
		case materializer.StatusPendingParent:
			dispositions[event.ID.Hex()] = indexstore.DispositionPendingParent
		default:
			t.Fatalf("apply %s: %#v", name, result)
		}
	}
	record := taskRecordFromEngine(t, key, "history-generation", engine)
	generation := indexstore.GenerationRecord{Repository: key.Repository, GenerationID: record.ProjectionGeneration, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("history-inputs")), StartedAt: time.Unix(100, 0).UTC()}
	writeEvents := append([]*gonostr.Event(nil), orderedEvents...)
	if reverse {
		for i, j := 0, len(writeEvents)-1; i < j; i, j = i+1, j-1 {
			writeEvents[i], writeEvents[j] = writeEvents[j], writeEvents[i]
		}
	}
	sequenceByID := make(map[string]uint64)
	for i, event := range orderedEvents {
		sequenceByID[event.ID.Hex()] = uint64(i + 1)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		for _, event := range writeEvents {
			raw, _ := json.Marshal(event)
			operation, err := protocol.ValidateOperationEvent(event)
			if err != nil {
				return err
			}
			record := indexstore.ValidEventRecord{EventID: event.ID.Hex(), Kind: int(event.Kind), PubKey: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
				Repository: key.Repository, TaskID: key.TaskID, OperationSelector: operation.Op, Raw: raw, RawDigest: indexstore.DigestBytes(raw),
				Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: sequenceByID[event.ID.Hex()], FirstSeenAt: time.Unix(100, 0).UTC()}
			if _, err := tx.PutValidEvent(ctx, record); err != nil {
				return err
			}
			decision := allow
			resolution := indexstore.AuthorizationAllowed
			if event == denied {
				decision = materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny, Reason: "policy denied"}
				resolution = indexstore.AuthorizationDenied
			}
			_, decisionDigest, err := indexstore.CanonicalAuthorizationDecision(decision)
			if err != nil {
				return err
			}
			if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{EventID: event.ID.Hex(), AttemptSequence: 1, Resolution: resolution,
				Decision: decision, DecisionDigest: decisionDigest, Effective: true, DecidedAt: time.Unix(100, 0).UTC()}); err != nil {
				return err
			}
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation.GenerationID,
				EventID: event.ID.Hex(), Task: key, Disposition: dispositions[event.ID.Hex()], AppliedAt: time.Unix(100, 0).UTC()}); err != nil {
				return err
			}
		}
		if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, key.Repository, generation.GenerationID, "")
	}); err != nil {
		t.Fatal(err)
	}
	stored, found := indexstore.TaskRecord{}, false
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		stored, found, err = tx.Task(ctx, key, generation.GenerationID)
		return err
	}); err != nil || !found {
		t.Fatalf("stored projection: found=%v err=%v", found, err)
	}
	ids := make([]string, 0, len(orderedEvents))
	for _, event := range orderedEvents {
		ids = append(ids, event.ID.Hex())
	}
	return historyFixture{service: Service{Store: store}, store: store, key: key, events: events, order: ids, record: stored}
}

func historyOperationEvent(t *testing.T, name, actor string, createdAt int64, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	if operation.Schema == "" {
		operation.Schema = protocol.SchemaOperationV1
	}
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository, operation.TaskID = historyRepository, historyTaskID
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, historyRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + policyD
	operation.PolicyEventID = historyID("policy")
	sort.Strings(operation.Parents)
	sort.Strings(operation.ObservedAdds)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	tags := gonostr.Tags{{protocol.TagSchema, operation.Schema}, {protocol.TagTopic, operation.Domain.Topic()}, {protocol.TagOp, string(operation.Op)}, {protocol.TagAddress, operation.Repository}, {protocol.TagAddress, operation.Policy}}
	return &gonostr.Event{ID: gonostr.ID(sha256.Sum256([]byte("event:" + name))), PubKey: gonostr.PubKey(sha256.Sum256([]byte("actor:" + actor))),
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Tags: tags, Content: string(content)}
}

func taskRecordFromEngine(t *testing.T, key indexstore.TaskKey, generation string, engine *materializer.TaskMaterializer) indexstore.TaskRecord {
	t.Helper()
	snapshot, err := engine.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	checkpointJSON, _ := json.Marshal(snapshot)
	conflicts := make([]indexstore.ConflictRecord, 0)
	for _, conflict := range engine.Conflicts() {
		raw, _ := json.Marshal(conflict)
		conflicts = append(conflicts, indexstore.ConflictRecord{Kind: conflict.Kind, Field: conflict.Field, WinnerEventID: conflict.Winner.EventID, LoserEventID: conflict.Loser.EventID, CanonicalJSON: raw})
	}
	dependencies := make([]indexstore.DependencyRecord, 0)
	for _, edge := range snapshot.Task.Dependencies {
		raw, _ := json.Marshal(edge)
		dependencies = append(dependencies, indexstore.DependencyRecord{Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: raw})
	}
	pending := make([]indexstore.PendingRecord, 0)
	for _, operation := range engine.Pending() {
		pending = append(pending, indexstore.PendingRecord{EventID: operation.Context.EventID, Task: key, Reason: indexstore.ReasonMissingParent, MissingParents: operation.MissingParents})
	}
	comments := make([]indexstore.CommentRecord, 0)
	revisions := make([]indexstore.CommentRevisionRecord, 0)
	for _, comment := range engine.Comments() {
		record, err := indexstore.NewCommentRecord(key, comment)
		if err != nil {
			t.Fatal(err)
		}
		comments = append(comments, record)
		for _, revision := range engine.CommentHistory(comment.ID) {
			record, err := indexstore.NewCommentRevisionRecord(key, revision)
			if err != nil {
				t.Fatal(err)
			}
			revisions = append(revisions, record)
		}
	}
	basis, err := engine.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	basisJSON, err := canonicalHistoryReplayBasisJSON(basis)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: key, ProjectionGeneration: generation, CheckpointJSON: checkpointJSON, ReplayBasisJSON: basisJSON,
		Frontier: engine.Frontier(), Conflicts: conflicts, Dependencies: dependencies, Pending: pending, Comments: comments, CommentRevisions: revisions,
		MaterializerCompleteness: indexstore.Completeness(engine.StateInfo().Completeness), ProtocolVersion: "3", MaterializerVersion: "history-test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func eventNameByID(events map[string]*gonostr.Event, id string) string {
	for name, event := range events {
		if event.ID.Hex() == id {
			return name
		}
	}
	return ""
}
func historyID(value string) string {
	digest := sha256.Sum256([]byte(value))
	return gonostr.ID(digest).Hex()
}
func hasPath(changes []FieldChange, path string) bool {
	for _, change := range changes {
		if change.Path == path {
			return true
		}
	}
	return false
}
