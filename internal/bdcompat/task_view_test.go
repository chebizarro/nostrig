package bdcompat

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestPresentStatusMapping(t *testing.T) {
	cases := []struct {
		name          string
		rawStatus     string
		category      protocol.StatusCategory
		want          Status
		canceled      bool
		representable bool
	}{
		{"raw open", "open", protocol.StatusBacklog, StatusOpen, false, true},
		{"raw in progress", "in_progress", protocol.StatusStarted, StatusInProgress, false, true},
		{"raw blocked", "blocked", protocol.StatusStarted, StatusBlocked, false, true},
		{"raw deferred", "deferred", protocol.StatusBacklog, StatusDeferred, false, true},
		{"raw closed", "closed", protocol.StatusCompleted, StatusClosed, false, true},
		{"triage category", "triaging", protocol.StatusTriage, StatusOpen, false, true},
		{"unstarted category", "queued", protocol.StatusUnstarted, StatusOpen, false, true},
		{"started category", "reviewing", protocol.StatusStarted, StatusInProgress, false, true},
		{"completed category", "shipped", protocol.StatusCompleted, StatusClosed, false, true},
		{"canceled category", "abandoned", protocol.StatusCanceled, StatusClosed, true, true},
		{"unknown category", "weird", protocol.StatusCategory("unknown"), "", false, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := PresentStatus(testCase.rawStatus, testCase.category)
			if got.Status != testCase.want {
				t.Errorf("status = %q, want %q", got.Status, testCase.want)
			}
			if got.Canceled != testCase.canceled {
				t.Errorf("canceled = %v, want %v", got.Canceled, testCase.canceled)
			}
			if got.Representable != testCase.representable {
				t.Errorf("representable = %v, want %v", got.Representable, testCase.representable)
			}
		})
	}
}

// A started custom state must never be presented as blocked: bd users treat
// blocked as an actionable signal, and inferring it would be a lie.
func TestStartedCustomStateIsNotPresentedAsBlocked(t *testing.T) {
	got := PresentStatus("waiting_on_review", protocol.StatusStarted)
	if got.Status != StatusInProgress {
		t.Fatalf("status = %q, want in_progress", got.Status)
	}
}

// A canceled task is closed for bd, but the cancellation is never hidden.
func TestCanceledTaskIsClosedWithAnExplicitMarker(t *testing.T) {
	got := PresentStatus("closed", protocol.StatusCanceled)
	if got.Status != StatusClosed || !got.Canceled {
		t.Fatalf("got %+v, want closed with canceled=true", got)
	}
}

func TestParseStatusRejectsNonBeadsValues(t *testing.T) {
	for _, value := range []string{"", "pinned", "hooked", "archived", "todo"} {
		if _, err := ParseStatus(value); err == nil {
			t.Errorf("ParseStatus(%q) must fail", value)
		}
	}
	for _, value := range []string{"open", "IN_PROGRESS", "in-progress", "blocked", "deferred", "closed"} {
		if _, err := ParseStatus(value); err != nil {
			t.Errorf("ParseStatus(%q) failed: %v", value, err)
		}
	}
}

func TestParsePriorityAcceptsBothSpellings(t *testing.T) {
	for _, value := range []string{"0", "P0", "p0"} {
		got, err := ParsePriority(value)
		if err != nil || got != "P0" {
			t.Errorf("ParsePriority(%q) = %q, %v; want P0", value, got, err)
		}
	}
	for _, value := range []string{"5", "P5", "P9", "-1", "high", ""} {
		if _, err := ParsePriority(value); err == nil {
			t.Errorf("ParsePriority(%q) must fail", value)
		}
	}
}

// Manifest P9 has no bd equivalent. It is surfaced, never silently rewritten.
func TestPresentPriorityKeepsP9Unrepresentable(t *testing.T) {
	got := PresentPriority("P9")
	if got.Number != nil {
		t.Errorf("priority number = %v, want nil", *got.Number)
	}
	if got.ManifestPriority != "P9" {
		t.Errorf("manifest priority = %q, want P9", got.ManifestPriority)
	}
	if got.Representable {
		t.Error("P9 must not be representable in the Beads surface")
	}
}

func TestPresentTaskProjectsIdentifiersStatusAndOrthogonalFlags(t *testing.T) {
	view := PresentTask(TaskProjection{
		CanonicalID:      "task-canonical-1",
		PermanentAlias:   "bd-42",
		ProvisionalAlias: "bd-import-7",
		Aliases:          []string{"bd-42.1.1"},
		Title:            "Extract shared command services",
		Status:           "in_progress",
		Category:         protocol.StatusStarted,
		ManifestPriority: "P1",
		Pinned:           true,
		Hooked:           true,
	})
	if view.DisplayID != "bd-42" {
		t.Errorf("display id = %q, want bd-42", view.DisplayID)
	}
	if view.CanonicalID != "task-canonical-1" {
		t.Errorf("canonical id = %q, want task-canonical-1", view.CanonicalID)
	}
	if len(view.Aliases) != 3 {
		t.Errorf("aliases = %v, want all three retained", view.Aliases)
	}
	if view.Status != StatusInProgress {
		t.Errorf("status = %q, want in_progress", view.Status)
	}
	// Pinned and hooked are orthogonal: they never replace the status.
	if !view.Pinned || !view.Hooked {
		t.Errorf("pinned/hooked must be independent booleans, got %+v", view)
	}
	if view.Priority == nil || *view.Priority != 1 {
		t.Errorf("priority = %v, want 1", view.Priority)
	}
	if len(view.IncompleteReasons) != 0 {
		t.Errorf("unexpected incomplete reasons %v", view.IncompleteReasons)
	}
}

func TestPresentTaskQualifiesUnrepresentableProjections(t *testing.T) {
	view := PresentTask(TaskProjection{
		CanonicalID:      "task-canonical-2",
		Status:           "weird",
		Category:         protocol.StatusCategory("unknown"),
		ManifestPriority: "P9",
	})
	if len(view.IncompleteReasons) != 2 {
		t.Fatalf("expected status and priority to be reported as incomplete, got %v", view.IncompleteReasons)
	}
	if view.DisplayID != "task-canonical-2" {
		t.Errorf("display id must fall back to the canonical ID, got %q", view.DisplayID)
	}
}

func TestDisplayIdentifierPrefersPermanentThenProvisional(t *testing.T) {
	if got := DisplayIdentifier("canonical", "bd-1", "bd-import-1"); got != "bd-1" {
		t.Errorf("got %q, want bd-1", got)
	}
	if got := DisplayIdentifier("canonical", "", "bd-import-1"); got != "bd-import-1" {
		t.Errorf("got %q, want bd-import-1", got)
	}
	if got := DisplayIdentifier("canonical", "", ""); got != "canonical" {
		t.Errorf("got %q, want canonical", got)
	}
}
