package developmentautomation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func magicPlannerFixture(t *testing.T) (Observation, []TaskReference, MagicWordSnapshot, MagicWordsConfig) {
	t.Helper()
	repository := "30617:" + strings.Repeat("1", 64) + ":repo"
	landing := LandingObservation{RepositoryBinding: "primary", Repository: repository, CommitSHA: strings.Repeat("a", 40), DefaultBranch: "main", DefaultBranchLanded: true,
		PullRequest: &ForgePullRequest{Number: 42, Body: "Fixes MANIFEST-42\nCloses manifest-42\n", BaseBranch: "main", Merged: true, MergedAt: time.Unix(10, 0).UTC()}}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := Observation{LogicalKey: LogicalCommitKey("primary", landing.CommitSHA), Reference: SourceReference{Binding: "primary", ExternalID: "pr:42", Revision: "source-r1", Digest: "digest"}, Payload: payload}
	refs := []TaskReference{{CanonicalTaskID: "task-42", CertifiedAlias: "MANIFEST-42", GenericAliases: []string{"provisional-42"}}}
	workflowEvent := strings.Repeat("b", 64)
	workflowCoordinate := "30910:" + strings.Repeat("2", 64) + ":workflow"
	workflowConfig := protocol.WorkflowConfigurationV1{Repository: repository, States: []protocol.WorkflowStateDefinition{
		{ID: "doing", Name: "Doing", Category: protocol.StatusStarted}, {ID: "done", Name: "Done", Category: protocol.StatusCompleted},
	}, Transitions: []protocol.WorkflowTransition{{FromStateID: "doing", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}}}}
	snapshot := MagicWordSnapshot{Complete: true, Generation: "generation-1", Repository: repository,
		Tasks:     []TaskPlanningRecord{{Reference: refs[0], State: protocol.TaskStateV3{ID: "task-42", Status: "Doing", StatusCategory: protocol.StatusStarted, WorkflowStateID: "doing"}, Checkpoint: strings.Repeat("c", 64), Complete: true}},
		Workflows: []WorkflowPlanningRecord{{Scope: repository, Coordinate: workflowCoordinate, EventID: workflowEvent, Configuration: workflowConfig, Completeness: indexstore.CompletenessComplete}},
		Evidence:  RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: repository, GrantReference: "grant-1", GrantState: "ACTIVE", GrantPrincipal: strings.Repeat("3", 64), GrantMethods: []string{"task/close"}, GrantRepositories: []string{repository}, GrantRoles: []string{"maintainer"}}}
	return observation, refs, snapshot, MagicWordsConfig{Enabled: true}
}

func TestPlanMagicWordActionsMergedDefaultBranchDeduplicatesAndPins(t *testing.T) {
	observation, refs, snapshot, config := magicPlannerFixture(t)
	decisions, err := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].Action == nil || decisions[0].Suppression != "" {
		t.Fatalf("decisions=%#v", decisions)
	}
	action := decisions[0].Action
	if action.Method != "task/close" || action.GrantReference != "grant-1" || action.TaskCheckpoint != strings.Repeat("c", 64) || action.WorkflowEventID != strings.Repeat("b", 64) {
		t.Fatalf("action lost pins: %#v", action)
	}
	if action.Params["workflow_state_id"] != "done" || action.Params["base_event_id"] != action.TaskCheckpoint {
		t.Fatalf("params=%#v", action.Params)
	}
	again, _ := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if again[0].Action.ActionKey != action.ActionKey {
		t.Fatal("action key is not deterministic")
	}
	observation.Reference.Revision = "source-r2"
	changed, _ := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if changed[0].Action.ActionKey == action.ActionKey {
		t.Fatal("source revision absent from action key")
	}
}

