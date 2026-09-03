package materializer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func testCycleCoordinate(t *testing.T, id string) string {
	t.Helper()
	owner := strings.Repeat("a", 64)
	coordinate, err := protocol.CycleCoordinate(owner, "30617:"+owner+":manifest", id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

// The frozen materializer is untouched by this workstream: cycle_id was already
// a scalar it folded, and membership is written by the same field/set and
// field/clear path every other scalar uses.
//
// This is a regression guard rather than new behaviour. If a future change gave
// cycle membership its own reducer, a task would have two places its cycle could
// converge, and the two could disagree.
func TestCycleMembershipMaterializesAsAnOrdinaryScalar(t *testing.T) {
	coordinate := testCycleCoordinate(t, "c-2026-01")
	other := testCycleCoordinate(t, "c-2026-02")

	state := protocol.TaskStateV3{ID: "t-1"}
	value, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyScalarValue(&state, "cycle_id", value, false); err != nil {
		t.Fatal(err)
	}
	if state.CycleID != coordinate {
		t.Fatalf("cycle_id = %q", state.CycleID)
	}

	// A move is one write, not a remove and an add: the field is a scalar, so a
	// task cannot be in two cycles even for the instant between two operations.
	moved, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyScalarValue(&state, "cycle_id", moved, false); err != nil {
		t.Fatal(err)
	}
	if state.CycleID != other {
		t.Fatalf("after a move cycle_id = %q", state.CycleID)
	}

	// Clearing leaves the task in no cycle at all, which is a different state
	// from being in one whose events have not arrived.
	if err := applyScalarValue(&state, "cycle_id", nil, true); err != nil {
		t.Fatal(err)
	}
	if state.CycleID != "" {
		t.Fatalf("after a departure cycle_id = %q", state.CycleID)
	}
}

// Project membership and cycle membership converge independently. A cycle move
// must not disturb the project set, because they answer different questions
// about the same task.
func TestCycleMembershipDoesNotDisturbProjectMembership(t *testing.T) {
	coordinate := testCycleCoordinate(t, "c-2026-01")
	projects := []string{"30910:" + strings.Repeat("a", 64) + ":project:x:y"}
	state := protocol.TaskStateV3{ID: "t-1", ProjectIDs: projects}
	value, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyScalarValue(&state, "cycle_id", value, false); err != nil {
		t.Fatal(err)
	}
	if len(state.ProjectIDs) != 1 || state.ProjectIDs[0] != projects[0] {
		t.Fatalf("project membership changed: %v", state.ProjectIDs)
	}
	if state.CycleID != coordinate {
		t.Fatalf("cycle_id = %q", state.CycleID)
	}
}
