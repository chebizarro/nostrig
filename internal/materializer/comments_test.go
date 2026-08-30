package materializer

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func commentEvent(t *testing.T, name string, createdAt int64, payload protocol.CommentAppendPayload, parents ...string) *gonostr.Event {
	t.Helper()
	return payloadEvent(t, name, createdAt, protocol.DomainComment, protocol.OpCommentAppend, payload, parents...)
}

func importedCommentEvent(t *testing.T, name string, createdAt int64, payload protocol.CommentAppendPayload, imported protocol.ImportMetadata, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return testEvent(t, name, createdAt, protocol.Operation{
		Domain: protocol.DomainComment, Op: protocol.OpCommentAppend, Value: raw,
		Parents: append([]string(nil), parents...), Import: &imported,
	})
}

func TestCommentCreateThreadNoteAndOuterIdentity(t *testing.T) {
	m := newTestMaterializer(t)
	assertedAt := int64(7)
	root := importedCommentEvent(t, "comment-root", 10, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "root",
		AssertedAuthor: "Legacy Author", AssertedCreatedAt: &assertedAt,
	}, protocol.ImportMetadata{BatchID: "batch", Source: "legacy", SourceID: "legacy-comment"})
	root.PubKey = pubKeyFor("migration-signer")
	child := commentEvent(t, "comment-child", 20, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		ParentID: root.ID.Hex(), Body: "child", Format: protocol.CommentFormatMarkdown,
	}, root.ID.Hex())
	note := commentEvent(t, "comment-note", 30, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeNote, Body: "progress",
	}, child.ID.Hex())
	for _, event := range []*gonostr.Event{child, note, root} {
		result := m.Apply(event, allowMutation())
		if result.Status == StatusRejected {
			t.Fatalf("comment fixture rejected: %#v", result.Rejection)
		}
	}

	comments := m.Comments()
	if len(comments) != 3 || comments[0].ID != root.ID.Hex() || comments[1].ID != child.ID.Hex() || comments[2].ID != note.ID.Hex() {
		t.Fatalf("comments = %#v", comments)
	}
	if comments[0].Creator != root.PubKey.Hex() || comments[0].Creator == comments[0].AssertedAuthor ||
		comments[0].AssertedAuthor != "Legacy Author" || comments[0].AssertedCreatedAt == nil || *comments[0].AssertedCreatedAt != assertedAt {
		t.Fatalf("imported identity = %#v", comments[0])
	}
	if comments[1].ParentID != root.ID.Hex() || comments[1].Format != protocol.CommentFormatMarkdown {
		t.Fatalf("threaded child = %#v", comments[1])
	}
	if comments[2].Mode != protocol.CommentModeNote {
		t.Fatalf("note = %#v", comments[2])
	}
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.CommentCount == nil || *snapshot.Task.CommentCount != 2 {
		t.Fatalf("live comment count = %#v", snapshot.Task.CommentCount)
	}
	if len(m.AppendEntries(StreamNote)) != 0 || len(m.AppendEntries(StreamComment)) != 3 {
		t.Fatalf("legacy note stream=%#v comment stream=%#v", m.AppendEntries(StreamNote), m.AppendEntries(StreamComment))
	}
}

func TestCommentRevisionAuthorizationAndNoteImmutability(t *testing.T) {
	m := newTestMaterializer(t)
	create := commentEvent(t, "auth-create", 10, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "created",
	})
	requireStatus(t, m.Apply(create, allowMutation()), StatusApplied)

	authorEdit := commentEvent(t, "auth-author-edit", 20, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "author edit",
	}, create.ID.Hex())
	requireStatus(t, m.Apply(authorEdit, allowMutation()), StatusApplied)

	denied := commentEvent(t, "auth-denied-edit", 21, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "denied",
	}, create.ID.Hex())
	denied.PubKey = pubKeyFor("other")
	requireCode(t, m.Apply(denied, allowMutation()), CodeAuthorityMissing)

	moderated := commentEvent(t, "auth-moderated-edit", 30, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "moderated",
	}, create.ID.Hex())
	moderated.PubKey = pubKeyFor("maintainer")
	requireStatus(t, m.Apply(moderated, allowCapabilities(CapabilityCommentModeration, CapabilityMutation)), StatusApplied)

	record, ok := m.Comment(create.ID.Hex())
	if !ok || record.Body != "moderated" || record.CurrentRevisionID != moderated.ID.Hex() {
		t.Fatalf("current comment = %#v, %v", record, ok)
	}
	history := m.CommentHistory(create.ID.Hex())
	if len(history) != 3 || !history[2].Moderated || history[2].Signer != moderated.PubKey.Hex() {
		t.Fatalf("history = %#v", history)
	}

	note := commentEvent(t, "auth-note", 40, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeNote, Body: "immutable",
	}, moderated.ID.Hex())
	requireStatus(t, m.Apply(note, allowMutation()), StatusApplied)
	noteEdit := commentEvent(t, "auth-note-edit", 50, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeNote,
		CommentID: note.ID.Hex(), Body: "forbidden",
	}, note.ID.Hex())
	requireCode(t, m.Apply(noteEdit, allowCapabilities(CapabilityCommentModeration, CapabilityMutation)), CodeInvalidEvent)
}

