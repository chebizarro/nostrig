package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type watcherSource struct {
	observations []Observation
	next         string
	err          error
}

func (s *watcherSource) Poll(context.Context, ObservationCursor) (ObservationBatch, error) {
	return ObservationBatch{Observations: s.observations, Cursor: ObservationCursor(s.next)}, s.err
}

type countingPlanner struct{ calls int }

type digestCountingPlanner struct{ calls int }

func (p *digestCountingPlanner) PlannerID() string    { return "ci" }
func (p *digestCountingPlanner) RuleRevision() string { return "rule-v1" }
func (p *digestCountingPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	return observation.Reference.Revision, true, nil
}
func (p *digestCountingPlanner) PlanDecisions(context.Context, Observation) ([]ActionDecision, error) {
	p.calls++
	return nil, nil
}

type fixedDigestPlanner struct {
	id     string
	action PlannedAction
}

func (p *fixedDigestPlanner) PlannerID() string    { return p.id }
func (p *fixedDigestPlanner) RuleRevision() string { return "rule-v1" }
func (p *fixedDigestPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	return observation.Reference.Revision, true, nil
}
func (p *fixedDigestPlanner) PlanDecisions(context.Context, Observation) ([]ActionDecision, error) {
	return []ActionDecision{{CanonicalTaskID: "task-1", Action: &p.action}}, nil
}

type countingMaterializedPlanner struct{ calls int }

func (p *countingMaterializedPlanner) PlannerID() string    { return "parent" }
func (p *countingMaterializedPlanner) RuleRevision() string { return "v1" }
func (p *countingMaterializedPlanner) TriggerDigest(record ActionRecord) (string, bool, error) {
	return record.MaterializedEventID, record.State == ActionMaterialized, nil
}
func (p *countingMaterializedPlanner) PlanMaterialized(context.Context, ActionRecord) ([]ActionDecision, error) {
	p.calls++
	return []ActionDecision{{Suppression: SuppressionParentChildrenOpen}}, nil
}

type eventualDecisionPlanner struct{ calls int }

func (p *eventualDecisionPlanner) RuleRevision() string { return "rule-v1" }
func (p *eventualDecisionPlanner) PlanDecisions(_ context.Context, observation Observation) ([]ActionDecision, error) {
	p.calls++
	if p.calls == 1 {
		return []ActionDecision{{Reference: "task-1", Suppression: SuppressionWorkflowIncomplete}}, nil
	}
	action := testAction("eventual-action", observation.Reference.ExternalID)
	action.Source = observation.Reference
	return []ActionDecision{{Reference: "task-1", CanonicalTaskID: "task-1", Action: &action}}, nil
}

func (p *countingPlanner) Plan(context.Context, Observation, RepositoryEvidence) ([]PlannedAction, error) {
	p.calls++
	return nil, nil
}

func landingObservation(t *testing.T, source, binding, sha string, at time.Time, pr *ForgePullRequest, nip *NIP34Landing) Observation {
	t.Helper()
	value := LandingObservation{RepositoryBinding: binding, CommitSHA: sha, DefaultBranch: "main", PullRequest: pr, NIP34: nip}
	revision, payload, err := observationRevision(value)
	if err != nil {
		t.Fatal(err)
	}
	return Observation{LogicalKey: LogicalCommitKey(binding, sha), Reference: SourceReference{Binding: binding, ExternalID: string(LogicalCommitKey(binding, sha)), Revision: revision, Digest: revision}, Origins: []ObservationOrigin{{Source: source, ExternalID: source + "-1", Revision: "r1"}}, ObservedAt: at, Payload: payload}
}

