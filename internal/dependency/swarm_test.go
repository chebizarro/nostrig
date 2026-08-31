package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func swarmTask(id, parent, issueType string, category protocol.StatusCategory) GraphTask {
	task := readinessTask(id, category)
	task.State.ParentID = parent
	task.State.Epic = parent
	task.State.IssueType = issueType
	task.State.Aliases = []string{"bd-" + id}
	return task
}

func swarmBlockEdge(id, source, target string) GraphEdge {
	normalized, err := NormalizeTarget(target)
	if err != nil {
		panic(err)
	}
	return GraphEdge{SourceTaskID: source, Relation: RelationBlocks, TargetKind: normalized.Kind,
		Dependency: protocol.TaskDependency{EdgeID: id, Source: source, Target: normalized.Canonical, Type: string(RelationBlocks)}}
}

func swarmAnalyzer(snapshot GraphSnapshot, policy Policy) *SwarmAnalyzer {
	return &SwarmAnalyzer{Source: staticSnapshotSource{snapshot: snapshot}, Policies: staticPolicyProvider{policy: policy}}
}

func analyzeSwarm(t testing.TB, snapshot GraphSnapshot, policy Policy, root string) SwarmReport {
	t.Helper()
	result, err := swarmAnalyzer(snapshot, policy).Analyze(context.Background(), SwarmRequest{
		Repository: testRepository, RootIdentifier: root, At: time.Unix(100, 0).UTC(), MaxDepth: MaxSwarmDepth,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSwarmAnalyzerHierarchyBlocksReadinessAndWaves(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		swarmTask("root", "", "epic", protocol.StatusUnstarted),
		swarmTask("a", "root", "task", protocol.StatusUnstarted),
		swarmTask("b", "root", "task", protocol.StatusCompleted),
		swarmTask("c", "root", "task", protocol.StatusUnstarted),
	)
	snapshot.Edges = []GraphEdge{swarmBlockEdge("block-a-c", "c", "a")}
	report := analyzeSwarm(t, snapshot, policy, "bd-root")
	if !report.Valid || !report.Connected || report.RootTaskID != "root" || report.HierarchyDigest == "" {
		t.Fatalf("proof/validity=%#v", report)
	}
	if got := swarmNodeIDs(report.Nodes); !reflect.DeepEqual(got, []string{"a", "b", "c", "root"}) {
		t.Fatalf("nodes=%v", got)
	}
	if len(report.Edges) != 4 || report.Edges[0].Kind != "blocks" || report.Edges[0].SourceTaskID != "c" || report.Edges[0].TargetTaskID != "a" {
		t.Fatalf("edges=%#v", report.Edges)
	}
	wantWaves := [][]string{{"a", "b"}, {"c"}, {"root"}}
	if len(report.Waves) != len(wantWaves) {
		t.Fatalf("waves=%#v", report.Waves)
	}
	for i, want := range wantWaves {
		if !reflect.DeepEqual(report.Waves[i].TaskIDs, want) {
			t.Fatalf("wave %d=%v want %v", i, report.Waves[i].TaskIDs, want)
		}
	}
	if !swarmReadinessHas(report.Readiness, "c", ReasonDependencyUnsatisfied) || !swarmReady(report.Readiness, "a") {
		t.Fatalf("readiness=%#v", report.Readiness)
	}
}

func TestSwarmRootResolutionPrefersCanonicalThenFinalThenUniqueGeneric(t *testing.T) {
	canonical := swarmTask("shared", "", "epic", protocol.StatusUnstarted)
	final := swarmTask("final", "", "epic", protocol.StatusUnstarted)
	final.State.Aliases = []string{"alias"}
	final.State.Metadata = map[string]string{protocol.DisplayAliasMetadataKey: "alias"}
	generic := swarmTask("generic", "", "epic", protocol.StatusUnstarted)
	generic.State.Aliases = []string{"alias"}
	tasks, _ := canonicalTasks([]GraphTask{generic, final, canonical})
	if got, err := resolveSwarmRoot(tasks, "shared"); err != nil || got != "shared" {
		t.Fatalf("canonical got=%q err=%v", got, err)
	}
	if got, err := resolveSwarmRoot(tasks, "alias"); err != nil || got != "final" {
		t.Fatalf("final got=%q err=%v", got, err)
	}
	generic.State.Aliases = []string{"generic-alias"}
	tasks, _ = canonicalTasks([]GraphTask{generic})
	if got, err := resolveSwarmRoot(tasks, "generic-alias"); err != nil || got != "generic" {
		t.Fatalf("generic got=%q err=%v", got, err)
	}
}

func TestSwarmAnalyzerCyclesAreDeterministicAndSuppressWaves(t *testing.T) {
	policy := mustPolicy(t)
	cases := []struct {
		name  string
		tasks []GraphTask
		edges []GraphEdge
		path  []string
	}{
		{name: "blocks", tasks: []GraphTask{
			swarmTask("root", "", "epic", protocol.StatusUnstarted), swarmTask("a", "root", "task", protocol.StatusUnstarted), swarmTask("b", "root", "task", protocol.StatusUnstarted),
		}, edges: []GraphEdge{swarmBlockEdge("a-b", "b", "a"), swarmBlockEdge("b-a", "a", "b")}, path: []string{"a", "b", "a"}},
		{name: "combined", tasks: []GraphTask{
			swarmTask("root", "", "epic", protocol.StatusUnstarted), swarmTask("a", "root", "task", protocol.StatusUnstarted),
		}, edges: []GraphEdge{swarmBlockEdge("root-a", "a", "root")}, path: []string{"a", "root", "a"}},
		{name: "hierarchy", tasks: []GraphTask{
			swarmTask("root", "child", "epic", protocol.StatusUnstarted), swarmTask("child", "root", "epic", protocol.StatusUnstarted),
		}, path: []string{"child", "root", "child"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := readinessSnapshot(policy, tc.tasks...)
			snapshot.Edges = tc.edges
			report := analyzeSwarm(t, snapshot, policy, "root")
			if report.Valid || len(report.Cycles) != 1 || len(report.Waves) != 0 || !reflect.DeepEqual(report.Cycles[0].Path, tc.path) {
				t.Fatalf("report=%#v", report)
			}
		})
	}
}

func TestSwarmAnalyzerBoundaryDependenciesCanceledAndExplicitTime(t *testing.T) {
	policy := mustPolicy(t)
	policy.CanceledTargetSatisfies = true
	policy = refreshPolicy(t, policy)
	deferUntil := int64(101)
	root := swarmTask("root", "", "epic", protocol.StatusUnstarted)
	job := swarmTask("job", "root", "task", protocol.StatusUnstarted)
	job.State.DeferUntil = &deferUntil
	outside := swarmTask("outside", "", "task", protocol.StatusCompleted)
	canceled := swarmTask("canceled", "root", "task", protocol.StatusCanceled)
	snapshot := readinessSnapshot(policy, root, job, outside, canceled)
	snapshot.Edges = []GraphEdge{
		swarmBlockEdge("outside", "job", "outside"),
		swarmBlockEdge("external", "job", "external:forge:build"),
	}
	analyzer := swarmAnalyzer(snapshot, policy)
	analyzer.GateResolvers.ExternalTarget = externalResolverFunc(func(context.Context, ExternalTargetRequest) (ExternalTargetResult, error) {
		return ExternalTargetResult{State: ResolutionSatisfied, ProofRevision: "external-proof"}, nil
	})
	before, err := analyzer.Analyze(context.Background(), SwarmRequest{Repository: testRepository, RootIdentifier: "root", At: time.Unix(100, 0).UTC(), MaxDepth: 16})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.BoundaryDependencies) != 2 || !before.BoundaryDependencies[1].TargetPresent ||
		!swarmReadinessHas(before.Readiness, "job", ReasonDeferred) {
		t.Fatalf("before=%#v", before)
	}
	after, err := analyzer.Analyze(context.Background(), SwarmRequest{Repository: testRepository, RootIdentifier: "root", At: time.Unix(101, 0).UTC(), MaxDepth: 16})
	if err != nil {
		t.Fatal(err)
	}
	if !swarmReady(after.Readiness, "job") {
		t.Fatalf("after readiness=%#v", after.Readiness)
	}
	if len(after.Waves) < 1 || !reflect.DeepEqual(after.Waves[0].TaskIDs, []string{"canceled", "job"}) {
		t.Fatalf("completed/canceled prerequisite waves=%#v", after.Waves)
	}
}

func TestSwarmAnalyzerPreservesGateAndMissingResolverExclusions(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		swarmTask("root", "", "epic", protocol.StatusUnstarted),
		swarmTask("external", "root", "task", protocol.StatusUnstarted),
		swarmTask("gate", "root", "task", protocol.StatusUnstarted),
		swarmTask("timer", "root", "task", protocol.StatusUnstarted),
	)
	snapshot.Edges = []GraphEdge{
		swarmBlockEdge("external", "external", "external:forge:build"),
		gateEdge("ci", "gate", RelationUntil, "external:ci:build", GateCI, `{"gate_id":"build"}`),
		gateEdge("timer", "timer", RelationUntil, "external:clock:release", GateTimer, `{"not_before":101}`),
	}
	report := analyzeSwarm(t, snapshot, policy, "root")
	if !swarmReadinessHas(report.Readiness, "external", ReasonExternalUnresolved) ||
		!swarmReadinessHas(report.Readiness, "gate", ReasonGateUnresolved) ||
		!swarmReadinessHas(report.Readiness, "timer", ReasonGateUnsatisfied) {
		t.Fatalf("resolver/timer exclusions=%#v", report.Readiness)
	}
	after, err := swarmAnalyzer(snapshot, policy).Analyze(context.Background(), SwarmRequest{
		Repository: testRepository, RootIdentifier: "root", At: time.Unix(101, 0).UTC(), MaxDepth: 16,
	})
	if err != nil || !swarmReady(after.Readiness, "timer") {
		t.Fatalf("timer boundary readiness=%#v err=%v", after.Readiness, err)
	}
}

