package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type staticSnapshotSource struct{ snapshot GraphSnapshot }

func (s staticSnapshotSource) Load(context.Context, string) (GraphSnapshot, error) {
	return s.snapshot, nil
}

type cyclePolicyProvider struct{ policy Policy }

func (s cyclePolicyProvider) ResolveDependencyPolicy(context.Context, string) (Policy, error) {
	return s.policy, nil
}

func testValidator(snapshot GraphSnapshot) *Validator {
	policy := CompatibilityPolicyV1(testRepository)
	snapshot.Repository = testRepository
	snapshot.Completeness = indexstore.CompletenessComplete
	snapshot.PolicyRevision = policy.Revision
	if snapshot.SnapshotToken == "" {
		snapshot.SnapshotToken = "snapshot-1"
	}
	return &Validator{Source: staticSnapshotSource{snapshot}, Policies: cyclePolicyProvider{policy}}
}

func graphEdge(id, source, target string, relation Relation) GraphEdge {
	return GraphEdge{SourceTaskID: source, Relation: relation, TargetKind: TargetLocalTask, Dependency: protocol.TaskDependency{EdgeID: id, Source: source, Target: target, Type: string(relation)}}
}

func task(id, frontier string) GraphTask {
	return GraphTask{TaskID: id, FrontierDigest: frontier, Completeness: indexstore.CompletenessComplete}
}

func TestValidateMutationGroupRejectsCyclesAmongProposedTasks(t *testing.T) {
	validator := testValidator(GraphSnapshot{})
	_, err := validator.ValidateMutationGroup(context.Background(), GroupMutationRequest{
		Repository: testRepository, CommandID: "group", ProposedTaskIDs: []string{"a", "b"},
		Deltas: map[string]EdgeDelta{
			"a": {Adds: []protocol.DependencyEdge{{ID: "a-b", Source: "a", Target: "b", Type: "blocks"}}},
			"b": {Adds: []protocol.DependencyEdge{{ID: "b-a", Source: "b", Target: "a", Type: "blocks"}}},
		},
	})
	var cycle *CycleError
	if !errors.As(err, &cycle) {
		t.Fatalf("expected group cycle error, got %v", err)
	}
}