func TestCommentTargetAndParentPendingCascade(t *testing.T) {
	m := newTestMaterializer(t)
	create := commentEvent(t, "pending-create", 10, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "created",
	})
	edit := commentEvent(t, "pending-edit", 20, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "edited",
	}, create.ID.Hex())
	child := commentEvent(t, "pending-child", 30, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		ParentID: create.ID.Hex(), Body: "child",
	}, create.ID.Hex())
	requireStatus(t, m.Apply(edit, allowMutation()), StatusPendingParent)
	requireStatus(t, m.Apply(child, allowMutation()), StatusPendingParent)
	result := m.Apply(create, allowMutation())
	if result.Status != StatusApplied || len(result.Cascade) != 2 {
		t.Fatalf("cascade = %#v", result)
	}
	if record, _ := m.Comment(create.ID.Hex()); record.Body != "edited" {
		t.Fatalf("released edit = %#v", record)
	}
	if record, _ := m.Comment(child.ID.Hex()); record.ParentID != create.ID.Hex() {
		t.Fatalf("released child = %#v", record)
	}
}

func TestConcurrentCommentEditsAndDeleteConverge(t *testing.T) {
	title := scalarSetEvent(t, "comment-converge-title", 1, "title", `"comments"`)
	lifecycle := payloadEvent(t, "comment-converge-lifecycle", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	create := commentEvent(t, "comment-converge-create", 10, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "created",
	}, lifecycle.ID.Hex())
	editEarly := commentEvent(t, "comment-converge-edit-early", 20, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "early",
	}, create.ID.Hex())
	editLate := commentEvent(t, "comment-converge-edit-late", 30, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "late",
	}, create.ID.Hex())
	deleteEvent := commentEvent(t, "comment-converge-delete", 25, protocol.CommentAppendPayload{
		Action: protocol.CommentActionDelete, Mode: protocol.CommentModeComment, CommentID: create.ID.Hex(),
	}, create.ID.Hex())
	events := []*gonostr.Event{title, lifecycle, create, editEarly, editLate, deleteEvent}

	var baseline convergenceView
	var baselineBasis string
	count := 0
	forEachPermutation(events, func(permutation []*gonostr.Event) {
		m := newTestMaterializer(t)
		for _, event := range permutation {
			result := m.Apply(event, convergenceAuthorization(t, event))
			if result.Status == StatusRejected {
				t.Fatalf("permutation rejected %s: %#v", event.ID.Hex(), result.Rejection)
			}
		}
		view := viewOfMaterializer(t, m)
		basis, err := m.ExportReplayBasis()
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			baseline, baselineBasis = view, basis.Digest
		} else {
			requireEquivalentView(t, baseline, view, "comment permutation")
			if basis.Digest != baselineBasis {
				t.Fatalf("replay basis digest = %s, want %s", basis.Digest, baselineBasis)
			}
		}
		count++
	})
	if count == 0 {
		t.Fatal("no permutations exercised")
	}

	m := newTestMaterializer(t)
	for _, event := range events {
		requireStatus(t, m.Apply(event, convergenceAuthorization(t, event)), StatusApplied)
	}
	record, _ := m.Comment(create.ID.Hex())
	if !record.Deleted || record.Body != "" || record.DeleteEventID != deleteEvent.ID.Hex() || record.CurrentRevisionID != editLate.ID.Hex() {
		t.Fatalf("deleted current view = %#v", record)
	}
	if history := m.CommentHistory(create.ID.Hex()); len(history) != 4 {
		t.Fatalf("history = %#v", history)
	}
	snapshot, _ := m.Snapshot()
	if snapshot.Task.CommentCount != nil {
		t.Fatalf("deleted comment counted: %#v", snapshot.Task.CommentCount)
	}

	causalEdit := commentEvent(t, "comment-after-delete", 40, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "restore attempt",
	}, create.ID.Hex(), deleteEvent.ID.Hex())
	requireCode(t, m.Apply(causalEdit, allowMutation()), CodeIllegalTransition)
}

