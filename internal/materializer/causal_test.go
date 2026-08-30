package materializer

import (
	"reflect"
	"sort"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func TestChildBeforeParentsQuarantinesAndCascadesDeterministically(t *testing.T) {
	m := newTestMaterializer(t)
	parentA := scalarSetEvent(t, "parent-a", 10, "title", `"a"`)
	parentB := scalarSetEvent(t, "parent-b", 20, "description", `"b"`)
	child := scalarSetEvent(t, "child", 30, "owner", `"child"`, parentA.ID.Hex(), parentB.ID.Hex())
	grandchild := scalarSetEvent(t, "grandchild", 40, "notes", `"grandchild"`, child.ID.Hex())

	grandchildResult := m.Apply(grandchild, allowMutation())
	requireStatus(t, grandchildResult, StatusPendingParent)
	childResult := m.Apply(child, allowMutation())
	requireStatus(t, childResult, StatusPendingParent)
	if got, want := childResult.MissingParents, sortedStrings(parentA.ID.Hex(), parentB.ID.Hex()); !reflect.DeepEqual(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	if info := m.StateInfo(); info.Completeness != CompletenessPendingParents || info.AppliedCount != 0 || info.PendingCount != 2 {
		t.Fatalf("state info = %#v", info)
	}

	requireStatus(t, m.Apply(parentA, allowMutation()), StatusApplied)
	result := m.Apply(parentB, allowMutation())
	requireStatus(t, result, StatusApplied)
	if got, want := cascadeIDs(result.Cascade), []string{child.ID.Hex(), grandchild.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cascade = %v, want %v", got, want)
	}
	if got, want := result.Frontier, []string{grandchild.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("result frontier = %v, want %v", got, want)
	}
	if got, want := m.Frontier(), []string{grandchild.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("frontier = %v, want %v", got, want)
	}
	if info := m.StateInfo(); info.Completeness != CompletenessComplete || info.AppliedCount != 4 || info.PendingCount != 0 {
		t.Fatalf("state info = %#v", info)
	}
}

func TestReadySiblingsUseConcurrentTupleOrder(t *testing.T) {
	m := newTestMaterializer(t)
	parent := scalarSetEvent(t, "ready-parent", 10, "title", `"parent"`)
	first := scalarSetEvent(t, "ready-first", 30, "description", `"first"`, parent.ID.Hex())
	second := scalarSetEvent(t, "ready-second", 20, "owner", `"second"`, parent.ID.Hex())
	requireStatus(t, m.Apply(first, allowMutation()), StatusPendingParent)
	requireStatus(t, m.Apply(second, allowMutation()), StatusPendingParent)
	result := m.Apply(parent, allowMutation())
	if got, want := cascadeIDs(result.Cascade), []string{second.ID.Hex(), first.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cascade = %v, want %v", got, want)
	}
	if got, want := m.Frontier(), sortedStrings(first.ID.Hex(), second.ID.Hex()); !reflect.DeepEqual(got, want) {
		t.Fatalf("frontier = %v, want %v", got, want)
	}
}

func TestTransitiveFrontierReduction(t *testing.T) {
	m := newTestMaterializer(t)
	root := scalarSetEvent(t, "frontier-root", 1, "title", `"root"`)
	middle := scalarSetEvent(t, "frontier-middle", 2, "description", `"middle"`, root.ID.Hex())
	leaf := scalarSetEvent(t, "frontier-leaf", 3, "owner", `"leaf"`, middle.ID.Hex())
	for _, event := range []*gonostr.Event{root, middle, leaf} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	if got, want := m.Frontier(), []string{leaf.ID.Hex()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("frontier = %v, want %v", got, want)
	}
}

func TestRejectedParentRejectsPendingDescendantsWithoutMutation(t *testing.T) {
	m := newTestMaterializer(t)
	badParent := scalarSetEvent(t, "bad-parent", 1, "priority", `8`)
	child := scalarSetEvent(t, "bad-child", 2, "title", `"must not apply"`, badParent.ID.Hex())
	requireStatus(t, m.Apply(child, allowMutation()), StatusPendingParent)
	result := m.Apply(badParent, allowMutation())
	requireCode(t, result, CodeInvalidValue)
	if len(result.Cascade) != 1 || result.Cascade[0].EventID != child.ID.Hex() ||
		result.Cascade[0].Rejection == nil || result.Cascade[0].Rejection.Code != CodeParentRejected {
		t.Fatalf("cascade = %#v", result.Cascade)
	}
	if info := m.StateInfo(); info.AppliedCount != 0 || info.PendingCount != 0 || info.RejectedCount != 2 {
		t.Fatalf("state info = %#v", info)
	}
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.Title != "" || len(snapshot.Frontier) != 0 {
		t.Fatalf("rejected chain mutated snapshot: %#v", snapshot)
	}
}

func TestPendingCycleFailsClosed(t *testing.T) {
	m := newTestMaterializer(t)
	leftID := idFor("cycle-left").Hex()
	rightID := idFor("cycle-right").Hex()
	left := scalarSetEvent(t, "cycle-left", 1, "title", `"left"`, rightID)
	right := scalarSetEvent(t, "cycle-right", 2, "title", `"right"`, leftID)
	requireStatus(t, m.Apply(left, allowMutation()), StatusPendingParent)
	result := m.Apply(right, allowMutation())
	requireCode(t, result, CodeInvalidCausalReference)
	if len(result.Cascade) != 1 || result.Cascade[0].EventID != leftID || result.Cascade[0].Rejection.Code != CodeParentRejected {
		t.Fatalf("cascade = %#v", result.Cascade)
	}
}

func cascadeIDs(results []CascadeResult) []string {
	ids := make([]string, len(results))
	for i, result := range results {
		ids[i] = result.EventID
	}
	return ids
}

func sortedStrings(values ...string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
