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

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The browser-sized corpora for the two dashboard widget derivations the web
// client deferred in v1: burnup-cycle and project/initiative-trend. They
// follow the analytics-series precedent exactly — the Go reference derives,
// the file carries the signed events plus the derived answer, and the TS port
// consumes the file in place and must reproduce the facts digest byte for
// byte.
//
// One fixture serves both because the two derivations read the same history
// from different angles: burnup reads a cycle's membership at sampled
// instants, the trend reads the roadmap graph at sampled instants. Sharing it
// means a task that regressed or was deleted has to be counted consistently
// by both, which is the property the CLI has always had and the browser did
// not.
var updateWebWidgetVectors = flag.Bool("update-web-widget-vectors", false, "update browser burnup and project-trend vectors")

const (
	webBurnupVectorPath       = "testdata/web/v1/analytics-burnup.json"
	webProjectTrendVectorPath = "testdata/web/v1/analytics-project-trend.json"
)

type webBurnupRequest struct {
	Cycle  string `json:"cycle"`
	Bucket string `json:"bucket"`
}

type webBurnupVector struct {
	Name    string           `json:"name"`
	About   string           `json:"about"`
	Request webBurnupRequest `json:"request"`
	Burnup  BurnupFacts      `json:"burnup"`
}

type webTrendRequest struct {
	Root       string `json:"root"`
	Bucket     string `json:"bucket"`
	WindowFrom int64  `json:"window_from"`
	WindowTo   int64  `json:"window_to"`
}

type webTrendVector struct {
	Name    string          `json:"name"`
	About   string          `json:"about"`
	Request webTrendRequest `json:"request"`
	Trend   ProjectTrend    `json:"trend"`
}

// webWidgetCorpus carries the browser-sized event set. Events is everything
// the browser ingests to answer these questions: the signed task operations,
// the kind-30910 project/initiative/cycle entity revisions, and the signed
// project-health appends. The browser derives from ITS OWN projections of
// these events at its own qualified frontier; the digests agree with the CLI
// only because both sides hold this identical corpus and therefore stand at
// an equal frontier.
type webWidgetCorpus struct {
	Schema        string            `json:"schema"`
	Repository    string            `json:"repository"`
	Events        []gonostr.Event   `json:"events"`
	BurnupVectors []webBurnupVector `json:"burnup_vectors,omitempty"`
	TrendVectors  []webTrendVector  `json:"trend_vectors,omitempty"`
}

type widgetCorpus struct {
	owner       gonostr.SecretKey
	repository  string
	policy      string
	policyEvent string
	t0          int64
	events      []*gonostr.Event
	lastByTask  map[string]string
	addByMember map[string]string

	initiative   string
	alpha        string
	alphaEventID string
	beta         string
	cycle        string
}

func (c *widgetCorpus) at(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }

func (c *widgetCorpus) sign(t *testing.T, event *gonostr.Event) *gonostr.Event {
	t.Helper()
	if err := event.Sign(c.owner); err != nil {
		t.Fatal(err)
	}
	c.events = append(c.events, event)
	return event
}

func (c *widgetCorpus) operation(t *testing.T, taskID string, offset int64, op protocol.Operation) *gonostr.Event {
	t.Helper()
	op.Schema, op.Domain = protocol.SchemaOperationV1, protocol.DomainTask
	op.Repository, op.TaskID = c.repository, taskID
	op.Policy, op.PolicyEventID = c.policy, c.policyEvent
	if previous := c.lastByTask[taskID]; previous != "" {
		op.Parents = []string{previous}
	}
	event, err := nostrig.BuildManifestOperationEvent(op, c.at(offset))
	if err != nil {
		t.Fatal(err)
	}
	c.sign(t, event)
	c.lastByTask[taskID] = event.ID.Hex()
	return event
}

func (c *widgetCorpus) field(t *testing.T, taskID string, offset int64, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	c.operation(t, taskID, offset, protocol.Operation{Op: protocol.OpFieldSet, Field: name, Value: raw})
}

func (c *widgetCorpus) joinCycle(t *testing.T, taskID string, offset int64) {
	t.Helper()
	raw, err := json.Marshal(c.cycle)
	if err != nil {
		t.Fatal(err)
	}
	c.operation(t, taskID, offset, protocol.Operation{
		Op: protocol.OpFieldSet, Field: protocol.CycleMembershipField,
		Value: raw, Targets: []string{c.cycle},
	})
}

func (c *widgetCorpus) leaveCycle(t *testing.T, taskID string, offset int64) {
	t.Helper()
	c.operation(t, taskID, offset, protocol.Operation{
		Op: protocol.OpFieldClear, Field: protocol.CycleMembershipField, Targets: []string{c.cycle},
	})
}