func TestSwarmAnalyzerPermutationAndConcurrentConvergence(t *testing.T) {
	policy := mustPolicy(t)
	base := readinessSnapshot(policy,
		swarmTask("root", "", "epic", protocol.StatusUnstarted), swarmTask("a", "root", "task", protocol.StatusUnstarted),
		swarmTask("nested", "root", "epic", protocol.StatusUnstarted), swarmTask("z", "nested", "task", protocol.StatusCompleted),
	)
	base.Edges = []GraphEdge{swarmBlockEdge("edge", "nested", "a"), swarmBlockEdge("boundary", "a", "external:ci:build")}
	resolver := externalResolverFunc(func(context.Context, ExternalTargetRequest) (ExternalTargetResult, error) {
		return ExternalTargetResult{State: ResolutionUnresolved, ProofRevision: "external-proof", Detail: "pending"}, nil
	})
	var expected []byte
	for seed := int64(0); seed < 20; seed++ {
		candidate := base
		candidate.Tasks = append([]GraphTask(nil), base.Tasks...)
		candidate.Edges = append([]GraphEdge(nil), base.Edges...)
		random := rand.New(rand.NewSource(seed))
		random.Shuffle(len(candidate.Tasks), func(i, j int) { candidate.Tasks[i], candidate.Tasks[j] = candidate.Tasks[j], candidate.Tasks[i] })
		random.Shuffle(len(candidate.Edges), func(i, j int) { candidate.Edges[i], candidate.Edges[j] = candidate.Edges[j], candidate.Edges[i] })
		analyzer := swarmAnalyzer(candidate, policy)
		analyzer.GateResolvers.ExternalTarget = resolver
		report, err := analyzer.Analyze(context.Background(), SwarmRequest{Repository: testRepository, RootIdentifier: "root", At: time.Unix(100, 0).UTC(), MaxDepth: 16})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if seed == 0 {
			expected = encoded
		} else if string(encoded) != string(expected) {
			t.Fatalf("seed %d did not converge\n%s\n%s", seed, encoded, expected)
		}
	}

	analyzer := swarmAnalyzer(base, policy)
	analyzer.GateResolvers.ExternalTarget = resolver
	var wait sync.WaitGroup
	errorsCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			report, err := analyzer.Analyze(context.Background(), SwarmRequest{Repository: testRepository, RootIdentifier: "root", At: time.Unix(100, 0).UTC(), MaxDepth: 16})
			if err != nil {
				errorsCh <- err
				return
			}
			encoded, _ := json.Marshal(report)
			if string(encoded) != string(expected) {
				errorsCh <- errors.New("concurrent result differs")
			}
		}()
	}
	wait.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Fatal(err)
	}
}

