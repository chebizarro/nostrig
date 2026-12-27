package dependency

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type claimProviderFunc func(context.Context, GraphSnapshot, time.Time) ([]TaskClaimState, error)

func (f claimProviderFunc) ResolveClaims(ctx context.Context, snapshot GraphSnapshot, at time.Time) ([]TaskClaimState, error) {
	return f(ctx, snapshot, at)
}

type externalResolverFunc func(context.Context, ExternalTargetRequest) (ExternalTargetResult, error)

func (f externalResolverFunc) ResolveTarget(ctx context.Context, request ExternalTargetRequest) (ExternalTargetResult, error) {
	return f(ctx, request)
}

func refreshPolicy(t testing.TB, policy Policy) Policy {
	t.Helper()
	var err error
	policy.Revision, err = policyRevision(policy)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func readinessSnapshot(policy Policy, tasks ...GraphTask) GraphSnapshot {
	return GraphSnapshot{
		Repository: testRepository, GenerationID: "generation", SnapshotToken: "token",
		Completeness: indexstore.CompletenessComplete, PolicyRevision: policy.Revision,
		Tasks: tasks, Edges: []GraphEdge{}, Gaps: []GraphGap{},
	}
}

func readinessTask(id string, category protocol.StatusCategory) GraphTask {
	return GraphTask{
		TaskID: id, State: protocol.TaskStateV3{ID: id, Status: "custom-" + id, StatusCategory: category},
		ProjectionRevision: "projection-" + id, Frontier: []string{}, FrontierDigest: "frontier-" + id,
		Completeness: indexstore.CompletenessComplete,
	}
}

func readinessEngine(snapshot GraphSnapshot, policy Policy) *Engine {
	return &Engine{Source: staticSnapshotSource{snapshot: snapshot}, Policies: staticPolicyProvider{policy: policy}}
}

func reasonCodes(result ReadinessResult, taskID string) []ExclusionCode {
	for _, task := range result.Excluded {
		if task.TaskID == taskID {
			codes := make([]ExclusionCode, len(task.Reasons))
			for index, reason := range task.Reasons {
				codes[index] = reason.Code
			}
			return codes
		}
	}
	return nil
}

func hasReason(result ReadinessResult, taskID string, code ExclusionCode) bool {
	for _, candidate := range reasonCodes(result, taskID) {
		if candidate == code {
			return true
		}
	}
	return false
}

func isReady(result ReadinessResult, taskID string) bool {
	for _, task := range result.Ready {
		if task.TaskID == taskID {
			return true
		}
	}
	return false
}

func TestEngineEvaluatesLifecycleAndExplicitTimeBoundaries(t *testing.T) {
	policy := mustPolicy(t)
	at := time.Unix(100, 123).UTC()
	before, equal, after := int64(101), int64(100), int64(99)
	archived, deleted, expired := int64(1), int64(2), int64(100)
	tasks := []GraphTask{
		readinessTask("ready", protocol.StatusUnstarted),
		readinessTask("status", protocol.StatusCompleted),
		readinessTask("deferred-before", protocol.StatusUnstarted),
		readinessTask("deferred-equal", protocol.StatusUnstarted),
		readinessTask("deferred-after", protocol.StatusUnstarted),
		readinessTask("assigned", protocol.StatusUnstarted),
		readinessTask("archived", protocol.StatusUnstarted),
		readinessTask("deleted", protocol.StatusUnstarted),
		readinessTask("expired", protocol.StatusUnstarted),
		readinessTask("pinned", protocol.StatusUnstarted),
		readinessTask("hooked", protocol.StatusUnstarted),
		readinessTask("purged", protocol.StatusCanceled),
	}
	tasks[2].State.DeferUntil, tasks[3].State.DeferUntil, tasks[4].State.DeferUntil = &before, &equal, &after
	tasks[5].State.Assignee = "worker"
	tasks[6].State.ArchivedAt, tasks[7].State.DeletedAt, tasks[8].State.ExpiresAt = &archived, &deleted, &expired
	tasks[9].State.Pinned, tasks[10].State.Hooked = true, true
	tasks[11].State.Status, tasks[11].State.DeletedAt = "purged", &deleted
	result, err := readinessEngine(readinessSnapshot(policy, tasks...), policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil {
		t.Fatal(err)
	}
	for _, taskID := range []string{"ready", "deferred-equal", "deferred-after"} {
		if !isReady(result, taskID) {
			t.Fatalf("%s was not ready: %#v", taskID, result)
		}
	}
	for taskID, code := range map[string]ExclusionCode{
		"status": ReasonStatusNotReady, "deferred-before": ReasonDeferred, "assigned": ReasonAssigned,
		"archived": ReasonArchived, "deleted": ReasonDeleted, "expired": ReasonExpired,
		"pinned": ReasonPinned, "hooked": ReasonHooked, "purged": ReasonPurged,
	} {
		if !hasReason(result, taskID, code) {
			t.Fatalf("%s lacks %s: %#v", taskID, code, result)
		}
	}
	if hasReason(result, "purged", ReasonDeleted) {
		t.Fatalf("purged task also reported deleted: %#v", result)
	}
	for _, excluded := range result.Excluded {
		if excluded.TaskID != "purged" {
			continue
		}
		for _, reason := range excluded.Reasons {
			if reason.Code == ReasonPurged && reason.Retryable {
				t.Fatalf("purged exclusion was retryable: %#v", reason)
			}
		}
	}
	if len(result.Ready)+len(result.Excluded) != len(tasks) {
		t.Fatalf("partition lost tasks: %#v", result)
	}
	for _, task := range result.Excluded {
		if len(task.Reasons) == 0 {
			t.Fatalf("excluded task has no reason: %#v", task)
		}
	}
}

func TestEngineEvaluatesReviewQualityAndClaims(t *testing.T) {
	policy := mustPolicy(t)
	policy.RequireReviewGate, policy.RequireQualityGate, policy.RequireClaimResolver = true, true, true
	policy = refreshPolicy(t, policy)
	at := time.Unix(100, 0).UTC()
	tasks := []GraphTask{
		readinessTask("accepted", protocol.StatusUnstarted),
		readinessTask("missing-gates", protocol.StatusUnstarted),
		readinessTask("confirmed", protocol.StatusUnstarted),
		readinessTask("eventual", protocol.StatusUnstarted),
		readinessTask("expired-claim", protocol.StatusUnstarted),
		readinessTask("unavailable", protocol.StatusUnstarted),
	}
	for index := range tasks {
		tasks[index].State.Review = &protocol.TaskReview{State: "approved"}
		tasks[index].State.QualityGate = &protocol.TaskQualityGate{State: "passed"}
	}
	tasks[1].State.Review, tasks[1].State.QualityGate = nil, nil
	snapshot := readinessSnapshot(policy, tasks...)
	engine := readinessEngine(snapshot, policy)
	engine.Claims = claimProviderFunc(func(_ context.Context, received GraphSnapshot, receivedAt time.Time) ([]TaskClaimState, error) {
		if receivedAt != at || len(received.Tasks) != len(tasks) {
			t.Fatalf("claim resolver received wrong proof input")
		}
		return []TaskClaimState{
			{TaskID: "confirmed", State: ClaimStateConfirmed, Worker: "worker-a", ExpiresAt: at.Add(time.Second), ProofRevision: "grant"},
			{TaskID: "eventual", State: ClaimStateEventual, Worker: "worker-b", ExpiresAt: at.Add(time.Second), ProofRevision: "request"},
			{TaskID: "expired-claim", State: ClaimStateConfirmed, Worker: "worker-c", ExpiresAt: at},
			{TaskID: "unavailable", State: ClaimStateUnavailable, Detail: "coverage gap"},
		}, nil
	})
	result, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil {
		t.Fatal(err)
	}
	for _, taskID := range []string{"accepted", "expired-claim"} {
		if !isReady(result, taskID) {
			t.Fatalf("%s unexpectedly excluded: %#v", taskID, result)
		}
	}
	for taskID, code := range map[string]ExclusionCode{
		"missing-gates": ReasonQualityUnsatisfied, "confirmed": ReasonClaimConfirmed,
		"eventual": ReasonClaimUnsafeUntilConfirmed, "unavailable": ReasonClaimEvidenceUnavailable,
	} {
		if !hasReason(result, taskID, code) {
			t.Fatalf("%s lacks %s: %#v", taskID, code, result)
		}
	}
}

func TestEngineFailsClosedForMissingClaimEvidenceAndAdapterError(t *testing.T) {
	policy := mustPolicy(t)
	policy.RequireClaimResolver = true
	policy = refreshPolicy(t, policy)
	snapshot := readinessSnapshot(policy, readinessTask("task", protocol.StatusUnstarted))
	at := time.Unix(100, 0).UTC()
	result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil || !hasReason(result, "task", ReasonClaimEvidenceUnavailable) {
		t.Fatalf("missing resolver result=%#v err=%v", result, err)
	}
	engine := readinessEngine(snapshot, policy)
	engine.Claims = claimProviderFunc(func(context.Context, GraphSnapshot, time.Time) ([]TaskClaimState, error) {
		return nil, errors.New("claim backend down")
	})
	result, err = engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil || !hasReason(result, "task", ReasonAdapterError) {
		t.Fatalf("adapter result=%#v err=%v", result, err)
	}
}

func TestEngineEvaluatesLocalExternalAndAdvisoryTargets(t *testing.T) {
	policy := mustPolicy(t)
	tasks := []GraphTask{
		readinessTask("wait-done", protocol.StatusUnstarted), readinessTask("wait-open", protocol.StatusUnstarted),
		readinessTask("wait-canceled", protocol.StatusUnstarted), readinessTask("wait-missing", protocol.StatusUnstarted),
		readinessTask("wait-deleted", protocol.StatusUnstarted), readinessTask("wait-external", protocol.StatusUnstarted),
		readinessTask("advisory", protocol.StatusUnstarted), readinessTask("done", protocol.StatusCompleted),
		readinessTask("open", protocol.StatusStarted), readinessTask("canceled", protocol.StatusCanceled),
		readinessTask("deleted-target", protocol.StatusCompleted),
	}
	deleted := int64(1)
	tasks[10].State.DeletedAt = &deleted
	snapshot := readinessSnapshot(policy, tasks...)
	add := func(id, source string, relation Relation, target string) {
		snapshot.Edges = append(snapshot.Edges, GraphEdge{SourceTaskID: source, Relation: relation, Dependency: protocol.TaskDependency{EdgeID: id, Source: source, Target: target, Type: string(relation)}})
	}
	add("1", "wait-done", RelationBlocks, "done")
	add("2", "wait-open", RelationBlockedBy, "open")
	add("3", "wait-canceled", RelationBlocks, "canceled")
	add("4", "wait-missing", RelationBlocks, "missing")
	add("5", "wait-deleted", RelationBlocks, "deleted-target")
	add("6", "wait-external", RelationBlocks, "external:forge:build")
	add("7", "advisory", RelationTracks, "missing-advisory")
	engine := readinessEngine(snapshot, policy)
	engine.GateResolvers.ExternalTarget = externalResolverFunc(func(_ context.Context, request ExternalTargetRequest) (ExternalTargetResult, error) {
		if request.Target.Canonical != "external:forge:build" {
			t.Fatalf("unexpected target: %#v", request)
		}
		return ExternalTargetResult{State: ResolutionUnresolved, Detail: "not observed"}, nil
	})
	result, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if !isReady(result, "wait-done") || !isReady(result, "advisory") {
		t.Fatalf("satisfied/advisory task excluded: %#v", result)
	}
	for taskID, code := range map[string]ExclusionCode{
		"wait-open": ReasonDependencyUnsatisfied, "wait-canceled": ReasonDependencyUnsatisfied,
		"wait-missing": ReasonTargetMissing, "wait-deleted": ReasonTargetDeleted,
		"wait-external": ReasonExternalUnresolved,
	} {
		if !hasReason(result, taskID, code) {
			t.Fatalf("%s lacks %s: %#v", taskID, code, result)
		}
	}
	if len(result.Advisories) != 1 || result.Advisories[0].TaskID != "advisory" || result.Advisories[0].Reasons[0].Code != ReasonTargetMissing {
		t.Fatalf("advisory finding missing: %#v", result.Advisories)
	}
}

func TestEngineSurfacesCompletenessAndRequestedMissingTasks(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy, readinessTask("visible", protocol.StatusUnstarted))
	snapshot.Completeness = indexstore.CompletenessPendingParents
	snapshot.CompletenessReason = indexstore.ReasonMissingParent
	result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{
		Repository: testRepository, At: time.Unix(100, 0).UTC(), TaskIDs: []string{"missing", "visible"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, taskID := range []string{"missing", "visible"} {
		if !hasReason(result, taskID, ReasonRepositoryIncomplete) {
			t.Fatalf("%s lacks repository evidence reason: %#v", taskID, result)
		}
	}
	if !hasReason(result, "missing", ReasonTaskIncomplete) {
		t.Fatalf("missing task lacks task evidence reason: %#v", result)
	}
}

func TestEngineRequiresExplicitEvaluationTime(t *testing.T) {
	policy := mustPolicy(t)
	_, err := readinessEngine(readinessSnapshot(policy, readinessTask("task", protocol.StatusUnstarted)), policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository})
	if err == nil {
		t.Fatal("zero evaluation time unexpectedly accepted")
	}
}

// countingSnapshotSource proves that EvaluateSnapshot never reloads the graph.
type countingSnapshotSource struct {
	snapshot GraphSnapshot
	loads    int
}

func (s *countingSnapshotSource) Load(context.Context, string) (GraphSnapshot, error) {
	s.loads++
	return s.snapshot, nil
}

func TestEvaluateSnapshotMatchesEvaluateWithoutReloadingTheGraph(t *testing.T) {
	policy := refreshPolicy(t, CompatibilityPolicyV1(testRepository))
	snapshot := readinessSnapshot(policy,
		readinessTask("task-a", protocol.StatusUnstarted),
		readinessTask("task-b", protocol.StatusStarted),
		readinessTask("task-c", protocol.StatusCompleted))
	snapshot.Edges = append(snapshot.Edges, GraphEdge{SourceTaskID: "task-a", Relation: RelationBlockedBy,
		Dependency: protocol.TaskDependency{EdgeID: "edge-1", Source: "task-a", Target: "task-b", Type: string(RelationBlockedBy)}})

	source := &countingSnapshotSource{snapshot: snapshot}
	engine := &Engine{Source: source, Policies: staticPolicyProvider{policy: policy}}
	request := ReadinessRequest{Repository: testRepository, At: time.Unix(1_000_000_000, 0).UTC()}

	loaded, err := engine.Evaluate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if source.loads != 1 {
		t.Fatalf("Evaluate loaded the graph %d times, want 1", source.loads)
	}
	direct, err := engine.EvaluateSnapshot(context.Background(), snapshot, request)
	if err != nil {
		t.Fatal(err)
	}
	if source.loads != 1 {
		t.Fatalf("EvaluateSnapshot reloaded the graph: loads=%d", source.loads)
	}

	left, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	right, err := json.Marshal(direct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(left, right) {
		t.Fatalf("EvaluateSnapshot result differs from Evaluate:\n%s\n%s", left, right)
	}
}

func TestEvaluateSnapshotRejectsMismatchedRepositoryAndMissingTime(t *testing.T) {
	policy := refreshPolicy(t, CompatibilityPolicyV1(testRepository))
	snapshot := readinessSnapshot(policy, readinessTask("task-a", protocol.StatusUnstarted))
	engine := readinessEngine(snapshot, policy)
	if _, err := engine.EvaluateSnapshot(context.Background(), snapshot,
		ReadinessRequest{Repository: testRepository}); err == nil {
		t.Fatal("a missing evaluation time was accepted")
	}
	other := snapshot
	other.Repository = "30617:" + strings.Repeat("b", 64) + ":other"
	if _, err := engine.EvaluateSnapshot(context.Background(), other,
		ReadinessRequest{Repository: testRepository, At: time.Unix(1, 0).UTC()}); err == nil {
		t.Fatal("a mismatched graph repository was accepted")
	}
}

func TestSoftGrantReadinessIsViewerRelative(t *testing.T) {
	policy := refreshPolicy(t, CompatibilityPolicyV1(testRepository))
	at := time.Unix(100, 0).UTC()

	soft := readinessTask("soft", protocol.StatusUnstarted)
	soft.State.Assignee = "worker-a"
	soft.State.AssigneeSoft = true
	hard := readinessTask("hard", protocol.StatusUnstarted)
	hard.State.Assignee = "worker-b"
	snapshot := readinessSnapshot(policy, soft, hard)
	engine := readinessEngine(snapshot, policy)

	// No viewer: a soft grant still blocks globally (any assignee is unready).
	result, err := engine.EvaluateSnapshot(context.Background(), snapshot, ReadinessRequest{Repository: testRepository, At: at})
	if err != nil {
		t.Fatal(err)
	}
	if !hasReason(result, "soft", ReasonAssigned) {
		t.Fatalf("soft grant without viewer lacked ReasonAssigned: %#v", result)
	}

	// Soft-grant holder sees the task as ready; a non-holder does not.
	result, err = engine.EvaluateSnapshot(context.Background(), snapshot, ReadinessRequest{Repository: testRepository, At: at, Viewer: "worker-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !isReady(result, "soft") {
		t.Fatalf("soft grant holder did not see the task as ready: %#v", result)
	}
	result, err = engine.EvaluateSnapshot(context.Background(), snapshot, ReadinessRequest{Repository: testRepository, At: at, Viewer: "someone-else"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasReason(result, "soft", ReasonAssigned) {
		t.Fatalf("soft grant non-holder lacked ReasonAssigned: %#v", result)
	}

	// Hard grant blocks globally, including for its own worker.
	result, err = engine.EvaluateSnapshot(context.Background(), snapshot, ReadinessRequest{Repository: testRepository, At: at, Viewer: "worker-b"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasReason(result, "hard", ReasonAssigned) {
		t.Fatalf("hard grant holder did not remain excluded: %#v", result)
	}
}

func TestReadinessUsesNonTerminalChildrenOutsideRequestedIDs(t *testing.T) {
	policy := mustPolicy(t)
	parent := readinessTask("parent", protocol.StatusUnstarted)
	child := readinessTask("child", protocol.StatusUnstarted)
	child.State.ParentID = parent.TaskID
	request := ReadinessRequest{Repository: policy.Repository, At: time.Unix(100, 0), TaskIDs: []string{parent.TaskID}}
	for _, category := range []protocol.StatusCategory{protocol.StatusUnstarted, protocol.StatusCompleted, protocol.StatusCanceled} {
		child.State.StatusCategory = category
		result, err := readinessEngine(readinessSnapshot(policy, parent, child), policy).Evaluate(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		if want := category == protocol.StatusUnstarted; hasReason(result, parent.TaskID, ReasonStructuralContainer) != want || isReady(result, parent.TaskID) == want {
			t.Fatalf("child category %q: ready = %v, exclusions = %v", category, result.Ready, result.Excluded)
		}
	}
}
