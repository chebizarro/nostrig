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

type acceptanceSnapshot struct {
	evidence da.RepositoryEvidence
	matching bool
}

func (s *acceptanceSnapshot) Evidence(context.Context, da.PlannedAction) (da.RepositoryEvidence, error) {
	return s.evidence, nil
}
func (s *acceptanceSnapshot) OperationObserved(context.Context, string, string) (bool, error) {
	return s.matching, nil
}
func (s *acceptanceSnapshot) OperationMatches(context.Context, da.PlannedAction, string) (bool, error) {
	return s.matching, nil
}

type acceptanceSubmitter struct {
	resultID    string
	submissions int
}

func (s *acceptanceSubmitter) ResolvePrincipal(context.Context) (da.PrincipalIdentity, error) {
	return da.PrincipalIdentity{Signer: acceptancePrincipal, Root: acceptancePrincipal}, nil
}
func (s *acceptanceSubmitter) Prepare(context.Context, da.PlannedAction) (da.PreparedArtifact, error) {
	return da.PreparedArtifact{CLIOperation: "task-close", InnerEventJSON: []byte("inner"), GiftWrapEventJSON: []byte("wrap"), RequestEventID: "request", PublishedEventID: "published", Recipient: acceptancePrincipal, CorrelationID: "correlation"}, nil
}
func (s *acceptanceSubmitter) Submit(context.Context, da.PreparedArtifact) (da.Submission, error) {
	s.submissions++
	return da.Submission{Accepted: 1, Acknowledged: true, AckEventID: "ack", OperationIDs: []string{s.resultID}}, nil
}

const acceptancePrincipal = "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac"

func TestMergedMagicWordRemainsNonAuthoritativeUntilExactOperationArrives(t *testing.T) {
	ctx := context.Background()
	repository := "30617:" + acceptancePrincipal + ":repo"
	workflowID, workflowEvent, checkpoint := "30910:"+strings.Repeat("2", 64)+":workflow", strings.Repeat("3", 64), strings.Repeat("4", 64)
	landing := da.LandingObservation{RepositoryBinding: "primary", Repository: repository, CommitSHA: strings.Repeat("a", 40), DefaultBranch: "main", DefaultBranchLanded: true,
		PullRequest: &da.ForgePullRequest{Number: 9, Body: "Fixes MANIFEST-9\nCloses manifest-9\n> Fixes MANIFEST-9\n```\nFixes MANIFEST-9\n```", BaseBranch: "main", Merged: true, MergedAt: time.Unix(20, 0)}}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := da.Observation{LogicalKey: da.LogicalCommitKey("primary", landing.CommitSHA), Reference: da.SourceReference{Binding: "primary", ExternalID: "pr:9", Revision: "r1", Digest: "r1"}, Payload: payload}
	refs := []da.TaskReference{{CanonicalTaskID: "task-9", CertifiedAlias: "MANIFEST-9"}}
	workflow := protocol.WorkflowConfigurationV1{Repository: repository, States: []protocol.WorkflowStateDefinition{{ID: "doing", Name: "Doing", Category: protocol.StatusStarted}, {ID: "done", Name: "Done", Category: protocol.StatusCompleted}}, Transitions: []protocol.WorkflowTransition{{FromStateID: "doing", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}}}}
	evidence := da.RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: repository, Coordinator: acceptancePrincipal, GrantReference: "grant-9", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{repository}, GrantRoles: []string{"maintainer"}, TaskCheckpoint: checkpoint, Workflow: workflowID, WorkflowEventID: workflowEvent, Generation: "g1"}
	snapshot := da.MagicWordSnapshot{Complete: true, Generation: "g1", Repository: repository, Evidence: evidence,
		Tasks:     []da.TaskPlanningRecord{{Reference: refs[0], State: protocol.TaskStateV3{ID: "task-9", Status: "Doing", StatusCategory: protocol.StatusStarted, WorkflowStateID: "doing"}, Checkpoint: checkpoint, Complete: true}},
		Workflows: []da.WorkflowPlanningRecord{{Scope: repository, Coordinate: workflowID, EventID: workflowEvent, Configuration: workflow, Completeness: indexstore.CompletenessComplete}}}
	decisions, err := da.PlanMagicWordActions(ctx, observation, refs, snapshot, da.MagicWordsConfig{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].Action == nil {
		t.Fatalf("decisions=%#v", decisions)
	}
	store, err := da.OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	resultID := strings.Repeat("5", 64)
	projected := &acceptanceSnapshot{evidence: evidence}
	submitter := &acceptanceSubmitter{resultID: resultID}
	config := da.AutomationConfig{ManifestRepository: repository, Relays: []string{"wss://relay.example"}, Coordinator: acceptancePrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: "automation.sqlite", AutomationPrincipal: acceptancePrincipal, GrantReference: "grant-9", SourceBindings: []da.SourceBinding{{Name: "forge", Source: "gitea", Reference: "primary"}}, RepositoryBindings: []da.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://code.example", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repository, CloneURLs: []string{"https://code.example/owner/repo.git"}, DefaultBranch: "main", PollingInterval: "1m"}}, Rules: []da.RuleConfig{{Name: "magic", SourceBinding: "forge", CLIOperation: "task-close", Method: "task/close"}}, MagicWords: da.MagicWordsConfig{Enabled: true}}
	runtime := da.Runtime{Config: config, Store: store, Snapshots: projected, Submitter: submitter}
	record, err := runtime.Execute(ctx, *decisions[0].Action)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionPublished || len(record.ACKOperationIDs) != 1 || record.ACKOperationIDs[0] != resultID || record.ResultingOperationID != "" || record.MaterializedEventID != "" {
		t.Fatalf("ACK changed authority: %+v", record)
	}
	projected.matching = true
	record, err = runtime.Retry(ctx, record.Action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionMaterialized || record.MaterializedEventID != resultID || submitter.submissions != 1 {
		t.Fatalf("exact operation was not the sole completion boundary: %+v submissions=%d", record, submitter.submissions)
	}
}
