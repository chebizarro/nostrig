package materializer

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func TestIndependentScalarFieldsMerge(t *testing.T) {
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "independent-title", 10, "title", `"title"`)
	description := scalarSetEvent(t, "independent-description", 20, "description", `"description"`)
	requireStatus(t, m.Apply(description, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(title, allowMutation()), StatusApplied)
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.Title != "title" || snapshot.Task.Description != "description" {
		t.Fatalf("task = %#v", snapshot.Task)
	}
	if conflicts := m.Conflicts(); len(conflicts) != 0 {
		t.Fatalf("conflicts = %#v", conflicts)
	}
}

func TestCausalScalarWriteSupersedesAncestorWithoutConflict(t *testing.T) {
	m := newTestMaterializer(t)
	ancestor := scalarSetEvent(t, "scalar-ancestor", 100, "title", `"ancestor"`)
	descendant := scalarSetEvent(t, "scalar-descendant", 1, "title", `"descendant"`, ancestor.ID.Hex())
	requireStatus(t, m.Apply(ancestor, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(descendant, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Title != "descendant" {
		t.Fatalf("title = %q, want descendant", snapshot.Task.Title)
	}
	if len(m.Conflicts()) != 0 {
		t.Fatalf("causal write produced conflict: %#v", m.Conflicts())
	}
}

func TestConcurrentScalarWinnerUsesTimestampThenEventID(t *testing.T) {
	t.Run("timestamp", func(t *testing.T) {
		m := newTestMaterializer(t)
		older := scalarSetEvent(t, "timestamp-older", 10, "title", `"older"`)
		newer := scalarSetEvent(t, "timestamp-newer", 20, "title", `"newer"`)
		requireStatus(t, m.Apply(newer, allowMutation()), StatusApplied)
		requireStatus(t, m.Apply(older, allowMutation()), StatusApplied)
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.Title != "newer" {
			t.Fatalf("title = %q, want newer", snapshot.Task.Title)
		}
		assertScalarConflict(t, m.Conflicts(), newer.ID.Hex(), older.ID.Hex())
	})

	t.Run("event id tie break", func(t *testing.T) {
		m := newTestMaterializer(t)
		left := scalarSetEvent(t, "tie-left", 10, "title", `"left"`)
		right := scalarSetEvent(t, "tie-right", 10, "title", `"right"`)
		requireStatus(t, m.Apply(left, allowMutation()), StatusApplied)
		requireStatus(t, m.Apply(right, allowMutation()), StatusApplied)
		winner, loser, wantTitle := right, left, "right"
		if left.ID.Hex() > right.ID.Hex() {
			winner, loser, wantTitle = left, right, "left"
		}
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.Title != wantTitle {
			t.Fatalf("title = %q, want %q", snapshot.Task.Title, wantTitle)
		}
		assertScalarConflict(t, m.Conflicts(), winner.ID.Hex(), loser.ID.Hex())
	})
}

func TestScalarConflictResolutionRequiresDescentFromEveryCandidate(t *testing.T) {
	t.Run("all candidates", func(t *testing.T) {
		m := newTestMaterializer(t)
		left := scalarSetEvent(t, "resolve-left", 10, "title", `"left"`)
		right := scalarSetEvent(t, "resolve-right", 20, "title", `"right"`)
		resolved := scalarSetEvent(t, "resolve-all", 1, "title", `"resolved"`, left.ID.Hex(), right.ID.Hex())
		for _, event := range []*gonostr.Event{left, right, resolved} {
			requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
		}
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.Title != "resolved" || len(m.Conflicts()) != 0 {
			t.Fatalf("snapshot=%#v conflicts=%#v", snapshot.Task, m.Conflicts())
		}
	})

	t.Run("winner only", func(t *testing.T) {
		m := newTestMaterializer(t)
		left := scalarSetEvent(t, "partial-left", 10, "title", `"left"`)
		right := scalarSetEvent(t, "partial-right", 20, "title", `"right"`)
		descendant := scalarSetEvent(t, "partial-descendant", 30, "title", `"descendant"`, right.ID.Hex())
		for _, event := range []*gonostr.Event{left, right, descendant} {
			requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
		}
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.Title != "descendant" {
			t.Fatalf("title = %q", snapshot.Task.Title)
		}
		assertScalarConflict(t, m.Conflicts(), descendant.ID.Hex(), left.ID.Hex())
	})
}

func TestScalarRegistryTypesAndClearSemantics(t *testing.T) {
	m := newTestMaterializer(t)
	events := []*gonostr.Event{
		scalarSetEvent(t, "types-title", 1, "title", `"typed"`),
		scalarSetEvent(t, "types-priority", 2, "priority", `4`),
		scalarSetEvent(t, "types-estimate", 3, "estimate_points", `8`),
		scalarSetEvent(t, "types-due", 4, "due_at", `12345`),
		scalarSetEvent(t, "types-archived", 5, "archived_at", `12346`),
		scalarSetEvent(t, "types-pinned", 6, "pinned", `true`),
		scalarSetEvent(t, "types-metadata", 7, "metadata/source", `"test"`),
	}
	for _, event := range events {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Priority == nil || *snapshot.Task.Priority != 4 ||
		snapshot.Task.EstimatePoints == nil || *snapshot.Task.EstimatePoints != 8 ||
		snapshot.Task.DueAt == nil || *snapshot.Task.DueAt != 12345 ||
		snapshot.Task.ArchivedAt == nil || *snapshot.Task.ArchivedAt != 12346 ||
		!snapshot.Task.Pinned || snapshot.Task.Metadata["source"] != "test" {
		t.Fatalf("typed task = %#v", snapshot.Task)
	}

	clearPriority := scalarClearEvent(t, "clear-priority", 10, "priority", events[1].ID.Hex())
	clearArchived := scalarClearEvent(t, "clear-archived", 11, "archived_at", events[4].ID.Hex())
	clearMetadata := scalarClearEvent(t, "clear-metadata", 12, "metadata/source", events[6].ID.Hex())
	requireStatus(t, m.Apply(clearPriority, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(clearArchived, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(clearMetadata, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Priority != nil || snapshot.Task.ArchivedAt != nil || snapshot.Task.Metadata != nil {
		t.Fatalf("clear task = %#v", snapshot.Task)
	}
}

func TestScalarRegistryRejectsUnknownAndMismatchedValuesAtomically(t *testing.T) {
	tests := []struct {
		name  string
		event func(*testing.T) *gonostr.Event
		code  RejectionCode
	}{
		{"unknown system field", func(t *testing.T) *gonostr.Event { return scalarSetEvent(t, "bad-status", 1, "status", `"open"`) }, CodeInvalidField},
		{"clear title", func(t *testing.T) *gonostr.Event { return scalarClearEvent(t, "bad-clear-title", 1, "title") }, CodeInvalidField},
		{"priority", func(t *testing.T) *gonostr.Event { return scalarSetEvent(t, "bad-priority", 1, "priority", `8`) }, CodeInvalidValue},
		{"estimate", func(t *testing.T) *gonostr.Event {
			return scalarSetEvent(t, "bad-estimate", 1, "estimate_points", `-1`)
		}, CodeInvalidValue},
		{"boolean", func(t *testing.T) *gonostr.Event { return scalarSetEvent(t, "bad-bool", 1, "pinned", `"true"`) }, CodeInvalidValue},
		{"metadata key", func(t *testing.T) *gonostr.Event { return scalarSetEvent(t, "bad-metadata", 1, "metadata/", `"x"`) }, CodeInvalidField},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newTestMaterializer(t)
			requireCode(t, m.Apply(test.event(t), allowMutation()), test.code)
			if info := m.StateInfo(); info.AppliedCount != 0 || len(m.Frontier()) != 0 {
				t.Fatalf("rejected scalar partially mutated state: %#v", info)
			}
		})
	}
}

func TestScalarDAGConvergesAcrossEveryPermutation(t *testing.T) {
	left := scalarSetEvent(t, "perm-left", 10, "title", `"left"`)
	right := scalarSetEvent(t, "perm-right", 20, "title", `"right"`)
	description := scalarSetEvent(t, "perm-description", 15, "description", `"description"`)
	resolved := scalarSetEvent(t, "perm-resolved", 5, "title", `"resolved"`, left.ID.Hex(), right.ID.Hex())
	owner := scalarSetEvent(t, "perm-owner", 25, "owner", `"owner"`, resolved.ID.Hex())
	events := []*gonostr.Event{left, right, description, resolved, owner}

	var baselineSnapshot, baselineConflicts []byte
	permutations := 0
	forEachPermutation(events, func(permutation []*gonostr.Event) {
		m := newTestMaterializer(t)
		for _, event := range permutation {
			result := m.Apply(event, allowMutation())
			if result.Status != StatusApplied && result.Status != StatusPendingParent {
				t.Fatalf("permutation rejected %s: %#v", event.ID.Hex(), result.Rejection)
			}
		}
		if info := m.StateInfo(); info.PendingCount != 0 || info.AppliedCount != len(events) {
			t.Fatalf("incomplete permutation state: %#v", info)
		}
		snapshot, err := snapshotForReducerTest(m)
		if err != nil {
			t.Fatal(err)
		}
		snapshotJSON, _ := json.Marshal(snapshot)
		conflictsJSON, _ := json.Marshal(m.Conflicts())
		if permutations == 0 {
			baselineSnapshot = snapshotJSON
			baselineConflicts = conflictsJSON
		} else if !bytes.Equal(snapshotJSON, baselineSnapshot) || !bytes.Equal(conflictsJSON, baselineConflicts) {
			t.Fatalf("permutation diverged\nsnapshot: %s\nwant: %s\nconflicts: %s\nwant: %s",
				snapshotJSON, baselineSnapshot, conflictsJSON, baselineConflicts)
		}
		permutations++
	})
	if permutations != 120 {
		t.Fatalf("permutations = %d, want 120", permutations)
	}
}

func assertScalarConflict(t *testing.T, conflicts []Conflict, winner, loser string) {
	t.Helper()
	if len(conflicts) != 1 || conflicts[0].Kind != ConflictScalar || conflicts[0].Field != "title" ||
		conflicts[0].Winner.EventID != winner || conflicts[0].Loser.EventID != loser {
		t.Fatalf("conflicts = %#v, want winner=%s loser=%s", conflicts, winner, loser)
	}
}

func forEachPermutation(events []*gonostr.Event, visit func([]*gonostr.Event)) {
	working := append([]*gonostr.Event(nil), events...)
	var permute func(int)
	permute = func(index int) {
		if index == len(working) {
			visit(append([]*gonostr.Event(nil), working...))
			return
		}
		for i := index; i < len(working); i++ {
			working[index], working[i] = working[i], working[index]
			permute(index + 1)
			working[index], working[i] = working[i], working[index]
		}
	}
	permute(0)
}

func TestCanonicalConflictJSONIsStable(t *testing.T) {
	m := newTestMaterializer(t)
	first := scalarSetEvent(t, "json-first", 1, "title", `"first"`)
	second := scalarSetEvent(t, "json-second", 2, "title", `"second"`)
	m.Apply(first, allowMutation())
	m.Apply(second, allowMutation())
	left, _ := json.Marshal(m.Conflicts())
	right, _ := json.Marshal(m.Conflicts())
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("conflicts changed: %s != %s", left, right)
	}
}

// The V2 compatibility document names a creator and a last-change time, and it
// is read back from V3 alone. Both must therefore be carriable operations in
// the closed scalar registry: while they were not, every projection dropped
// them and no legacy document could equal its own projection.
func TestCreatorAndUpdateTimeAreCarriedIntoTheV2Projection(t *testing.T) {
	m := newTestMaterializer(t)
	author := "6731ca60e85154d295a4e81fa476f433b277dbf7a59e06a092ff837a61322375"
	requireStatus(t, m.Apply(scalarSetEvent(t, "creator-title", 10, "title", `"carried"`), allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(scalarSetEvent(t, "creator-by", 10, "created_by", `"`+author+`"`), allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(scalarSetEvent(t, "creator-at", 10, "created_at", `1700000000`), allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(scalarSetEvent(t, "creator-updated", 10, "updated_at", `1700000600`), allowMutation()), StatusApplied)

	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.CreatedBy != author || snapshot.Task.UpdatedAt == nil || *snapshot.Task.UpdatedAt != 1700000600 {
		t.Fatalf("V3 state lost creator or update time: %#v", snapshot.Task)
	}
	projected, err := ProjectV3ToV2(snapshot.Task)
	if err != nil {
		t.Fatal(err)
	}
	if projected.CreatedBy != author {
		t.Fatalf("V2 projection created_by = %q, want %q", projected.CreatedBy, author)
	}
	if projected.Updated == nil || projected.Updated.AsTime().Unix() != 1700000600 {
		t.Fatalf("V2 projection updated = %v, want 1700000600", projected.Updated)
	}
	if projected.Created == nil || projected.Created.AsTime().Unix() != 1700000000 {
		t.Fatalf("V2 projection created = %v, want 1700000000", projected.Created)
	}
}
