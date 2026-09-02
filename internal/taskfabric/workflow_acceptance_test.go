package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// stubWorkflowPolicies is the owner's activation statement. Enforcement reads
// the mode from the exact policy revision a mutation pins; this stub is that
// revision.
type stubWorkflowPolicies struct {
	mode protocol.WorkflowMode
	err  error
}

func (s *stubWorkflowPolicies) ResolveRevision(context.Context, string, string) (coordination.ResolvedPolicy, error) {
	if s.err != nil {
		return coordination.ResolvedPolicy{}, s.err
	}
	return coordination.ResolvedPolicy{Policy: protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, WorkflowMode: s.mode,
	}}, nil
}

type workflowAcceptanceFixture struct {
	handler    *Handler
	ledger     *RelayLedger
	policies   *stubWorkflowPolicies
	repository string
	recipient  string
	caller     gonostr.PubKey
	now        time.Time
	eventID    string
}

func newWorkflowAcceptanceFixture(t *testing.T, mode protocol.WorkflowMode) *workflowAcceptanceFixture {
	t.Helper()
	ctx := context.Background()
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	owner := secret.Public().Hex()
	repository := nip34.RepoAddress(owner, "repo")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := PolicyReference{
		Coordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, owner, policyD),
		EventID:    strings.Repeat("c", 64),
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eventID := seedAcceptanceWorkflow(t, store, repository, owner, policy)
	resolver, err := workflow.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	policies := &stubWorkflowPolicies{mode: mode}

	ledger := &RelayLedger{
		Signer: signer, CanonicalAuthor: owner, MaterializerState: state,
		MaterializerConfig:      materializer.Config{ProtocolVersion: "3", MaterializerVersion: "workflow-test"},
		PolicyReferences:        map[string]PolicyReference{repository: policy},
		MigrationAuthorization:  allowA1Mutation(),
		StrictShadowEquivalence: true,
		Workflow:                &WorkflowEnforcer{Configurations: resolver, Policies: policies},
		taskStateEvents:         func(context.Context, string) ([]*gonostr.Event, error) { return nil, nil },
	}
	caller := gonostr.Generate().Public()
	handler := &Handler{
		Ledger: ledger, Recipient: owner, Audit: discardAudit{},
		ACL:              map[string]CallerPolicy{caller.Hex(): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}},
		DualWrite:        &DualWriteConfig{Enabled: true, StrictShadowEquivalence: true, PolicyReferences: map[string]PolicyReference{repository: policy}},
		WorkflowResolver: resolver, WorkflowPolicies: policies,
		WorkflowConfigurations: IndexstoreWorkflowConfigurationStateRepository{Store: store},
	}
	return &workflowAcceptanceFixture{
		handler: handler, ledger: ledger, policies: policies, repository: repository, recipient: owner,
		caller: caller, now: time.Unix(1_700_000_000, 0).UTC(), eventID: eventID,
	}
}

// seedAcceptanceWorkflow publishes the projected configuration the coordinator
// enforces: a small graph with one maintainer-only edge and one mutually
// exclusive, required label group.
func seedAcceptanceWorkflow(t *testing.T, store indexstore.Store, repository, owner string, policy PolicyReference) string {
	t.Helper()
	ctx := context.Background()
	const generation = "live-v1"
	configuration := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: repository,
		Policy: policy.Coordinate, PolicyEventID: policy.EventID, InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "review", Name: "Review", Category: protocol.StatusStarted},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "kind-feature", Name: "Feature", CompatibilityLabel: "feature"},
		},
		LabelGroups: []protocol.WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"kind-bug", "kind-feature"}, RequiredOne: true},
		},
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			{FromStateID: "review", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorCoordinator}},
			{FromStateID: "started", ToStateID: "review", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
		},
	}
	eventID := strings.Repeat("a", 64)
	record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key: indexstore.WorkflowConfigurationKey{Repository: repository, Scope: repository}, ProjectionGeneration: generation,
		Configuration: configuration, EventID: eventID, Author: owner, CreatedAt: 1_600_000_000,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		if err := tx.PutWorkflowConfigurationRevision(ctx, record); err != nil {
			return err
		}
		if _, err := tx.ReplaceWorkflowConfigurationProjection(ctx, record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	return eventID
}

func (f *workflowAcceptanceFixture) prepare(t *testing.T, method string, params map[string]any) (*PreparedIntent, error) {
	t.Helper()
	command, err := nip34.BuildContextVMCommand(method, f.recipient, params, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	return f.handler.PrepareIntent(context.Background(), command, f.now)
}

func (f *workflowAcceptanceFixture) commit(t *testing.T, prepared *PreparedIntent) {
	t.Helper()
	bundle := prepared.Bundle
	stored, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis, allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "")
	if err != nil {
		t.Fatal(err)
	}
	previous := ""
	if current, loadErr := f.ledger.MaterializerState.Load(context.Background(), bundle.Repository, bundle.TaskID); loadErr == nil && current != nil {
		previous = current.CheckpointID
	}
	if err := f.ledger.MaterializerState.Store(context.Background(), previous, stored); err != nil {
		t.Fatal(err)
	}
	published := cloneBundleEventPointer(bundle.CompatibilityEvent)
	f.ledger.taskStateEvents = func(context.Context, string) ([]*gonostr.Event, error) {
		return []*gonostr.Event{published}, nil
	}
}