func (c *widgetCorpus) joinProject(t *testing.T, taskID string, offset int64, coordinate string) {
	t.Helper()
	raw, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	event := c.operation(t, taskID, offset, protocol.Operation{
		Op: protocol.OpSetAdd, Field: protocol.ProjectMembershipField,
		ElementID: coordinate, Value: raw, Targets: []string{coordinate},
	})
	c.addByMember[taskID+"|"+coordinate] = event.ID.Hex()
}

func (c *widgetCorpus) lifecycle(t *testing.T, taskID string, offset int64, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	c.operation(t, taskID, offset, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: raw})
}

func (c *widgetCorpus) softDelete(t *testing.T, taskID string, offset int64, recoverUntil int64) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"reason": "withdrawn", "recover_until": recoverUntil})
	if err != nil {
		t.Fatal(err)
	}
	c.operation(t, taskID, offset, protocol.Operation{Op: protocol.OpDeleteSoft, Value: raw})
}

func (c *widgetCorpus) projectEntity(t *testing.T, entityType protocol.EntityType, variant protocol.ProjectVariant,
	id, parent string, offset int64, status protocol.ProjectStatus, previousEventID string, completedAt *int64) (*gonostr.Event, string) {
	t.Helper()
	owner := c.owner.Public().Hex()
	coordinate, err := protocol.ProjectCoordinate(entityType, owner, c.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
		ProjectCoordinate: coordinate, Repository: c.repository,
		Policy: c.policy, PolicyEventID: c.policyEvent, PreviousEventID: previousEventID,
		Name: strings.ToUpper(id[:1]) + id[1:], Owner: owner,
		Status: status, Health: protocol.ProjectHealthOnTrack, CompletedAt: completedAt,
		Priority: 2, Parent: parent,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive},
	}
	event, err := nostrig.BuildProjectEntityEvent(payload, c.at(offset))
	if err != nil {
		t.Fatal(err)
	}
	c.sign(t, event)
	return event, coordinate
}

func (c *widgetCorpus) health(t *testing.T, offset int64, health protocol.ProjectHealth, narrative string, parents ...string) *gonostr.Event {
	t.Helper()
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: c.alpha, ProjectEventID: c.alphaEventID,
		Health: health, Narrative: narrative, RecordedAt: c.t0 + offset,
		PreviousFrontierDigest: protocol.FrontierDigest(parents),
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth, Op: protocol.OpProjectHealthAppend,
		Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
		Targets: []string{c.alpha}, Value: value, Parents: append([]string(nil), parents...),
	}, c.at(offset))
	if err != nil {
		t.Fatal(err)
	}
	return c.sign(t, event)
}

