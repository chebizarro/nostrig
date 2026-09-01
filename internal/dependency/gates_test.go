package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type gateResolverFunc func(context.Context, GateRequest) (GateResult, error)

func (f gateResolverFunc) ResolveGate(ctx context.Context, request GateRequest) (GateResult, error) {
	return f(ctx, request)
}

type humanGateProviderFunc func(context.Context, HumanGateRequest) (HumanGateResult, error)

func (f humanGateProviderFunc) ResolveHumanGate(ctx context.Context, request HumanGateRequest) (HumanGateResult, error) {
	return f(ctx, request)
}

func gateEdge(id, source string, relation Relation, target string, mode GateMode, metadata string) GraphEdge {
	gateMode := string(mode)
	if mode == GateNone {
		gateMode = ""
	}
	return GraphEdge{
		SourceTaskID: source, Relation: relation,
		Dependency: protocol.TaskDependency{
			EdgeID: id, Source: source, Target: target, Type: string(relation), GateMode: gateMode,
			Metadata: json.RawMessage(metadata),
		},
	}
}

func TestChildGatesUseAllAndAnyFanOutSemantics(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		readinessTask("all", protocol.StatusUnstarted), readinessTask("any", protocol.StatusUnstarted),
		readinessTask("done", protocol.StatusCompleted), readinessTask("open", protocol.StatusStarted),
	)
	snapshot.Edges = []GraphEdge{
		gateEdge("all-1", "all", RelationBlocks, "done", GateAllChild, `{"gate_id":"children"}`),
		gateEdge("all-2", "all", RelationBlocks, "open", GateAllChild, `{"gate_id":"children"}`),
		gateEdge("any-1", "any", RelationBlocks, "done", GateAnyChild, `{"gate_id":"children"}`),
		gateEdge("any-2", "any", RelationBlocks, "open", GateAnyChild, `{"gate_id":"children"}`),
	}
	result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC(), TaskIDs: []string{"all", "any"}})
	if err != nil {
		t.Fatal(err)
	}
	if !hasReason(result, "all", ReasonGateUnsatisfied) || !isReady(result, "any") {
		t.Fatalf("child gate result = %#v", result)
	}
	empty, err := builtInGateResult(GateRequest{Mode: GateAllChild, Edges: []GraphEdge{}, Targets: []Target{}}, map[string]GraphTask{}, false)
	if err != nil || empty.State != ResolutionUnresolved {
		t.Fatalf("empty child group = %#v, %v", empty, err)
	}
}

func TestHumanAndTimerGateBoundaries(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		readinessTask("approved", protocol.StatusUnstarted), readinessTask("pending", protocol.StatusUnstarted),
		readinessTask("rejected", protocol.StatusUnstarted), readinessTask("timer-before", protocol.StatusUnstarted),
		readinessTask("timer-equal", protocol.StatusUnstarted),
	)
	snapshot.Edges = []GraphEdge{
		gateEdge("human-a", "approved", RelationUntil, "external:human:approval", GateHuman, `{"gate_id":"review","state":"approved"}`),
		gateEdge("human-p", "pending", RelationUntil, "external:human:approval", GateHuman, `{"gate_id":"review","state":"pending"}`),
		gateEdge("human-r", "rejected", RelationUntil, "external:human:approval", GateHuman, `{"gate_id":"review","state":"rejected"}`),
		gateEdge("timer-b", "timer-before", RelationUntil, "external:clock:release", GateTimer, `{"not_before":101}`),
		gateEdge("timer-e", "timer-equal", RelationUntil, "external:clock:release", GateTimer, `{"not_before":100}`),
	}
	result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 999).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	for _, taskID := range []string{"approved", "timer-equal"} {
		if !isReady(result, taskID) {
			t.Fatalf("%s excluded: %#v", taskID, result)
		}
	}
	for _, taskID := range []string{"pending", "rejected", "timer-before"} {
		if !hasReason(result, taskID, ReasonGateUnsatisfied) {
			t.Fatalf("%s lacks gate reason: %#v", taskID, result)
		}
	}
}

func TestResponseRequiredHumanGateUsesIndexedProof(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		readinessTask("approved", protocol.StatusUnstarted), readinessTask("rejected", protocol.StatusUnstarted), readinessTask("missing", protocol.StatusUnstarted),
	)
	snapshot.Edges = []GraphEdge{
		gateEdge("approve", "approved", RelationUntil, "external:molecule:approve", GateHuman, `{"gate_id":"review","response_required":true,"run_id":"run-1","state":"pending"}`),
		gateEdge("reject", "rejected", RelationUntil, "external:molecule:reject", GateHuman, `{"gate_id":"review","response_required":true,"run_id":"run-1","state":"pending"}`),
		gateEdge("missing", "missing", RelationUntil, "external:molecule:missing", GateHuman, `{"gate_id":"review","response_required":true,"run_id":"run-1","state":"pending"}`),
	}
	engine := readinessEngine(snapshot, policy)
	engine.GateResolvers.Human = humanGateProviderFunc(func(_ context.Context, request HumanGateRequest) (HumanGateResult, error) {
		if request.RunID != "run-1" || request.GateID != "review" || request.SnapshotToken != snapshot.SnapshotToken {
			t.Fatalf("human request is not proof-bound: %#v", request)
		}
		switch request.SourceTaskID {
		case "approved":
			return HumanGateResult{State: ResolutionSatisfied, ProofRevision: "proof-approved"}, nil
		case "rejected":
			return HumanGateResult{State: ResolutionUnsatisfied, ProofRevision: "proof-rejected"}, nil
		default:
			return HumanGateResult{State: ResolutionUnresolved, Detail: "missing proof"}, nil
		}
	})
	result, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if !isReady(result, "approved") || !hasReason(result, "rejected", ReasonGateUnsatisfied) || !hasReason(result, "missing", ReasonGateUnresolved) {
		t.Fatalf("response-required gate result=%#v", result)
	}
	for _, excluded := range result.Excluded {
		if excluded.TaskID == "rejected" && (len(excluded.Reasons) != 1 || excluded.Reasons[0].ProofRevision != "proof-rejected") {
			t.Fatalf("rejected proof revision missing: %#v", excluded)
		}
	}

	invalid := snapshot
	invalid.Edges = []GraphEdge{gateEdge("invalid", "approved", RelationUntil, "external:molecule:invalid", GateHuman, `{"gate_id":"review","response_required":true,"run_id":"run-1","state":"approved"}`)}
	invalidResult, err := readinessEngine(invalid, policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()})
	if err != nil || !hasReason(invalidResult, "approved", ReasonGateUnresolved) {
		t.Fatalf("response-required gate accepted a non-pending embedded state: result=%#v err=%v", invalidResult, err)
	}
}