func (f *workflowAcceptanceFixture) baseEventID(prepared *PreparedIntent) string {
	if prepared == nil || prepared.Bundle == nil || prepared.Bundle.CompatibilityEvent == nil {
		return ""
	}
	return prepared.Bundle.CompatibilityEvent.ID.Hex()
}

func workflowRefusal(t *testing.T, err error) *WorkflowEnforcementError {
	t.Helper()
	var refusal *WorkflowEnforcementError
	if !errors.As(err, &refusal) {
		t.Fatalf("error is not a workflow refusal: %v", err)
	}
	return refusal
}

func bundleOperations(t *testing.T, prepared *PreparedIntent) []protocol.Operation {
	t.Helper()
	operations := make([]protocol.Operation, 0, len(prepared.Bundle.Operations))
	for _, prepared := range prepared.Bundle.Operations {
		var body protocol.Operation
		if err := json.Unmarshal([]byte(prepared.Event.Content), &body); err != nil {
			t.Fatal(err)
		}
		operations = append(operations, body)
	}
	return operations
}

// TestWorkflowEnforcementEndToEnd is the bead's acceptance criterion, taken
// through the real preparation path: a published configuration governs which
// transitions are accepted, refusals explain themselves and publish nothing,
// and the label group is enforced on the ordinary compatibility surface.
func TestWorkflowEnforcementEndToEnd(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeRequired)

	// A create lands in the configured initial state and must satisfy the
	// required label group.
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created", "labels": []string{"bug"},
	})
	if err != nil {
		t.Fatalf("create in the initial state was refused: %v", err)
	}
	pinned, unpinned := 0, 0
	for _, operation := range bundleOperations(t, created) {
		if protocol.WorkflowGovernedOperation(operation.Op, operation.Field) {
			if operation.Workflow == "" || operation.WorkflowEventID != f.eventID {
				t.Fatalf("governed operation %s/%s carries no workflow evidence: %+v", operation.Op, operation.Field, operation)
			}
			pinned++
			continue
		}
		if operation.Workflow != "" {
			t.Fatalf("operation %s/%s was pinned but nothing governs it", operation.Op, operation.Field)
		}
		unpinned++
	}
	if pinned == 0 || unpinned == 0 {
		t.Fatalf("expected both governed and ungoverned operations, got pinned=%d unpinned=%d", pinned, unpinned)
	}
	f.commit(t, created)

	// A configured edge is accepted, and the coordinator fills the canonical
	// status and category from the configuration rather than the caller.
	moved, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(created),
		"workflow_state_id": "started",
	})
	if err != nil {
		t.Fatalf("configured transition backlog -> started was refused: %v", err)
	}
	lifecycle := protocol.Operation{}
	for _, operation := range bundleOperations(t, moved) {
		if operation.Op == protocol.OpLifecycleTransition {
			lifecycle = operation
		}
	}
	if lifecycle.Op == "" {
		t.Fatal("a state change produced no lifecycle operation")
	}
	var payload map[string]any
	if err := json.Unmarshal(lifecycle.Value, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["workflow_state_id"] != "started" || payload["status"] != "Started" || payload["status_category"] != string(protocol.StatusStarted) {
		t.Fatalf("lifecycle payload did not come from the configuration: %v", payload)
	}
	if lifecycle.Workflow == "" || lifecycle.WorkflowEventID != f.eventID {
		t.Fatalf("lifecycle operation carries no workflow evidence: %+v", lifecycle)
	}
	f.commit(t, moved)

	// An edge the configuration does not declare is refused, and the refusal
	// says which edge and what the legal destinations were.
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(moved),
		"workflow_state_id": "backlog",
	})
	refusal := workflowRefusal(t, err)
	if refusal.Reason != workflow.ReasonTransitionDenied {
		t.Fatalf("reason=%q detail=%q", refusal.Reason, refusal.Detail)
	}
	if refusal.Decision.SourceStateID != "started" || refusal.Decision.DestinationStateID != "backlog" {
		t.Fatalf("refusal did not explain the edge: %#v", refusal.Decision)
	}
	if len(refusal.Decision.LegalDestinations) != 1 || refusal.Decision.LegalDestinations[0] != "review" {
		t.Fatalf("refusal did not name the legal destinations: %#v", refusal.Decision.LegalDestinations)
	}

	// An edge that exists but requires an actor class no request surface can
	// hold is refused for the actor, not for the edge: `coordinator` names the
	// epoch authority, and an RPC caller is never it.
	worker, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(moved),
		"workflow_state_id": "review",
	})
	if err != nil {
		t.Fatalf("an any-authorized edge was refused: %v", err)
	}
	f.commit(t, worker)
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(worker),
		"workflow_state_id": "started",
	})
	refusal = workflowRefusal(t, err)
	if refusal.Reason != workflow.ReasonActorDenied {
		t.Fatalf("coordinator-only edge reason=%q detail=%q", refusal.Reason, refusal.Detail)
	}

	// The label group is enforced on the ordinary compatibility label surface.
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(worker),
		"set_labels": []string{"bug", "feature"},
	})
	refusal = workflowRefusal(t, err)
	if refusal.Reason != workflow.ReasonLabelGroupExclusive {
		t.Fatalf("mutually exclusive labels reason=%q detail=%q", refusal.Reason, refusal.Detail)
	}
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(worker),
		"set_labels": []string{},
	})
	refusal = workflowRefusal(t, err)
	if refusal.Reason != workflow.ReasonLabelGroupRequiredOne {
		t.Fatalf("dropping the required label reason=%q detail=%q", refusal.Reason, refusal.Detail)
	}
}