func TestValidateMutationGroupProducesRevalidatableProof(t *testing.T) {
	validator := testValidator(GraphSnapshot{})
	validated, err := validator.ValidateMutationGroup(context.Background(), GroupMutationRequest{
		Repository: testRepository, CommandID: "group", ProposedTaskIDs: []string{"a", "b"},
		Deltas: map[string]EdgeDelta{"b": {Adds: []protocol.DependencyEdge{{ID: "b-a", Source: "b", Target: "a", Type: "blocks"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if validated.ProofDigest == "" || len(validated.ProposedTaskIDs) != 2 || len(validated.Deltas) != 1 {
		t.Fatalf("validated group=%#v", validated)
	}
	if err := validator.RevalidateGroup(context.Background(), validated); err != nil {
		t.Fatal(err)
	}
}

func TestValidateMutationRejectsDeterministicCycles(t *testing.T) {
	tests := []struct {
		name  string
		edges []GraphEdge
		add   protocol.DependencyEdge
		path  []string
	}{
		{"self", nil, protocol.DependencyEdge{ID: "add", Target: "a", Type: "blocks"}, []string{"a", "a"}},
		{"two-node", []GraphEdge{graphEdge("e1", "b", "a", RelationBlocks)}, protocol.DependencyEdge{ID: "add", Target: "b", Type: "blocks"}, []string{"a", "b", "a"}},
		{"long-lex-shortest", []GraphEdge{
			graphEdge("e1", "b", "c", RelationBlocks), graphEdge("e2", "c", "a", RelationBlocks),
			graphEdge("e3", "b", "d", RelationBlocks), graphEdge("e4", "d", "a", RelationBlocks),
		}, protocol.DependencyEdge{ID: "add", Target: "b", Type: "blocks"}, []string{"a", "b", "c", "a"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v := testValidator(GraphSnapshot{Tasks: []GraphTask{task("a", "fa"), task("b", "fb"), task("c", "fc"), task("d", "fd")}, Edges: test.edges})
			_, err := v.ValidateMutation(context.Background(), MutationRequest{Repository: testRepository, SourceTaskID: "a", CommandID: "command", ExpectedFrontierDigest: "fa", Delta: EdgeDelta{Adds: []protocol.DependencyEdge{test.add}}})
			var cycle *CycleError
			if !errors.As(err, &cycle) {
				t.Fatalf("expected CycleError, got %v", err)
			}
			if cycle.EdgeID != "add" || !reflect.DeepEqual(cycle.Path, test.path) {
				t.Fatalf("cycle=%#v, want path %v", cycle, test.path)
			}
		})
	}
}

func TestValidateMutationAppliesRemovalsBeforeAddsAndIgnoresAdvisoryExternal(t *testing.T) {
	v := testValidator(GraphSnapshot{
		Tasks: []GraphTask{task("a", "fa"), task("b", "fb")},
		Edges: []GraphEdge{graphEdge("old", "b", "a", RelationBlocks), graphEdge("advisory", "b", "a", RelationDiscoveredFrom)},
	})
	validated, err := v.ValidateMutation(context.Background(), MutationRequest{
		Repository: testRepository, SourceTaskID: "a", CommandID: "command", ExpectedFrontierDigest: "fa",
		Delta: EdgeDelta{Removes: []string{"old"}, Adds: []protocol.DependencyEdge{
			{ID: "local", Target: "b", Type: "blocks"},
			{ID: "external", Target: "external:other:cap", Type: "blocks"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(validated.Delta.Adds) != 2 || validated.Delta.Adds[0].ID != "external" || validated.Delta.Adds[1].ID != "local" {
		t.Fatalf("delta not canonical: %#v", validated.Delta)
	}
}

func TestValidateMutationRejectsCycleFormedByBatch(t *testing.T) {
	v := testValidator(GraphSnapshot{Tasks: []GraphTask{task("a", "fa"), task("b", "fb")}})
	_, err := v.ValidateMutation(context.Background(), MutationRequest{
		Repository: testRepository, SourceTaskID: "a", CommandID: "command", ExpectedFrontierDigest: "fa",
		Delta: EdgeDelta{Adds: []protocol.DependencyEdge{
			{ID: "1", Source: "a", Target: "b", Type: "blocks"},
			{ID: "2", Source: "a", Target: "a", Type: "blocks"},
		}},
	})
	var cycle *CycleError
	if !errors.As(err, &cycle) || cycle.EdgeID != "2" {
		t.Fatalf("expected second addition cycle, got %v", err)
	}
}

func TestNormalizeDeltaCanonicalizesMetadataAndRejectsIdentityConflicts(t *testing.T) {
	delta, err := NormalizeDelta(MutationRequest{SourceTaskID: "a", CommandID: "command", Delta: EdgeDelta{Adds: []protocol.DependencyEdge{{Target: "b", Type: "blocks", Metadata: json.RawMessage(`{"z":1,"a":2}`)}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(delta.Adds) != 1 || string(delta.Adds[0].Metadata) != `{"a":2,"z":1}` || delta.Adds[0].ID == "" {
		t.Fatalf("unexpected canonical delta: %#v", delta)
	}
	_, err = NormalizeDelta(MutationRequest{SourceTaskID: "a", CommandID: "command", Delta: EdgeDelta{Adds: []protocol.DependencyEdge{{ID: "same", Target: "b", Type: "blocks"}}, Removes: []string{"same"}}})
	if err == nil {
		t.Fatal("expected add/remove identity conflict")
	}
}

func TestValidateMutationFailsClosedOnIncompleteAndStaleFrontier(t *testing.T) {
	policy := CompatibilityPolicyV1(testRepository)
	incomplete := GraphSnapshot{Repository: testRepository, SnapshotToken: "s", Completeness: indexstore.CompletenessStale, PolicyRevision: policy.Revision}
	v := &Validator{Source: staticSnapshotSource{incomplete}, Policies: cyclePolicyProvider{policy}}
	_, err := v.ValidateMutation(context.Background(), MutationRequest{Repository: testRepository, SourceTaskID: "a", CommandID: "c", Delta: EdgeDelta{Adds: []protocol.DependencyEdge{{ID: "e", Target: "b", Type: "blocks"}}}})
	if !errors.Is(err, ErrGraphIncomplete) {
		t.Fatalf("expected incomplete error, got %v", err)
	}

	v = testValidator(GraphSnapshot{Tasks: []GraphTask{task("a", "actual")}})
	_, err = v.ValidateMutation(context.Background(), MutationRequest{Repository: testRepository, SourceTaskID: "a", CommandID: "c", ExpectedFrontierDigest: "expected", Delta: EdgeDelta{Adds: []protocol.DependencyEdge{{ID: "e", Target: "b", Type: "blocks"}}}})
	if !errors.Is(err, ErrFrontierMismatch) {
		t.Fatalf("expected frontier error, got %v", err)
	}
}
