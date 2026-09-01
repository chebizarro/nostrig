package dependency

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func inspectPolicy() Policy {
	return Policy{
		Repository: "repo",
		Relations: []RelationRule{
			{Relation: RelationBlockedBy, Acyclic: true, AffectsReadiness: true,
				MissingTargetBehavior: MissingTargetBlocking, AllowedGateModes: []GateMode{GateNone}},
			{Relation: RelationRelated, Acyclic: false,
				MissingTargetBehavior: MissingTargetAdvisory, AllowedGateModes: []GateMode{GateNone}},
		},
	}
}

func inspectTask(id string) GraphTask {
	return GraphTask{
		TaskID: id,
		State: protocol.TaskStateV3{
			ID: id, Title: "task " + id, Status: "open", StatusCategory: protocol.StatusBacklog,
		},
		Completeness: indexstore.CompletenessComplete,
	}
}

func inspectEdge(id, source, target string, relation Relation) GraphEdge {
	return GraphEdge{
		SourceTaskID: source, Relation: relation, TargetKind: TargetLocalTask,
		Dependency: protocol.TaskDependency{
			EdgeID: id, Source: source, Target: target, Type: string(relation),
		},
	}
}

// chainSnapshot builds a -> b -> c using blocked_by, plus an unrelated related_to edge.
func chainSnapshot(tasks []GraphTask, edges []GraphEdge) GraphSnapshot {
	return GraphSnapshot{
		Repository: "repo", GenerationID: "gen-1", SnapshotToken: "token-1",
		Completeness: indexstore.CompletenessComplete, PolicyRevision: "policy-1",
		Tasks: tasks, Edges: edges, Gaps: []GraphGap{},
	}
}

func TestInspectTreeIsDeterministicRegardlessOfInsertionOrder(t *testing.T) {
	tasks := []GraphTask{inspectTask("a"), inspectTask("b"), inspectTask("c")}
	edges := []GraphEdge{
		inspectEdge("e1", "a", "b", RelationBlockedBy),
		inspectEdge("e2", "b", "c", RelationBlockedBy),
	}
	forward, err := InspectTree(chainSnapshot(tasks, edges), inspectPolicy(), TreeRequest{RootTaskID: "a"})
	if err != nil {
		t.Fatalf("InspectTree: %v", err)
	}

	reversedTasks := []GraphTask{tasks[2], tasks[1], tasks[0]}
	reversedEdges := []GraphEdge{edges[1], edges[0]}
	reversed, err := InspectTree(chainSnapshot(reversedTasks, reversedEdges), inspectPolicy(), TreeRequest{RootTaskID: "a"})
	if err != nil {
		t.Fatalf("InspectTree reversed: %v", err)
	}

	if len(forward.Nodes) != len(reversed.Nodes) || len(forward.Edges) != len(reversed.Edges) {
		t.Fatalf("shape differs: %d/%d nodes, %d/%d edges",
			len(forward.Nodes), len(reversed.Nodes), len(forward.Edges), len(reversed.Edges))
	}
	for index := range forward.Nodes {
		if forward.Nodes[index].TaskID != reversed.Nodes[index].TaskID ||
			forward.Nodes[index].Depth != reversed.Nodes[index].Depth {
			t.Fatalf("node %d differs: %+v vs %+v", index, forward.Nodes[index], reversed.Nodes[index])
		}
	}
	for index := range forward.Edges {
		if forward.Edges[index] != reversed.Edges[index] {
			t.Fatalf("edge %d differs: %+v vs %+v", index, forward.Edges[index], reversed.Edges[index])
		}
	}
}

func TestInspectTreeFollowsRequestedDirection(t *testing.T) {
	snapshot := chainSnapshot(
		[]GraphTask{inspectTask("a"), inspectTask("b")},
		[]GraphEdge{inspectEdge("e1", "a", "b", RelationBlockedBy)},
	)
	dependencies, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "a", Direction: TreeDependencies})
	if err != nil {
		t.Fatalf("dependencies: %v", err)
	}
	if len(dependencies.Nodes) != 2 {
		t.Errorf("expected a to reach b, got %d nodes", len(dependencies.Nodes))
	}
	isolated, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "a", Direction: TreeDependents})
	if err != nil {
		t.Fatalf("dependents: %v", err)
	}
	if len(isolated.Nodes) != 1 {
		t.Errorf("nothing depends on a, expected 1 node, got %d", len(isolated.Nodes))
	}
	reverse, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "b", Direction: TreeDependents})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if len(reverse.Nodes) != 2 {
		t.Errorf("expected b to reach a via dependents, got %d nodes", len(reverse.Nodes))
	}
}