func TestCommentImportIdentityAndDefensiveCopies(t *testing.T) {
	m := newTestMaterializer(t)
	stamp := int64(9)
	hash := strings.Repeat("a", 64)
	payload := protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "legacy",
		Evidence:       []protocol.TaskArtifact{{URL: "https://example.test/" + hash, SHA256: hash}},
		AssertedAuthor: "Legacy", AssertedCreatedAt: &stamp,
	}
	imported := protocol.ImportMetadata{BatchID: "batch", Source: "legacy", SourceID: "legacy-1"}
	first := importedCommentEvent(t, "import-first", 10, payload, imported)
	requireStatus(t, m.Apply(first, allowMutation()), StatusApplied)
	duplicate := importedCommentEvent(t, "import-duplicate", 11, payload, imported, first.ID.Hex())
	requireCode(t, m.Apply(duplicate, allowMutation()), CodeInvalidValue)

	comments := m.Comments()
	history := m.CommentHistory(first.ID.Hex())
	comments[0].Body = "mutated"
	comments[0].Evidence[0].URL = "mutated"
	*comments[0].AssertedCreatedAt = 99
	comments[0].Import.SourceID = "mutated"
	history[0].Body = "mutated"
	history[0].Evidence[0].URL = "mutated"
	fresh := m.Comments()[0]
	freshHistory := m.CommentHistory(first.ID.Hex())[0]
	if fresh.Body != "legacy" || fresh.Evidence[0].URL == "mutated" || *fresh.AssertedCreatedAt != stamp || fresh.Import.SourceID != "legacy-1" ||
		freshHistory.Body != "legacy" || freshHistory.Evidence[0].URL == "mutated" {
		t.Fatalf("comment accessors alias state: %#v %#v", fresh, freshHistory)
	}
}

func TestCommentExactAndCheckpointOnlyRestoreCountSemantics(t *testing.T) {
	full, _, create := publishableHistory(t)
	edit := commentEvent(t, "restore-comment-edit", 50, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "edited",
	}, create.ID.Hex())
	requireStatus(t, full.Apply(edit, allowMutation()), StatusApplied)
	checkpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	basis, err := full.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}

	count := int32(3) // one replayed V3 comment plus two legacy embedded comments.
	checkpoint.Task.CommentCount = &count
	checkpoint.CompatibilityRevision, err = V2CompatibilityRevision(checkpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	basis.CompatibilityRevision = checkpoint.CompatibilityRevision
	basis.Digest, err = replayBasisDigest(basis)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &basis, allowMutation())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(full.Comments(), restored.Comments()) || !reflect.DeepEqual(full.CommentHistory(create.ID.Hex()), restored.CommentHistory(create.ID.Hex())) {
		t.Fatalf("exact comment restore diverged\nfull=%#v\nrestored=%#v", full.Comments(), restored.Comments())
	}
	restoredSnapshot, err := restored.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if restoredSnapshot.Task.CommentCount == nil || *restoredSnapshot.Task.CommentCount != 3 {
		t.Fatalf("exact restored count = %#v", restoredSnapshot.Task.CommentCount)
	}

	bounded, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, allowMutation())
	if err != nil {
		t.Fatal(err)
	}
	if bounded.StateInfo().Completeness != CompletenessBoundedIncomplete || len(bounded.Comments()) != 0 || len(bounded.CommentHistory(create.ID.Hex())) != 0 {
		t.Fatalf("checkpoint-only comment view = %#v %#v", bounded.StateInfo(), bounded.Comments())
	}
	newComment := commentEvent(t, "restore-new-comment", 60, protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "after checkpoint",
	}, checkpoint.Frontier...)
	requireStatus(t, bounded.Apply(newComment, allowMutation()), StatusApplied)
	boundedSnapshot, err := bounded.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if boundedSnapshot.Task.CommentCount == nil || *boundedSnapshot.Task.CommentCount != 4 || len(bounded.Comments()) != 1 {
		t.Fatalf("bounded post-checkpoint comments = %#v %#v", boundedSnapshot.Task.CommentCount, bounded.Comments())
	}

	preCheckpointEdit := commentEvent(t, "restore-precheckpoint-edit", 70, protocol.CommentAppendPayload{
		Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment,
		CommentID: create.ID.Hex(), Body: "unknown history",
	}, create.ID.Hex())
	requireCode(t, bounded.Apply(preCheckpointEdit, allowMutation()), CodeMissingSeedProvenance)
}

func TestCommentRestoreRejectsNegativeLegacyBaseline(t *testing.T) {
	full, _, _ := publishableHistory(t)
	checkpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	basis, err := full.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	checkpoint.Task.CommentCount = nil
	checkpoint.CompatibilityRevision, err = V2CompatibilityRevision(checkpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	basis.CompatibilityRevision = checkpoint.CompatibilityRevision
	basis.Digest, err = replayBasisDigest(basis)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &basis, allowMutation()); err == nil || !bytes.Contains([]byte(err.Error()), []byte("more live comments")) {
		t.Fatalf("negative baseline restore error = %v", err)
	}
}
