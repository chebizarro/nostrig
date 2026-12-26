package materializer

import (
	"encoding/json"
	"reflect"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func payloadEvent(t *testing.T, name string, createdAt int64, domain protocol.OperationDomain, op protocol.OperationName, payload any, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return testEvent(t, name, createdAt, protocol.Operation{
		Domain: domain, Op: op, Value: raw, Parents: append([]string(nil), parents...),
	})
}

func TestAppendStreamUsesCausalTopologicalOrderAndConcurrentTuple(t *testing.T) {
	m := newTestMaterializer(t)
	lateRoot := payloadEvent(t, "comment-late-root", 100, protocol.DomainComment, protocol.OpCommentAppend, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "late root"})
	earlyRoot := payloadEvent(t, "comment-early-root", 20, protocol.DomainComment, protocol.OpCommentAppend, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "early root"})
	descendant := payloadEvent(t, "comment-descendant", 1, protocol.DomainComment, protocol.OpCommentAppend, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "descendant"}, lateRoot.ID.Hex())
	for _, event := range []*gonostr.Event{descendant, lateRoot, earlyRoot} {
		result := m.Apply(event, allowMutation())
		if result.Status != StatusApplied && result.Status != StatusPendingParent {
			t.Fatalf("apply = %#v", result)
		}
	}
	entries := m.AppendEntries(StreamComment)
	if got, want := entryIDs(entries), []string{earlyRoot.ID.Hex(), lateRoot.ID.Hex(), descendant.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stream = %v, want %v", got, want)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.CommentCount == nil || *snapshot.Task.CommentCount != 3 {
		t.Fatalf("comment count = %#v", snapshot.Task.CommentCount)
	}
	if snapshot.Task.Notes != "" {
		t.Fatalf("comments embedded in task: %q", snapshot.Task.Notes)
	}
}

func TestCheckpointAndNoteStreamsProjectWithoutLosingAudit(t *testing.T) {
	m := newTestMaterializer(t)
	checkpoint := payloadEvent(t, "checkpoint", 10, protocol.DomainTask, protocol.OpCheckpointAppend,
		CheckpointAppendPayload{ID: "cp-1", Status: "started", Summary: "working"})
	noteOne := scalarSetEvent(t, "note-one", 20, "notes", `"one"`)
	noteTwo := scalarSetEvent(t, "note-two", 30, "notes", `"two"`, noteOne.ID.Hex())
	for _, event := range []*gonostr.Event{checkpoint, noteOne, noteTwo} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Checkpoints) != 1 || snapshot.Task.Checkpoints[0].ID != "cp-1" || snapshot.Task.Checkpoints[0].Actor == "" {
		t.Fatalf("checkpoints = %#v", snapshot.Task.Checkpoints)
	}
	if snapshot.Task.Notes != "two" || len(m.AppendEntries(StreamNote)) != 2 {
		t.Fatalf("notes=%q stream=%#v", snapshot.Task.Notes, m.AppendEntries(StreamNote))
	}
}

func TestAppendEntriesAreDefensiveCopies(t *testing.T) {
	m := newTestMaterializer(t)
	event := payloadEvent(t, "copy-comment", 1, protocol.DomainComment, protocol.OpCommentAppend, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "body"})
	m.Apply(event, allowMutation())
	entries := m.AppendEntries(StreamComment)
	entries[0].Value[0] = 'x'
	entries[0].Parents = append(entries[0].Parents, "mutated")
	fresh := m.AppendEntries(StreamComment)
	if string(fresh[0].Value) != `{"action":"create","mode":"comment","body":"body","format":"plain"}` || len(fresh[0].Parents) != 0 {
		t.Fatalf("stream aliases internal state: %#v", fresh)
	}
}

// A project-health update is reduced by the project health stream, never by the
// task materializer.
//
// The fixture is a fully valid health operation on purpose. A malformed one
// would also be refused, but for the wrong reason, and the test would keep
// passing even if the task materializer started accepting well-formed health
// updates -- which is the only failure this test exists to catch.
func TestProjectHealthRemainsOutsideTaskMaterializerScope(t *testing.T) {
	m := newTestMaterializer(t)
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, pubKeyFor("project-owner").Hex(), testCoordinate(t).Repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	const recordedAt = 1
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: coordinate,
		ProjectEventID: idFor("project-revision").Hex(), Health: protocol.ProjectHealthAtRisk,
		Narrative: "integration slipped a week", RecordedAt: recordedAt,
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	health := testEvent(t, "health", recordedAt, protocol.Operation{
		Domain: protocol.DomainProjectHealth, Op: protocol.OpProjectHealthAppend,
		Targets: []string{coordinate}, Value: value,
	})
	requireCode(t, m.Apply(health, allowMutation()), CodeWrongMaterializerScope)
	if len(m.AppendEntries(StreamKind("health"))) != 0 {
		t.Fatal("project health entered task stream")
	}
}

func TestAppendPayloadUnknownFieldsFailClosedAtomically(t *testing.T) {
	m := newTestMaterializer(t)
	event := testEvent(t, "bad-comment-payload", 1, protocol.Operation{
		Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
		Value: json.RawMessage(`{"body":"x","future":true}`),
	})
	requireCode(t, m.Apply(event, allowMutation()), CodeInvalidEvent)
	if len(m.AppendEntries(StreamComment)) != 0 || m.StateInfo().AppliedCount != 0 {
		t.Fatal("malformed append partially mutated state")
	}
}

func entryIDs(entries []AppendEntry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.Version.EventID
	}
	return ids
}

func TestImportedCheckpointPreservesAssertedCreatedAt(t *testing.T) {
	asserted := int64(10)
	payload := CheckpointAppendPayload{ID: "cp-import", Summary: "legacy", AssertedCreatedAt: &asserted}
	ordinary := payloadEvent(t, "checkpoint-asserted-ordinary", 100, protocol.DomainTask, protocol.OpCheckpointAppend, payload)
	requireCode(t, newTestMaterializer(t).Apply(ordinary, allowMutation()), CodeInvalidValue)

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	imported := testEvent(t, "checkpoint-asserted-imported", 100, protocol.Operation{
		Domain: protocol.DomainTask, Op: protocol.OpCheckpointAppend, Value: raw,
		Import: &protocol.ImportMetadata{BatchID: "legacy-batch", Source: "kind-30900", SourceID: "legacy-revision"},
	})
	m := newTestMaterializer(t)
	requireStatus(t, m.Apply(imported, allowMutation()), StatusApplied)
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Task.Checkpoints) != 1 || snapshot.Task.Checkpoints[0].CreatedAt == nil || *snapshot.Task.Checkpoints[0].CreatedAt != asserted {
		t.Fatalf("imported checkpoint = %#v", snapshot.Task.Checkpoints)
	}
}