// buildWidgetCorpus is the browser-sized fixture. It deliberately exercises
// the reopen and delete folds the TS materializer gained in nostrig-93l: a
// task that regresses leaves the completed tally and comes back, and a
// soft-deleted task leaves the scope entirely. Before that port those two
// tasks were the exact cases where a browser burnup would have disagreed with
// the CLI, so a corpus that omitted them would certify nothing worth
// certifying.
func buildWidgetCorpus(t *testing.T) *widgetCorpus {
	t.Helper()
	c := &widgetCorpus{
		policyEvent: strings.Repeat("9", 64), t0: 1_700_000_000,
		lastByTask: map[string]string{}, addByMember: map[string]string{},
	}
	c.owner[31] = 74
	owner := c.owner.Public().Hex()
	c.repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + owner + ":" + policyD

	_, c.initiative = c.projectEntity(t, protocol.EntityInitiative, protocol.ProjectVariantInitiative,
		"north", "", -600, protocol.ProjectStatusInProgress, "", nil)
	alphaEvent, alpha := c.projectEntity(t, protocol.EntityProject, protocol.ProjectVariantProject,
		"alpha", c.initiative, -500, protocol.ProjectStatusInProgress, "", nil)
	c.alpha, c.alphaEventID = alpha, alphaEvent.ID.Hex()
	betaEvent, beta := c.projectEntity(t, protocol.EntityProject, protocol.ProjectVariantProject,
		"beta", c.alpha, -400, protocol.ProjectStatusInProgress, "", nil)
	c.beta = beta

	cycleCoordinate, err := protocol.CycleCoordinate(owner, c.repository, "c1")
	if err != nil {
		t.Fatal(err)
	}
	c.cycle = cycleCoordinate
	// A real IANA zone with a non-zero offset, so the window boundaries are a
	// genuine timezone resolution rather than a UTC identity the port could
	// pass without implementing anything.
	cycleEvent, err := nostrig.BuildCycleEntityEvent(protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: c.repository, ID: "c1",
		CycleCoordinate: cycleCoordinate, Action: protocol.CycleActionCreate,
		Creator: owner, Policy: c.policy, PolicyEventID: c.policyEvent,
		Sequence: 1, Name: "Cycle c1", TimeZone: "America/Los_Angeles",
		StartDate: "2023-11-14", EndDate: "2023-11-21", CooldownDays: 0,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentDisabled,
	}, c.at(-700))
	if err != nil {
		t.Fatal(err)
	}
	c.sign(t, cycleEvent)

	// task-a: plain completion inside the first day bucket.
	c.field(t, "task-a", 100, "title", "A")
	c.field(t, "task-a", 110, "estimate_points", 3)
	c.joinCycle(t, "task-a", 150)
	c.joinProject(t, "task-a", 160, c.alpha)
	c.lifecycle(t, "task-a", 200, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})
	c.lifecycle(t, "task-a", 30_000, map[string]any{"status": "done", "status_category": protocol.StatusCompleted})

	// task-b: completes in the second bucket.
	c.field(t, "task-b", 300, "title", "B")
	c.field(t, "task-b", 310, "estimate_points", 2)
	c.joinCycle(t, "task-b", 350)
	c.joinProject(t, "task-b", 360, c.alpha)
	c.lifecycle(t, "task-b", 400, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})
	c.lifecycle(t, "task-b", 250_000, map[string]any{"status": "done", "status_category": protocol.StatusCompleted})

	// task-c: started and never completed, in the subproject.
	c.field(t, "task-c", 700, "title", "C")
	c.field(t, "task-c", 710, "estimate_points", 5)
	c.joinCycle(t, "task-c", 750)
	c.joinProject(t, "task-c", 760, c.beta)
	c.lifecycle(t, "task-c", 800, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})

	// task-d: leaves the cycle mid-window, so scope shrinks at a sampled
	// instant without anything being completed.
	c.field(t, "task-d", 900, "title", "D")
	c.joinCycle(t, "task-d", 950)
	c.joinProject(t, "task-d", 960, c.alpha)
	c.lifecycle(t, "task-d", 1_000, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})
	c.leaveCycle(t, "task-d", 60_000)

	// task-e: the regression. Completed in bucket one, reopened before bucket
	// two's boundary, completed again before bucket three's.
	c.field(t, "task-e", 1_100, "title", "E")
	c.field(t, "task-e", 1_110, "estimate_points", 1)
	c.joinCycle(t, "task-e", 1_150)
	c.joinProject(t, "task-e", 1_160, c.alpha)
	c.lifecycle(t, "task-e", 1_200, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})
	c.lifecycle(t, "task-e", 20_000, map[string]any{"status": "done", "status_category": protocol.StatusCompleted})
	c.lifecycle(t, "task-e", 40_000, map[string]any{
		"action": "reopen", "status": "open", "status_category": protocol.StatusUnstarted,
		"reason": "regressed in staging",
	})
	c.lifecycle(t, "task-e", 400_000, map[string]any{"status": "done", "status_category": protocol.StatusCompleted})

	// task-f: soft-deleted mid-window, so it leaves the scope entirely rather
	// than lingering as outstanding work forever.
	c.field(t, "task-f", 1_300, "title", "F")
	c.field(t, "task-f", 1_310, "estimate_points", 8)
	c.joinCycle(t, "task-f", 1_350)
	c.joinProject(t, "task-f", 1_360, c.beta)
	c.lifecycle(t, "task-f", 1_400, map[string]any{"status": "in_progress", "status_category": protocol.StatusStarted})
	c.softDelete(t, "task-f", 50_000, c.t0+300_000)

	betaCompletedAt := c.t0 + 300_000
	first := c.health(t, 2_000, protocol.ProjectHealthOnTrack, "kickoff is clean")
	c.health(t, 300_000, protocol.ProjectHealthAtRisk, "one task regressed", first.ID.Hex())

	// A later revision of the subproject: the graph at an early instant must
	// use the definition in force THEN, never this one applied backwards.
	c.projectEntity(t, protocol.EntityProject, protocol.ProjectVariantProject,
		"beta", c.alpha, 300_000, protocol.ProjectStatusCompleted, betaEvent.ID.Hex(), &betaCompletedAt)
	return c
}

func (c *widgetCorpus) open(t *testing.T, path string) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, seriesAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "widgets"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range c.events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined &&
			result.Status != indexer.IngestPendingParent {
			t.Fatalf("ingest %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key: indexstore.CursorKey{
				Relay: "wss://relay.sharegap.net", Repository: c.repository,
				Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64),
			},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ObservedAt: time.Unix(c.t0+30*day, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// carriedEvents is the browser's ingest set: the signed task operations, the
// project-health appends, and the kind-30910 entity revisions. Every retained
// revision is carried, not just the current one, because the trend reduces the
// graph as it stood at each sampled instant and a corpus holding only today's
// definition could not prove that.
func (c *widgetCorpus) carriedEvents() []gonostr.Event {
	out := make([]gonostr.Event, 0, len(c.events))
	for _, event := range c.events {
		out = append(out, *event)
	}
	return out
}

func writeWidgetCorpus(t *testing.T, path string, corpus webWidgetCorpus) {
	t.Helper()
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebWidgetVectors {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; run with -update-web-widget-vectors", path, err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s drifted:\n%s", path, want)
	}
}

