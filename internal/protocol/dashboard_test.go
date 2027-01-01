package protocol

import (
	"strings"
	"testing"
)

// dashboardFixture builds a valid personal dashboard carrying every question
// kind the acceptance criteria name: an analytics series, a velocity chain, a
// saved-view count, and a project trend.
func dashboardFixture(t *testing.T) DashboardV1 {
	t.Helper()
	owner := strings.Repeat("ab", 32)
	repository := "30617:" + owner + ":manifest"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := DashboardCoordinate(owner, ViewScopePersonal, repository, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	cycle, err := CycleCoordinate(owner, repository, "c1")
	if err != nil {
		t.Fatal(err)
	}
	project, err := ProjectCoordinate(EntityProject, owner, repository, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	viewToken, err := SavedViewScopeToken(ViewScopePersonal, repository, "")
	if err != nil {
		t.Fatal(err)
	}
	view, err := SavedViewCoordinate(owner, ViewScopePersonal, viewToken, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	return DashboardV1{
		Schema: SchemaDashboardV1, Repository: repository,
		Scope: ViewScopePersonal, ScopeToken: repository, ID: "delivery",
		DashboardCoordinate: coordinate, Action: DashboardActionCreate,
		Owner: owner, Visibility: ViewVisibilityPersonal,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		Name: "Delivery",
		Widgets: []DashboardWidgetV1{
			{ID: "throughput", Title: "Throughput", Chart: DashboardChartLine, Question: DashboardQuestionV1{
				Kind: DashboardQuestionSeries, Measure: "throughput", Dimension: "team",
				Bucket: "day", Window: &DashboardWindowV1{From: 1_700_000_000, To: 1_700_600_000},
			}},
			{ID: "velocity", Title: "Velocity", Chart: DashboardChartLine, Question: DashboardQuestionV1{
				Kind: DashboardQuestionVelocityChain, Cycle: cycle,
			}},
			{ID: "open-work", Title: "Open work", Chart: DashboardChartNumber, Question: DashboardQuestionV1{
				Kind: DashboardQuestionSavedView, View: view, Mode: DashboardViewCount,
			}},
			{ID: "alpha", Title: "Alpha", Chart: DashboardChartTable, Question: DashboardQuestionV1{
				Kind: DashboardQuestionProjectTrend, Project: project, Bucket: "week",
			}},
		},
	}
}

func TestCanonicalDashboardAcceptsTheFixture(t *testing.T) {
	payload := dashboardFixture(t)
	canonical, err := CanonicalDashboardV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateDashboard(canonical); err != nil {
		t.Fatal(err)
	}
	entity, err := BuildDashboardEntity(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != EntityDashboard || entity.Scope != payload.ScopeToken || entity.ID != "personal.delivery" {
		t.Fatalf("entity identity=%q %q %q", entity.Type, entity.Scope, entity.ID)
	}
	decoded, err := DecodeDashboard(entity)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.DashboardCoordinate != payload.DashboardCoordinate || len(decoded.Widgets) != 4 {
		t.Fatalf("decoded=%+v", decoded)
	}
	// The d value is namespaced per dashboard, never a repository singleton.
	d, err := DashboardDValue(payload.Scope, payload.ScopeToken, payload.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d, "dashboard:") || !strings.HasSuffix(d, ":personal.delivery") {
		t.Fatalf("d value=%q", d)
	}
}

// Every refusal below is stated in the coordinator's exact words: closed
// vocabularies name themselves, and an extension is a new schema name.
func TestCanonicalDashboardRefusalVectors(t *testing.T) {
	for name, test := range map[string]struct {
		mutate  func(*DashboardV1)
		message string
	}{
		"unknown measure": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Question.Measure = "velocity" },
			message: "the vocabulary is closed and an extension is a new schema name",
		},
		"unknown dimension": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Question.Dimension = "sprint" },
			message: "the vocabulary is closed and an extension is a new schema name",
		},
		"unknown chart": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Chart = "pie" },
			message: "is not one of number, line, bar, or table",
		},
		"unknown question kind": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Question = DashboardQuestionV1{Kind: "forecast"} },
			message: "is not one of series, velocity-chain, burnup-cycle, project-trend, initiative-trend, or saved-view",
		},
		"chart matrix violation": {
			mutate:  func(d *DashboardV1) { d.Widgets[1].Chart = DashboardChartNumber },
			message: "cannot carry a velocity-chain question",
		},
		"saved-view count as table": {
			mutate: func(d *DashboardV1) {
				d.Widgets[2].Chart = DashboardChartTable
			},
			message: "saved-view count renders as a number",
		},
		"window on a velocity chain": {
			mutate: func(d *DashboardV1) {
				d.Widgets[1].Question.Window = &DashboardWindowV1{From: 1, To: 2}
			},
			message: "forbids a window",
		},
		"unknown bucket": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Question.Bucket = "month" },
			message: "the vocabulary is closed",
		},
		"duplicate widget id": {
			mutate:  func(d *DashboardV1) { d.Widgets[1].ID = d.Widgets[0].ID },
			message: "widget ids are unique within a dashboard",
		},
		"no widgets": {
			mutate:  func(d *DashboardV1) { d.Widgets = nil },
			message: "at least one widget",
		},
		"series carrying a cycle": {
			mutate:  func(d *DashboardV1) { d.Widgets[0].Question.Cycle = d.Widgets[1].Question.Cycle },
			message: "series question forbids cycle",
		},
		"create naming a predecessor": {
			mutate:  func(d *DashboardV1) { d.PreviousEventID = strings.Repeat("d", 64) },
			message: "opens a lineage and names no predecessor",
		},
		"visibility disagreeing with scope": {
			mutate:  func(d *DashboardV1) { d.Visibility = ViewVisibilityRepository },
			message: "visibility of a personal dashboard must be personal",
		},
	} {
		t.Run(name, func(t *testing.T) {
			payload := dashboardFixture(t)
			test.mutate(&payload)
			_, err := CanonicalDashboardV1(payload)
			if err == nil {
				t.Fatal("mutated dashboard was accepted")
			}
			if !strings.Contains(err.Error(), test.message) {
				t.Fatalf("refusal %q does not state %q", err.Error(), test.message)
			}
		})
	}
}

