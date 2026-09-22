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
	"github.com/chebizarro/nostrig/internal/dependency"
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

func TestCompileLegacySeedPromotesEpicToParentID(t *testing.T) {
	issue := compilerTestIssue()
	issue.Epic = "epic-legacy"
	operations, err := CompileTaskMutation(compilerIntent(issue))
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		if operation.Op == protocol.OpFieldSet && operation.Field == string(protocol.TaskFieldParentID) && string(operation.Value) == `"epic-legacy"` {
			return
		}
	}
	t.Fatalf("legacy epic was not promoted: %#v", operations)
}

func TestCompileDisplayAliasAssignmentOrdersAliasBeforeMarkerAndRejectsParentEdges(t *testing.T) {
	issue := compilerTestIssue()
	issue.Metadata = &beadspb.Metadata{Custom: map[string]string{protocol.DisplayAliasMetadataKey: "bd-a1b2c3d4"}}
	intent := compilerIntent(issue)
	intent.ProtocolDelta = &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldAliases, Adds: []string{"bd-a1b2c3d4"}}}}
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	aliasIndex, markerIndex := -1, -1
	for i, operation := range operations {
		if operation.Op == protocol.OpSetAdd && operation.Field == string(protocol.TaskFieldAliases) {
			aliasIndex = i
		}
		if operation.Op == protocol.OpFieldSet && operation.Field == "metadata/"+protocol.DisplayAliasMetadataKey {
			markerIndex = i
		}
	}
	if aliasIndex < 0 || markerIndex <= aliasIndex {
		t.Fatalf("alias/marker order alias=%d marker=%d operations=%#v", aliasIndex, markerIndex, operations)
	}
	intent.DependencyDelta = &dependency.EdgeDelta{Adds: []protocol.DependencyEdge{{ID: strings.Repeat("a", 64), Source: issue.Id, Target: "child", Type: string(dependency.RelationParentChild)}}}
	if _, err := CompileTaskMutation(intent); err == nil || !strings.Contains(err.Error(), "parent_id") {
		t.Fatalf("direct parent-child addition error=%v", err)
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
	edgeID := frozenElementID(t, "edge", intent.CommandID, "task-b", "blocks")
	intent.DependencyDelta = &dependency.EdgeDelta{Adds: []protocol.DependencyEdge{{ID: edgeID, Source: issue.Id, Target: "task-b", Type: "blocks"}}}
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	var remove *protocol.Operation
	var compiledEdgeID string
	for i := range operations {
		if operations[i].Op == protocol.OpSetRemove {
			remove = &operations[i]
		}
		if operations[i].Op == protocol.OpDependencyAdd {
			compiledEdgeID = operations[i].Edge.ID
		}
	}
	if remove == nil || remove.ElementID != "label-bug" || !reflect.DeepEqual(remove.ObservedAdds, []string{dot}) {
		t.Fatalf("remove did not preserve observed dots: %#v", remove)
	}
	if compiledEdgeID == "" || compiledEdgeID != edgeID {
		t.Fatalf("dependency edge ID is not stable: %q", compiledEdgeID)
	}
}