func TestWatcherRunsMaterializedPlannerOnceAcrossRestartAndIgnoresACK(t *testing.T) {
	runtime, store, snapshots, _, action := runtimeFixture(t)
	defer store.Close()
	snapshots.observed = []bool{true}
	record, err := runtime.Execute(context.Background(), action)
	if err != nil || record.State != ActionMaterialized {
		t.Fatalf("record=%+v err=%v", record, err)
	}
	planner := &countingMaterializedPlanner{}
	watcher := Watcher{Store: store, Runtime: runtime, MaterializedPlanners: []MaterializedDecisionPlanner{planner}}
	if err := watcher.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := watcher.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("planner calls=%d", planner.calls)
	}

	published := testAction("published", "source")
	if _, _, err := store.PutObserved(context.Background(), published, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordSubmission(context.Background(), published.ActionKey, Submission{Acknowledged: true, OperationIDs: []string{"candidate"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := watcher.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatal("ACK-only action triggered parent planning")
	}
}

func TestWatcherCoalescesEquivalentMagicAndCITransitions(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	observation := landingObservation(t, "forge", "primary", "abcdef1", time.Unix(30, 0).UTC(), nil, nil)
	first := testAction("ci-action", observation.Reference.ExternalID)
	first.Repository, first.TaskCheckpoint, first.Method, first.Workflow, first.WorkflowEventID, first.GrantReference = "repo", "checkpoint", "task/close", "workflow", "workflow-event", "grant"
	first.Params = map[string]any{"task_id": "task-1", "workflow_state_id": "done"}
	second := first
	second.ActionKey = "magic-action"
	second.Params = map[string]any{"task_id": "task-1", "workflow_state_id": "done", "close_reason": "merge"}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "forge", Source: &watcherSource{observations: []Observation{observation}, next: "next"}}}, Store: store, Planners: []DigestDecisionPlanner{&fixedDigestPlanner{id: "ci", action: first}, &fixedDigestPlanner{id: "magic", action: second}}}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	actions, err := store.ListActions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 {
		t.Fatalf("equivalent planners produced %d actions", len(actions))
	}
}

func TestWatcherDigestPlannerRunsOnlyWhenInputDigestChangesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(40, 0).UTC()
	observation := landingObservation(t, "forge", "primary", "abcdef1", at, nil, nil)
	source := &watcherSource{observations: []Observation{observation}, next: "one"}
	planner := &digestCountingPlanner{}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "forge", Source: source}}, Store: store, Planners: []DigestDecisionPlanner{planner}, Now: func() time.Time { return at }}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("unchanged digest replanned %d times", planner.calls)
	}
	store.Close()
	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	watcher.Store = store
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("restart lost planner checkpoint: calls=%d", planner.calls)
	}
	var changed LandingObservation
	if err := json.Unmarshal(observation.Payload, &changed); err != nil {
		t.Fatal(err)
	}
	changed.CommitMessage = "changed"
	observation.Reference.Revision, observation.Payload, err = observationRevision(changed)
	if err != nil {
		t.Fatal(err)
	}
	source.observations = []Observation{observation}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 2 {
		t.Fatalf("changed digest was not planned: calls=%d", planner.calls)
	}
}

func TestWatcherRetriesObservationAfterIncompleteProjection(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	at := time.Unix(50, 0).UTC()
	observation := landingObservation(t, "forge", "primary", "abcdef", at, nil, nil)
	source := &watcherSource{observations: []Observation{observation}, next: "one"}
	planner := &eventualDecisionPlanner{}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "forge", Source: source}}, Store: store, DecisionPlanner: planner, Now: func() time.Time { return at }}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("initial planner calls=%d", planner.calls)
	}
	source.observations = nil
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 2 {
		t.Fatalf("incomplete projection was not reconsidered: calls=%d", planner.calls)
	}
	if _, err := store.GetAction(ctx, "eventual-action"); err != nil {
		t.Fatalf("eventual action missing: %v", err)
	}
}

func TestWatcherReconcilesDelayedMaterializationAfterRestart(t *testing.T) {
	runtime, store, snapshots, submitter, action := runtimeFixture(t)
	defer store.Close()
	snapshots.observed = []bool{false, false}
	record, err := runtime.Execute(context.Background(), action)
	if err != nil || record.State != ActionPublished || len(submitter.submitted) != 1 {
		t.Fatalf("initial publish record=%+v submissions=%d err=%v", record, len(submitter.submitted), err)
	}
	snapshots.observed = []bool{true}
	watcher := Watcher{Store: store, Runtime: runtime}
	if err := watcher.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, err = store.GetAction(context.Background(), action.ActionKey)
	if err != nil || record.State != ActionMaterialized || len(submitter.submitted) != 1 {
		t.Fatalf("delayed reconciliation record=%+v submissions=%d err=%v", record, len(submitter.submitted), err)
	}
}

