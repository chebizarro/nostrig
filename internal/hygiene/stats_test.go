package hygiene

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var statsEvaluatedAt = time.Unix(1_000_000_000, 0).UTC()

type fakeReadinessEngine struct {
	result   dependency.ReadinessResult
	err      error
	requests []dependency.ReadinessRequest
	graphs   int
}

func (f *fakeReadinessEngine) EvaluateSnapshot(_ context.Context, snapshot dependency.GraphSnapshot,
	request dependency.ReadinessRequest) (dependency.ReadinessResult, error) {
	f.graphs++
	f.requests = append(f.requests, request)
	if f.err != nil {
		return dependency.ReadinessResult{}, f.err
	}
	// A real engine echoes the evaluated graph's proof coordinates; the fake
	// must too, or it would not exercise the verification Stats performs.
	result := f.result
	if result.SnapshotToken == "" {
		result.SnapshotToken = snapshot.SnapshotToken
	}
	if result.PolicyRevision == "" {
		result.PolicyRevision = snapshot.PolicyRevision
	}
	if result.Completeness == "" {
		result.Completeness = snapshot.Completeness
	}
	return result, nil
}

// statsGraph mirrors a fake store into a matching graph snapshot.
func statsGraph(store *fakeStore) dependency.GraphSnapshot {
	graph := dependency.GraphSnapshot{Repository: fakeRepository, GenerationID: store.generationID,
		SnapshotToken: "graph-token", PolicyRevision: "policy-revision",
		Completeness: indexstore.CompletenessComplete}
	for _, task := range store.tasks {
		graph.Tasks = append(graph.Tasks, dependency.GraphTask{TaskID: task.Key.TaskID,
			ProjectionRevision: task.ProjectionRevision, FrontierDigest: task.FrontierDigest})
	}
	return graph
}

func countFor(counts []Count, key string) int {
	for _, count := range counts {
		if count.Key == key {
			return count.Count
		}
	}
	return -1
}

func TestStatsGroupsEveryDimensionWithExplicitSentinels(t *testing.T) {
	high, low := int32(1), int32(10)
	deleted := int64(5)
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "Open", StatusCategory: protocol.StatusUnstarted,
			IssueType: "Bug", Assignee: "alice", Priority: &high}},
		fixtureTask{State: protocol.TaskStateV3{ID: "b", Status: "In-Progress", StatusCategory: protocol.StatusStarted,
			IssueType: "bug", Assignee: "alice", Priority: &low}},
		// Unset status, category, and type plus an absent assignee and priority.
		fixtureTask{State: protocol.TaskStateV3{ID: "c"}},
		// Administratively removed work is never counted.
		fixtureTask{State: protocol.TaskStateV3{ID: "d", Status: "open", StatusCategory: protocol.StatusUnstarted, DeletedAt: &deleted}},
	)
	engine := &fakeReadinessEngine{result: dependency.ReadinessResult{
		Ready:    []dependency.ReadyTask{{TaskID: "a"}},
		Excluded: []dependency.ExcludedTask{{TaskID: "b"}, {TaskID: "c"}}}}
	service := Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)}, ReadinessEngine: engine}

	report, err := service.Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportPass || report.TotalTasks != 3 || report.SnapshotDrift {
		t.Fatalf("report status=%s total=%d drift=%v", report.Status, report.TotalTasks, report.SnapshotDrift)
	}
	// Normalization folds `In-Progress` onto `in_progress`, and `Bug` onto `bug`.
	if countFor(report.ByStatus, "open") != 1 || countFor(report.ByStatus, "in_progress") != 1 ||
		countFor(report.ByStatus, StatsUnsetKey) != 1 {
		t.Fatalf("by_status=%#v", report.ByStatus)
	}
	if countFor(report.ByStatusCategory, "unstarted") != 1 || countFor(report.ByStatusCategory, StatsUnsetKey) != 1 {
		t.Fatalf("by_status_category=%#v", report.ByStatusCategory)
	}
	if countFor(report.ByIssueType, "bug") != 2 || countFor(report.ByIssueType, StatsUnsetKey) != 1 {
		t.Fatalf("by_issue_type=%#v", report.ByIssueType)
	}
	if countFor(report.ByAssignee, "alice") != 2 || countFor(report.ByAssignee, StatsUnassignedKey) != 1 {
		t.Fatalf("by_assignee=%#v", report.ByAssignee)
	}
	if countFor(report.ByPriority, "1") != 1 || countFor(report.ByPriority, "10") != 1 ||
		countFor(report.ByPriority, StatsNoPriorityKey) != 1 {
		t.Fatalf("by_priority=%#v", report.ByPriority)
	}
	// Numeric priorities sort numerically and the sentinel stays last.
	if report.ByPriority[0].Key != "1" || report.ByPriority[1].Key != "10" ||
		report.ByPriority[len(report.ByPriority)-1].Key != StatsNoPriorityKey {
		t.Fatalf("priority ordering=%#v", report.ByPriority)
	}
	if report.ReadyCount == nil || *report.ReadyCount != 1 || report.ExcludedCount == nil || *report.ExcludedCount != 2 {
		t.Fatalf("ready=%v excluded=%v", report.ReadyCount, report.ExcludedCount)
	}
	if report.GraphToken != "graph-token" || report.PolicyRevision != "policy-revision" {
		t.Fatalf("proof coordinates: token=%q revision=%q", report.GraphToken, report.PolicyRevision)
	}
	// Readiness is classified over exactly the counted population.
	if len(engine.requests) != 1 || len(engine.requests[0].TaskIDs) != 3 {
		t.Fatalf("readiness request=%#v", engine.requests)
	}
	for _, taskID := range engine.requests[0].TaskIDs {
		if taskID == "d" {
			t.Fatal("a deleted task was submitted for readiness evaluation")
		}
	}
}