func TestCompileTaskMutationUsesOnlyExplicitDependencyDelta(t *testing.T) {
	issue := compilerTestIssue()
	intent := compilerIntent(issue)
	intent.Current = protocol.TaskStateV3{
		ID: issue.Id, Repository: intent.Repository, Title: issue.Title,
		Status: "open", StatusCategory: protocol.StatusUnstarted,
		Dependencies: []protocol.TaskDependency{{EdgeID: "v3-only", Source: issue.Id, Target: "task-z", Type: "tracks"}},
	}
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		if operation.Op == protocol.OpDependencyRemove || operation.Op == protocol.OpDependencyAdd {
			t.Fatalf("unrelated V2 update inferred dependency operation: %#v", operation)
		}
	}

	metadata := json.RawMessage(`{"gate":"proof"}`)
	intent.DependencyDelta = &dependency.EdgeDelta{
		Adds:    []protocol.DependencyEdge{{ID: "edge-expanded", Source: issue.Id, Target: "external:project:capability", Type: "tracks", GateMode: "human", Metadata: metadata}},
		Removes: []string{"v3-only"},
	}
	operations, err = CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	var add, remove *protocol.Operation
	for index := range operations {
		switch operations[index].Op {
		case protocol.OpDependencyAdd:
			add = &operations[index]
		case protocol.OpDependencyRemove:
			remove = &operations[index]
		}
	}
	if remove == nil || remove.EdgeID != "v3-only" {
		t.Fatalf("stable remove was not compiled exactly: %#v", remove)
	}
	if add == nil || add.Edge == nil || add.Edge.ID != "edge-expanded" || add.Edge.Source != issue.Id ||
		add.Edge.Target != "external:project:capability" || add.Edge.Type != "tracks" || add.Edge.GateMode != "human" || string(add.Edge.Metadata) != string(metadata) {
		t.Fatalf("expanded edge data was not preserved: %#v", add)
	}
}