func TestWatcherAtomicTraversalCoalescesOriginsAndPlansOnceAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(100, 0).UTC()
	sha := "0123456789abcdef0123456789abcdef01234567"
	g := landingObservation(t, "gitea", "primary", sha, at, &ForgePullRequest{Number: 7, UpdatedAt: at}, nil)
	n := landingObservation(t, "nip34", "primary", sha, at, nil, &NIP34Landing{RootEventID: "root", StatusEventID: "status"})
	forge := &watcherSource{observations: []Observation{g, g}, next: "forge-next"}
	relay := &watcherSource{err: errors.New("partial relay traversal")}
	planner := &countingPlanner{}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "forge", Source: forge}, {Name: "relay", Source: relay}}, Store: store, Planner: planner, Evidence: func(context.Context, Observation) (RepositoryEvidence, error) {
		return RepositoryEvidence{Complete: true}, nil
	}, Now: func() time.Time { return at }}
	if err := watcher.RunOnce(ctx); err == nil {
		t.Fatal("expected partial traversal failure")
	}
	if cursor, err := store.SourceCursor(ctx, "forge"); err != nil || cursor != "" {
		t.Fatalf("cursor advanced after partial failure: %q %v", cursor, err)
	}
	relay.err = nil
	relay.observations = []Observation{n}
	relay.next = "relay-next"
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("planner calls=%d", planner.calls)
	}
	if count, err := store.ObservationCount(ctx); err != nil || count != 1 {
		t.Fatalf("observations=%d err=%v", count, err)
	}
	if cursor, _ := store.SourceCursor(ctx, "forge"); cursor != "forge-next" {
		t.Fatalf("forge cursor=%q", cursor)
	}
	if cursor, _ := store.SourceCursor(ctx, "relay"); cursor != "relay-next" {
		t.Fatalf("relay cursor=%q", cursor)
	}
	store.Close()
	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	watcher.Store = store
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("restart invoked planner again: %d", planner.calls)
	}
	updatedAt := at.Add(time.Second)
	forge.observations = []Observation{landingObservation(t, "gitea", "primary", sha, updatedAt, &ForgePullRequest{Number: 7, Title: "rewritten", UpdatedAt: updatedAt}, nil)}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 2 {
		t.Fatalf("new source revision did not replan: %d", planner.calls)
	}
	var raw []byte
	if err := store.db.QueryRowContext(ctx, `SELECT observation_json FROM logical_observations`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got Observation
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var landing LandingObservation
	if err := json.Unmarshal(got.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	if landing.PullRequest == nil || landing.NIP34 == nil {
		t.Fatalf("cross-source enrichment missing: %+v", landing)
	}
}

func TestObservationOriginCollisionRollsBackCursor(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	at := time.Unix(1, 0).UTC()
	first := landingObservation(t, "forge", "primary", "01234567", at, nil, nil)
	first.Origins = []ObservationOrigin{{Source: "forge", ExternalID: "pr-1", Revision: "r1"}}
	if err := store.CommitObservationBatch(ctx, map[string]string{"forge": "one"}, []Observation{first}, at); err != nil {
		t.Fatal(err)
	}
	second := landingObservation(t, "forge", "primary", "89abcdef", at, nil, nil)
	second.Origins = first.Origins
	if err := store.CommitObservationBatch(ctx, map[string]string{"forge": "two"}, []Observation{second}, at); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("err=%v", err)
	}
	cursor, err := store.SourceCursor(ctx, "forge")
	if err != nil || cursor != "one" {
		t.Fatalf("cursor=%q err=%v", cursor, err)
	}
}

func TestGiteaAndNIP34LandingLogicalKeyParity(t *testing.T) {
	sha := "ABCDEF0123456789"
	if LogicalCommitKey("primary", sha) != LogicalCommitKey("primary", "abcdef0123456789") {
		t.Fatal("commit key is not SHA-case canonical")
	}
	if LogicalMergeKey("primary", 12, sha) == LogicalCommitKey("primary", sha) {
		t.Fatal("provider-local merge key must be distinct")
	}
}