func TestPlanMagicWordActionsMergeGatesAndSuppressions(t *testing.T) {
	observation, refs, snapshot, config := magicPlannerFixture(t)
	mutate := func(fn func(*LandingObservation)) Observation {
		var landing LandingObservation
		if err := json.Unmarshal(observation.Payload, &landing); err != nil {
			t.Fatal(err)
		}
		fn(&landing)
		landing.PullRequest.Body = "Fixes MANIFEST-42"
		payload, _ := json.Marshal(landing)
		copy := observation
		copy.Payload = payload
		return copy
	}
	cases := []struct {
		name        string
		observation Observation
		snapshot    MagicWordSnapshot
		want        SuppressionCode
	}{
		{"unmerged", mutate(func(v *LandingObservation) { v.PullRequest.Merged = false; v.PullRequest.MergedAt = time.Time{} }), snapshot, SuppressionNotMerged},
		{"wrong branch", mutate(func(v *LandingObservation) { v.PullRequest.BaseBranch = "release" }), snapshot, SuppressionNotDefaultBranch},
		{"missing task", observation, func() MagicWordSnapshot { v := snapshot; v.Tasks = nil; return v }(), SuppressionTaskUnresolved},
		{"terminal", observation, func() MagicWordSnapshot {
			v := snapshot
			v.Tasks = append([]TaskPlanningRecord(nil), snapshot.Tasks...)
			v.Tasks[0].State.StatusCategory = protocol.StatusCompleted
			return v
		}(), SuppressionTaskTerminal},
		{"incomplete", observation, func() MagicWordSnapshot { v := snapshot; v.Complete = false; return v }(), SuppressionWorkflowIncomplete},
		{"transition", observation, func() MagicWordSnapshot {
			v := snapshot
			v.Workflows = append([]WorkflowPlanningRecord(nil), snapshot.Workflows...)
			v.Workflows[0].Configuration.Transitions = nil
			return v
		}(), SuppressionTransitionForbidden},
		{"grant", observation, func() MagicWordSnapshot { v := snapshot; v.Evidence.GrantState = "REVOKED"; return v }(), SuppressionGrantIneligible},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PlanMagicWordActions(context.Background(), tc.observation, refs, tc.snapshot, config)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Suppression != tc.want || got[0].Action != nil {
				t.Fatalf("got=%#v want=%s", got, tc.want)
			}
		})
	}
}

func TestPlanMagicWordActionsRefusesProvisionalAndUnknownReferences(t *testing.T) {
	observation, refs, snapshot, config := magicPlannerFixture(t)
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	landing.PullRequest.Body = "Fixes provisional-42, UNKNOWN-1\nCloses MANIFEST-42"
	payload, _ := json.Marshal(landing)
	observation.Payload = payload
	got, err := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Suppression != SuppressionTaskUnresolved || got[1].Suppression != SuppressionTaskUnresolved || got[2].Action == nil {
		t.Fatalf("decisions=%#v", got)
	}
}

func TestPlanMagicWordActionsDirectDefaultBranchCommitActs(t *testing.T) {
	observation, refs, snapshot, config := magicPlannerFixture(t)
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	landing.PullRequest = nil
	landing.CommitMessage = "Resolves MANIFEST-42"
	payload, _ := json.Marshal(landing)
	observation.Payload = payload
	got, err := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if err != nil || len(got) != 1 || got[0].Action == nil {
		t.Fatalf("got=%#v err=%v", got, err)
	}
	landing.DefaultBranchLanded = false
	payload, _ = json.Marshal(landing)
	observation.Payload = payload
	got, _ = PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if len(got) != 1 || got[0].Suppression != SuppressionNotDefaultBranch {
		t.Fatalf("off-branch direct commit decisions=%#v", got)
	}
}

func TestPlanMagicWordActionsMultipleCompletedStatesRequireExactConfiguredTarget(t *testing.T) {
	observation, refs, snapshot, config := magicPlannerFixture(t)
	record := &snapshot.Workflows[0]
	record.Configuration.States = append(record.Configuration.States, protocol.WorkflowStateDefinition{ID: "released", Name: "Released", Category: protocol.StatusCompleted})
	record.Configuration.Transitions = append(record.Configuration.Transitions, protocol.WorkflowTransition{FromStateID: "doing", ToStateID: "released", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}})
	got, _ := PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if got[0].Suppression != SuppressionTransitionForbidden {
		t.Fatalf("got=%#v", got)
	}
	config.TargetStateByWorkflow = map[string]string{record.Coordinate: "released"}
	got, _ = PlanMagicWordActions(context.Background(), observation, refs, snapshot, config)
	if got[0].Action == nil || got[0].Action.Params["workflow_state_id"] != "released" {
		t.Fatalf("got=%#v", got)
	}
}
