package materializer

import (
	"encoding/json"
	"reflect"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func dependencyAddEvent(t *testing.T, name string, createdAt int64, edge protocol.DependencyEdge, parents ...string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpDependencyAdd, Edge: &edge, Parents: append([]string(nil), parents...),
	})
}

func dependencyRemoveEvent(t *testing.T, name string, createdAt int64, edgeID string, parents ...string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpDependencyRemove, EdgeID: edgeID, Parents: append([]string(nil), parents...),
	})
}

func TestDependencyStableEdgeAddAndRemove(t *testing.T) {
	m := newTestMaterializer(t)
	edge := protocol.DependencyEdge{ID: "edge-1", Source: "task-1", Target: "task-2", Type: "blocks", Metadata: json.RawMessage(`{"z":1,"a":2}`)}
	add := dependencyAddEvent(t, "dependency-add", 10, edge)
	requireStatus(t, m.Apply(add, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Dependencies) != 1 || snapshot.Task.Dependencies[0].EdgeID != "edge-1" ||
		!reflect.DeepEqual(snapshot.Task.DependsOn, []string{"task-2"}) || string(snapshot.Task.Dependencies[0].Metadata) != `{"a":2,"z":1}` {
		t.Fatalf("dependencies = %#v depends_on=%v", snapshot.Task.Dependencies, snapshot.Task.DependsOn)
	}
	remove := dependencyRemoveEvent(t, "dependency-remove", 20, "edge-1", add.ID.Hex())
	requireStatus(t, m.Apply(remove, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Dependencies != nil || snapshot.Task.DependsOn != nil || snapshot.Task.DependencyCount != nil {
		t.Fatalf("dependency survived remove: %#v", snapshot.Task)
	}
}

func TestDependencyRemovePreservesConcurrentAdd(t *testing.T) {
	m := newTestMaterializer(t)
	left := dependencyAddEvent(t, "edge-left", 10, protocol.DependencyEdge{ID: "edge", Source: "task-1", Target: "left", Type: "blocks"})
	right := dependencyAddEvent(t, "edge-right", 20, protocol.DependencyEdge{ID: "edge", Source: "task-1", Target: "right", Type: "blocks"})
	removeLeft := dependencyRemoveEvent(t, "edge-remove-left", 30, "edge", left.ID.Hex())
	for _, event := range []*gonostr.Event{left, right, removeLeft} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Dependencies) != 1 || snapshot.Task.Dependencies[0].Target != "right" {
		t.Fatalf("dependencies = %#v", snapshot.Task.Dependencies)
	}
	if len(m.Conflicts()) != 0 {
		t.Fatalf("removed dependency version conflicted: %#v", m.Conflicts())
	}
}

func TestConcurrentDependencyVersionsUseCausalLWWAndConflict(t *testing.T) {
	m := newTestMaterializer(t)
	older := dependencyAddEvent(t, "edge-conflict-old", 10, protocol.DependencyEdge{ID: "edge", Source: "task-1", Target: "old", Type: "blocks"})
	newer := dependencyAddEvent(t, "edge-conflict-new", 20, protocol.DependencyEdge{ID: "edge", Source: "task-1", Target: "new", Type: "related"})
	m.Apply(newer, allowMutation())
	m.Apply(older, allowMutation())
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Dependencies) != 1 || snapshot.Task.Dependencies[0].Target != "new" {
		t.Fatalf("dependencies = %#v", snapshot.Task.Dependencies)
	}
	conflicts := m.Conflicts()
	if len(conflicts) != 1 || conflicts[0].Kind != ConflictDependencyEdge || conflicts[0].Field != "dependency/edge" ||
		conflicts[0].Winner.EventID != newer.ID.Hex() || conflicts[0].Loser.EventID != older.ID.Hex() {
		t.Fatalf("conflicts = %#v", conflicts)
	}
}

func TestDependencyProjectionOrderingAndExternalOmission(t *testing.T) {
	m := newTestMaterializer(t)
	external := "30910:" + idFor("external-owner").Hex() + ":external-task"
	events := []*gonostr.Event{
		dependencyAddEvent(t, "edge-z", 1, protocol.DependencyEdge{ID: "z", Source: "task-1", Target: "task-z", Type: "blocks"}),
		dependencyAddEvent(t, "edge-a", 2, protocol.DependencyEdge{ID: "a", Source: "task-1", Target: "task-a", Type: "blocks"}),
		dependencyAddEvent(t, "edge-ext", 3, protocol.DependencyEdge{ID: "external", Source: "task-1", Target: external, Type: "blocks"}),
	}
	for _, event := range events {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if got, want := []string{snapshot.Task.Dependencies[0].EdgeID, snapshot.Task.Dependencies[1].EdgeID, snapshot.Task.Dependencies[2].EdgeID}, []string{"a", "external", "z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("edge order = %v, want %v", got, want)
	}
	if got, want := snapshot.Task.DependsOn, []string{"task-a", "task-z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("depends_on = %v, want %v", got, want)
	}
}

func TestDependencyValidationIsAtomic(t *testing.T) {
	m := newTestMaterializer(t)
	badSource := dependencyAddEvent(t, "edge-bad-source", 1, protocol.DependencyEdge{ID: "edge", Source: "other", Target: "task-2", Type: "blocks"})
	requireCode(t, m.Apply(badSource, allowMutation()), CodeInvalidValue)
	if info := m.StateInfo(); info.AppliedCount != 0 || len(m.Frontier()) != 0 {
		t.Fatalf("bad edge mutated state: %#v", info)
	}
}