func TestAdapterGateResolversAreClosedProofBackedAndCalledOncePerGroup(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		readinessTask("ci", protocol.StatusUnstarted), readinessTask("forge-missing", protocol.StatusUnstarted),
		readinessTask("cross-incomplete", protocol.StatusUnstarted), readinessTask("forge-error", protocol.StatusUnstarted),
	)
	snapshot.Edges = []GraphEdge{
		gateEdge("ci-2", "ci", RelationValidates, "external:ci:test", GateCI, `{"branch":"main","gate_id":"build"}`),
		gateEdge("ci-1", "ci", RelationValidates, "external:ci:lint", GateCI, `{"branch":"main","gate_id":"build"}`),
		gateEdge("missing", "forge-missing", RelationValidates, "external:forge:pr", GateForge, `{"gate_id":"merge"}`),
		gateEdge("incomplete", "cross-incomplete", RelationValidates, "external:other:release", GateCrossProject, `{"gate_id":"release"}`),
		gateEdge("error", "forge-error", RelationValidates, "external:forge:checks", GateForge, `{"gate_id":"checks"}`),
	}
	engine := readinessEngine(snapshot, policy)
	ciCalls := 0
	engine.GateResolvers.CI = gateResolverFunc(func(_ context.Context, request GateRequest) (GateResult, error) {
		ciCalls++
		if len(request.Edges) != 2 || request.Edges[0].Dependency.EdgeID != "ci-1" || request.GateID != "build" {
			t.Fatalf("CI group is not canonical: %#v", request)
		}
		if string(request.Edges[0].Dependency.Metadata) != `{"branch":"main","gate_id":"build"}` {
			t.Fatalf("resolver metadata is not canonical: %s", request.Edges[0].Dependency.Metadata)
		}
		return GateResult{State: ResolutionSatisfied, ProofRevision: "ci-proof"}, nil
	})
	engine.GateResolvers.CrossProject = gateResolverFunc(func(context.Context, GateRequest) (GateResult, error) {
		return GateResult{State: ResolutionSatisfied}, nil
	})
	engine.GateResolvers.Forge = gateResolverFunc(func(_ context.Context, request GateRequest) (GateResult, error) {
		if request.GateID == "checks" {
			return GateResult{}, errors.New("forge offline")
		}
		return GateResult{State: ResolutionUnresolved, Detail: "not configured"}, nil
	})
	result, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if ciCalls != 1 || !isReady(result, "ci") {
		t.Fatalf("CI resolver calls=%d result=%#v", ciCalls, result)
	}
	if !hasReason(result, "forge-missing", ReasonGateUnresolved) {
		t.Fatalf("unresolved forge gate missing reason: %#v", result)
	}
	if !hasReason(result, "cross-incomplete", ReasonGateUnresolved) {
		t.Fatalf("incomplete proof was accepted: %#v", result)
	}
	if !hasReason(result, "forge-error", ReasonAdapterError) {
		t.Fatalf("adapter error missing: %#v", result)
	}
}

func TestMissingGateResolverNeverDefaultsToSuccess(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy, readinessTask("task", protocol.StatusUnstarted))
	snapshot.Edges = []GraphEdge{gateEdge("edge", "task", RelationValidates, "external:forge:pr", GateForge, `{"gate_id":"merge"}`)}
	result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()})
	if err != nil || !hasReason(result, "task", ReasonGateUnresolved) {
		t.Fatalf("missing resolver result=%#v err=%v", result, err)
	}
}

func TestGateAndExternalResolverCancellationPropagates(t *testing.T) {
	policy := mustPolicy(t)
	at := time.Unix(100, 0).UTC()
	snapshot := readinessSnapshot(policy, readinessTask("gate", protocol.StatusUnstarted))
	snapshot.Edges = []GraphEdge{gateEdge("edge", "gate", RelationValidates, "external:ci:build", GateCI, `{"gate_id":"build"}`)}
	engine := readinessEngine(snapshot, policy)
	engine.GateResolvers.CI = gateResolverFunc(func(context.Context, GateRequest) (GateResult, error) {
		return GateResult{}, context.Canceled
	})
	if _, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at}); !errors.Is(err, context.Canceled) {
		t.Fatalf("gate cancellation = %v", err)
	}

	snapshot.Edges = []GraphEdge{gateEdge("external", "gate", RelationBlocks, "external:ci:build", GateNone, `{}`)}
	engine = readinessEngine(snapshot, policy)
	engine.GateResolvers.ExternalTarget = externalResolverFunc(func(context.Context, ExternalTargetRequest) (ExternalTargetResult, error) {
		return ExternalTargetResult{}, context.DeadlineExceeded
	})
	if _, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("target cancellation = %v", err)
	}
}
