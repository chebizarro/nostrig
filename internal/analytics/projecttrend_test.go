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

// trendCorpus is one nested initiative with two child projects, tasks moving
// across states and BETWEEN projects mid-window, and three signed health
// revisions on one child.
type trendCorpus struct {
	owner       gonostr.SecretKey
	repository  string
	policy      string
	policyEvent string
	t0          int64
	events      []*gonostr.Event

	initiative, alpha, beta          string
	alphaEventID                     string
	betaEvent                        *gonostr.Event
	healthEvents                     []*gonostr.Event
	lastByTask                       map[string]string
	addEventByTaskProject            map[string]string // taskID+"|"+coordinate -> add event id
}

func (c *trendCorpus) at(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }

func (c *trendCorpus) sign(t *testing.T, event *gonostr.Event) *gonostr.Event {
	t.Helper()
	if err := event.Sign(c.owner); err != nil {
		t.Fatal(err)
	}
	c.events = append(c.events, event)
	return event
}

func (c *trendCorpus) operation(t *testing.T, taskID string, offset int64, op protocol.Operation) *gonostr.Event {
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

func (c *trendCorpus) field(t *testing.T, taskID string, offset int64, name string, value any) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return c.operation(t, taskID, offset, protocol.Operation{Op: protocol.OpFieldSet, Field: name, Value: raw})
}

func (c *trendCorpus) join(t *testing.T, taskID string, offset int64, coordinate string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	event := c.operation(t, taskID, offset, protocol.Operation{
		Op: protocol.OpSetAdd, Field: protocol.ProjectMembershipField,
		ElementID: coordinate, Value: raw, Targets: []string{coordinate},
	})
	c.addEventByTaskProject[taskID+"|"+coordinate] = event.ID.Hex()
	return event
}

func (c *trendCorpus) leave(t *testing.T, taskID string, offset int64, coordinate string) *gonostr.Event {
	t.Helper()
	return c.operation(t, taskID, offset, protocol.Operation{
		Op: protocol.OpSetRemove, Field: protocol.ProjectMembershipField,
		ElementID: coordinate, Targets: []string{coordinate},
		ObservedAdds: []string{c.addEventByTaskProject[taskID+"|"+coordinate]},
	})
}

func (c *trendCorpus) lifecycle(t *testing.T, taskID string, offset int64, status string, category protocol.StatusCategory) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"status": status, "status_category": category})
	if err != nil {
		t.Fatal(err)
	}
	return c.operation(t, taskID, offset, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: raw})
}

