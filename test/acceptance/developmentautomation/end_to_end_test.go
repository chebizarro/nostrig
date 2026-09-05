package developmentautomation_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type relayOnlyAutomationSubmitter struct {
	principal string
	resultID  string
	refuse    bool
	failOnce  bool
	prepared  [][]byte
	published [][]byte
}

func (s *relayOnlyAutomationSubmitter) ResolvePrincipal(context.Context) (da.PrincipalIdentity, error) {
	if s.refuse {
		return da.PrincipalIdentity{}, errors.New("NIP-46 refused signing")
	}
	return da.PrincipalIdentity{Signer: s.principal, Root: s.principal}, nil
}
func (s *relayOnlyAutomationSubmitter) Prepare(_ context.Context, action da.PlannedAction) (da.PreparedArtifact, error) {
	if s.refuse {
		return da.PreparedArtifact{}, errors.New("NIP-46 refused signing")
	}
	inner := []byte("nip46-signed:" + action.ActionKey)
	wrap := []byte("nip59-wrap:" + action.ActionKey)
	s.prepared = append(s.prepared, append([]byte(nil), wrap...))
	return da.PreparedArtifact{CLIOperation: action.CLIOperation, InnerEventJSON: inner, GiftWrapEventJSON: wrap, RequestEventID: "request", PublishedEventID: "published", Recipient: s.principal, CorrelationID: "correlation"}, nil
}
func (s *relayOnlyAutomationSubmitter) Submit(_ context.Context, artifact da.PreparedArtifact) (da.Submission, error) {
	s.published = append(s.published, append([]byte(nil), artifact.GiftWrapEventJSON...))
	if s.failOnce {
		s.failOnce = false
		return da.Submission{Ambiguous: true}, errors.New("relay failed after possible acceptance")
	}
	return da.Submission{Accepted: 1, Acknowledged: true, AckEventID: "ack", OperationIDs: []string{s.resultID}}, nil
}