// TestWebAnalyticsBurnupGoldenVectors certifies the browser burnup
// derivation: the cycle's own signed dates resolved in its own signed zone,
// membership decided at each sampled instant, and byte-identical facts
// digests.
func TestWebAnalyticsBurnupGoldenVectors(t *testing.T) {
	ctx := context.Background()
	c := buildWidgetCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "burnup.db"))

	questions := []struct {
		name, about string
		bucket      BucketV1
	}{
		{"burnup-cycle-day", "one sample per day boundary of the cycle's own signed window: the regression leaves the completed tally and returns, the soft-deleted task leaves the scope, and the task that left the cycle stops being counted", BucketDay},
		{"burnup-cycle-window", "the same cycle read as one closing sample, so a port cannot pass the day grid by accident", BucketWindow},
	}

	corpus := webWidgetCorpus{
		Schema: "manifest.web-analytics-burnup.v1", Repository: c.repository, Events: c.carriedEvents(),
	}
	for _, question := range questions {
		facts, err := DeriveBurnup(ctx, store, BurnupRequest{
			Repository: c.repository, Cycle: c.cycle, Bucket: question.bucket,
		})
		if err != nil {
			t.Fatalf("%s: %v", question.name, err)
		}
		if facts.Completeness != indexstore.CompletenessComplete || len(facts.CompletenessReasons) != 0 {
			t.Fatalf("%s: the vector corpus must derive complete, got %s %v", question.name, facts.Completeness, facts.CompletenessReasons)
		}
		facts.EvidenceGeneration = ""
		corpus.BurnupVectors = append(corpus.BurnupVectors, webBurnupVector{
			Name: question.name, About: question.about,
			Request: webBurnupRequest{Cycle: c.cycle, Bucket: string(question.bucket)},
			Burnup:  facts,
		})
	}
	writeWidgetCorpus(t, webBurnupVectorPath, corpus)
}

// TestWebAnalyticsProjectTrendGoldenVectors certifies the browser
// project/initiative trend: the roadmap graph reduced at each sampled instant
// from the project revision in force THEN, rolled up by the same rules the
// CLI uses, with health as discrete signed readings.
func TestWebAnalyticsProjectTrendGoldenVectors(t *testing.T) {
	ctx := context.Background()
	c := buildWidgetCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "trend.db"))

	windowFrom, windowTo := int64(1_699_948_800), int64(1_700_553_600)
	questions := []struct {
		name, about string
		root        string
		bucket      BucketV1
		from, to    int64
	}{
		{"project-trend-alpha-day", "a project with a subproject: the rollup counts tasks once across the recursive scope, and the subproject's later revision never applies backwards", c.alpha, BucketDay, windowFrom, windowTo},
		{"initiative-trend-north-day", "the initiative above both projects, proving the recursive scope and the subproject tallies", c.initiative, BucketDay, windowFrom, windowTo},
		{"project-trend-alpha-derived-window", "the same root with no explicit window, so the corpus itself supplies the bounds", c.alpha, BucketWindow, 0, 0},
	}

	corpus := webWidgetCorpus{
		Schema: "manifest.web-analytics-project-trend.v1", Repository: c.repository, Events: c.carriedEvents(),
	}
	for _, question := range questions {
		trend, err := DeriveProjectTrend(ctx, store, ProjectTrendRequest{
			Repository: c.repository, Root: question.root, Bucket: question.bucket,
			WindowFrom: question.from, WindowTo: question.to,
		})
		if err != nil {
			t.Fatalf("%s: %v", question.name, err)
		}
		if trend.Completeness != indexstore.CompletenessComplete || len(trend.CompletenessReasons) != 0 {
			t.Fatalf("%s: the vector corpus must derive complete, got %s %v", question.name, trend.Completeness, trend.CompletenessReasons)
		}
		trend.EvidenceGeneration = ""
		corpus.TrendVectors = append(corpus.TrendVectors, webTrendVector{
			Name: question.name, About: question.about,
			Request: webTrendRequest{
				Root: question.root, Bucket: string(question.bucket),
				WindowFrom: question.from, WindowTo: question.to,
			},
			Trend: trend,
		})
	}
	writeWidgetCorpus(t, webProjectTrendVectorPath, corpus)
}