func (c *trendCorpus) projectEntity(t *testing.T, entityType protocol.EntityType, variant protocol.ProjectVariant,
	id, parent string, offset int64) (*gonostr.Event, string) {
	t.Helper()
	owner := c.owner.Public().Hex()
	coordinate, err := protocol.ProjectCoordinate(entityType, owner, c.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
		ProjectCoordinate: coordinate, Repository: c.repository,
		Policy: c.policy, PolicyEventID: c.policyEvent,
		Name: strings.ToUpper(id[:1]) + id[1:], Owner: owner,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack,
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

func (c *trendCorpus) health(t *testing.T, offset int64, health protocol.ProjectHealth, narrative string, parents ...string) *gonostr.Event {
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
	c.sign(t, event)
	c.healthEvents = append(c.healthEvents, event)
	return event
}

func buildTrendCorpus(t *testing.T) *trendCorpus {
	t.Helper()
	c := &trendCorpus{
		policyEvent: strings.Repeat("e", 64), t0: 1_700_006_400,
		lastByTask: map[string]string{}, addEventByTaskProject: map[string]string{},
	}
	c.owner[31] = 91
	owner := c.owner.Public().Hex()
	c.repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + owner + ":" + policyD

	_, c.initiative = c.projectEntity(t, protocol.EntityInitiative, protocol.ProjectVariantInitiative, "north", "", -600)
	alphaEvent, alpha := c.projectEntity(t, protocol.EntityProject, protocol.ProjectVariantProject, "alpha", c.initiative, -500)
	c.alpha, c.alphaEventID = alpha, alphaEvent.ID.Hex()
	c.betaEvent, c.beta = c.projectEntity(t, protocol.EntityProject, protocol.ProjectVariantProject, "beta", c.initiative, -400)

	// task-a: joins alpha, completes on day 2.
	c.field(t, "task-a", 100, "title", "A")
	c.join(t, "task-a", 110, c.alpha)
	c.lifecycle(t, "task-a", 200, "in_progress", protocol.StatusStarted)
	c.lifecycle(t, "task-a", 2*day, "done", protocol.StatusCompleted)

	// task-b: starts in alpha, MOVES to beta on day 3, completes on day 4.
	c.field(t, "task-b", 150, "title", "B")
	c.join(t, "task-b", 160, c.alpha)
	c.lifecycle(t, "task-b", 170, "todo", protocol.StatusBacklog)
	c.leave(t, "task-b", 3*day, c.alpha)
	c.join(t, "task-b", 3*day+10, c.beta)
	c.lifecycle(t, "task-b", 4*day, "done", protocol.StatusCompleted)

	// task-c: joins beta on day 1 and stays started.
	c.field(t, "task-c", day, "title", "C")
	c.join(t, "task-c", day+10, c.beta)
	c.lifecycle(t, "task-c", day+20, "in_progress", protocol.StatusStarted)

	// Three signed health readings on alpha, causally chained.
	h1 := c.health(t, day+500, protocol.ProjectHealthOnTrack, "steady")
	h2 := c.health(t, 2*day+500, protocol.ProjectHealthAtRisk, "slipped", h1.ID.Hex())
	c.health(t, 5*day, protocol.ProjectHealthOnTrack, "recovered", h2.ID.Hex())
	return c
}

func (c *trendCorpus) open(t *testing.T, path string, events []*gonostr.Event) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, seriesAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "trend"},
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
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined &&
			result.Status != indexer.IngestPendingParent {
			t.Fatalf("ingest %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key:          indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ObservedAt: time.Unix(c.t0+30*day, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func (c *trendCorpus) request(root string) ProjectTrendRequest {
	return ProjectTrendRequest{
		Repository: c.repository, Root: root, Bucket: BucketDay,
		WindowFrom: c.t0, WindowTo: c.t0 + 6*day,
	}
}

func TestProjectTrendTracksMembershipMovesAtEachInstant(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	alpha, err := DeriveProjectTrend(ctx, store, c.request(c.alpha))
	if err != nil {
		t.Fatal(err)
	}
	if alpha.Completeness != indexstore.CompletenessComplete || len(alpha.Samples) != 6 {
		t.Fatalf("alpha completeness=%s reasons=%v samples=%d", alpha.Completeness, alpha.CompletenessReasons, len(alpha.Samples))
	}
	type want struct{ total, completed, started, backlog int }
	// Manual timeline inspection: the day-3 boundary still sees task-b in
	// alpha (its move is signed AT day 3, strictly-before excludes it); the
	// day-4 boundary sees it gone.
	alphaWant := []want{
		{total: 2, started: 1, backlog: 1},
		{total: 2, started: 1, backlog: 1},
		{total: 2, completed: 1, backlog: 1},
		{total: 1, completed: 1},
		{total: 1, completed: 1},
		{total: 1, completed: 1},
	}
	for index, expected := range alphaWant {
		sample := alpha.Samples[index]
		if !sample.Present || !sample.Complete ||
			sample.Tasks.TotalCount != expected.total || sample.Tasks.CompletedCount != expected.completed ||
			sample.Tasks.StartedCount != expected.started || sample.Tasks.BacklogCount != expected.backlog {
			t.Fatalf("alpha sample %d=%+v want %+v", index, sample.Tasks, expected)
		}
	}

	beta, err := DeriveProjectTrend(ctx, store, c.request(c.beta))
	if err != nil {
		t.Fatal(err)
	}
	betaWant := []want{
		{},
		{total: 1, started: 1},
		{total: 1, started: 1},
		{total: 2, started: 1, backlog: 1},
		{total: 2, started: 1, completed: 1},
		{total: 2, started: 1, completed: 1},
	}
	for index, expected := range betaWant {
		sample := beta.Samples[index]
		if sample.Tasks.TotalCount != expected.total || sample.Tasks.CompletedCount != expected.completed ||
			sample.Tasks.StartedCount != expected.started || sample.Tasks.BacklogCount != expected.backlog {
			t.Fatalf("beta sample %d=%+v want %+v", index, sample.Tasks, expected)
		}
	}

	// The initiative rolls both projects up, deduplicated: the moved task is
	// one task in the right project at every instant, never two.
	initiative, err := DeriveProjectTrend(ctx, store, c.request(c.initiative))
	if err != nil {
		t.Fatal(err)
	}
	if initiative.Variant != protocol.ProjectVariantInitiative {
		t.Fatalf("variant=%s", initiative.Variant)
	}
	initiativeWant := []want{
		{total: 2, started: 1, backlog: 1},
		{total: 3, started: 2, backlog: 1},
		{total: 3, started: 1, completed: 1, backlog: 1},
		{total: 3, started: 1, completed: 1, backlog: 1},
		{total: 3, started: 1, completed: 2},
		{total: 3, started: 1, completed: 2},
	}
	for index, expected := range initiativeWant {
		sample := initiative.Samples[index]
		if sample.Tasks.TotalCount != expected.total || sample.Tasks.CompletedCount != expected.completed ||
			sample.Tasks.StartedCount != expected.started || sample.Tasks.BacklogCount != expected.backlog {
			t.Fatalf("initiative sample %d=%+v want %+v", index, sample.Tasks, expected)
		}
		if sample.Subprojects.TotalCount != 2 {
			t.Fatalf("initiative sample %d subprojects=%+v", index, sample.Subprojects)
		}
	}
	if got := initiative.Samples[5].Tasks.ProgressPPM; got != 666_666 {
		t.Fatalf("initiative final ppm=%d", got)
	}

	// Byte-identical re-derivation.
	again, err := DeriveProjectTrend(ctx, store, c.request(c.initiative))
	if err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(initiative)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatalf("re-derivation changed bytes")
	}
}

func TestProjectTrendHealthPointsMatchRetainedRevisions(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	trend, err := DeriveProjectTrend(ctx, store, c.request(c.alpha))
	if err != nil {
		t.Fatal(err)
	}
	if len(trend.HealthPoints) != 3 {
		t.Fatalf("health points=%d", len(trend.HealthPoints))
	}
	wantHealth := []protocol.ProjectHealth{protocol.ProjectHealthOnTrack, protocol.ProjectHealthAtRisk, protocol.ProjectHealthOnTrack}
	wantNarrative := []string{"steady", "slipped", "recovered"}
	for index, point := range trend.HealthPoints {
		signed := c.healthEvents[index]
		if point.EventID != signed.ID.Hex() || point.At != int64(signed.CreatedAt) ||
			point.Health != wantHealth[index] || point.Narrative != wantNarrative[index] ||
			point.ProjectEventID != c.alphaEventID || point.Author != c.owner.Public().Hex() {
			t.Fatalf("health point %d=%+v does not match retained revision %s", index, point, signed.ID.Hex())
		}
	}
	// The derived window ends just past the last signed instant and starts at
	// the root's own root revision — never the wall clock.
	derived, err := DeriveProjectTrend(ctx, store, ProjectTrendRequest{Repository: c.repository, Root: c.alpha})
	if err != nil {
		t.Fatal(err)
	}
	if derived.WindowFrom != c.t0-500 || derived.WindowTo != c.t0+5*day+1 {
		t.Fatalf("derived window=%d..%d", derived.WindowFrom, derived.WindowTo)
	}
	if len(derived.Samples) != 1 || derived.Samples[0].Tasks.TotalCount != 1 {
		t.Fatalf("derived samples=%+v", derived.Samples)
	}
}

func TestInitiativeTrendDeclaresMissingChildEvidence(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	// Withhold the beta project entity: tasks still name it, and the graph at
	// every instant where they do must declare the hole rather than silently
	// narrow the rollup.
	withheld := make([]*gonostr.Event, 0, len(c.events))
	for _, event := range c.events {
		if event == c.betaEvent {
			continue
		}
		withheld = append(withheld, event)
	}
	store := c.open(t, filepath.Join(t.TempDir(), "withheld.db"), withheld)
	trend, err := DeriveProjectTrend(ctx, store, c.request(c.initiative))
	if err != nil {
		t.Fatal(err)
	}
	late := trend.Samples[4] // day-5 boundary: task-b and task-c both name beta
	if late.Complete || len(late.Gaps) == 0 {
		t.Fatalf("missing child not declared: %+v", late)
	}
	declared := false
	for _, gap := range late.Gaps {
		if strings.Contains(gap, string(indexstore.ReasonProjectAbsent)) && strings.Contains(gap, c.beta) {
			declared = true
		}
	}
	if !declared {
		t.Fatalf("beta's absence not named: %v", late.Gaps)
	}
	// The narrowed count is visible next to its declaration: only task-a
	// remains countable, and the sample says why.
	if late.Tasks.TotalCount != 1 {
		t.Fatalf("declared-incomplete sample counts=%+v", late.Tasks)
	}
	// The day-1 boundary predates every beta membership, so it is honestly
	// complete even in the withheld corpus.
	if !trend.Samples[0].Complete {
		t.Fatalf("pre-membership sample must be complete: %+v", trend.Samples[0])
	}
}

func TestProjectTrendDeclaresCoverageGapsOutsideTheDigest(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "gapped.db"), c.events)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, indexstore.CoverageGap{
			ID:  "gap-1",
			Key: indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			Reason: indexstore.ReasonSubscriptionLost, OpenedAt: time.Unix(c.t0, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	trend, err := DeriveProjectTrend(ctx, store, c.request(c.initiative))
	if err != nil {
		t.Fatal(err)
	}
	if trend.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s", trend.Completeness)
	}
	named := false
	for _, reason := range trend.CompletenessReasons {
		if strings.Contains(reason, "gap-1") && strings.Contains(reason, "wss://relay.sharegap.net") {
			named = true
		}
	}
	if !named {
		t.Fatalf("gap not named: %v", trend.CompletenessReasons)
	}
	clean := c.open(t, filepath.Join(t.TempDir(), "clean.db"), c.events)
	cleanTrend, err := DeriveProjectTrend(ctx, clean, c.request(c.initiative))
	if err != nil || cleanTrend.FactsDigest != trend.FactsDigest {
		t.Fatalf("coverage leaked into the facts digest err=%v", err)
	}
}

