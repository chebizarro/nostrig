package graphql

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/cliapp"
)

func TestGraphQLErrorEmitsConflictDetails(t *testing.T) {
	details := []cliapp.QueueEntryConflict{
		{EntryID: "entry-1", Reason: "stale_revision: task-1 base_event_id conflict"},
		{EntryID: "entry-2", Reason: "active_claim: task-2 is already claimed"},
	}
	underlying := cliapp.ConflictWithDetails(cliapp.ReasonQueueFlushConflicted, details,
		errors.New("2 queued mutation(s) conflicted with the authoritative revision"))

	wrapped := classify(underlying)
	if wrapped == nil {
		t.Fatal("classify returned nil")
	}

	ext := wrapped.Extensions()
	if ext == nil {
		t.Fatal("Extensions returned nil")
	}
	if ext["code"] != CodeConflict {
		t.Fatalf("code = %q, want %q", ext["code"], CodeConflict)
	}

	cd, ok := ext["conflict_details"]
	if !ok {
		t.Fatal("Extensions missing conflict_details key")
	}
	lst, ok := cd.([]cliapp.QueueEntryConflict)
	if !ok {
		t.Fatalf("conflict_details is %T, want []cliapp.QueueEntryConflict", cd)
	}
	if len(lst) != 2 {
		t.Fatalf("got %d entries, want 2", len(lst))
	}
	got := make(map[string]string)
	for _, d := range lst {
		got[d.EntryID] = d.Reason
	}
	if got["entry-1"] != "stale_revision: task-1 base_event_id conflict" ||
		got["entry-2"] != "active_claim: task-2 is already claimed" {
		t.Fatalf("unexpected details: %#v", lst)
	}
}
