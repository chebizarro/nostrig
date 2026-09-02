package bdcompat

import (
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const filterRepository = "30617:" +
	"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + ":filter-tests"

// A bd status must select both the raw Manifest status and its lifecycle
// categories, so a repository using custom workflow states still answers.
func TestStatusFilterSelectsRawStatusAndCategories(t *testing.T) {
	query, err := ListFilter{Statuses: []string{"open"}}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if len(query.Statuses) != 1 || query.Statuses[0] != "open" {
		t.Errorf("statuses = %v, want [open]", query.Statuses)
	}
	wanted := map[protocol.StatusCategory]bool{
		protocol.StatusTriage: true, protocol.StatusBacklog: true, protocol.StatusUnstarted: true,
	}
	if len(query.StatusCategories) != len(wanted) {
		t.Fatalf("categories = %v, want %d entries", query.StatusCategories, len(wanted))
	}
	for _, category := range query.StatusCategories {
		if !wanted[category] {
			t.Errorf("unexpected category %q for open", category)
		}
	}
}

// TestCustomWorkflowStatesStayDiscoverableThroughCategories pins the property
// configurable workflows depend on: a task whose raw status is a team's own
// state name is still found by the bd status that shares its fixed category.
// The mapping is unchanged by workflow configuration -- that is the point --
// so a bd user keeps seeing every task a custom state can hold.
func TestCustomWorkflowStatesStayDiscoverableThroughCategories(t *testing.T) {
	for bdStatus, custom := range map[string]protocol.StatusCategory{
		"open":        protocol.StatusBacklog,
		"in_progress": protocol.StatusStarted,
		"closed":      protocol.StatusCanceled,
	} {
		query, err := ListFilter{Statuses: []string{bdStatus}}.TaskQuery(filterRepository)
		if err != nil {
			t.Fatalf("TaskQuery(%s): %v", bdStatus, err)
		}
		found := false
		for _, category := range query.StatusCategories {
			if category == custom {
				found = true
			}
		}
		if !found {
			t.Fatalf("bd status %q does not select category %q, so a custom state in it would be invisible: %v",
				bdStatus, custom, query.StatusCategories)
		}
		// The raw status filter still names only the legacy spelling; a custom
		// state is reached through its category, never by renaming bd's terms.
		if len(query.Statuses) != 1 || query.Statuses[0] != bdStatus {
			t.Fatalf("bd status %q raw terms = %v", bdStatus, query.Statuses)
		}
	}
}

// Blocked is raw-only: inferring it from a category would present ordinary
// in-progress work as blocked.
func TestBlockedFilterIsRawStatusOnly(t *testing.T) {
	query, err := ListFilter{Statuses: []string{"blocked"}}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if len(query.StatusCategories) != 0 {
		t.Fatalf("blocked must not select categories, got %v", query.StatusCategories)
	}
}

func TestClosedFilterIncludesCanceled(t *testing.T) {
	query, err := ListFilter{Statuses: []string{"closed"}}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	var canceled bool
	for _, category := range query.StatusCategories {
		if category == protocol.StatusCanceled {
			canceled = true
		}
	}
	if !canceled {
		t.Errorf("closed must include the canceled category, got %v", query.StatusCategories)
	}
}

func TestPriorityFilterNormalizesBothSpellings(t *testing.T) {
	query, err := ListFilter{Priorities: []string{"0", "P4"}}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if len(query.Priorities) != 2 || query.Priorities[0] != 0 || query.Priorities[1] != 4 {
		t.Fatalf("priorities = %v, want [0 4]", query.Priorities)
	}
}

// Unsupported vocabulary is a usage error, never a silently dropped filter.
func TestUnsupportedFilterValuesAreUsageErrors(t *testing.T) {
	cases := []ListFilter{
		{Statuses: []string{"archived"}},
		{Priorities: []string{"P9"}},
		{Sort: "title-ish"},
		{Limit: -1},
		{Limit: MaxListLimit + 1},
	}
	for index, filter := range cases {
		_, err := filter.TaskQuery(filterRepository)
		if cliapp.Classify(err) != cliapp.ErrorUsage {
			t.Errorf("case %d: Classify = %q, want usage (err %v)", index, cliapp.Classify(err), err)
		}
	}
}

func TestTaskQueryRequiresARepository(t *testing.T) {
	_, err := ListFilter{}.TaskQuery("   ")
	if cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("Classify = %q, want usage", cliapp.Classify(err))
	}
}

func TestTaskQueryDefaultsAndSorting(t *testing.T) {
	query, err := ListFilter{}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if query.Limit != DefaultListLimit {
		t.Errorf("limit = %d, want %d", query.Limit, DefaultListLimit)
	}
	if query.Sort != indexstore.TaskSortUpdatedAt || query.Direction != indexstore.SortAscending {
		t.Errorf("sort = %q/%q, want updated_at ascending", query.Sort, query.Direction)
	}
	reversed, err := ListFilter{Reverse: true}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if reversed.Direction != indexstore.SortDescending {
		t.Errorf("direction = %q, want descending", reversed.Direction)
	}
}

// Labels are conjunctive: repeating --label narrows rather than widens.
func TestLabelFilterRequiresAllLabels(t *testing.T) {
	query, err := ListFilter{Labels: []string{"alpha", "beta,gamma"}}.TaskQuery(filterRepository)
	if err != nil {
		t.Fatalf("TaskQuery: %v", err)
	}
	if len(query.Labels.All) != 3 {
		t.Fatalf("labels = %v, want three required labels", query.Labels.All)
	}
	if len(query.Labels.Any) != 0 {
		t.Errorf("labels must not be disjunctive, got %v", query.Labels.Any)
	}
}

func TestParseEvaluationTime(t *testing.T) {
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now, err := ParseEvaluationTime("", func() time.Time { return fixed })
	if err != nil || !now.Equal(fixed) {
		t.Fatalf("default = %v, %v; want %v", now, err, fixed)
	}
	parsed, err := ParseEvaluationTime("2026-01-01T00:00:00Z", nil)
	if err != nil || !parsed.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("parsed = %v, %v", parsed, err)
	}
	if _, err := ParseEvaluationTime("yesterday", nil); cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("loose date parsing must be a usage error, got %v", err)
	}
}