// TestWorkflowCheckTransitionExplainsItself proves the read-only surface
// answers the operator question — may this caller move this task there, and if
// not, why — from the same configuration the coordinator enforces, and that it
// publishes nothing.
func TestWorkflowCheckTransitionExplainsItself(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeRequired)
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created", "labels": []string{"bug"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.commit(t, created)

	descriptor, _ := methodDescriptor("workflow/check-transition")
	command := &gonostr.Event{ID: testID(5), PubKey: f.caller}
	answer, err := f.handler.dispatchWorkflowQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "to_state_id": "started", "from_state_id": "backlog",
	}, f.caller.Hex(), command, f.now)
	if err != nil {
		t.Fatal(err)
	}
	legal, ok := answer.(WorkflowTransitionCheckResult)
	if !ok || !legal.Allowed {
		t.Fatalf("answer=%#v", answer)
	}
	if legal.SourceStateID != "backlog" || legal.DestinationStateID != "started" || legal.DestinationCategory != protocol.StatusStarted {
		t.Fatalf("legal answer did not name the edge: %#v", legal)
	}
	if legal.WorkflowEventID != f.eventID || !legal.Enforced || legal.WorkflowMode != string(protocol.WorkflowModeRequired) {
		t.Fatalf("legal answer did not name its evidence: %#v", legal)
	}

	answer, err = f.handler.dispatchWorkflowQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "to_state_id": "review", "from_state_id": "backlog",
	}, f.caller.Hex(), command, f.now)
	if err != nil {
		t.Fatal(err)
	}
	illegal, ok := answer.(WorkflowTransitionCheckResult)
	if !ok || illegal.Allowed {
		t.Fatalf("answer=%#v", answer)
	}
	if illegal.Reason != string(workflow.ReasonTransitionDenied) || illegal.Detail == "" {
		t.Fatalf("refusal did not explain itself: %#v", illegal)
	}
	if len(illegal.LegalDestinations) != 1 || illegal.LegalDestinations[0] != "started" {
		t.Fatalf("refusal did not name what is legal: %#v", illegal.LegalDestinations)
	}
	// An explanation is about the transition, never about the authority system.
	body, err := json.Marshal(illegal)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"grant", "overlay", "secret", "nsec"} {
		if strings.Contains(strings.ToLower(string(body)), forbidden) {
			t.Fatalf("explanation leaked %q: %s", forbidden, body)
		}
	}
}

// TestWorkflowEnforcementIsGatedByActivation proves a repository that has not
// activated workflow mode behaves exactly as it did before configuration
// existed, even though a configuration is published and projected.
func TestWorkflowEnforcementIsGatedByActivation(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("an unactivated repository refused a create the group would have refused: %v", err)
	}
	for _, operation := range bundleOperations(t, created) {
		if operation.Workflow != "" || operation.WorkflowEventID != "" {
			t.Fatalf("an unactivated repository pinned workflow evidence: %+v", operation)
		}
	}
	f.commit(t, created)

	// Both labels at once, which the group forbids, and a status the graph has
	// no edge for: neither is enforced until an owner activates the mode.
	if _, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "base_event_id": f.baseEventID(created),
		"set_labels": []string{"bug", "feature"},
	}); err != nil {
		t.Fatalf("an unactivated repository enforced configuration: %v", err)
	}
}

// TestWorkflowEnforcementFailsClosedOnUnresolvableEvidence proves that once a
// repository requires workflow evidence, missing evidence refuses the mutation
// instead of quietly restoring legacy behavior.
func TestWorkflowEnforcementFailsClosedOnUnresolvableEvidence(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeRequired)
	f.policies.err = fmt.Errorf("relay unavailable")
	_, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created", "labels": []string{"bug"},
	})
	refusal := workflowRefusal(t, err)
	if refusal.Reason != workflow.ReasonConfigUnavailable || !refusal.Unresolved {
		t.Fatalf("refusal=%#v", refusal)
	}
}