func TestStatsAssignsMutuallyExclusiveActivityBuckets(t *testing.T) {
	now := statsEvaluatedAt.Unix()
	day := int64(86_400)
	future := now + 1
	atNow := now
	exactly24h := now - day
	justOver24h := now - day - 1
	exactly7d := now - 7*day
	exactly30d := now - 30*day
	justOver30d := now - 30*day - 1

	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a-future", Status: "open", UpdatedAt: &future}},
		fixtureTask{State: protocol.TaskStateV3{ID: "b-now", Status: "open", UpdatedAt: &atNow}},
		// A boundary value belongs to the newer bucket.
		fixtureTask{State: protocol.TaskStateV3{ID: "c-24h", Status: "open", UpdatedAt: &exactly24h}},
		fixtureTask{State: protocol.TaskStateV3{ID: "d-over-24h", Status: "open", UpdatedAt: &justOver24h}},
		fixtureTask{State: protocol.TaskStateV3{ID: "e-7d", Status: "open", UpdatedAt: &exactly7d}},
		fixtureTask{State: protocol.TaskStateV3{ID: "f-30d", Status: "open", UpdatedAt: &exactly30d}},
		fixtureTask{State: protocol.TaskStateV3{ID: "g-older", Status: "open", UpdatedAt: &justOver30d}},
		fixtureTask{State: protocol.TaskStateV3{ID: "h-unknown", Status: "open"}},
	)
	report := evaluateStats(loadFakeSnapshot(t, store), statsEvaluatedAt)

	want := map[string]int{
		ActivityBucketFuture: 1, ActivityBucketWithin24h: 2, ActivityBucketWithin7d: 2,
		ActivityBucketWithin30d: 1, ActivityBucketOlder: 1, ActivityBucketUnknown: 1,
	}
	total := 0
	for _, bucket := range report.RecentActivity {
		if bucket.Count != want[bucket.Key] {
			t.Fatalf("bucket %s = %d, want %d (all=%#v)", bucket.Key, bucket.Count, want[bucket.Key], report.RecentActivity)
		}
		total += bucket.Count
	}
	if total != report.TotalTasks {
		t.Fatalf("buckets are not mutually exclusive: %d bucketed vs %d tasks", total, report.TotalTasks)
	}
	// Every declared bucket is emitted, including empty ones, in a fixed order.
	if len(report.RecentActivity) != len(activityBucketOrder) {
		t.Fatalf("recent activity=%#v", report.RecentActivity)
	}
	for index, key := range activityBucketOrder {
		if report.RecentActivity[index].Key != key {
			t.Fatalf("bucket %d = %s, want %s", index, report.RecentActivity[index].Key, key)
		}
	}
}

func TestStatsEmitsEmptyGroupingsAsArraysNotMaps(t *testing.T) {
	report := evaluateStats(loadFakeSnapshot(t, newFakeStore(t)), statsEvaluatedAt)
	if report.TotalTasks != 0 {
		t.Fatalf("total=%d", report.TotalTasks)
	}
	for name, counts := range map[string][]Count{
		"by_status": report.ByStatus, "by_status_category": report.ByStatusCategory,
		"by_priority": report.ByPriority, "by_issue_type": report.ByIssueType, "by_assignee": report.ByAssignee,
	} {
		if counts == nil {
			t.Fatalf("%s must be an empty array, not null", name)
		}
		if len(counts) != 0 {
			t.Fatalf("%s=%#v", name, counts)
		}
	}
	if len(report.RecentActivity) != len(activityBucketOrder) {
		t.Fatalf("recent activity buckets are always emitted: %#v", report.RecentActivity)
	}
}

