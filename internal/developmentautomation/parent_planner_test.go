package developmentautomation

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func parentFixture() (ActionRecord, ParentPlanningSnapshot) {
	repo := "30617:" + strings.Repeat("1", 64) + ":repo"
	principal := strings.Repeat("2", 64)
	access := RepositoryEvidence{Complete: true, Repository: repo, Coordinator: principal, PolicyEventID: strings.Repeat("9", 64), GrantReference: "grant", GrantState: "ACTIVE", GrantPrincipal: principal, GrantMethods: []string{"task/note-add", "task/get"}, GrantRepositories: []string{repo}, GrantRoles: []string{"maintainer"}}
	parent := TaskPlanningRecord{State: protocol.TaskStateV3{ID: "parent", Status: "Doing", StatusCategory: protocol.StatusStarted}, Checkpoint: strings.Repeat("a", 64), Complete: true,
		EvidenceByMethod: map[string]RepositoryEvidence{"task/note-add": access, "task/get": access}}
	child := func(id, revision string, category protocol.StatusCategory) TaskPlanningRecord {
		return TaskPlanningRecord{State: protocol.TaskStateV3{ID: id, ParentID: "parent", Status: string(category), StatusCategory: category}, Checkpoint: revision, Complete: true, EvidenceByMethod: map[string]RepositoryEvidence{"task/get": access}}
	}
	trigger := ActionRecord{Action: PlannedAction{ActionKey: "child-close", Method: "task/close", Repository: repo, Params: map[string]any{"task_id": "child-a"}, TaskCheckpoint: strings.Repeat("b", 64)}, State: ActionMaterialized, MaterializedEventID: strings.Repeat("c", 64)}
	snapshot := ParentPlanningSnapshot{Complete: true, Generation: "g1", Repository: repo, ConfiguredCoordinator: principal, ConfiguredPrincipal: principal, ConfiguredGrantReference: "grant", TriggeredChild: child("child-a", strings.Repeat("d", 64), protocol.StatusCompleted), TriggeredChildFound: true, TriggeredChildReadable: true, Parent: parent, ParentFound: true, ParentReadable: true, ChildrenComplete: true, ChildrenReadable: true, Children: []TaskPlanningRecord{child("child-b", strings.Repeat("e", 64), protocol.StatusCompleted), child("child-a", strings.Repeat("d", 64), protocol.StatusCompleted)}}
	return trigger, snapshot
}