func TestProjectTrendIsPermutationIndependent(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	canonicalStore := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	requests := []ProjectTrendRequest{c.request(c.initiative), c.request(c.alpha)}
	want := make([]ProjectTrend, len(requests))
	for index, request := range requests {
		derived, err := DeriveProjectTrend(ctx, canonicalStore, request)
		if err != nil {
			t.Fatal(err)
		}
		want[index] = derived
	}
	bytesOf := func(trend ProjectTrend) string {
		trend.EvidenceGeneration = ""
		encoded, err := json.Marshal(trend)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	permutations := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(c.events))
	for index := len(c.events) - 1; index >= 0; index-- {
		reversed = append(reversed, c.events[index])
	}
	permutations = append(permutations, reversed)
	for shift := 1; shift < len(c.events); shift += 5 {
		permutations = append(permutations, append(append([]*gonostr.Event(nil), c.events[shift:]...), c.events[:shift]...))
	}
	for pindex, permutation := range permutations {
		store := c.open(t, filepath.Join(t.TempDir(), "permutation.db"), permutation)
		for rindex, request := range requests {
			got, err := DeriveProjectTrend(ctx, store, request)
			if err != nil {
				t.Fatalf("permutation %d request %d: %v", pindex, rindex, err)
			}
			if bytesOf(got) != bytesOf(want[rindex]) {
				t.Fatalf("permutation %d request %d changed trend bytes", pindex, rindex)
			}
		}
	}
}