// A bound must produce a marked boundary and a truncation reason rather than a
// silently short tree.
func TestInspectTreeMarksBoundedTraversal(t *testing.T) {
	snapshot := chainSnapshot(
		[]GraphTask{inspectTask("a"), inspectTask("b"), inspectTask("c")},
		[]GraphEdge{
			inspectEdge("e1", "a", "b", RelationBlockedBy),
			inspectEdge("e2", "b", "c", RelationBlockedBy),
		},
	)
	report, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "a", MaxDepth: 1})
	if err != nil {
		t.Fatalf("InspectTree: %v", err)
	}
	if !report.Truncated || report.TruncationReason != "max_depth" {
		t.Fatalf("expected a max_depth truncation, got %+v", report)
	}
	var boundary bool
	for _, node := range report.Nodes {
		if node.TaskID == "b" && node.Boundary {
			boundary = true
		}
	}
	if !boundary {
		t.Error("the unexpanded frontier node must be marked as a boundary")
	}
}

// A referenced but absent target is reported as missing, not silently dropped.
func TestInspectTreeMarksMissingTargets(t *testing.T) {
	snapshot := chainSnapshot(
		[]GraphTask{inspectTask("a")},
		[]GraphEdge{inspectEdge("e1", "a", "ghost", RelationBlockedBy)},
	)
	report, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "a"})
	if err != nil {
		t.Fatalf("InspectTree: %v", err)
	}
	var found bool
	for _, node := range report.Nodes {
		if node.TaskID == "ghost" && node.Missing {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a missing node for the absent target, got %+v", report.Nodes)
	}
}

func TestInspectTreeRejectsUnknownRoot(t *testing.T) {
	snapshot := chainSnapshot([]GraphTask{inspectTask("a")}, nil)
	_, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "missing"})
	if !errors.Is(err, ErrTaskNotInSnapshot) {
		t.Fatalf("error = %v, want ErrTaskNotInSnapshot", err)
	}
}

func TestInspectTreeMarksIncompleteSnapshot(t *testing.T) {
	snapshot := chainSnapshot([]GraphTask{inspectTask("a")}, nil)
	snapshot.Completeness = indexstore.CompletenessStale
	snapshot.CompletenessReason = indexstore.ReasonCode("coverage_gap")
	report, err := InspectTree(snapshot, inspectPolicy(), TreeRequest{RootTaskID: "a"})
	if err != nil {
		t.Fatalf("InspectTree: %v", err)
	}
	if !report.Truncated || report.TruncationReason != "coverage_gap" {
		t.Fatalf("an incomplete snapshot must qualify the tree, got %+v", report)
	}
}

// Cycle detection must agree with the validator: only policy-acyclic relations
// form cycles, so an informational back-edge is not reported.
func TestFindCyclesUsesPolicyAcyclicRelationsOnly(t *testing.T) {
	blocking := chainSnapshot(
		[]GraphTask{inspectTask("a"), inspectTask("b")},
		[]GraphEdge{
			inspectEdge("e1", "a", "b", RelationBlockedBy),
			inspectEdge("e2", "b", "a", RelationBlockedBy),
		},
	)
	report := FindCycles(blocking, inspectPolicy())
	if len(report.Cycles) != 1 {
		t.Fatalf("expected exactly one cycle, got %+v", report.Cycles)
	}
	if len(report.Cycles[0].Tasks) != 2 {
		t.Errorf("cycle should contain both tasks, got %v", report.Cycles[0].Tasks)
	}

	informational := chainSnapshot(
		[]GraphTask{inspectTask("a"), inspectTask("b")},
		[]GraphEdge{
			inspectEdge("e1", "a", "b", RelationRelated),
			inspectEdge("e2", "b", "a", RelationRelated),
		},
	)
	if cycles := FindCycles(informational, inspectPolicy()).Cycles; len(cycles) != 0 {
		t.Errorf("informational relations must not form cycles, got %+v", cycles)
	}
}

func TestFindCyclesCarriesSnapshotEvidence(t *testing.T) {
	snapshot := chainSnapshot([]GraphTask{inspectTask("a")}, nil)
	report := FindCycles(snapshot, inspectPolicy())
	if report.SnapshotToken != snapshot.SnapshotToken || report.GenerationID != snapshot.GenerationID {
		t.Fatalf("cycle report must be bound to its snapshot, got %+v", report)
	}
	if report.Cycles == nil {
		t.Error("empty cycle collections must stay non-nil")
	}
}
