package analytics

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// dashboardCorpus extends the project-trend corpus with everything the
// acceptance dashboard asks about: an open cycle, a saved view, and the
// signed dashboard itself — all created through ordinary signed entity events
// ingested by the indexer, so replay reconstructs the whole thing.
type dashboardCorpus struct {
	*trendCorpus
	cycle       string
	view        string
	dashboard   string
	dashboardID string // signed entity event id
	events      []*gonostr.Event
}

func buildDashboardCorpus(t *testing.T) *dashboardCorpus {
	t.Helper()
	base := buildTrendCorpus(t)
	c := &dashboardCorpus{trendCorpus: base}
	owner := base.owner.Public().Hex()
	day0 := time.Unix(base.t0, 0).UTC()

	// An open cycle over days 0..7, with task-c a member.
	cycleCoordinate, err := protocol.CycleCoordinate(owner, base.repository, "c1")
	if err != nil {
		t.Fatal(err)
	}
	c.cycle = cycleCoordinate
	cyclePayload := protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: base.repository, ID: "c1",
		CycleCoordinate: cycleCoordinate, Action: protocol.CycleActionCreate,
		Creator: owner, Policy: base.policy, PolicyEventID: base.policyEvent,
		Sequence: 1, Name: "Cycle c1", TimeZone: "UTC",
		StartDate: day0.Format("2006-01-02"), EndDate: day0.AddDate(0, 0, 7).Format("2006-01-02"),
		CooldownDays:   0,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentDisabled,
	}
	cycleEvent, err := nostrig.BuildCycleEntityEvent(cyclePayload, base.at(-300))
	if err != nil {
		t.Fatal(err)
	}
	base.sign(t, cycleEvent)

	raw, err := json.Marshal(cycleCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	base.operation(t, "task-c", day+30, protocol.Operation{
		Op: protocol.OpFieldSet, Field: protocol.CycleMembershipField,
		Value: raw, Targets: []string{cycleCoordinate},
	})

	// A personal saved view with no filter: every task in the repository.
	viewToken, err := protocol.SavedViewScopeToken(protocol.ViewScopePersonal, base.repository, "")
	if err != nil {
		t.Fatal(err)
	}
	viewCoordinate, err := protocol.SavedViewCoordinate(owner, protocol.ViewScopePersonal, viewToken, "everything")
	if err != nil {
		t.Fatal(err)
	}
	c.view = viewCoordinate
	viewPayload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: base.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: viewToken, ID: "everything",
		ViewCoordinate: viewCoordinate, Action: protocol.SavedViewActionCreate, Owner: owner,
		Visibility: protocol.ViewVisibilityPersonal,
		Policy:     base.policy, PolicyEventID: base.policyEvent,
		Name: "Everything", TimeZone: "UTC",
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
	viewEvent, err := nostrig.BuildSavedViewEntityEvent(viewPayload, base.at(100))
	if err != nil {
		t.Fatal(err)
	}
	base.sign(t, viewEvent)

	// The dashboard itself: the four acceptance widgets, published as one
	// signed entity through the same registry-shaped path everything uses.
	dashboardCoordinate, err := protocol.DashboardCoordinate(owner, protocol.ViewScopePersonal, base.repository, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	c.dashboard = dashboardCoordinate
	dashboardPayload := protocol.DashboardV1{
		Schema: protocol.SchemaDashboardV1, Repository: base.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: base.repository, ID: "delivery",
		DashboardCoordinate: dashboardCoordinate, Action: protocol.DashboardActionCreate,
		Owner: owner, Visibility: protocol.ViewVisibilityPersonal,
		Policy: base.policy, PolicyEventID: base.policyEvent,
		Name: "Delivery",
		Widgets: []protocol.DashboardWidgetV1{
			{ID: "throughput", Title: "Throughput", Chart: protocol.DashboardChartLine, Question: protocol.DashboardQuestionV1{
				Kind: protocol.DashboardQuestionSeries, Measure: "throughput", Dimension: "team",
			}},
			{ID: "velocity", Title: "Velocity", Chart: protocol.DashboardChartLine, Question: protocol.DashboardQuestionV1{
				Kind: protocol.DashboardQuestionVelocityChain, Cycle: cycleCoordinate,
			}},
			{ID: "everything", Title: "Everything", Chart: protocol.DashboardChartNumber, Question: protocol.DashboardQuestionV1{
				Kind: protocol.DashboardQuestionSavedView, View: viewCoordinate, Mode: protocol.DashboardViewCount,
			}},
			{ID: "alpha", Title: "Alpha", Chart: protocol.DashboardChartTable, Question: protocol.DashboardQuestionV1{
				Kind: protocol.DashboardQuestionProjectTrend, Project: base.alpha,
				Bucket: "day", Window: &protocol.DashboardWindowV1{From: base.t0, To: base.t0 + 6*day},
			}},
		},
	}
	dashboardEvent, err := nostrig.BuildDashboardEntityEvent(dashboardPayload, base.at(200))
	if err != nil {
		t.Fatal(err)
	}
	base.sign(t, dashboardEvent)
	c.dashboardID = dashboardEvent.ID.Hex()
	c.events = base.events
	return c
}

func (c *dashboardCorpus) loadDashboard(t *testing.T, store indexstore.Store) indexstore.DashboardRecord {
	t.Helper()
	key, err := indexstore.DashboardKeyForCoordinate(c.dashboard)
	if err != nil {
		t.Fatal(err)
	}
	var record indexstore.DashboardRecord
	var found bool
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(context.Background(), c.repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Dashboard(context.Background(), key, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("dashboard was not projected")
	}
	return record
}

func stripRenderGenerations(render DashboardRender) DashboardRender {
	render.EvidenceGeneration = ""
	for index := range render.Widgets {
		widget := &render.Widgets[index]
		if widget.Series != nil {
			series := *widget.Series
			series.EvidenceGeneration = ""
			widget.Series = &series
		}
		if widget.Velocity != nil {
			velocity := *widget.Velocity
			velocity.EvidenceGeneration = ""
			widget.Velocity = &velocity
		}
		if widget.Burnup != nil {
			burnup := *widget.Burnup
			burnup.EvidenceGeneration = ""
			widget.Burnup = &burnup
		}
		if widget.ProjectTrend != nil {
			trend := *widget.ProjectTrend
			trend.EvidenceGeneration = ""
			widget.ProjectTrend = &trend
		}
	}
	return render
}

// The acceptance path end to end: a dashboard with a throughput line, a
// velocity-chain widget, a saved-view count, and a project-trend table is
// created via signed entities; replay reconstructs it; render derives all
// four at ONE shared evidence frontier with per-widget coverage.
func TestDashboardRenderDerivesEveryWidgetAtOneFrontier(t *testing.T) {
	ctx := context.Background()
	c := buildDashboardCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	record := c.loadDashboard(t, store)
	if record.EventID != c.dashboardID || len(record.Dashboard.Widgets) != 4 {
		t.Fatalf("projected dashboard=%+v", record)
	}

	request := DashboardRenderRequest{
		Repository: c.repository, Dashboard: record.Dashboard, DashboardEventID: record.EventID,
		WindowFrom: c.t0, WindowTo: c.t0 + 6*day, EvaluatedAt: c.t0 + 6*day,
	}
	render, err := RenderDashboard(ctx, store, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(render.Widgets) != 4 || render.EvidenceFrontierDigest == "" {
		t.Fatalf("render=%+v", render)
	}
	if render.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("completeness=%s widgets=%+v", render.Completeness, render.Widgets)
	}

	// The throughput widget used the render's window override: tasks a and b
	// completed inside it, c stayed started.
	throughput := render.Widgets[0]
	if throughput.Series == nil || throughput.Series.Totals.Aggregate.Tasks != 2 {
		t.Fatalf("throughput=%+v", throughput)
	}
	// The velocity widget walked the one-cycle chain to its open tip.
	velocity := render.Widgets[1]
	if velocity.Velocity == nil || len(velocity.Velocity.Points) != 1 ||
		velocity.Velocity.Points[0].Closed || velocity.Velocity.Points[0].InitialScope.Tasks != 1 {
		t.Fatalf("velocity=%+v", velocity)
	}
	// The saved-view count widget evaluated the filterless view: every task.
	count := render.Widgets[2]
	if count.ViewCount == nil || *count.ViewCount != 3 || count.ViewEventID == "" {
		t.Fatalf("count=%+v", count)
	}
	// The project-trend table used its stored window and bucket.
	alpha := render.Widgets[3]
	if alpha.ProjectTrend == nil || len(alpha.ProjectTrend.Samples) != 6 {
		t.Fatalf("alpha=%+v", alpha)
	}
	if final := alpha.ProjectTrend.Samples[5]; final.Tasks.TotalCount != 1 || final.Tasks.CompletedCount != 1 {
		t.Fatalf("alpha final sample=%+v", final)
	}

	// Every widget's evidence is inside the one shared frontier, cited once.
	shared := map[string]struct{}{}
	for _, id := range render.EvidenceFrontier {
		shared[id] = struct{}{}
	}
	for _, widget := range render.Widgets {
		for _, id := range widgetFrontier(widget) {
			if _, ok := shared[id]; !ok {
				t.Fatalf("widget %s evidence %s is outside the shared frontier", widget.ID, id)
			}
		}
	}

	// Replay reconstructs: reversed ingestion converges on the identical
	// projection and the identical rendering, modulo generation names.
	reversed := make([]*gonostr.Event, 0, len(c.events))
	for index := len(c.events) - 1; index >= 0; index-- {
		reversed = append(reversed, c.events[index])
	}
	replayStore := c.open(t, filepath.Join(t.TempDir(), "replayed.db"), reversed)
	replayRecord := c.loadDashboard(t, replayStore)
	if replayRecord.ProjectionDigest != record.ProjectionDigest {
		t.Fatalf("replay diverged: %s vs %s", replayRecord.ProjectionDigest, record.ProjectionDigest)
	}
	replayRequest := request
	replayRequest.Dashboard, replayRequest.DashboardEventID = replayRecord.Dashboard, replayRecord.EventID
	replayRender, err := RenderDashboard(ctx, replayStore, replayRequest)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(stripRenderGenerations(render))
	second, _ := json.Marshal(stripRenderGenerations(replayRender))
	if string(first) != string(second) {
		t.Fatalf("replayed render changed bytes:\n%s\n%s", first, second)
	}
}

// A widget whose stored question could not be validated never exists — the
// coordinator refuses it at validation, in its exact words — and a widget
// that cannot be derived at render refuses itself without hiding the rest.
func TestDashboardRefusalsAreStatedNotSilent(t *testing.T) {
	ctx := context.Background()
	c := buildDashboardCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	record := c.loadDashboard(t, store)

	// An unknown measure is refused at validation.
	mutated := record.Clone().Dashboard
	mutated.Widgets[0].Question.Measure = "velocity"
	_, err := protocol.CanonicalDashboardV1(mutated)
	if err == nil || !strings.Contains(err.Error(), "the vocabulary is closed and an extension is a new schema name") {
		t.Fatalf("unknown measure err=%v", err)
	}

	// A series widget with no window and no override refuses itself at
	// render; the other widgets still answer.
	request := DashboardRenderRequest{
		Repository: c.repository, Dashboard: record.Dashboard, DashboardEventID: record.EventID,
		EvaluatedAt: c.t0 + 6*day,
	}
	render, err := RenderDashboard(ctx, store, request)
	if err != nil {
		t.Fatal(err)
	}
	if render.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s", render.Completeness)
	}
	if render.Widgets[0].Refused == "" || !strings.Contains(render.Widgets[0].Refused, "stores no window") {
		t.Fatalf("windowless widget=%+v", render.Widgets[0])
	}
	if render.Widgets[1].Velocity == nil || render.Widgets[2].ViewCount == nil || render.Widgets[3].ProjectTrend == nil {
		t.Fatalf("one refused widget hid the others: %+v", render.Widgets)
	}
}
