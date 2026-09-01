package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type fixedMoleculeLifecycleState struct{ state MoleculeLifecycleState }

func (s fixedMoleculeLifecycleState) LoadMoleculeLifecycleState(context.Context, string, string) (MoleculeLifecycleState, error) {
	return s.state, nil
}

type lifecycleTestLedger struct {
	*memoryLedger
	issues    map[string]*beadspb.Issue
	decisions map[string]TaskMutationResult
}

func (l *lifecycleTestLedger) PrepareTaskMutation(_ context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	decision, err := mutate(&TaskRecord{Issue: cloneIssue(l.issues[request.TaskID]), EventID: request.ExpectedBaseEventID})
	if err != nil {
		return nil, err
	}
	l.decisions[request.TaskID] = decision
	return &MutationBundle{BundleID: "task-" + request.TaskID, Repository: request.Repository, ResourceKind: ResourceKindTask, ResourceID: request.TaskID, TaskID: request.TaskID}, nil
}

func (l *lifecycleTestLedger) PrepareQueueMutation(context.Context, QueueMutationRequest, QueueMutation) (*MutationBundle, error) {
	return nil, nil
}

func TestMoleculePromotionAndBurnProduceBoundedSignedGroups(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:" + secret.Public().Hex() + ":repo"
	expires := int64(200)
	run := protocol.MoleculeRunV1{Schema: protocol.SchemaMoleculeRunV1, Repository: repository, RunID: "run-1", InstanceKey: "instance",
		FormulaID: "formula", FormulaRevision: strings.Repeat("1", 64), ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat("3", 64),
		Category: protocol.FormulaCategoryWork, Mode: protocol.MoleculeModeWisp, Lifecycle: protocol.MoleculeLifecycleActive, LifecycleRevision: 2, CommandID: strings.Repeat("8", 64), GroupID: strings.Repeat("9", 64), PreparingEventID: strings.Repeat("a", 64),
		CreatedAt: 100, ExpiresAt: &expires, RootTaskID: "root", Steps: []protocol.MoleculeStepBindingV1{{StepKey: "a", TaskID: "child", Queue: "work", TemplateID: "formula@rev"}}, Edges: []protocol.MoleculeEdgeBindingV1{}}
	state := MoleculeLifecycleState{Generation: "generation", Run: indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: run.RunID}, Run: run, EventID: strings.Repeat("4", 64), RowRevision: 7},
		Tasks: map[string]protocol.TaskCheckpointV3{
			"root":  {CompatibilityRevision: strings.Repeat("5", 64), Task: protocol.TaskStateV3{ID: "root", Status: "open", StatusCategory: protocol.StatusUnstarted, ExpiresAt: &expires}},
			"child": {CompatibilityRevision: strings.Repeat("6", 64), Task: protocol.TaskStateV3{ID: "child", Status: "done", StatusCategory: protocol.StatusCompleted, ExpiresAt: &expires}},
		}}
	ledger := &lifecycleTestLedger{memoryLedger: &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}},
		issues: map[string]*beadspb.Issue{"root": {Id: "root", Status: beadspb.Status_STATUS_OPEN}, "child": {Id: "child", Status: beadspb.Status_STATUS_CLOSED}}, decisions: map[string]TaskMutationResult{}}
	preparer := &MoleculeMutationPreparer{LifecycleState: fixedMoleculeLifecycleState{state: state}, Tasks: ledger, Signer: signer}
	request := MoleculeLifecycleRequest{CommandID: strings.Repeat("7", 64), Repository: repository, RunID: run.RunID, ExpectedRunEventID: state.Run.EventID,
		ExpectedRunRevision: state.Run.RowRevision, ExpectedGeneration: state.Generation, PlanDigest: run.PlanDigest,
		TaskBaseRevisions: map[string]string{"root": state.Tasks["root"].CompatibilityRevision, "child": state.Tasks["child"].CompatibilityRevision},
		At:                time.Unix(201, 0).UTC(), Policy: PolicyReference{Coordinate: "policy", EventID: "policy-event"}}

	promote, err := preparer.PrepareMoleculePromote(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if promote.Kind != MutationGroupMoleculePromote || len(promote.Bundles) != 3 {
		t.Fatalf("promotion group=%#v", promote)
	}
	promoted := promote.Bundles[len(promote.Bundles)-1].ResultMolecule
	if promoted == nil || promoted.Mode != protocol.MoleculeModePersistent || promoted.ExpiresAt != nil || promoted.Lifecycle != protocol.MoleculeLifecyclePromoted || promoted.PromotedAt == nil {
		t.Fatalf("promoted run=%#v", promoted)
	}
	for id, decision := range ledger.decisions {
		if decision.ProtocolDelta == nil || len(decision.ProtocolDelta.Scalars) != 1 || decision.ProtocolDelta.Scalars[0].Field != protocol.TaskFieldExpiresAt || decision.ProtocolDelta.Scalars[0].Action != protocol.TaskScalarClear {
			t.Fatalf("promotion task %s delta=%#v", id, decision.ProtocolDelta)
		}
	}

	ledger.decisions = map[string]TaskMutationResult{}
	burn, err := preparer.PrepareMoleculeBurn(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if burn.Kind != MutationGroupMoleculeBurn || len(burn.Bundles) != 3 || burn.Bundles[0].ResultMolecule.Lifecycle != protocol.MoleculeLifecycleBurning || burn.Bundles[2].ResultMolecule.Lifecycle != protocol.MoleculeLifecycleBurned {
		t.Fatalf("burn group=%#v", burn)
	}
	if _, changed := ledger.decisions["child"]; changed {
		t.Fatal("completed child was canceled by burn")
	}
	rootDecision, changed := ledger.decisions["root"]
	if !changed || rootDecision.ProtocolDelta == nil || rootDecision.ProtocolDelta.Lifecycle == nil || rootDecision.ProtocolDelta.Lifecycle.StatusCategory != protocol.StatusCanceled {
		t.Fatalf("nonterminal root was not canceled: %#v", rootDecision)
	}
	for _, bundle := range []*MutationBundle{promote.Bundles[len(promote.Bundles)-1], burn.Bundles[0], burn.Bundles[2]} {
		if bundle.EntityEvent == nil || bundle.EntityEvent.ID == gonostr.ZeroID {
			t.Fatal("lifecycle run entity was not signed")
		}
	}
}
