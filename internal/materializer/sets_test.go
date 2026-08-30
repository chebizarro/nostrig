package materializer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func setAddEvent(t *testing.T, name string, createdAt int64, field, elementID, raw string, parents ...string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpSetAdd, Field: field, ElementID: elementID,
		Value: json.RawMessage(raw), Parents: append([]string(nil), parents...),
	})
}

func setRemoveEvent(t *testing.T, name string, createdAt int64, field, elementID string, observed, parents []string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpSetRemove, Field: field, ElementID: elementID,
		ObservedAdds: append([]string(nil), observed...), Parents: append([]string(nil), parents...),
	})
}

func TestObservedRemoveMasksOnlyNamedAddDots(t *testing.T) {
	m := newTestMaterializer(t)
	left := setAddEvent(t, "set-left", 10, "labels", "priority", `"left"`)
	right := setAddEvent(t, "set-right", 20, "labels", "priority", `"right"`)
	removeLeft := setRemoveEvent(t, "remove-left", 30, "labels", "priority",
		[]string{left.ID.Hex()}, []string{left.ID.Hex()})
	for _, event := range []*gonostr.Event{left, right, removeLeft} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if got, want := snapshot.Task.Labels, []string{"right"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	if len(m.Conflicts()) != 0 {
		t.Fatalf("removed dot retained conflict: %#v", m.Conflicts())
	}
}

func TestSetRemoveWaitsForUnseenDotThenValidatesCausality(t *testing.T) {
	m := newTestMaterializer(t)
	add := setAddEvent(t, "late-add", 10, "skills", "go", `"go"`)
	remove := setRemoveEvent(t, "early-remove", 20, "skills", "go", []string{add.ID.Hex()}, nil)
	result := m.Apply(remove, allowMutation())
	requireStatus(t, result, StatusPendingParent)
	if got, want := result.MissingParents, []string{add.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	result = m.Apply(add, allowMutation())
	requireStatus(t, result, StatusApplied)
	if len(result.Cascade) != 1 || result.Cascade[0].EventID != remove.ID.Hex() ||
		result.Cascade[0].Rejection == nil || result.Cascade[0].Rejection.Code != CodeInvalidCausalReference {
		t.Fatalf("cascade = %#v", result.Cascade)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if got, want := snapshot.Task.Skills, []string{"go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
}

func TestSetElementConflictUsesCausalLWWAndRetainsDifferentLoser(t *testing.T) {
	m := newTestMaterializer(t)
	older := setAddEvent(t, "set-conflict-old", 10, "labels", "color", `"red"`)
	newer := setAddEvent(t, "set-conflict-new", 20, "labels", "color", `"blue"`)
	requireStatus(t, m.Apply(newer, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(older, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if got, want := snapshot.Task.Labels, []string{"blue"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	conflicts := m.Conflicts()
	if len(conflicts) != 1 || conflicts[0].Kind != ConflictSetElement ||
		conflicts[0].Field != "set/labels/color" || conflicts[0].Winner.EventID != newer.ID.Hex() ||
		conflicts[0].Loser.EventID != older.ID.Hex() {
		t.Fatalf("conflicts = %#v", conflicts)
	}

	equal := newTestMaterializer(t)
	left := setAddEvent(t, "set-equal-left", 1, "labels", "same", `"same"`)
	right := setAddEvent(t, "set-equal-right", 2, "labels", "same", `"same"`)
	equal.Apply(left, allowMutation())
	equal.Apply(right, allowMutation())
	if len(equal.Conflicts()) != 0 {
		t.Fatalf("equal values conflicted: %#v", equal.Conflicts())
	}
}

func TestSetCollectionsProjectByStableElementID(t *testing.T) {
	m := newTestMaterializer(t)
	tests := []struct{ field, taskValue string }{
		{"skills", "go"}, {"spec_ids", "spec-1"}, {"project_ids", "project-1"},
		{"label_ids", "label-1"}, {"labels", "bug"}, {"commits", "abc123"},
		{"pull_requests", "https://example.test/pr/1"}, {"customer_request_refs", "customer-1"},
		{"intake_request_refs", "intake-1"}, {"aliases", "alias-1"},
	}
	for i, test := range tests {
		event := setAddEvent(t, "collection-"+test.field, int64(i+1), test.field, "element-"+test.field, mustJSON(test.taskValue))
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if !reflect.DeepEqual(snapshot.Task.Skills, []string{"go"}) || !reflect.DeepEqual(snapshot.Task.SpecIDs, []string{"spec-1"}) ||
		!reflect.DeepEqual(snapshot.Task.LabelIDs, []string{"label-1"}) || !reflect.DeepEqual(snapshot.Task.Commits, []string{"abc123"}) ||
		!reflect.DeepEqual(snapshot.Task.PullRequests, []string{"https://example.test/pr/1"}) {
		t.Fatalf("collections not projected: %#v", snapshot.Task)
	}
}

func TestEvidenceUsesEventDotAndCanBeObservedRemoved(t *testing.T) {
	m := newTestMaterializer(t)
	artifact := protocol.TaskArtifact{URL: "https://example.test/" + strings.Repeat("a", 64), SHA256: strings.Repeat("a", 64)}
	raw, _ := json.Marshal(artifact)
	attach := testEvent(t, "evidence-attach", 1, protocol.Operation{Op: protocol.OpEvidenceAttach, Value: raw})
	requireStatus(t, m.Apply(attach, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Evidence) != 1 || snapshot.Task.Evidence[0].SHA256 != artifact.SHA256 {
		t.Fatalf("evidence = %#v", snapshot.Task.Evidence)
	}
	remove := setRemoveEvent(t, "evidence-remove", 2, "evidence", attach.ID.Hex(),
		[]string{attach.ID.Hex()}, []string{attach.ID.Hex()})
	requireStatus(t, m.Apply(remove, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Evidence != nil {
		t.Fatalf("evidence survived observed remove: %#v", snapshot.Task.Evidence)
	}
}

func TestSetReducerRejectsUnknownFieldAndWrongValue(t *testing.T) {
	m := newTestMaterializer(t)
	requireCode(t, m.Apply(setAddEvent(t, "bad-set-field", 1, "future", "x", `"x"`), allowMutation()), CodeInvalidField)
	m = newTestMaterializer(t)
	requireCode(t, m.Apply(setAddEvent(t, "bad-set-value", 1, "labels", "x", `42`), allowMutation()), CodeInvalidValue)
}

func mustJSON(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