func TestPlanParentSuggestionAllCompletedIsDeterministicAndPrivate(t *testing.T) {
	trigger, snapshot := parentFixture()
	decision, err := PlanParentSuggestion(context.Background(), trigger, snapshot)
	if err != nil || decision.Action == nil {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	action := decision.Action
	if action.Method != "task/note-add" || action.CLIOperation != "task-note-add" || action.Params["task_id"] != "parent" || action.TaskCheckpoint != strings.Repeat("a", 64) || action.GrantReference != "grant" {
		t.Fatalf("action=%#v", action)
	}
	body := action.Params["body"].(string)
	if !strings.Contains(body, "Suggest completing") || strings.Contains(body, "secret title") || !strings.HasSuffix(body, action.ParentSuggestion.Marker) {
		t.Fatalf("body=%q", body)
	}
	reversed := snapshot
	reversed.Children = []TaskPlanningRecord{snapshot.Children[1], snapshot.Children[0]}
	again, _ := PlanParentSuggestion(context.Background(), trigger, reversed)
	if again.Action == nil || again.Action.ActionKey != action.ActionKey || again.Action.Params["body"] != body {
		t.Fatalf("permutation changed action: %#v", again)
	}
	if parentSuggestionActionKey(snapshot.Repository+"-other", "parent", action.ParentSuggestion.Children) == action.ActionKey {
		t.Fatal("parent suggestion key is not repository-qualified")
	}
}

func TestPlanParentSuggestionMixedCanceledSuggestsReview(t *testing.T) {
	trigger, snapshot := parentFixture()
	snapshot.Children[1].State.StatusCategory = protocol.StatusCanceled
	decision, err := PlanParentSuggestion(context.Background(), trigger, snapshot)
	if err != nil || decision.Action == nil || !strings.Contains(decision.Action.Params["body"].(string), "Suggest reviewing") {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
}

func TestPlanParentSuggestionConservativeMatrix(t *testing.T) {
	trigger, base := parentFixture()
	cases := []struct {
		name   string
		mutate func(*ParentPlanningSnapshot)
		want   SuppressionCode
	}{
		{"no-child", func(v *ParentPlanningSnapshot) { v.Children = nil }, SuppressionParentNoChildren},
		{"incomplete", func(v *ParentPlanningSnapshot) { v.Children[0].Complete = false }, SuppressionParentHierarchyIncomplete},
		{"pending-parent", func(v *ParentPlanningSnapshot) { v.PendingParents = 1 }, SuppressionParentHierarchyIncomplete},
		{"reopened", func(v *ParentPlanningSnapshot) { v.Children[0].State.StatusCategory = protocol.StatusStarted }, SuppressionParentChildrenOpen},
		{"terminal-parent", func(v *ParentPlanningSnapshot) { v.Parent.State.StatusCategory = protocol.StatusCompleted }, SuppressionParentTerminal},
		{"invalid-parent-status", func(v *ParentPlanningSnapshot) { v.Parent.State.StatusCategory = protocol.StatusCategory("unknown") }, SuppressionParentHierarchyIncomplete},
		{"invalid-child-status", func(v *ParentPlanningSnapshot) {
			v.Children[0].State.StatusCategory = protocol.StatusCategory("unknown")
		}, SuppressionParentHierarchyIncomplete},
		{"hidden-child", func(v *ParentPlanningSnapshot) { v.ChildrenReadable = false }, SuppressionParentHierarchyIncomplete},
		{"revoked-grant", func(v *ParentPlanningSnapshot) {
			e := v.Parent.EvidenceByMethod["task/note-add"]
			e.GrantState = "REVOKED"
			v.Parent.EvidenceByMethod["task/note-add"] = e
		}, SuppressionGrantIneligible},
		{"missing-parent", func(v *ParentPlanningSnapshot) { v.ParentFound = false }, SuppressionParentUnresolved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := base
			v.Children = append([]TaskPlanningRecord(nil), base.Children...)
			v.Parent.EvidenceByMethod = map[string]RepositoryEvidence{"task/note-add": base.Parent.EvidenceByMethod["task/note-add"], "task/get": base.Parent.EvidenceByMethod["task/get"]}
			tc.mutate(&v)
			got, err := PlanParentSuggestion(context.Background(), trigger, v)
			if err != nil || got.Action != nil || got.Suppression != tc.want {
				t.Fatalf("got=%#v err=%v want=%s", got, err, tc.want)
			}
		})
	}
}

func TestParentSuggestionActionValidationRejectsTampering(t *testing.T) {
	trigger, snapshot := parentFixture()
	decision, err := PlanParentSuggestion(context.Background(), trigger, snapshot)
	if err != nil || decision.Action == nil {
		t.Fatal(err)
	}
	if err := validateParentSuggestionAction(*decision.Action); err != nil {
		t.Fatal(err)
	}
	tampered := *decision.Action
	tampered.Params = map[string]any{}
	for key, value := range decision.Action.Params {
		tampered.Params[key] = value
	}
	tampered.Params["body"] = "different"
	if err := validateParentSuggestionAction(tampered); err == nil {
		t.Fatal("tampered note was accepted")
	}
}

func TestPlanParentSuggestionDeletedChildAndMaterializedMarkerDedup(t *testing.T) {
	trigger, snapshot := parentFixture()
	deleted := snapshot.Children[0]
	now := int64(1)
	deleted.State.DeletedAt = &now
	deleted.State.StatusCategory = protocol.StatusStarted
	snapshot.Children[0] = deleted
	decision, err := PlanParentSuggestion(context.Background(), trigger, snapshot)
	if err != nil || decision.Action == nil || len(decision.Action.ParentSuggestion.Children) != 1 {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	snapshot.Notes = []MaterializedParentNote{{OperationID: strings.Repeat("f", 64), Body: "existing\n" + decision.Action.ParentSuggestion.Marker}}
	dedup, err := PlanParentSuggestion(context.Background(), trigger, snapshot)
	if err != nil || dedup.Suppression != SuppressionParentAlreadySuggested {
		t.Fatalf("dedup=%#v err=%v", dedup, err)
	}
}
