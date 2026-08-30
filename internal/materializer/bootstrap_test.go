package materializer

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func publishableHistory(t *testing.T) (*TaskMaterializer, *gonostr.Event, *gonostr.Event) {
	t.Helper()
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "basis-title", 10, "title", `"basis task"`)
	lifecycle := payloadEvent(t, "basis-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	label := setAddEvent(t, "basis-label", 30, "labels", "bug", `"bug"`, lifecycle.ID.Hex())
	comment := payloadEvent(t, "basis-comment", 40, protocol.DomainComment, protocol.OpCommentAppend,
		protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "hello"}, lifecycle.ID.Hex())
	for _, event := range []*gonostr.Event{title, lifecycle, label, comment} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	return m, label, comment
}

func signedCheckpointFixture(t *testing.T, checkpoint protocol.TaskCheckpointV3) *gonostr.Event {
	t.Helper()
	event := checkpointValidationEvent(checkpoint)
	event.ID = idFor("checkpoint")
	event.PubKey = pubKeyFor("checkpoint-author")
	event.CreatedAt = gonostr.Timestamp(100)
	return event
}

func TestExactReplayBasisConvergesWithFullHistory(t *testing.T) {
	full, label, _ := publishableHistory(t)
	checkpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	basis, err := full.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	basisAgain, err := full.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	leftBasis, _ := json.Marshal(basis)
	rightBasis, _ := json.Marshal(basisAgain)
	if !bytes.Equal(leftBasis, rightBasis) {
		t.Fatalf("replay basis is not deterministic\n%s\n%s", leftBasis, rightBasis)
	}
	restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &basis, allowMutation())
	if err != nil {
		t.Fatal(err)
	}
	if restored.StateInfo().Completeness != CompletenessComplete {
		t.Fatalf("exact restore completeness = %q", restored.StateInfo().Completeness)
	}
	later := setRemoveEvent(t, "basis-remove", 50, "labels", "bug", []string{label.ID.Hex()}, checkpoint.Frontier)
	requireStatus(t, full.Apply(later, allowMutation()), StatusApplied)
	requireStatus(t, restored.Apply(later, allowMutation()), StatusApplied)
	fullCheckpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	restoredCheckpoint, err := restored.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, _ := json.Marshal(fullCheckpoint)
	restoredJSON, _ := json.Marshal(restoredCheckpoint)
	if !bytes.Equal(fullJSON, restoredJSON) {
		t.Fatalf("exact restore diverged\nfull=%s\nrestored=%s", fullJSON, restoredJSON)
	}
	if !reflect.DeepEqual(full.Conflicts(), restored.Conflicts()) ||
		!reflect.DeepEqual(full.AppendEntries(StreamComment), restored.AppendEntries(StreamComment)) ||
		!reflect.DeepEqual(full.Frontier(), restored.Frontier()) {
		t.Fatal("exact restore conflict/stream/frontier views diverged")
	}
}

func TestCheckpointOnlyRestoreIsBoundedAndFailsClosedOnSeedProvenance(t *testing.T) {
	full, label, _ := publishableHistory(t)
	checkpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Frontier) != 2 {
		t.Fatalf("fixture frontier = %v, want two branches", checkpoint.Frontier)
	}
	restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, allowMutation())
	if err != nil {
		t.Fatal(err)
	}
	if restored.StateInfo().Completeness != CompletenessBoundedIncomplete {
		t.Fatalf("checkpoint-only completeness = %q", restored.StateInfo().Completeness)
	}
	remove := setRemoveEvent(t, "bounded-remove", 50, "labels", "bug", []string{label.ID.Hex()}, checkpoint.Frontier)
	requireCode(t, restored.Apply(remove, allowMutation()), CodeMissingSeedProvenance)

	partial := scalarSetEvent(t, "bounded-partial", 51, "description", `"partial"`, checkpoint.Frontier[0])
	requireCode(t, restored.Apply(partial, allowMutation()), CodeInvalidCausalReference)
	fullCover := scalarSetEvent(t, "bounded-full", 52, "description", `"covered"`, checkpoint.Frontier...)
	requireStatus(t, restored.Apply(fullCover, allowMutation()), StatusApplied)
	after, err := restored.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if after.Task.Description != "covered" || !reflect.DeepEqual(after.Task.Labels, []string{"bug"}) {
		t.Fatalf("bounded projection = %#v", after.Task)
	}
}

func TestRestoreRejectsCorruptedOrMismatchedBasis(t *testing.T) {
	full, _, _ := publishableHistory(t)
	checkpoint, err := full.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	basis, err := full.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	basis.Digest = "corrupt"
	_, err = RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &basis, allowMutation())
	var materializerError *Error
	if !errors.As(err, &materializerError) || materializerError.Code != CodeInvalidValue {
		t.Fatalf("corrupt basis error = %v", err)
	}
	if _, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, AuthorizationDecision{Outcome: AuthorizationDeny}); err == nil {
		t.Fatal("unauthorized checkpoint restore succeeded")
	}
}