func TestStatsNeverInfersReadinessWithoutTheEngine(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	report, err := Service{Store: store}.Stats(context.Background(),
		StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyCount != nil || report.ExcludedCount != nil {
		t.Fatalf("readiness must not be inferred: ready=%v excluded=%v", report.ReadyCount, report.ExcludedCount)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("status = %s, want incomplete", report.Status)
	}
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != CodeDependencyPolicyUnconfigured {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
	// The counts themselves are still usable.
	if report.TotalTasks != 1 || countFor(report.ByStatus, "open") != 1 {
		t.Fatalf("counts=%#v", report.ByStatus)
	}
}

func TestStatsReportsGraphDriftInsteadOfComposingIt(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	drifted := statsGraph(store)
	drifted.Tasks[0].ProjectionRevision = "forged"
	engine := &fakeReadinessEngine{}
	report, err := Service{Store: store, GraphSource: fakeGraphSource{snapshot: drifted}, ReadinessEngine: engine}.
		Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !report.SnapshotDrift || report.Status != ReportIncomplete || report.ReadyCount != nil {
		t.Fatalf("drift=%v status=%s ready=%v", report.SnapshotDrift, report.Status, report.ReadyCount)
	}
	if engine.graphs != 0 {
		t.Fatal("a drifted graph was still evaluated for readiness")
	}
}

func TestStatsSurfacesReadinessFailuresAndUnprovenEvidence(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	failing := Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)},
		ReadinessEngine: &fakeReadinessEngine{err: errors.New("policy unresolved")}}
	report, err := failing.Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete || report.ReadyCount != nil {
		t.Fatalf("status=%s ready=%v", report.Status, report.ReadyCount)
	}

	store.coverage = nil
	unproven := Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)},
		ReadinessEngine: &fakeReadinessEngine{result: dependency.ReadinessResult{
			Ready: []dependency.ReadyTask{{TaskID: "a"}}}}}
	report, err = unproven.Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("unproven evidence status = %s", report.Status)
	}
}

func TestStatsRequiresAnEvaluationTime(t *testing.T) {
	if _, err := (Service{Store: newFakeStore(t)}).Stats(context.Background(),
		StatsRequest{Repository: fakeRepository}); err == nil {
		t.Fatal("a missing evaluation time was accepted")
	}
}

// loadFakeSnapshot captures the shared repository snapshot for evaluator-level
// tests that do not need the full service wiring.
func loadFakeSnapshot(t *testing.T, store *fakeStore) repositorySnapshot {
	t.Helper()
	snapshot, err := Service{Store: store}.loadRepositorySnapshot(context.Background(), fakeRepository)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestStatsRefusesAnIncompleteGraphAndMismatchedProof(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	// Task identity can match while the graph's own coverage is unproven.
	bounded := statsGraph(store)
	bounded.Completeness = indexstore.CompletenessBoundedIncomplete
	engine := &fakeReadinessEngine{result: dependency.ReadinessResult{Ready: []dependency.ReadyTask{{TaskID: "a"}}}}
	report, err := Service{Store: store, GraphSource: fakeGraphSource{snapshot: bounded}, ReadinessEngine: engine}.
		Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyCount != nil || report.Status != ReportIncomplete || engine.graphs != 0 {
		t.Fatalf("ready=%v status=%s engineCalls=%d", report.ReadyCount, report.Status, engine.graphs)
	}

	// A result whose proof coordinates disagree with the evaluated graph is drift.
	forged := &fakeReadinessEngine{result: dependency.ReadinessResult{
		Ready: []dependency.ReadyTask{{TaskID: "a"}}, SnapshotToken: "other-token", PolicyRevision: "policy-revision",
		Completeness: indexstore.CompletenessComplete}}
	report, err = Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)}, ReadinessEngine: forged}.
		Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !report.SnapshotDrift || report.ReadyCount != nil {
		t.Fatalf("drift=%v ready=%v", report.SnapshotDrift, report.ReadyCount)
	}

	// A classification that does not cover the counted population is drift too.
	partial := &fakeReadinessEngine{result: dependency.ReadinessResult{Completeness: indexstore.CompletenessComplete}}
	report, err = Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)}, ReadinessEngine: partial}.
		Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyCount != nil || report.Status != ReportIncomplete {
		t.Fatalf("ready=%v status=%s", report.ReadyCount, report.Status)
	}
}

func TestStatsTreatsAnEmptyCountedPopulationAsZeroReady(t *testing.T) {
	deleted := int64(5)
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, DeletedAt: &deleted}},
	)
	// The graph still contains the task; an empty selection must not be read by
	// the readiness API as "select every visible task".
	engine := &fakeReadinessEngine{result: dependency.ReadinessResult{
		Ready: []dependency.ReadyTask{{TaskID: "a"}}, Completeness: indexstore.CompletenessComplete}}
	report, err := Service{Store: store, GraphSource: fakeGraphSource{snapshot: statsGraph(store)}, ReadinessEngine: engine}.
		Stats(context.Background(), StatsRequest{Repository: fakeRepository, EvaluatedAt: statsEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if engine.graphs != 0 {
		t.Fatal("an empty selection must not be submitted to the readiness engine")
	}
	if report.TotalTasks != 0 || report.ReadyCount == nil || *report.ReadyCount != 0 ||
		report.ExcludedCount == nil || *report.ExcludedCount != 0 {
		t.Fatalf("total=%d ready=%v excluded=%v", report.TotalTasks, report.ReadyCount, report.ExcludedCount)
	}
	if report.Status != ReportPass {
		t.Fatalf("status = %s, want pass", report.Status)
	}
}
