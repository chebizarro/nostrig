package developmentautomation_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCompleteCIRemainsNonAuthoritativeUntilExactOperationArrives(t *testing.T) {
	ctx := context.Background()
	repository := "30617:" + acceptancePrincipal + ":repo"
	workflowID := "30910:" + strings.Repeat("2", 64) + ":workflow"
	workflowEvent, checkpoint := strings.Repeat("3", 64), strings.Repeat("4", 64)
	landing := da.LandingObservation{RepositoryBinding: "primary", Repository: repository, CommitSHA: strings.Repeat("a", 40), DefaultBranch: "main", DefaultBranchLanded: true,
		PullRequest: &da.ForgePullRequest{Number: 9, Body: "Fixes MANIFEST-9", BaseBranch: "main", Merged: true, MergedAt: time.Unix(20, 0)},
		CI: []da.CIObservation{
			{Repository: repository, CommitSHA: strings.Repeat("a", 40), Context: "build", Provider: "gitea", ProviderRevision: "1", RevisionTimestamp: 1, State: da.CISuccess, EvidenceID: "1"},
			{Repository: repository, CommitSHA: strings.Repeat("a", 40), Context: "test", Provider: "gitea", ProviderRevision: "2", RevisionTimestamp: 2, State: da.CISuccess, EvidenceID: "2"},
		}}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := da.Observation{LogicalKey: da.LogicalCommitKey("primary", landing.CommitSHA), Reference: da.SourceReference{Binding: "primary", ExternalID: "pr:9", Revision: "r1", Digest: "r1"}, Payload: payload}
	workflow := protocol.WorkflowConfigurationV1{Repository: repository, States: []protocol.WorkflowStateDefinition{{ID: "doing", Name: "Doing", Category: protocol.StatusStarted}, {ID: "done", Name: "Done", Category: protocol.StatusCompleted}}, Transitions: []protocol.WorkflowTransition{{FromStateID: "doing", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}}}}
	evidence := da.RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: repository, Coordinator: acceptancePrincipal, GrantReference: "grant-9", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{repository}, GrantRoles: []string{"maintainer"}, TaskCheckpoint: checkpoint, Workflow: workflowID, WorkflowEventID: workflowEvent, Generation: "g1"}
	snapshot := da.MagicWordSnapshot{Complete: true, Generation: "g1", Repository: repository, Evidence: evidence, ConfiguredCoordinator: acceptancePrincipal, ConfiguredPrincipal: acceptancePrincipal, ConfiguredGrantReference: "grant-9",
		Tasks:     []da.TaskPlanningRecord{{Reference: da.TaskReference{CanonicalTaskID: "task-9", CertifiedAlias: "MANIFEST-9"}, State: protocol.TaskStateV3{ID: "task-9", Status: "Doing", StatusCategory: protocol.StatusStarted, WorkflowStateID: "doing"}, Checkpoint: checkpoint, Complete: true}},
		Workflows: []da.WorkflowPlanningRecord{{Scope: repository, Coordinate: workflowID, EventID: workflowEvent, Configuration: workflow, Completeness: indexstore.CompletenessComplete}}}
	rule := da.CITransitionRule{RequiredContexts: []string{"build", "test"}, Conclusion: da.CIConclusionSuccess, TargetStateID: "done", RequireDefaultBranch: true, RequireMergedPR: true}
	aggregate := da.AggregateCI(da.CICommit{Repository: repository, SHA: landing.CommitSHA}, rule.RequiredContexts, landing.CI)
	decision, err := da.PlanCITransition(ctx, observation, aggregate, snapshot, rule)
	if err != nil || decision.Action == nil {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}

	store, err := da.OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resultID := strings.Repeat("5", 64)
	projected := &acceptanceSnapshot{evidence: evidence}
	submitter := &acceptanceSubmitter{resultID: resultID}
	config := da.AutomationConfig{ManifestRepository: repository, Relays: []string{"wss://relay.example"}, Coordinator: acceptancePrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: "automation.sqlite", AutomationPrincipal: acceptancePrincipal, GrantReference: "grant-9", SourceBindings: []da.SourceBinding{{Name: "forge", Source: "gitea", Reference: "primary"}}, RepositoryBindings: []da.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://code.example", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repository, CloneURLs: []string{"https://code.example/owner/repo.git"}, DefaultBranch: "main", PollingInterval: "1m"}}, Rules: []da.RuleConfig{{Name: "ci", SourceBinding: "forge", CLIOperation: "task-close", Method: "task/close"}}}
	runtime := da.Runtime{Config: config, Store: store, Snapshots: projected, Submitter: submitter}
	record, err := runtime.Execute(ctx, *decision.Action)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionPublished || record.MaterializedEventID != "" {
		t.Fatalf("ACK changed task authority: %+v", record)
	}
	projected.matching = true
	record, err = runtime.Retry(ctx, record.Action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionMaterialized || record.MaterializedEventID != resultID || submitter.submissions != 1 {
		t.Fatalf("record=%+v submissions=%d", record, submitter.submissions)
	}
}