func TestProtocolDependencyDeltaIsStrictAndDerivesStableIDs(t *testing.T) {
	params := map[string]any{
		"add_edges":       []any{map[string]any{"target": "task-b", "type": "tracks", "gate_mode": "human", "metadata": map[string]any{"z": float64(1), "a": "x"}}},
		"remove_edge_ids": []any{"old-edge"},
	}
	delta, present, err := protocolDependencyDelta(params, "task-a", "command")
	if err != nil || !present {
		t.Fatalf("parse delta present=%v err=%v", present, err)
	}
	if len(delta.Adds) != 1 || delta.Adds[0].ID == "" || delta.Adds[0].Source != "task-a" || string(delta.Adds[0].Metadata) != `{"a":"x","z":1}` {
		t.Fatalf("delta was not canonical: %#v", delta)
	}
	if _, _, err := protocolDependencyDelta(map[string]any{"add_edges": []any{map[string]any{"target": "b", "type": "tracks", "extra": true}}}, "task-a", "command"); err == nil {
		t.Fatal("unknown expanded edge field was accepted")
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

func TestPlanTaskMutationV3OnlyEdgesKeepCompatibilityRevision(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "dependency-test"}
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()), Config: config, Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	intent := compilerIntent(base.ResultIssue)
	intent.Import = nil
	intent.ReplayBasis = &base.ResultReplayBasis
	intent.DependencyDelta = &dependency.EdgeDelta{Adds: []protocol.DependencyEdge{
		{ID: "edge-tracks", Source: base.TaskID, Target: "task-b", Type: "tracks"},
		{ID: "edge-external", Source: base.TaskID, Target: "external:project:capability", Type: "blocks"},
	}}
	intent.DependencySnapshotToken = "snapshot"
	intent.DependencyPolicyRevision = "policy"
	continued, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: intent, Config: config, Signer: signer, Authorization: allowA1Mutation(),
		CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(continued.Operations) != 2 {
		t.Fatalf("expanded dependency operations=%d, want 2", len(continued.Operations))
	}
	if continued.CompatibilityRevision != base.CompatibilityRevision || len(continued.ResultIssue.Dependencies) != 0 {
		t.Fatalf("V3-only edges changed compatibility projection: revision %s -> %s dependencies=%#v", base.CompatibilityRevision, continued.CompatibilityRevision, continued.ResultIssue.Dependencies)
	}
	if continued.DependencyValidation == nil || continued.DependencyValidation.SnapshotToken != "snapshot" {
		t.Fatalf("validation evidence was not carried into bundle: %#v", continued.DependencyValidation)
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

// TestCompileTaskMutationNeverWritesV3OnlyFields is the second half of the
// compatibility-revision CAS contract in
// docs/designs/compatibility-revision-cas-contract.md.
//
// checkTaskBase accepts the V2 compatibility revision as a compare-and-set
// base, and that revision is deliberately blind to V3-only state
// (materializer.TestV2CompatibilityRevisionIgnoresV3OnlyState). Blindness is
// only safe while the converse holds: a mutation expressed in V2 vocabulary
// must be unable to write any field the compatibility revision cannot see.
// Otherwise two callers holding the same compatibility base could both write
// the same V3-only field and the later write would silently discard the
// earlier one with no conflict reported.
//
// Compiling a V2 desired document against a current V3 state that has every
// V3-only field populated must therefore emit no operation naming any of them.
func TestCompileTaskMutationNeverWritesV3OnlyFields(t *testing.T) {
	v3Only := []protocol.TaskMutationField{
		protocol.TaskFieldEstimatePoints, protocol.TaskFieldDueAt, protocol.TaskFieldDeferUntil,
		protocol.TaskFieldArchivedAt, protocol.TaskFieldDeletedAt, protocol.TaskFieldRecoverUntil,
		protocol.TaskFieldExpiresAt, protocol.TaskFieldDesign, protocol.TaskFieldTemplateID,
		protocol.TaskFieldRecurrenceRule, protocol.TaskFieldNextOccurrence, protocol.TaskFieldSkills,
		protocol.TaskFieldSpecIDs, protocol.TaskFieldAliases, protocol.TaskFieldDuplicateOf,
		protocol.TaskFieldSupersededBy, protocol.TaskFieldPinned, protocol.TaskFieldHooked,
		protocol.TaskFieldLabelIDs, protocol.TaskFieldProjectIDs, protocol.TaskFieldCycleID,
		protocol.TaskFieldIntakeRequestRefs,
	}
	forbidden := make(map[string]struct{}, len(v3Only))
	for _, field := range v3Only {
		forbidden[string(field)] = struct{}{}
	}

	stamp := int64(1_700_000_500)
	points := int32(8)
	issue := compilerTestIssue()
	intent := compilerIntent(issue)
	// Current carries populated V3-only state; Desired carries none, because a
	// V2 document has no vocabulary for any of it. A compiler that diffed these
	// naively would emit a clear for every field below.
	intent.Current = protocol.TaskStateV3{
		ID: issue.Id, Title: issue.Title, Description: issue.Description,
		Status: "open", StatusCategory: protocol.StatusUnstarted, Repository: intent.Repository,
		TeamID: "team", WorkflowStateID: "workflow-state", EstimatePoints: &points,
		DueAt: &stamp, DeferUntil: &stamp, ArchivedAt: &stamp, ExpiresAt: &stamp,
		Design: "design body", Skills: []string{"go"}, SpecIDs: []string{"spec-1"},
		ProjectIDs: []string{"project-1"}, CycleID: "cycle-1", LabelIDs: []string{"label-1"},
		DuplicateOf: "task-x", SupersededBy: "task-y", Pinned: true, Hooked: true,
		TemplateID: "formula@revision/step", RecurrenceRule: "FREQ=DAILY", NextOccurrence: &stamp,
		CustomerRequestRefs: []string{"customer-1"}, IntakeRequestRefs: []string{"intake-1"},
	}
	// A real V2 edit, so the compiler is exercised on a non-empty plan.
	issue.Title = "retitled by a V2 client"

	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatal("compiling a V2 title change produced no operations")
	}
	sawTitle := false
	for _, operation := range operations {
		field := strings.TrimSpace(operation.Field)
		if field == "title" {
			sawTitle = true
		}
		if _, bad := forbidden[field]; bad {
			t.Errorf("a V2-vocabulary mutation compiled %s on V3-only field %q; "+
				"the compatibility revision cannot see this field, so a caller citing it as a "+
				"CAS base could silently discard a concurrent write", operation.Op, field)
		}
	}
	if !sawTitle {
		t.Fatal("expected the V2 title change to compile into a title operation")
	}
}