func TestSwarmAnalyzerIncompleteLimitsAndCancellation(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy, swarmTask("root", "", "epic", protocol.StatusUnstarted))
	snapshot.Completeness = indexstore.CompletenessPendingParents
	snapshot.CompletenessReason = indexstore.ReasonMissingParent
	report := analyzeSwarm(t, snapshot, policy, "root")
	if report.Valid || len(report.Findings) != 1 || report.Findings[0].Code != "dependency_incomplete" {
		t.Fatalf("incomplete report=%#v", report)
	}

	many := make([]GraphTask, 0, MaxSwarmNodes+1)
	many = append(many, swarmTask("root", "", "epic", protocol.StatusUnstarted))
	for i := 0; i < MaxSwarmNodes; i++ {
		many = append(many, swarmTask("child-"+fmtInt(i), "root", "task", protocol.StatusUnstarted))
	}
	_, err := swarmAnalyzer(readinessSnapshot(policy, many...), policy).Analyze(context.Background(), SwarmRequest{
		Repository: testRepository, RootIdentifier: "root", At: time.Unix(100, 0).UTC(), MaxDepth: 16,
	})
	if !errors.Is(err, ErrSwarmNodeLimit) {
		t.Fatalf("node limit err=%v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = swarmAnalyzer(snapshot, policy).Analyze(ctx, SwarmRequest{Repository: testRepository, RootIdentifier: "root", At: time.Unix(100, 0).UTC(), MaxDepth: 16})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation err=%v", err)
	}
}

func fmtInt(value int) string {
	const digits = "0123456789"
	if value == 0 {
		return "0"
	}
	out := make([]byte, 0, 8)
	for value > 0 {
		out = append(out, digits[value%10])
		value /= 10
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return string(out)
}

func swarmNodeIDs(nodes []SwarmNode) []string {
	ids := make([]string, len(nodes))
	for i := range nodes {
		ids[i] = nodes[i].TaskID
	}
	return ids
}

func swarmReady(values []SwarmNodeReadiness, id string) bool {
	for _, value := range values {
		if value.TaskID == id {
			return value.Ready
		}
	}
	return false
}

func swarmReadinessHas(values []SwarmNodeReadiness, id string, code ExclusionCode) bool {
	for _, value := range values {
		if value.TaskID != id {
			continue
		}
		for _, reason := range value.Exclusions {
			if reason.Code == code {
				return true
			}
		}
	}
	return false
}
