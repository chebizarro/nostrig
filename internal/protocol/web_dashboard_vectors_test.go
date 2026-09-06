package protocol

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

var updateWebDashboardVectors = flag.Bool("update-web-dashboard-vectors", false, "update browser dashboard entity vectors")

const webDashboardVectorPath = "testdata/web/v1/dashboard-entities.json"

type webDashboardCorpus struct {
	Schema  string            `json:"schema"`
	Vectors []webEntityVector `json:"vectors"`
}

// webDashboardVectors builds the browser certification set for
// manifest.dashboard.v1: accepted entities whose canonical bytes the TS port
// must reproduce exactly, and refused entities whose refusal strings it must
// state in the coordinator's exact words.
func webDashboardVectors(t *testing.T) []webEntityVector {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + owner + ":" + policyD
	policyEvent := strings.Repeat("b", 64)
	at := time.Unix(1_700_000_000, 0).UTC()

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
	initiative, err := ProjectCoordinate(EntityInitiative, owner, repository, "north")
	if err != nil {
		t.Fatal(err)
	}
	viewToken, err := SavedViewScopeToken(ViewScopePersonal, repository, "")
	if err != nil {
		t.Fatal(err)
	}
	view, err := SavedViewCoordinate(owner, ViewScopePersonal, viewToken, "everything")
	if err != nil {
		t.Fatal(err)
	}

	dashboard := DashboardV1{
		Schema: SchemaDashboardV1, Repository: repository,
		Scope: ViewScopePersonal, ScopeToken: repository, ID: "delivery",
		DashboardCoordinate: coordinate, Action: DashboardActionCreate,
		Owner: owner, Visibility: ViewVisibilityPersonal,
		Policy: policy, PolicyEventID: policyEvent,
		Name: "Delivery",
		Widgets: []DashboardWidgetV1{
			{ID: "throughput", Title: "Throughput", Chart: DashboardChartLine, Question: DashboardQuestionV1{
				Kind: DashboardQuestionSeries, Measure: "throughput", Dimension: "team",
				Bucket: "day", Window: &DashboardWindowV1{From: 1_700_000_000, To: 1_700_600_000},
			}},
			{ID: "velocity", Title: "Velocity", Chart: DashboardChartBar, Question: DashboardQuestionV1{
				Kind: DashboardQuestionVelocityChain, Cycle: cycle,
			}},
			{ID: "burnup", Title: "Burnup", Chart: DashboardChartLine, Question: DashboardQuestionV1{
				Kind: DashboardQuestionBurnupCycle, Cycle: cycle, Bucket: "day",
			}},
			{ID: "alpha", Title: "Alpha", Chart: DashboardChartTable, Question: DashboardQuestionV1{
				Kind: DashboardQuestionProjectTrend, Project: project,
			}},
			{ID: "north", Title: "North", Chart: DashboardChartNumber, Question: DashboardQuestionV1{
				Kind: DashboardQuestionInitiativeTrend, Project: initiative,
			}},
			{ID: "everything", Title: "Everything", Chart: DashboardChartNumber, Question: DashboardQuestionV1{
				Kind: DashboardQuestionSavedView, View: view, Mode: DashboardViewCount,
			}},
		},
	}
	tombstone := DashboardV1{
		Schema: SchemaDashboardV1, Repository: repository,
		Scope: ViewScopePersonal, ScopeToken: repository, ID: "delivery",
		DashboardCoordinate: coordinate, Action: DashboardActionDelete,
		Owner: owner, Visibility: ViewVisibilityPersonal,
		Policy: policy, PolicyEventID: policyEvent,
		PreviousEventID: strings.Repeat("c", 64), Name: "Delivery",
	}

	build := func(payload DashboardV1) gonostr.Event {
		t.Helper()
		entity, err := BuildDashboardEntity(payload)
		if err != nil {
			t.Fatal(err)
		}
		event, err := buildEntityVectorEvent(entity, owner, at)
		if err != nil {
			t.Fatal(err)
		}
		return *event
	}

	dashboardEvent := build(dashboard)
	tombstoneEvent := build(tombstone)

	unknownMeasure := dashboardEvent
	mutateEntityData(t, &unknownMeasure, func(data map[string]any) {
		widgets := data["widgets"].([]any)
		widgets[0].(map[string]any)["question"].(map[string]any)["measure"] = "velocity"
	})
	unknownChart := dashboardEvent
	mutateEntityData(t, &unknownChart, func(data map[string]any) {
		widgets := data["widgets"].([]any)
		widgets[0].(map[string]any)["chart"] = "pie"
	})
	chartMatrix := dashboardEvent
	mutateEntityData(t, &chartMatrix, func(data map[string]any) {
		widgets := data["widgets"].([]any)
		widgets[1].(map[string]any)["chart"] = "number"
	})
	duplicateWidget := dashboardEvent
	mutateEntityData(t, &duplicateWidget, func(data map[string]any) {
		widgets := data["widgets"].([]any)
		widgets[1].(map[string]any)["id"] = widgets[0].(map[string]any)["id"]
	})
	countAsTable := dashboardEvent
	mutateEntityData(t, &countAsTable, func(data map[string]any) {
		widgets := data["widgets"].([]any)
		widgets[5].(map[string]any)["chart"] = "table"
	})
	tombstoneWithWidgets := tombstoneEvent
	mutateEntityData(t, &tombstoneWithWidgets, func(data map[string]any) {
		data["widgets"] = []any{map[string]any{
			"id": "ghost", "title": "Ghost", "chart": "number",
			"question": map[string]any{"kind": "saved-view", "view": view, "mode": "count"},
		}}
	})

	return []webEntityVector{
		{Name: "dashboard-create", About: "a canonical personal dashboard carrying every question kind", Event: dashboardEvent},
		{Name: "dashboard-delete", About: "the terminal tombstone: identity spent, no questions carried", Event: tombstoneEvent},
		{Name: "dashboard-unknown-measure-refused", About: "a measure outside the frozen vocabulary", Event: unknownMeasure},
		{Name: "dashboard-unknown-chart-refused", About: "a chart outside the closed vocabulary", Event: unknownChart},
		{Name: "dashboard-chart-matrix-refused", About: "a number chart carrying a velocity-chain question", Event: chartMatrix},
		{Name: "dashboard-duplicate-widget-refused", About: "two widgets sharing one id", Event: duplicateWidget},
		{Name: "dashboard-count-as-table-refused", About: "a saved-view count rendered as a table", Event: countAsTable},
		{Name: "dashboard-tombstone-widgets-refused", About: "a delete revision still carrying widgets", Event: tombstoneWithWidgets},
	}
}

func TestWebDashboardEntityGoldenVectors(t *testing.T) {
	corpus := webDashboardCorpus{Schema: "manifest.web-dashboard-entities.v1", Vectors: webDashboardVectors(t)}
	for index := range corpus.Vectors {
		vector := &corpus.Vectors[index]
		entity, err := ValidateCollaborationEntityEvent(&vector.Event)
		vector.Accepted = err == nil
		if err != nil {
			vector.Error = err.Error()
			continue
		}
		vector.Type = string(entity.Type)
		payload, err := DecodeDashboard(*entity)
		if err != nil {
			t.Fatalf("%s validated but did not decode: %v", vector.Name, err)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		vector.Canonical = string(encoded)
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebDashboardVectors {
		if err := os.MkdirAll(filepath.Dir(webDashboardVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webDashboardVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webDashboardVectorPath)
	if err != nil {
		t.Fatalf("read web dashboard vectors: %v; run with -update-web-dashboard-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web dashboard entity corpus drifted:\n%s", want)
	}
	accepted := 0
	for _, vector := range corpus.Vectors {
		if vector.Accepted {
			accepted++
		}
	}
	if accepted != 2 {
		t.Fatalf("expected 2 accepted vectors, got %d", accepted)
	}
}