func TestDashboardWidgetBoundIsRefusedNotTruncated(t *testing.T) {
	payload := dashboardFixture(t)
	template := payload.Widgets[0]
	payload.Widgets = nil
	for index := 0; index <= MaxDashboardWidgets; index++ {
		widget := template
		widget.ID = widgetTestID(index)
		payload.Widgets = append(payload.Widgets, widget)
	}
	_, err := CanonicalDashboardV1(payload)
	if err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("oversized dashboard err=%v", err)
	}
}

func widgetTestID(index int) string {
	return "w" + strings.Repeat("a", index+1)
}

func TestDashboardTombstoneCarriesNoQuestions(t *testing.T) {
	payload := dashboardFixture(t)
	payload.Action = DashboardActionDelete
	payload.PreviousEventID = strings.Repeat("d", 64)
	if _, err := CanonicalDashboardV1(payload); err == nil || !strings.Contains(err.Error(), "must not carry widgets") {
		t.Fatalf("err=%v", err)
	}
	payload.Widgets = nil
	canonical, err := CanonicalDashboardV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !canonical.Deleted() {
		t.Fatal("tombstone must report deleted")
	}
}

func TestDashboardRevisionSuccessionIsImmutableAndTerminal(t *testing.T) {
	previous := dashboardFixture(t)
	next := dashboardFixture(t)
	next.Action = DashboardActionUpdate
	next.PreviousEventID = strings.Repeat("e", 64)
	if err := ValidateDashboardRevisionSuccession(previous, next); err != nil {
		t.Fatalf("honest succession refused: %v", err)
	}

	mutated := next
	mutated.Owner = strings.Repeat("cd", 32)
	if err := ValidateDashboardRevisionSuccession(previous, mutated); err == nil {
		t.Fatal("an owner change was accepted")
	}
	root := next
	root.Action = DashboardActionCreate
	root.PreviousEventID = ""
	if err := ValidateDashboardRevisionSuccession(previous, root); err == nil {
		t.Fatal("a second root replaced a revision")
	}
	deleted := previous
	deleted.Action = DashboardActionDelete
	deleted.Widgets = nil
	deleted.Description = ""
	deleted.PreviousEventID = strings.Repeat("f", 64)
	if err := ValidateDashboardRevisionSuccession(deleted, next); err == nil {
		t.Fatal("a tombstone accepted a successor")
	}
}
