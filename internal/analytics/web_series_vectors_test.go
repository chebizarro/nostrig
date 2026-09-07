package analytics

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var updateWebSeriesVectors = flag.Bool("update-web-series-vectors", false, "update browser analytics series vectors")

const webSeriesVectorPath = "testdata/web/v1/analytics-series.json"

type webSeriesRequest struct {
	Measure    string `json:"measure"`
	Dimension  string `json:"dimension"`
	WindowFrom int64  `json:"window_from"`
	WindowTo   int64  `json:"window_to"`
	Bucket     string `json:"bucket"`
}

type webSeriesVector struct {
	Name    string           `json:"name"`
	About   string           `json:"about"`
	Request webSeriesRequest `json:"request"`
	Series  SeriesFacts      `json:"series"`
}

type webSeriesCorpus struct {
	Schema     string            `json:"schema"`
	Repository string            `json:"repository"`
	// Events is the browser-sized corpus: exactly the signed task operations
	// the series derivation consumes. The browser ingests THESE into its own
	// materializer and derives from ITS OWN projections at its own qualified
	// frontier — the facts digests below agree with a CLI derivation only
	// because both sides hold this identical corpus and therefore stand at an
	// equal frontier. Two workspaces at different frontiers legitimately
	// derive different digests; that is the frontier doing its job, not a
	// port defect.
	Events  []gonostr.Event   `json:"events"`
	Vectors []webSeriesVector `json:"vectors"`
}

// buildWebSeriesCorpus is the browser-sized fixture: two teams, two projects,
// one cycle, four assignees' worth of plain-transition task history.
//
// It exercises field sets, set add/remove, and plain lifecycle transitions.
// That subset was originally a boundary — the TS materializer folded nothing
// else — but nostrig-93l closed it, so the restriction is now only this
// corpus's scope rather than a limit of the port. The regression and
// deletion-exclusion cases moved to the widget corpora
// (analytics-burnup.json, analytics-project-trend.json), which exercise a
// reopened and a soft-deleted task end to end in the browser; this corpus is
// left unchanged deliberately, because regenerating a certified corpus that
// nothing required to change would be drift.
func buildWebSeriesCorpus(t *testing.T) *seriesCorpus {
	t.Helper()
	c := &seriesCorpus{policyEvent: strings.Repeat("f", 64), t0: 1_700_000_000}
	c.owner[31] = 73
	owner := c.owner.Public().Hex()
	c.repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + owner + ":" + policyD
	if c.projA, err = protocol.ProjectCoordinate(protocol.EntityProject, owner, c.repository, "proj-a"); err != nil {
		t.Fatal(err)
	}
	if c.projB, err = protocol.ProjectCoordinate(protocol.EntityProject, owner, c.repository, "proj-b"); err != nil {
		t.Fatal(err)
	}
	cycleCoordinate, err := protocol.CycleCoordinate(owner, c.repository, "c1")
	if err != nil {
		t.Fatal(err)
	}
	at := func(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }
	sign := func(event *gonostr.Event) *gonostr.Event {
		t.Helper()
		if err := event.Sign(c.owner); err != nil {
			t.Fatal(err)
		}
		c.events = append(c.events, event)
		return event
	}
	last := map[string]string{}
	operation := func(taskID string, offset int64, op protocol.Operation) *gonostr.Event {
		t.Helper()
		op.Schema, op.Domain = protocol.SchemaOperationV1, protocol.DomainTask
		op.Repository, op.TaskID = c.repository, taskID
		op.Policy, op.PolicyEventID = c.policy, c.policyEvent
		if previous := last[taskID]; previous != "" {
			op.Parents = []string{previous}
		}
		event, err := nostrig.BuildManifestOperationEvent(op, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		sign(event)
		last[taskID] = event.ID.Hex()
		return event
	}
	field := func(taskID string, offset int64, name string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		operation(taskID, offset, protocol.Operation{Op: protocol.OpFieldSet, Field: name, Value: raw})
	}
	cycleMember := func(taskID string, offset int64) {
		t.Helper()
		raw, err := json.Marshal(cycleCoordinate)
		if err != nil {
			t.Fatal(err)
		}
		operation(taskID, offset, protocol.Operation{
			Op: protocol.OpFieldSet, Field: protocol.CycleMembershipField,
			Value: raw, Targets: []string{cycleCoordinate},
		})
	}
	project := func(taskID string, offset int64, coordinate string) {
		t.Helper()
		raw, err := json.Marshal(coordinate)
		if err != nil {
			t.Fatal(err)
		}
		operation(taskID, offset, protocol.Operation{
			Op: protocol.OpSetAdd, Field: protocol.ProjectMembershipField,
			ElementID: coordinate, Value: raw, Targets: []string{coordinate},
		})
	}
	lifecycle := func(taskID string, offset int64, status string, category protocol.StatusCategory) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"status": status, "status_category": category})
		if err != nil {
			t.Fatal(err)
		}
		operation(taskID, offset, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: raw})
	}

	field("task-a", 100, "title", "A")
	field("task-a", 110, "team_id", "team-a")
	field("task-a", 120, "assignee", "amy")
	field("task-a", 130, "estimate_points", 3)
	project("task-a", 140, c.projA)
	cycleMember("task-a", 150)
	lifecycle("task-a", 200, "in_progress", protocol.StatusStarted)
	lifecycle("task-a", day+500, "done", protocol.StatusCompleted)

	field("task-b", 300, "title", "B")
	field("task-b", 310, "team_id", "team-a")
	field("task-b", 320, "assignee", "bob")
	field("task-b", 330, "estimate_points", 2)
	project("task-b", 340, c.projA)
	lifecycle("task-b", 350, "todo", protocol.StatusBacklog)
	lifecycle("task-b", 500, "in_progress", protocol.StatusStarted)
	lifecycle("task-b", 2*day+200, "done", protocol.StatusCompleted)

	field("task-c", 700, "title", "C")
	field("task-c", 710, "team_id", "team-b")
	field("task-c", 720, "assignee", "cara")
	field("task-c", 730, "estimate_points", 5)
	project("task-c", 740, c.projB)
	field("task-c", day+50, "estimate_points", 2)
	lifecycle("task-c", day+300, "in_progress", protocol.StatusStarted)
	lifecycle("task-c", day+400, "done", protocol.StatusCompleted)

	field("task-d", 900, "title", "D")
	field("task-d", 910, "team_id", "team-b")
	project("task-d", 920, c.projB)
	cycleMember("task-d", 930)
	lifecycle("task-d", day+600, "in_progress", protocol.StatusStarted)
	return c
}

