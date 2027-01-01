package analytics

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const day = int64(86_400)

type seriesAuthorizer struct {
	applied protocol.AppliedRepositoryPolicyV1
}

func seriesAllow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{
				materializer.CapabilityMutation, materializer.CapabilityProtectedTransition,
			},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a seriesAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideCustomer(context.Context, indexer.AuthorizedEvent, protocol.CustomerV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideSLAPolicy(context.Context, indexer.AuthorizedEvent, protocol.SLAPolicyV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}
func (a seriesAuthorizer) DecideCycle(context.Context, indexer.AuthorizedEvent, protocol.CycleV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideSavedView(context.Context, indexer.AuthorizedEvent, protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}
func (a seriesAuthorizer) DecideDashboard(context.Context, indexer.AuthorizedEvent, protocol.DashboardV1) (indexer.AuthorizationResult, error) {
	return seriesAllow()
}

// seriesCorpus is a deliberately small history of two teams and two projects:
// tasks that complete cleanly, a task that regresses (completed → reopened →
// completed), a task still in progress at the cut, and a completed task that
// was deleted afterwards. One intake links one task to a strategic customer.
type seriesCorpus struct {
	owner, requester gonostr.SecretKey
	repository       string
	policy           string
	policyEvent      string
	projA, projB     string
	t0               int64
	events           []*gonostr.Event
	intake           string
}

func buildSeriesCorpus(t *testing.T) *seriesCorpus {
	t.Helper()
	c := &seriesCorpus{policyEvent: strings.Repeat("c", 64), t0: 1_700_000_000}
	c.owner[31], c.requester[31] = 71, 72
	owner := c.owner.Public().Hex()
	requester := c.requester.Public().Hex()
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
	at := func(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }

	sign := func(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
		t.Helper()
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		c.events = append(c.events, event)
		return event
	}
	operation := func(taskID string, offset int64, op protocol.Operation, parents ...string) *gonostr.Event {
		t.Helper()
		op.Schema, op.Domain = protocol.SchemaOperationV1, protocol.DomainTask
		op.Repository, op.TaskID = c.repository, taskID
		op.Policy, op.PolicyEventID = c.policy, c.policyEvent
		op.Parents = append([]string(nil), parents...)
		event, err := nostrig.BuildManifestOperationEvent(op, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		return sign(event, c.owner)
	}
	field := func(taskID string, offset int64, name string, value any, parents ...string) *gonostr.Event {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return operation(taskID, offset, protocol.Operation{Op: protocol.OpFieldSet, Field: name, Value: raw}, parents...)
	}
	project := func(taskID string, offset int64, coordinate string, parents ...string) *gonostr.Event {
		t.Helper()
		raw, err := json.Marshal(coordinate)
		if err != nil {
			t.Fatal(err)
		}
		return operation(taskID, offset, protocol.Operation{
			Op: protocol.OpSetAdd, Field: "project_ids", ElementID: coordinate,
			Value: raw, Targets: []string{coordinate},
		}, parents...)
	}
	lifecycle := func(taskID string, offset int64, status string, category protocol.StatusCategory, action string, parents ...string) *gonostr.Event {
		t.Helper()
		payload := map[string]any{"status": status, "status_category": category}
		if action != "" {
			payload["action"] = action
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return operation(taskID, offset, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: raw}, parents...)
	}
	chain := func(events ...*gonostr.Event) string { return events[len(events)-1].ID.Hex() }

	// alpha: team-a / proj-a / amy / estimate 3; started day 0, completed day 1.
	a1 := field("task-alpha", 100, "title", "Alpha")
	a2 := field("task-alpha", 110, "team_id", "team-a", chain(a1))
	a3 := project("task-alpha", 120, c.projA, chain(a2))
	a4 := field("task-alpha", 130, "assignee", "amy", chain(a3))
	a5 := field("task-alpha", 140, "estimate_points", 3, chain(a4))
	a6 := lifecycle("task-alpha", 300, "in_progress", protocol.StatusStarted, "", chain(a5))
	lifecycle("task-alpha", day+500, "done", protocol.StatusCompleted, "", chain(a6))

	// beta: team-a / proj-a / bob / estimate 2; REGRESSED — completed day 0,
	// reopened day 1, completed again day 2. Throughput must count it once,
	// at the last completion.
	b1 := field("task-beta", 400, "title", "Beta")
	b2 := field("task-beta", 410, "team_id", "team-a", chain(b1))
	b3 := project("task-beta", 420, c.projA, chain(b2))
	b4 := field("task-beta", 430, "assignee", "bob", chain(b3))
	b5 := field("task-beta", 440, "estimate_points", 2, chain(b4))
	b6 := lifecycle("task-beta", 500, "in_progress", protocol.StatusStarted, "", chain(b5))
	b7 := lifecycle("task-beta", 600, "done", protocol.StatusCompleted, "", chain(b6))
	b8 := lifecycle("task-beta", day+100, "in_progress", protocol.StatusStarted, "reopen", chain(b7))
	lifecycle("task-beta", 2*day+200, "done", protocol.StatusCompleted, "", chain(b8))

	// gamma: team-b / proj-b / cara; estimate 5 then 2 (scope removal), one
	// clean completion on day 1.
	g1 := field("task-gamma", 700, "title", "Gamma")
	g2 := field("task-gamma", 710, "team_id", "team-b", chain(g1))
	g3 := project("task-gamma", 720, c.projB, chain(g2))
	g4 := field("task-gamma", 730, "assignee", "cara", chain(g3))
	g5 := field("task-gamma", 800, "estimate_points", 5, chain(g4))
	g6 := field("task-gamma", day+50, "estimate_points", 2, chain(g5))
	g7 := lifecycle("task-gamma", day+300, "in_progress", protocol.StatusStarted, "", chain(g6))
	lifecycle("task-gamma", day+400, "done", protocol.StatusCompleted, "", chain(g7))

	// delta: team-b / proj-b, unestimated, still started at the cut — WIP.
	d1 := field("task-delta", 900, "title", "Delta")
	d2 := field("task-delta", 910, "team_id", "team-b", chain(d1))
	d3 := project("task-delta", 920, c.projB, chain(d2))
	lifecycle("task-delta", day+600, "in_progress", protocol.StatusStarted, "", chain(d3))

	// epsilon: completed on day 0, then soft-deleted — not work anyone can
	// point at, so no measure may count it.
	e1 := field("task-epsilon", 1000, "title", "Epsilon")
	e2 := field("task-epsilon", 1010, "team_id", "team-a", chain(e1))
	e3 := lifecycle("task-epsilon", 1100, "in_progress", protocol.StatusStarted, "", chain(e2))
	e4 := lifecycle("task-epsilon", 1200, "done", protocol.StatusCompleted, "", chain(e3))
	operation("task-epsilon", day+800, protocol.Operation{Op: protocol.OpDeleteSoft, Value: json.RawMessage("{}")}, chain(e4))

	// One intake accepted into task-alpha, owned by a strategic customer at
	// the admission cut.
	customer := func(id, tier, previous string, links []string, offset int64, action protocol.CustomerAction) *gonostr.Event {
		t.Helper()
		coordinate, err := protocol.CustomerCoordinate(owner, c.repository, id)
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.CustomerV1{
			Schema: protocol.SchemaCustomerV1, ID: id, CustomerCoordinate: coordinate,
			Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
			Action: action, PreviousEventID: previous, Name: strings.ToUpper(id[:1]) + id[1:], Tier: tier,
		}
		for _, ref := range links {
			payload.RequestLinks = append(payload.RequestLinks, protocol.CustomerRequestLinkV1{Kind: protocol.CustomerRequestIntake, Ref: ref})
		}
		event, err := nostrig.BuildCustomerEntityEvent(payload, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		return sign(event, c.owner)
	}
	payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: requester},
		Title:     "Alpha request",
	})
	if err != nil {
		t.Fatal(err)
	}
	submit, err := nostrig.BuildIntakeRequestEntityEvent(payload, requester, at(50))
	if err != nil {
		t.Fatal(err)
	}
	if c.intake, err = protocol.IntakeRequestCoordinate(requester, c.repository, payload.IntakeID); err != nil {
		t.Fatal(err)
	}
	sign(submit, c.requester)
	acmeCreate := customer("acme", "strategic", "", nil, -90, protocol.CustomerActionCreate)
	customer("acme", "strategic", acmeCreate.ID.Hex(), []string{c.intake}, 60, protocol.CustomerActionLinkRequest)
	accept, err := nostrig.BuildIntakeDecisionEvent(protocol.OpTriageAccept, protocol.IntakeDecisionV1{
		Intake: c.intake, IntakeEventID: submit.ID.Hex(), Reason: protocol.IntakeReasonActionable, LinkedTask: "task-alpha",
	}, c.policy, c.policyEvent, "", nil, at(150))
	if err != nil {
		t.Fatal(err)
	}
	sign(accept, c.owner)
	return c
}

func (c *seriesCorpus) open(t *testing.T, path string, events []*gonostr.Event) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}
	index, err := indexer.New(store, seriesAuthorizer{applied: applied}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "series"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		// Permuted ingestion legitimately parks children until their parents
		// arrive; the indexer releases them, and the derivation must converge
		// regardless.
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined &&
			result.Status != indexer.IngestPendingParent {
			t.Fatalf("ingest %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	// A series consults per-relay coverage; the hermetic corpus records one
	// healthy relay so the baseline is provably complete rather than unproven.
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key:          indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ObservedAt: time.Unix(c.t0+5*day, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func (c *seriesCorpus) request(measure MeasureV1, dimension DimensionV1, bucket BucketV1) Request {
	return Request{
		Repository: c.repository, Measure: measure, Dimension: dimension,
		WindowFrom: c.t0, WindowTo: c.t0 + 3*day, Bucket: bucket,
	}
}

func groupByValue(t *testing.T, series SeriesFacts, value string) GroupSeriesV1 {
	t.Helper()
	for _, group := range series.Groups {
		if group.Value == value {
			return group
		}
	}
	t.Fatalf("no group %q in %+v", value, series.Groups)
	return GroupSeriesV1{}
}

func factByTask(t *testing.T, series SeriesFacts, taskID string) TaskFactV1 {
	t.Helper()
	for _, fact := range series.TaskFacts {
		if fact.TaskID == taskID {
			return fact
		}
	}
	t.Fatalf("no fact for %s", taskID)
	return TaskFactV1{}
}

func TestAnalyticsSeriesDerivesThroughputByTeamWithRegression(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	series, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	if series.Completeness != indexstore.CompletenessComplete || len(series.CompletenessReasons) != 0 {
		t.Fatalf("completeness=%s reasons=%v", series.Completeness, series.CompletenessReasons)
	}
	if len(series.TaskFacts) != 5 {
		t.Fatalf("facts=%d", len(series.TaskFacts))
	}
	if got := series.Totals; len(got.Buckets) != 3 ||
		got.Buckets[0].Aggregate.Tasks != 0 || got.Buckets[1].Aggregate.Tasks != 2 || got.Buckets[2].Aggregate.Tasks != 1 {
		t.Fatalf("totals=%+v", got)
	}
	if got := series.Totals.Buckets[1].TaskIDs; len(got) != 2 || got[0] != "task-alpha" || got[1] != "task-gamma" {
		t.Fatalf("day-1 tasks=%v", got)
	}
	teamA := groupByValue(t, series, "team-a")
	teamB := groupByValue(t, series, "team-b")
	if teamA.Buckets[1].Aggregate.Tasks != 1 || teamA.Buckets[2].Aggregate.Tasks != 1 || teamA.Aggregate.Tasks != 2 {
		t.Fatalf("team-a=%+v", teamA)
	}
	if teamB.Buckets[1].Aggregate.Tasks != 1 || teamB.Aggregate.Tasks != 1 {
		t.Fatalf("team-b=%+v", teamB)
	}

	// The regressed task is counted once, at its LAST completion, and its
	// fact states both completions honestly.
	beta := factByTask(t, series, "task-beta")
	if beta.Completions != 2 || beta.FirstStartedAt != c.t0+500 || beta.LastCompletedAt != c.t0+2*day+200 {
		t.Fatalf("beta=%+v", beta)
	}
	// The deleted task is not work anyone can point at: completed once, then
	// excluded from every count.
	epsilon := factByTask(t, series, "task-epsilon")
	if !epsilon.Deleted || series.Totals.Aggregate.Tasks != 3 {
		t.Fatalf("epsilon=%+v totals=%+v", epsilon, series.Totals.Aggregate)
	}

	// Two derivations from the same corpus at the same frontier are
	// byte-identical.
	again, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(series)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatalf("re-derivation changed bytes:\n%s\n%s", first, second)
	}
}

func TestAnalyticsSeriesDerivesDurationsPointsWIPAndScope(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	// Cycle time is first-start → last-completion, stated honestly.
	cycle, err := Derive(ctx, store, c.request(MeasureCycleTime, DimensionTeam, BucketWindow))
	if err != nil {
		t.Fatal(err)
	}
	if cycle.Totals.Aggregate.Samples != 3 || cycle.Totals.Aggregate.SumSeconds != 259_200 {
		t.Fatalf("cycle totals=%+v", cycle.Totals.Aggregate)
	}
	if got := groupByValue(t, cycle, "team-a").Aggregate; got.Samples != 2 || got.SumSeconds != 259_100 {
		t.Fatalf("cycle team-a=%+v", got)
	}
	if got := groupByValue(t, cycle, "team-b").Aggregate; got.Samples != 1 || got.SumSeconds != 100 {
		t.Fatalf("cycle team-b=%+v", got)
	}

	lead, err := Derive(ctx, store, c.request(MeasureLeadTime, DimensionTeam, BucketWindow))
	if err != nil {
		t.Fatal(err)
	}
	if lead.Totals.Aggregate.Samples != 3 || lead.Totals.Aggregate.SumSeconds != 345_500 {
		t.Fatalf("lead totals=%+v", lead.Totals.Aggregate)
	}

	// Points sum the estimate as of the last completion: gamma delivers its
	// re-estimated 2, not its original 5.
	points, err := Derive(ctx, store, c.request(MeasurePoints, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	if got := points.Totals.Aggregate; got.Tasks != 3 || got.EstimatedTasks != 3 || got.Points != 7 {
		t.Fatalf("points totals=%+v", got)
	}
	if got := points.Totals.Buckets[1].Aggregate.Points; got != 5 {
		t.Fatalf("points day-1=%d", got)
	}
	if got := groupByValue(t, points, "team-b").Aggregate.Points; got != 2 {
		t.Fatalf("points team-b=%d", got)
	}

	// WIP is measured at each bucket's closing boundary.
	wip, err := Derive(ctx, store, c.request(MeasureWIP, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	totals := wip.Totals
	if totals.Buckets[0].Aggregate.Tasks != 1 || totals.Buckets[1].Aggregate.Tasks != 2 || totals.Buckets[2].Aggregate.Tasks != 1 {
		t.Fatalf("wip totals=%+v", totals)
	}
	if got := totals.Buckets[0].TaskIDs; len(got) != 1 || got[0] != "task-alpha" {
		t.Fatalf("wip day-0=%v", got)
	}
	teamAWIP := groupByValue(t, wip, "team-a")
	if got := teamAWIP.Buckets[1]; got.Aggregate.Tasks != 1 || got.Aggregate.Points != 2 || got.TaskIDs[0] != "task-beta" {
		t.Fatalf("wip team-a day-1=%+v", got)
	}
	if got := groupByValue(t, wip, "team-b").Buckets[2]; got.Aggregate.Tasks != 1 || got.TaskIDs[0] != "task-delta" {
		t.Fatalf("wip team-b day-2=%+v", got)
	}

	// Scope change: alpha +3 and beta +2 (team-a), gamma +5 then −3 (team-b).
	scope, err := Derive(ctx, store, c.request(MeasureScopeChange, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	if got := scope.Totals.Buckets[0].Aggregate; got.PointsAdded != 10 || got.PointsRemoved != 0 || got.Tasks != 3 {
		t.Fatalf("scope day-0=%+v", got)
	}
	if got := scope.Totals.Buckets[1].Aggregate; got.PointsAdded != 0 || got.PointsRemoved != 3 || got.Tasks != 1 {
		t.Fatalf("scope day-1=%+v", got)
	}
	if got := groupByValue(t, scope, "team-b").Aggregate; got.PointsAdded != 5 || got.PointsRemoved != 3 {
		t.Fatalf("scope team-b=%+v", got)
	}
}

func TestAnalyticsSeriesDimensionsProjectAssigneeAndCustomerTier(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	byProject, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionProject, BucketWindow))
	if err != nil {
		t.Fatal(err)
	}
	if got := groupByValue(t, byProject, c.projA).Aggregate.Tasks; got != 2 {
		t.Fatalf("proj-a=%d", got)
	}
	if got := groupByValue(t, byProject, c.projB).Aggregate.Tasks; got != 1 {
		t.Fatalf("proj-b=%d", got)
	}

	byAssignee, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionAssignee, BucketWindow))
	if err != nil {
		t.Fatal(err)
	}
	for assignee, want := range map[string]int32{"amy": 1, "bob": 1, "cara": 1} {
		if got := groupByValue(t, byAssignee, assignee).Aggregate.Tasks; got != want {
			t.Fatalf("%s=%d want %d", assignee, got, want)
		}
	}

	// Customer tier flows from the applied triage/accept into task-alpha; the
	// unlinked completions appear in totals and no group.
	byTier, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionCustomerTier, BucketWindow))
	if err != nil {
		t.Fatal(err)
	}
	strategic := groupByValue(t, byTier, "strategic")
	if strategic.Aggregate.Tasks != 1 || strategic.Buckets[0].TaskIDs[0] != "task-alpha" {
		t.Fatalf("strategic=%+v", strategic)
	}
	if byTier.Totals.Aggregate.Tasks != 3 || len(byTier.Groups) != 1 {
		t.Fatalf("tier totals=%+v groups=%d", byTier.Totals.Aggregate, len(byTier.Groups))
	}
}

func marshalWithoutGeneration(t *testing.T, series SeriesFacts) []byte {
	t.Helper()
	series.EvidenceGeneration = ""
	encoded, err := json.Marshal(series)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestAnalyticsSeriesIsPermutationIndependent(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	canonicalStore := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	requests := []Request{
		c.request(MeasureThroughput, DimensionTeam, BucketDay),
		c.request(MeasureWIP, DimensionStateCategory, BucketDay),
		c.request(MeasureScopeChange, DimensionProject, BucketDay),
		c.request(MeasureCycleTime, DimensionCustomerTier, BucketWindow),
	}
	want := make([]SeriesFacts, len(requests))
	for index, request := range requests {
		derived, err := Derive(ctx, canonicalStore, request)
		if err != nil {
			t.Fatal(err)
		}
		want[index] = derived
	}

	permutations := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(c.events))
	for index := len(c.events) - 1; index >= 0; index-- {
		reversed = append(reversed, c.events[index])
	}
	permutations = append(permutations, reversed)
	for shift := 1; shift < len(c.events); shift += 7 {
		permutations = append(permutations, append(append([]*gonostr.Event(nil), c.events[shift:]...), c.events[:shift]...))
	}
	for pindex, permutation := range permutations {
		store := c.open(t, filepath.Join(t.TempDir(), "permutation.db"), permutation)
		for rindex, request := range requests {
			got, err := Derive(ctx, store, request)
			if err != nil {
				t.Fatalf("permutation %d request %d: %v", pindex, rindex, err)
			}
			if got.FactsDigest != want[rindex].FactsDigest || got.EvidenceFrontierDigest != want[rindex].EvidenceFrontierDigest {
				t.Fatalf("permutation %d request %d diverged: %s vs %s", pindex, rindex, got.FactsDigest, want[rindex].FactsDigest)
			}
			if string(marshalWithoutGeneration(t, got)) != string(marshalWithoutGeneration(t, want[rindex])) {
				t.Fatalf("permutation %d request %d changed series bytes", pindex, rindex)
			}
		}
	}
}

func TestAnalyticsSeriesCoverageGapIsBoundedIncompleteAndNamed(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "gapped.db"), c.events)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, indexstore.CoverageGap{
			ID:     "gap-1",
			Key:    indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			Reason: indexstore.ReasonSubscriptionLost, OpenedAt: time.Unix(c.t0, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	series, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	if series.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s", series.Completeness)
	}
	named := false
	for _, reason := range series.CompletenessReasons {
		if strings.Contains(reason, "gap-1") && strings.Contains(reason, "wss://relay.sharegap.net") {
			named = true
		}
	}
	if !named {
		t.Fatalf("gap not named: %v", series.CompletenessReasons)
	}
	// Coverage is workspace-local: the facts digest is unchanged by the gap.
	clean := c.open(t, filepath.Join(t.TempDir(), "clean.db"), c.events)
	cleanSeries, err := Derive(ctx, clean, c.request(MeasureThroughput, DimensionTeam, BucketDay))
	if err != nil || cleanSeries.FactsDigest != series.FactsDigest {
		t.Fatalf("coverage state leaked into the facts digest: %s vs %s err=%v", cleanSeries.FactsDigest, series.FactsDigest, err)
	}
}

func TestVerifyAnalyticsSeriesRefusesTampering(t *testing.T) {
	ctx := context.Background()
	c := buildSeriesCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "verify.db"), c.events)
	derived, err := Derive(ctx, store, c.request(MeasureThroughput, DimensionTeam, BucketDay))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyAnalyticsSeries(derived, derived); err != nil {
		t.Fatalf("honest series refused: %v", err)
	}
	inflated := derived
	inflated.Totals.Aggregate.Tasks += 2
	if err := VerifyAnalyticsSeries(derived, inflated); err == nil {
		t.Fatal("an inflated aggregate under the honest digest was accepted")
	}
	recomputed := inflated
	digest, err := factsDigest(recomputed)
	if err != nil {
		t.Fatal(err)
	}
	recomputed.FactsDigest = digest
	if err := VerifyAnalyticsSeries(derived, recomputed); err == nil {
		t.Fatal("an inflated aggregate with a recomputed digest was accepted")
	}
	stripped := derived
	stripped.TaskFacts = stripped.TaskFacts[:len(stripped.TaskFacts)-1]
	if err := VerifyAnalyticsSeries(derived, stripped); err == nil {
		t.Fatal("a stripped fact list was accepted")
	}
	foreign := derived
	foreign.EvidenceFrontierDigest = strings.Repeat("f", 64)
	if err := VerifyAnalyticsSeries(derived, foreign); err == nil {
		t.Fatal("a foreign evidence frontier was accepted")
	}
}