func TestRelayOnlyDevelopmentAutomationJourneyEndsInOneParentSuggestion(t *testing.T) {
	ctx := context.Background()
	repo := "30617:" + acceptancePrincipal + ":repo"
	parentRevision, childRevision, operationID, noteID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	workflowID, workflowRevision := "30910:"+acceptancePrincipal+":workflow", strings.Repeat("6", 64)
	commitSHA := strings.Repeat("7", 40)
	landing := da.LandingObservation{RepositoryBinding: "primary", Repository: repo, Provider: "gitea+nip34", CommitSHA: commitSHA, DefaultBranch: "main", DefaultBranchLanded: true,
		PullRequest: &da.ForgePullRequest{Number: 6, Body: "Fixes MANIFEST-6\n> Fixes MANIFEST-6\n```\nFixes MANIFEST-6\n```", BaseBranch: "main", Merged: true, MergedAt: time.Unix(20, 0)},
		CI:          []da.CIObservation{{Repository: repo, CommitSHA: commitSHA, Context: "build", Provider: "gitea", ProviderRevision: "1", RevisionTimestamp: 1, State: da.CISuccess, EvidenceID: "gitea-status"}, {Repository: repo, CommitSHA: commitSHA, Context: "test", Provider: "nip34", ProviderRevision: strings.Repeat("8", 64), RevisionTimestamp: 2, State: da.CISuccess, EvidenceID: "nip34-status"}}}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := da.Observation{LogicalKey: da.LogicalCommitKey("primary", commitSHA), Reference: da.SourceReference{Binding: "primary", ExternalID: "pr:6", Revision: "merged-r1", Digest: "merged-r1"}, Origins: []da.ObservationOrigin{{Source: "gitea", ExternalID: "pr:6", Revision: "gitea-r1"}, {Source: "nip34", ExternalID: strings.Repeat("9", 64), Revision: strings.Repeat("9", 64)}}, Payload: payload}
	workflow := protocol.WorkflowConfigurationV1{Repository: repo, States: []protocol.WorkflowStateDefinition{{ID: "doing", Name: "Doing", Category: protocol.StatusStarted}, {ID: "done", Name: "Done", Category: protocol.StatusCompleted}}, Transitions: []protocol.WorkflowTransition{{FromStateID: "doing", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}}}}
	closeEvidence := da.RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: repo, Coordinator: acceptancePrincipal, PolicyEventID: strings.Repeat("e", 64), GrantReference: "grant", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{repo}, GrantRoles: []string{"maintainer"}, TaskCheckpoint: childRevision, Workflow: workflowID, WorkflowEventID: workflowRevision, Generation: "generation"}
	planningSnapshot := da.MagicWordSnapshot{Complete: true, Generation: "generation", Repository: repo, ConfiguredCoordinator: acceptancePrincipal, ConfiguredPrincipal: acceptancePrincipal, ConfiguredGrantReference: "grant", Tasks: []da.TaskPlanningRecord{{Reference: da.TaskReference{CanonicalTaskID: "child", CertifiedAlias: "MANIFEST-6"}, State: protocol.TaskStateV3{ID: "child", ParentID: "parent", Status: "Doing", StatusCategory: protocol.StatusStarted, WorkflowStateID: "doing"}, Checkpoint: childRevision, Complete: true, Evidence: closeEvidence, EvidenceByMethod: map[string]da.RepositoryEvidence{"task/close": closeEvidence}}}, Workflows: []da.WorkflowPlanningRecord{{Scope: repo, Coordinate: workflowID, EventID: workflowRevision, Configuration: workflow, Completeness: indexstore.CompletenessComplete}}}
	magic, err := da.PlanMagicWordActions(ctx, observation, []da.TaskReference{{CanonicalTaskID: "child", CertifiedAlias: "MANIFEST-6"}}, planningSnapshot, da.MagicWordsConfig{Enabled: true})
	if err != nil || len(magic) != 1 || magic[0].Action == nil {
		t.Fatalf("magic decisions=%#v err=%v", magic, err)
	}
	ciRule := da.CITransitionRule{RequiredContexts: []string{"build", "test"}, Conclusion: da.CIConclusionSuccess, TargetStateID: "done", RequireDefaultBranch: true, RequireMergedPR: true}
	ci := da.AggregateCI(da.CICommit{Repository: repo, SHA: commitSHA}, ciRule.RequiredContexts, landing.CI)
	ciDecision, err := da.PlanCITransition(ctx, observation, ci, planningSnapshot, ciRule)
	if err != nil || ciDecision.Action == nil {
		t.Fatalf("CI decision=%#v err=%v", ciDecision, err)
	}
	if magic[0].Action.Method != "task/close" || ciDecision.Action.Method != "task/close" {
		t.Fatal("merge and complete CI did not produce ordinary lifecycle commands")
	}

	evidence := da.RepositoryEvidence{Complete: true, Repository: repo, Coordinator: acceptancePrincipal, PolicyEventID: strings.Repeat("e", 64), GrantReference: "grant", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/note-add", "task/get"}, GrantRepositories: []string{repo}, GrantRoles: []string{"maintainer"}, TaskCheckpoint: parentRevision}
	parent := da.TaskPlanningRecord{State: protocol.TaskStateV3{ID: "parent", Status: "Doing", StatusCategory: protocol.StatusStarted}, Checkpoint: parentRevision, Complete: true, EvidenceByMethod: map[string]da.RepositoryEvidence{"task/note-add": evidence}}
	parent.EvidenceByMethod["task/get"] = evidence
	child := da.TaskPlanningRecord{State: protocol.TaskStateV3{ID: "child", ParentID: "parent", Status: "Done", StatusCategory: protocol.StatusCompleted}, Checkpoint: childRevision, Complete: true, EvidenceByMethod: map[string]da.RepositoryEvidence{"task/get": evidence}}
	trigger := da.ActionRecord{Action: *ciDecision.Action, State: da.ActionMaterialized, MaterializedEventID: operationID}
	snapshot := da.ParentPlanningSnapshot{Complete: true, Generation: "generation", Repository: repo, ConfiguredCoordinator: acceptancePrincipal, ConfiguredPrincipal: acceptancePrincipal, ConfiguredGrantReference: "grant", TriggeredChild: child, TriggeredChildFound: true, TriggeredChildReadable: true, Parent: parent, ParentFound: true, ParentReadable: true, Children: []da.TaskPlanningRecord{child}, ChildrenComplete: true, ChildrenReadable: true}
	decision, err := da.PlanParentSuggestion(ctx, trigger, snapshot)
	if err != nil || decision.Action == nil {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	if decision.Action.Method != "task/note-add" || decision.Action.Params["task_id"] != "parent" {
		t.Fatalf("automation attempted a parent transition: %#v", decision.Action)
	}

	store, err := da.OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	projection := &acceptanceSnapshot{evidence: evidence}
	signer := &relayOnlyAutomationSubmitter{principal: acceptancePrincipal, resultID: noteID, failOnce: true}
	config := da.AutomationConfig{ManifestRepository: repo, Relays: []string{"wss://fake-relay.invalid"}, Coordinator: acceptancePrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: "automation.sqlite", AutomationPrincipal: acceptancePrincipal, GrantReference: "grant", SourceBindings: []da.SourceBinding{{Name: "gitea-and-nip34", Source: "gitea", Reference: "primary"}}, RepositoryBindings: []da.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://fake-gitea.invalid", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repo, CloneURLs: []string{"https://fake-gitea.invalid/owner/repo.git"}, DefaultBranch: "main", PollingInterval: "1m"}}, ParentSuggestions: da.ParentSuggestionsConfig{Enabled: true}}
	runtime := da.Runtime{Config: config, Store: store, Snapshots: projection, Submitter: signer}
	record, err := runtime.Execute(ctx, *decision.Action)
	if err == nil || record.State != da.ActionPublished || record.MaterializedEventID != "" {
		t.Fatalf("ambiguous relay publication was not preserved: record=%+v err=%v", record, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := da.OpenSQLite(ctx, store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	runtime.Store = reopened
	record, err = runtime.Retry(ctx, record.Action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionPublished || record.MaterializedEventID != "" {
		t.Fatalf("ACK became authoritative: %+v", record)
	}
	if len(signer.prepared) != 1 || len(signer.published) != 2 || string(signer.published[0]) != string(signer.published[1]) {
		t.Fatalf("restart did not republish exact stored bytes: prepares=%d publishes=%d", len(signer.prepared), len(signer.published))
	}
	projection.matching = true
	projection.evidence.TaskCheckpoint = "parent-checkpoint-after-note-fold"
	record, err = runtime.Retry(ctx, record.Action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != da.ActionMaterialized || record.MaterializedEventID != noteID || len(signer.prepared) != 1 || len(signer.published) != 2 {
		t.Fatalf("record=%+v prepares=%d publishes=%d", record, len(signer.prepared), len(signer.published))
	}

	snapshot.Notes = []da.MaterializedParentNote{{OperationID: noteID, Body: decision.Action.Params["body"].(string)}}
	dedup, err := da.PlanParentSuggestion(ctx, trigger, snapshot)
	if err != nil || dedup.Suppression != da.SuppressionParentAlreadySuggested {
		t.Fatalf("dedup=%#v err=%v", dedup, err)
	}
	if parent.State.StatusCategory != protocol.StatusStarted {
		t.Fatal("parent state changed automatically")
	}
}

func TestRelayOnlyAutomationNIP46RefusalSignsNothing(t *testing.T) {
	signer := &relayOnlyAutomationSubmitter{principal: acceptancePrincipal, refuse: true}
	if _, err := signer.ResolvePrincipal(context.Background()); err == nil || len(signer.prepared) != 0 || len(signer.published) != 0 {
		t.Fatal("NIP-46 refusal was not fail closed")
	}
}
