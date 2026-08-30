package dependency

import (
	"context"
	"reflect"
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
