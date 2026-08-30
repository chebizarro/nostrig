package taskfabric

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestCompileTaskMutationIsDeterministicAcrossPermutedCollections(t *testing.T) {
	left := compilerTestIssue()
	left.Labels = []string{"zeta", "alpha"}
	left.Metadata = &beadspb.Metadata{Custom: map[string]string{"z": "last", "a": "first"}}
	left.Dependencies = []*beadspb.Dependency{{IssueId: left.Id, DependsOnId: "task-z", Type: "blocks"}, {IssueId: left.Id, DependsOnId: "task-a", Type: "blocks"}}
	left.Checkpoints = []*beadspb.Checkpoint{{Id: "z", Summary: "last"}, {Id: "a", Summary: "first"}}
	right := compilerTestIssue()
	right.Labels = []string{"alpha", "zeta"}
	right.Metadata = &beadspb.Metadata{Custom: map[string]string{"a": "first", "z": "last"}}
	right.Dependencies = []*beadspb.Dependency{{IssueId: right.Id, DependsOnId: "task-a", Type: "blocks"}, {IssueId: right.Id, DependsOnId: "task-z", Type: "blocks"}}
	right.Checkpoints = []*beadspb.Checkpoint{{Id: "a", Summary: "first"}, {Id: "z", Summary: "last"}}

	first, err := CompileTaskMutation(compilerIntent(left))
	if err != nil {
		t.Fatal(err)
	}
	second, err := CompileTaskMutation(compilerIntent(right))
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("permuted inputs changed operation plan\n%s\n%s", firstJSON, secondJSON)
	}
	var names []protocol.OperationName
	for _, operation := range first {
		names = append(names, operation.Op)
	}
	if len(names) < 2 || names[0] != protocol.OpFieldSet || names[1] != protocol.OpLifecycleTransition {
		t.Fatalf("required seed order changed: %v", names)
	}
}

func TestCompileTaskMutationUsesObservedDotsAndStableEdgeIDs(t *testing.T) {
	issue := compilerTestIssue()
	issue.Labels = nil
	issue.Dependencies = []*beadspb.Dependency{{IssueId: issue.Id, DependsOnId: "task-b", Type: "blocks"}}
	dot := strings.Repeat("1", 64)
	basis := &materializer.ReplayBasis{Nodes: []materializer.ReplayNode{{Context: materializer.OperationContext{
		EventID: dot, Operation: protocol.Operation{Op: protocol.OpSetAdd, Field: "labels", ElementID: "label-bug", Value: json.RawMessage(`"bug"`)},
	}}}}
	intent := compilerIntent(issue)
	intent.Current = protocol.TaskStateV3{ID: issue.Id, Repository: intent.Repository, Title: issue.Title, Status: "open", StatusCategory: protocol.StatusUnstarted, Labels: []string{"bug"}}
	intent.ReplayBasis = basis
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	var remove *protocol.Operation
	var edgeID string
	for i := range operations {
		if operations[i].Op == protocol.OpSetRemove {
			remove = &operations[i]
		}
		if operations[i].Op == protocol.OpDependencyAdd {
			edgeID = operations[i].Edge.ID
		}
	}
	if remove == nil || remove.ElementID != "label-bug" || !reflect.DeepEqual(remove.ObservedAdds, []string{dot}) {
		t.Fatalf("remove did not preserve observed dots: %#v", remove)
	}
	if edgeID == "" || edgeID != stableMutationID("edge", intent.CommandID, "task-b\x00blocks") {
		t.Fatalf("dependency edge ID is not stable: %q", edgeID)
	}
}