// TestWebAnalyticsSeriesGoldenVectors certifies the browser series derivation:
// the same signed task operations, the same closed measure/dimension
// vocabulary, and byte-identical facts digests. The subset is deliberate: the
// customer_tier dimension needs intake and customer projections the browser
// derives through a different surface, so it stays CLI-derived in v1 (see
// docs/designs/analytics-rollout.md).
func TestWebAnalyticsSeriesGoldenVectors(t *testing.T) {
	ctx := context.Background()
	c := buildWebSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "vectors.db"), c.events)

	taskEvents := make([]gonostr.Event, 0, len(c.events))
	for _, event := range c.events {
		operation, err := protocol.ValidateOperationEvent(event)
		if err != nil || operation.Domain != protocol.DomainTask {
			continue
		}
		taskEvents = append(taskEvents, *event)
	}

	questions := []struct {
		name, about string
		request     Request
	}{
		{"throughput-team-day", "completions per team per day, the regressed task counted once at its last completion",
			Request{Measure: MeasureThroughput, Dimension: DimensionTeam, Bucket: BucketDay}},
		{"wip-team-day", "started work at each day boundary",
			Request{Measure: MeasureWIP, Dimension: DimensionTeam, Bucket: BucketDay}},
		{"cycle-time-assignee-window", "first-start to last-completion durations per assignee",
			Request{Measure: MeasureCycleTime, Dimension: DimensionAssignee, Bucket: BucketWindow}},
		{"lead-time-category-window", "created to last-completion durations grouped by final category",
			Request{Measure: MeasureLeadTime, Dimension: DimensionStateCategory, Bucket: BucketWindow}},
		{"points-team-day", "estimate points delivered per team per day",
			Request{Measure: MeasurePoints, Dimension: DimensionTeam, Bucket: BucketDay}},
		{"scope-change-project-day", "estimate points added and removed per project per day",
			Request{Measure: MeasureScopeChange, Dimension: DimensionProject, Bucket: BucketDay}},
		{"wip-cycle-window", "started work per cycle at the window boundary",
			Request{Measure: MeasureWIP, Dimension: DimensionCycle, Bucket: BucketWindow}},
	}

	corpus := webSeriesCorpus{
		Schema: "manifest.web-analytics-series.v1", Repository: c.repository, Events: taskEvents,
	}
	for _, question := range questions {
		request := question.request
		request.Repository = c.repository
		request.WindowFrom, request.WindowTo = c.t0, c.t0+3*day
		series, err := Derive(ctx, store, request)
		if err != nil {
			t.Fatalf("%s: %v", question.name, err)
		}
		if series.Completeness != "complete" || len(series.CompletenessReasons) != 0 {
			t.Fatalf("%s: the vector corpus must derive complete, got %s %v", question.name, series.Completeness, series.CompletenessReasons)
		}
		// The generation names this workspace's own projection and no other
		// workspace ever shares one; it is outside every digest, so it is
		// outside the certified file too.
		series.EvidenceGeneration = ""
		corpus.Vectors = append(corpus.Vectors, webSeriesVector{
			Name: question.name, About: question.about,
			Request: webSeriesRequest{
				Measure: string(request.Measure), Dimension: string(request.Dimension),
				WindowFrom: request.WindowFrom, WindowTo: request.WindowTo, Bucket: string(request.Bucket),
			},
			Series: series,
		})
	}

	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebSeriesVectors {
		if err := os.MkdirAll(filepath.Dir(webSeriesVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webSeriesVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webSeriesVectorPath)
	if err != nil {
		t.Fatalf("read web series vectors: %v; run with -update-web-series-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web analytics series corpus drifted:\n%s", want)
	}
}