func TestVerifyProjectTrendRefusesTampering(t *testing.T) {
	ctx := context.Background()
	c := buildTrendCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "verify.db"), c.events)
	trend, err := DeriveProjectTrend(ctx, store, c.request(c.initiative))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyProjectTrend(trend, trend); err != nil {
		t.Fatalf("honest trend refused: %v", err)
	}
	inflated := trend
	inflated.Samples = append([]ProjectTrendSampleV1(nil), trend.Samples...)
	inflated.Samples[5].Tasks.CompletedCount += 2
	if err := VerifyProjectTrend(trend, inflated); err == nil {
		t.Fatal("an inflated sample under the honest digest was accepted")
	}
	recomputed := inflated
	digest, err := projectTrendFactsDigest(recomputed)
	if err != nil {
		t.Fatal(err)
	}
	recomputed.FactsDigest = digest
	if err := VerifyProjectTrend(trend, recomputed); err == nil {
		t.Fatal("an inflated sample with a recomputed digest was accepted")
	}
	alphaTrend, err := DeriveProjectTrend(ctx, store, c.request(c.alpha))
	if err != nil {
		t.Fatal(err)
	}
	stripped := alphaTrend
	stripped.HealthPoints = alphaTrend.HealthPoints[:len(alphaTrend.HealthPoints)-1]
	if err := VerifyProjectTrend(alphaTrend, stripped); err == nil {
		t.Fatal("a stripped health history was accepted")
	}
	foreign := trend
	foreign.EvidenceFrontierDigest = strings.Repeat("f", 64)
	if err := VerifyProjectTrend(trend, foreign); err == nil {
		t.Fatal("a foreign evidence frontier was accepted")
	}
}