func TestPlanTaskMutationProducesDeterministicSignedCausalBundle(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskMutationPlanRequest{
		Intent:        compilerIntent(compilerTestIssue()),
		Config:        materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a1-test"},
		Signer:        signer,
		Authorization: allowA1Mutation(),
	}
	first, err := PlanTaskMutation(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanTaskMutation(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("identical planning inputs produced different bundles")
	}
	if len(first.Operations) < 2 {
		t.Fatalf("expected multi-operation seed: %#v", first)
	}
	for i := 1; i < len(first.Operations); i++ {
		operation, err := protocol.ValidateOperationEvent(&first.Operations[i].Event)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{first.Operations[i-1].Event.ID.Hex()}
		if !reflect.DeepEqual(operation.Parents, want) {
			t.Fatalf("operation %d parents=%v want=%v", i, operation.Parents, want)
		}
	}
	if _, err := protocol.ValidateTaskCheckpointEvent(first.CheckpointEvent); err != nil {
		t.Fatal(err)
	}
	if first.CompatibilityRevision != first.ResultCheckpoint.CompatibilityRevision || !reflect.DeepEqual(first.ExpectedFrontier, first.ResultCheckpoint.Frontier) {
		t.Fatalf("bundle revisions/frontier disagree with checkpoint")
	}
}

func TestPlanTaskMutationExactContinuationAndNoOp(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a1-test"}
	first, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()), Config: config,
		Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	intent := compilerIntent(first.ResultIssue)
	intent.Import = nil
	intent.ReplayBasis = &first.ResultReplayBasis
	continued, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: intent, Config: config, Signer: signer,
		Authorization: allowA1Mutation(), CurrentCheckpointEvent: first.CheckpointEvent,
		CurrentCheckpointAuthorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !continued.Unchanged || len(continued.Operations) != 0 || continued.CompatibilityEvent != nil {
		t.Fatalf("semantic no-op created new publication work: %#v", continued)
	}
	if continued.CheckpointEvent.ID != first.CheckpointEvent.ID || continued.CompatibilityRevision != first.CompatibilityRevision {
		t.Fatal("semantic no-op did not retain existing revision")
	}
}

func TestCompileTaskMutationMapsAppendAndDeleteFamilies(t *testing.T) {
	issue := compilerTestIssue()
	issue.Checkpoints = []*beadspb.Checkpoint{{Id: "handoff", Summary: "ready"}}
	issue.Review = &beadspb.Review{Required: true, Requirements: []string{"two approvals"}, Reviewer: "reviewer", State: "requested"}
	issue.ExecutionAttempts = []*beadspb.ExecutionAttempt{{Id: "attempt-1", Agent: "agent", Status: "started"}}
	intent := compilerIntent(issue)
	intent.Delete, intent.DeleteReason = true, "obsolete"
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint, review, execution, delete bool
	for _, operation := range operations {
		checkpoint = checkpoint || operation.Op == protocol.OpCheckpointAppend
		review = review || operation.Op == protocol.OpReviewRequest
		execution = execution || operation.Op == protocol.OpExecutionStart
		delete = delete || operation.Op == protocol.OpDeleteSoft
	}
	if !checkpoint || !review || !execution || !delete {
		t.Fatalf("dedicated append/delete operations missing: %#v", operations)
	}
}

func compilerIntent(issue *beadspb.Issue) TaskMutationIntent {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/repo"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	return TaskMutationIntent{
		CommandID: "command-1", Repository: repository, Desired: issue,
		Policy: PolicyReference{Coordinate: "30910:" + strings.Repeat("b", 64) + ":" + policyD, EventID: strings.Repeat("c", 64)},
		At:     time.Unix(1_700_000_000, 0).UTC(),
		Import: &protocol.ImportMetadata{BatchID: "legacy-seed", Source: "kind-30900", SourceID: strings.Repeat("d", 64)},
	}
}

func compilerTestIssue() *beadspb.Issue {
	return &beadspb.Issue{
		Id: "task-1", Title: "Test task", Description: "body",
		Status: beadspb.Status_STATUS_OPEN, Priority: beadspb.Priority_PRIORITY_P2,
		Repository: "30617:" + strings.Repeat("a", 64) + ":manifest/repo",
		Created:    timestamppb.New(time.Unix(1_699_999_000, 0).UTC()),
	}
}

func allowA1Mutation() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
}
