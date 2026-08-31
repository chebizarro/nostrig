package dependency

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCheckHygieneFindsAllCyclesInStableOrder(t *testing.T) {
	v := testValidator(GraphSnapshot{
		Tasks: []GraphTask{task("d", "fd"), task("c", "fc"), task("b", "fb"), task("a", "fa")},
		Edges: []GraphEdge{
			graphEdge("4", "d", "c", RelationBlocks), graphEdge("3", "c", "d", RelationBlocks),
			graphEdge("2", "b", "a", RelationBlocks), graphEdge("1", "a", "b", RelationBlocks),
		},
	})
	report, err := v.CheckHygiene(context.Background(), HygieneRequest{Repository: testRepository})
	if err != nil {
		t.Fatal(err)
	}
	var cycles [][]string
	for _, finding := range report.Findings {
		if finding.Code == "dependency_cycle" {
			cycles = append(cycles, finding.Tasks)
		}
	}
	if !reflect.DeepEqual(cycles, [][]string{{"a", "b"}, {"c", "d"}}) {
		t.Fatalf("cycles=%v", cycles)
	}
	if report.Clean {
		t.Fatal("cyclic graph reported clean")
	}
}

func TestCheckHygieneReportsShapeGateTargetAndIncomplete(t *testing.T) {
	policy := CompatibilityPolicyV1(testRepository)
	snapshot := GraphSnapshot{
		Repository: testRepository, SnapshotToken: "snapshot", Completeness: indexstore.CompletenessStale,
		PolicyRevision: policy.Revision, Tasks: []GraphTask{task("a", "fa")},
		Edges: []GraphEdge{
			{SourceTaskID: "a", Relation: RelationBlocks, TargetKind: TargetLocalTask, Dependency: protocol.TaskDependency{EdgeID: "missing", Source: "a", Target: "missing", Type: "blocks"}},
			{SourceTaskID: "a", Relation: RelationBlocks, TargetKind: TargetLocalTask, Dependency: protocol.TaskDependency{EdgeID: "gate", Source: "a", Target: "a", Type: "blocks", GateMode: "human"}},
			{SourceTaskID: "a", Relation: Relation("unknown"), TargetKind: TargetLocalTask, Dependency: protocol.TaskDependency{EdgeID: "relation", Source: "a", Target: "a", Type: "unknown"}},
		},
	}
	v := &Validator{Source: staticSnapshotSource{snapshot}, Policies: cyclePolicyProvider{policy}}
	report, err := v.CheckHygiene(context.Background(), HygieneRequest{Repository: testRepository})
	if err != nil {
		t.Fatal(err)
	}
	codes := []string{}
	for _, finding := range report.Findings {
		codes = append(codes, finding.Code)
	}
	want := []string{"invalid_gate", "missing_local_target", "snapshot_incomplete", "unknown_relation"}
	if !reflect.DeepEqual(codes, want) {
		t.Fatalf("codes=%v want=%v", codes, want)
	}
	if report.Clean {
		t.Fatal("incomplete graph reported clean")
	}
}

func TestCheckHygieneSnapshotMatchesCheckHygieneWithoutReloading(t *testing.T) {
	policy := refreshPolicy(t, CompatibilityPolicyV1(testRepository))
	snapshot := readinessSnapshot(policy,
		readinessTask("task-a", protocol.StatusUnstarted),
		readinessTask("task-b", protocol.StatusUnstarted))
	// A cycle and a missing target so the report is non-trivial.
	snapshot.Edges = []GraphEdge{
		{SourceTaskID: "task-a", Relation: RelationBlockedBy,
			Dependency: protocol.TaskDependency{EdgeID: "edge-1", Source: "task-a", Target: "task-b", Type: string(RelationBlockedBy)}},
		{SourceTaskID: "task-b", Relation: RelationBlockedBy,
			Dependency: protocol.TaskDependency{EdgeID: "edge-2", Source: "task-b", Target: "task-a", Type: string(RelationBlockedBy)}},
		{SourceTaskID: "task-a", Relation: RelationBlockedBy,
			Dependency: protocol.TaskDependency{EdgeID: "edge-3", Source: "task-a", Target: "task-missing", Type: string(RelationBlockedBy)}},
	}
	source := &countingSnapshotSource{snapshot: snapshot}
	validator := &Validator{Source: source, Policies: staticPolicyProvider{policy: policy}}

	loaded, err := validator.CheckHygiene(context.Background(), HygieneRequest{Repository: testRepository})
	if err != nil {
		t.Fatal(err)
	}
	if source.loads != 1 {
		t.Fatalf("CheckHygiene loaded the graph %d times, want 1", source.loads)
	}
	direct, err := validator.CheckHygieneSnapshot(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if source.loads != 1 {
		t.Fatalf("CheckHygieneSnapshot reloaded the graph: loads=%d", source.loads)
	}
	if len(loaded.Findings) == 0 {
		t.Fatal("fixture produced no findings")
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
		t.Fatalf("CheckHygieneSnapshot differs from CheckHygiene:\n%s\n%s", left, right)
	}
}

func TestCheckHygieneSnapshotRequiresAPolicyAndRepository(t *testing.T) {
	policy := refreshPolicy(t, CompatibilityPolicyV1(testRepository))
	snapshot := readinessSnapshot(policy, readinessTask("task-a", protocol.StatusUnstarted))
	if _, err := (&Validator{}).CheckHygieneSnapshot(context.Background(), snapshot); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("missing policy error = %v", err)
	}
	validator := &Validator{Policies: staticPolicyProvider{policy: policy}}
	empty := snapshot
	empty.Repository = ""
	if _, err := validator.CheckHygieneSnapshot(context.Background(), empty); err == nil {
		t.Fatal("an empty repository was accepted")
	}
	other := snapshot
	other.Repository = "30617:" + strings.Repeat("b", 64) + ":other"
	if _, err := validator.CheckHygieneSnapshot(context.Background(), other); err == nil {
		t.Fatal("a policy for a different repository was accepted")
	}
}
