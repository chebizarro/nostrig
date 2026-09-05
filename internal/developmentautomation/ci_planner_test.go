package developmentautomation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func ciPlannerFixture(t *testing.T) (Observation, MagicWordSnapshot, CIAggregate, CITransitionRule) {
	t.Helper()
	observation, _, snapshot, _ := magicPlannerFixture(t)
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	landing.PullRequest.Body = "Fixes MANIFEST-42"
	landing.CI = []CIObservation{
		{Repository: landing.Repository, CommitSHA: landing.CommitSHA, Context: "build", Provider: "gitea", ProviderRevision: "status-1", RevisionTimestamp: 1, State: CISuccess, EvidenceID: "1"},
		{Repository: landing.Repository, CommitSHA: landing.CommitSHA, Context: "test", Provider: "gitea", ProviderRevision: "status-2", RevisionTimestamp: 2, State: CISuccess, EvidenceID: "2"},
	}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation.Payload = payload
	snapshot.ConfiguredGrantReference = snapshot.Evidence.GrantReference
	snapshot.ConfiguredPrincipal = snapshot.Evidence.GrantPrincipal
	snapshot.ConfiguredCoordinator = snapshot.Evidence.Coordinator
	if snapshot.ConfiguredCoordinator == "" {
		snapshot.ConfiguredCoordinator = strings.Repeat("4", 64)
		snapshot.Evidence.Coordinator = snapshot.ConfiguredCoordinator
	}
	rule := CITransitionRule{RequiredContexts: []string{"build", "test"}, Conclusion: CIConclusionSuccess, TargetStateID: "done", RequireDefaultBranch: true, RequireMergedPR: true}
	aggregate := AggregateCI(CICommit{Repository: landing.Repository, SHA: landing.CommitSHA}, rule.RequiredContexts, landing.CI)
	return observation, snapshot, aggregate, rule
}

func TestPlanCITransitionPinsWorkflowCheckpointGrantAndAggregate(t *testing.T) {
	observation, snapshot, aggregate, rule := ciPlannerFixture(t)
	decision, err := PlanCITransition(context.Background(), observation, aggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Action == nil || decision.Suppression != "" {
		t.Fatalf("decision=%#v", decision)
	}
	action := decision.Action
	if action.Method != "task/close" || action.TaskCheckpoint != snapshot.Tasks[0].Checkpoint || action.WorkflowEventID != snapshot.Workflows[0].EventID || action.GrantReference != snapshot.Evidence.GrantReference {
		t.Fatalf("action lost authorization pins: %#v", action)
	}
	if action.CI == nil || action.CI.Digest != aggregate.Digest || len(action.CI.Observations) != 2 || action.ExpectedLifecycle == nil || action.ExpectedLifecycle.WorkflowStateID != "done" {
		t.Fatalf("action lost exact CI/result evidence: %#v", action)
	}
}

func TestPlanCITransitionRefusesIncompleteDisabledInvalidAndRevoked(t *testing.T) {
	observation, snapshot, aggregate, rule := ciPlannerFixture(t)
	tests := []struct {
		name      string
		aggregate CIAggregate
		snapshot  MagicWordSnapshot
		want      SuppressionCode
	}{
		{"incomplete", AggregateCI(aggregate.Commit, rule.RequiredContexts, aggregate.Observations[:1]), snapshot, SuppressionCIIncomplete},
		{"disabled", aggregate, func() MagicWordSnapshot {
			v := snapshot
			v.Workflows = append([]WorkflowPlanningRecord(nil), v.Workflows...)
			v.Workflows[0].Configuration.States = append([]protocol.WorkflowStateDefinition(nil), v.Workflows[0].Configuration.States...)
			v.Workflows[0].Configuration.States[1].Disabled = true
			return v
		}(), SuppressionTargetInvalid},
		{"transition", aggregate, func() MagicWordSnapshot {
			v := snapshot
			v.Workflows = append([]WorkflowPlanningRecord(nil), v.Workflows...)
			v.Workflows[0].Configuration.Transitions = nil
			return v
		}(), SuppressionTransitionForbidden},
		{"revoked", aggregate, func() MagicWordSnapshot { v := snapshot; v.Evidence.GrantState = "REVOKED"; return v }(), SuppressionGrantIneligible},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := PlanCITransition(context.Background(), observation, test.aggregate, test.snapshot, rule)
			if err != nil {
				t.Fatal(err)
			}
			if got.Action != nil || got.Suppression != test.want {
				t.Fatalf("got=%#v want=%s", got, test.want)
			}
		})
	}
}

func TestPlanCITransitionIgnoresUnendorsedNIP34AssociationMetadata(t *testing.T) {
	observation, snapshot, aggregate, rule := ciPlannerFixture(t)
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	landing.NIP34 = &NIP34Landing{RootEventID: "attacker", Body: "Fixes MANIFEST-99", BranchName: "manifest/attacker-work-00000000"}
	observation.Payload, _ = json.Marshal(landing)
	decision, err := PlanCITransition(context.Background(), observation, aggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Action == nil || decision.CanonicalTaskID != "task-42" {
		t.Fatalf("unendorsed relay metadata redirected association: %#v", decision)
	}
}

func TestPlanCITransitionGeneratedBranchAssociationAndCollision(t *testing.T) {
	observation, snapshot, aggregate, rule := ciPlannerFixture(t)
	var landing LandingObservation
	_ = json.Unmarshal(observation.Payload, &landing)
	landing.PullRequest.Body = ""
	branch, err := GenerateBranchName(BranchNameInput{Repository: snapshot.Repository, CanonicalTaskID: snapshot.Tasks[0].Reference.CanonicalTaskID, Title: "CI work", CertifiedDisplayAlias: snapshot.Tasks[0].Reference.CertifiedAlias})
	if err != nil {
		t.Fatal(err)
	}
	landing.PullRequest.HeadBranch = branch
	observation.Payload, _ = json.Marshal(landing)
	got, err := PlanCITransition(context.Background(), observation, aggregate, snapshot, rule)
	if err != nil || got.Action == nil {
		t.Fatalf("decision=%#v err=%v", got, err)
	}

	collision := snapshot.Tasks[0]
	collision.Reference.CanonicalTaskID = snapshot.Tasks[0].Reference.CanonicalTaskID
	collision.Reference.CertifiedAlias = "OTHER-42"
	snapshot.Tasks = append(snapshot.Tasks, collision)
	got, err = PlanCITransition(context.Background(), observation, aggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if got.Suppression != SuppressionAssociationCollision {
		t.Fatalf("decision=%#v", got)
	}
}
