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

	addWebCustomerTierEvidence(t, c, at, sign)
	return c
}

// addWebCustomerTierEvidence is the ADDITIVE item-3 extension (nostrig-50k):
// the intake requests, customer revisions, and applied triage/accept
// decisions the customer_tier dimension attributes through. It adds events
// and adds nothing to the task history, so every vector that existed before
// it derives byte-identically — verified by the corpus diff, not assumed.
//
// The fixture is built to DISCRIMINATE. Its whole purpose is that reading the
// customer's CURRENT tier gives a different answer from reading the tier in
// force at the intake's admission cut, so a port that resolved the wrong
// revision cannot pass:
//
//   - acme is created "standard", becomes "strategic" BEFORE its intake is
//     submitted, and becomes "enterprise" long AFTER. The attributed tier is
//     "strategic"; a port reading the current revision would say "enterprise".
//   - aardvark is archived and also links the same intake. It sorts before
//     acme by coordinate, so a port that took the first link without checking
//     archived would attribute the wrong customer entirely.
func addWebCustomerTierEvidence(t *testing.T, c *seriesCorpus,
	at func(int64) time.Time, sign func(*gonostr.Event) *gonostr.Event) {
	t.Helper()
	owner := c.owner.Public().Hex()
	c.requester[31] = 75
	requester := c.requester.Public().Hex()

	customer := func(id, tier, previous string, links []string, offset int64,
		action protocol.CustomerAction, archivedAt *int64) *gonostr.Event {
		t.Helper()
		coordinate, err := protocol.CustomerCoordinate(owner, c.repository, id)
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.CustomerV1{
			Schema: protocol.SchemaCustomerV1, ID: id, CustomerCoordinate: coordinate,
			Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
			Action: action, PreviousEventID: previous,
			Name: strings.ToUpper(id[:1]) + id[1:], Tier: tier, ArchivedAt: archivedAt,
		}
		for _, ref := range links {
			payload.RequestLinks = append(payload.RequestLinks, protocol.CustomerRequestLinkV1{
				Kind: protocol.CustomerRequestIntake, Ref: ref,
			})
		}
		event, err := nostrig.BuildCustomerEntityEvent(payload, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		return sign(event)
	}
	intake := func(title string, offset int64) (string, string) {
		t.Helper()
		payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
			Schema: protocol.SchemaIntakeRequestV1, Repository: c.repository,
			Policy: c.policy, PolicyEventID: c.policyEvent,
			Source:    protocol.IntakeSourceSelfService,
			Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: requester},
			Title:     title,
		})
		if err != nil {
			t.Fatal(err)
		}
		event, err := nostrig.BuildIntakeRequestEntityEvent(payload, requester, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(c.requester); err != nil {
			t.Fatal(err)
		}
		c.events = append(c.events, event)
		coordinate, err := protocol.IntakeRequestCoordinate(requester, c.repository, payload.IntakeID)
		if err != nil {
			t.Fatal(err)
		}
		return coordinate, event.ID.Hex()
	}
	accept := func(coordinate, intakeEventID, task string, offset int64) {
		t.Helper()
		event, err := nostrig.BuildIntakeDecisionEvent(protocol.OpTriageAccept, protocol.IntakeDecisionV1{
			Intake: coordinate, IntakeEventID: intakeEventID,
			Reason: protocol.IntakeReasonActionable, LinkedTask: task,
		}, c.policy, c.policyEvent, "", nil, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		sign(event)
	}

	alphaIntake, alphaEvent := intake("A request", 50)
	c.intake = alphaIntake
	gammaIntake, gammaEvent := intake("C request", 60)

	// A revision may change only one thing at a time (link-request touches
	// only links, update may not touch them, archive may touch only
	// archived_at), so the tier walk and the link are separate revisions.
	//
	// acme: standard at creation, strategic in force at the admission cut,
	// enterprise long afterwards.
	acmeCreate := customer("acme", "standard", "", nil, -90, protocol.CustomerActionCreate, nil)
	acmeStrategic := customer("acme", "strategic", acmeCreate.ID.Hex(), nil, 10, protocol.CustomerActionUpdate, nil)
	acmeLink := customer("acme", "strategic", acmeStrategic.ID.Hex(), []string{alphaIntake}, 20, protocol.CustomerActionLinkRequest, nil)
	customer("acme", "enterprise", acmeLink.ID.Hex(), []string{alphaIntake}, 2*day, protocol.CustomerActionUpdate, nil)

	// aardvark sorts first by coordinate and is archived: the rule skips it.
	// Its tier is deliberately the one acme ends on, so a port that took the
	// first link without checking archived would land on "enterprise" twice
	// over and still look plausible.
	archivedAt := c.t0 + 30
	aardvarkCreate := customer("aardvark", "enterprise", "", nil, -80, protocol.CustomerActionCreate, nil)
	aardvarkLink := customer("aardvark", "enterprise", aardvarkCreate.ID.Hex(), []string{alphaIntake}, 22, protocol.CustomerActionLinkRequest, nil)
	customer("aardvark", "enterprise", aardvarkLink.ID.Hex(), []string{alphaIntake}, 30, protocol.CustomerActionArchive, &archivedAt)

	zenithCreate := customer("zenith", "standard", "", nil, -70, protocol.CustomerActionCreate, nil)
	customer("zenith", "standard", zenithCreate.ID.Hex(), []string{gammaIntake}, 25, protocol.CustomerActionLinkRequest, nil)

	accept(alphaIntake, alphaEvent, "task-a", 150)
	accept(gammaIntake, gammaEvent, "task-c", 160)
}

// TestWebAnalyticsSeriesGoldenVectors certifies the browser series derivation:
// the same signed task operations, the same closed measure/dimension
// vocabulary, and byte-identical facts digests.
//
// customer_tier was a stated CLI-only boundary in v1 and is no longer one
// (nostrig-50k). The corpus now carries the intake requests, customer
// revisions, and applied triage/accept decisions the attribution reads, so
// the browser derives the dimension from the same signed evidence rather than
// refusing it.
func TestWebAnalyticsSeriesGoldenVectors(t *testing.T) {
	ctx := context.Background()
	c := buildWebSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "vectors.db"), c.events)

	// The corpus must be SELF-CONTAINED: the browser has only these bytes.
	// Task operations answer the five task-shaped dimensions; customer_tier
	// additionally needs the kind-30910 intake request and customer revisions
	// and the signed triage/accept decisions it attributes through, so those
	// are carried too. Filtering them out would certify the browser against a
	// vector it could never reach (nostrig-50k).
	carried := make([]gonostr.Event, 0, len(c.events))
	for _, event := range c.events {
		if event.Kind == protocol.KindCollaborationEntity {
			carried = append(carried, *event)
			continue
		}
		operation, err := protocol.ValidateOperationEvent(event)
		if err != nil {
			continue
		}
		switch operation.Domain {
		case protocol.DomainTask, protocol.DomainTriage:
			carried = append(carried, *event)
		}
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
		{"throughput-customer-tier-window", "completions grouped by the tier the attributed customer held AT ITS INTAKE'S ADMISSION CUT, not the tier it holds now",
			Request{Measure: MeasureThroughput, Dimension: DimensionCustomerTier, Bucket: BucketWindow}},
		{"points-customer-tier-day", "estimate points delivered per customer tier per day, over the same admission-cut attribution",
			Request{Measure: MeasurePoints, Dimension: DimensionCustomerTier, Bucket: BucketDay}},
	}

	corpus := webSeriesCorpus{
		Schema: "manifest.web-analytics-series.v1", Repository: c.repository, Events: carried,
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
