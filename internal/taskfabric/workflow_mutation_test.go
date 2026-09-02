package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubWorkflowState struct {
	record indexstore.WorkflowConfigurationRecord
	found  bool
	err    error
	list   []indexstore.WorkflowConfigurationRecord
}

func (s *stubWorkflowState) LoadWorkflowConfiguration(context.Context, string, string) (indexstore.WorkflowConfigurationRecord, bool, error) {
	return s.record, s.found, s.err
}

func (s *stubWorkflowState) ListWorkflowConfigurations(context.Context, indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	return s.list, s.err
}

type workflowFixture struct {
	ownerKey    gonostr.SecretKey
	outsiderKey gonostr.SecretKey
	owner       string
	outsider    string
	repository  string
	policy      string
	policyEvent string
	team        string
	at          time.Time
	state       *stubWorkflowState
}

func newWorkflowFixture(t *testing.T) *workflowFixture {
	t.Helper()
	var owner, outsider gonostr.SecretKey
	owner[31], outsider[31] = 31, 32
	f := &workflowFixture{
		ownerKey: owner, outsiderKey: outsider,
		owner: owner.Public().Hex(), outsider: outsider.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubWorkflowState{},
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *workflowFixture) preparer() *WorkflowConfigurationMutationPreparer {
	return &WorkflowConfigurationMutationPreparer{State: f.state}
}

func (f *workflowFixture) configuration(team, previous string) protocol.WorkflowConfigurationV1 {
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository, Team: team,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"}},
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
		},
	}
}

func (f *workflowFixture) signedEvent(t *testing.T, configuration protocol.WorkflowConfigurationV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildWorkflowConfigurationEntityEvent(configuration, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *workflowFixture) request(event *gonostr.Event, expected string) WorkflowEntityPublishRequest {
	return WorkflowEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: strings.Repeat("1", 64), CommandSigner: event.PubKey.Hex(),
	}
}

func (f *workflowFixture) project(t *testing.T, event *gonostr.Event, configuration protocol.WorkflowConfigurationV1) {
	t.Helper()
	scope, err := configuration.Scope()
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.WorkflowConfigurationCoordinate(event.PubKey.Hex(), scope)
	if err != nil {
		t.Fatal(err)
	}
	f.state.record = indexstore.WorkflowConfigurationRecord{
		Key: indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: scope}, Coordinate: coordinate,
		Configuration: canonical, EventID: event.ID.Hex(), PreviousEventID: canonical.PreviousEventID,
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
		Completeness: indexstore.CompletenessComplete,
	}
	f.state.found = true
}

// TestWorkflowPublishIsByteIdenticalAndIdempotent is the item acceptance
// criterion: the preparer carries the caller's exact bytes, and re-submitting
// the identical event against its own projection is Unchanged rather than a
// conflict.
func TestWorkflowPublishIsByteIdenticalAndIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowFixture(t)
	configuration := f.configuration("", "")
	event := f.signedEvent(t, configuration, f.ownerKey, f.at)

	first, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(event, ""))
	if err != nil {
		t.Fatal(err)
	}
	if first.Unchanged || first.EntityEvent == nil || first.ResourceKind != ResourceKindWorkflowConfiguration {
		t.Fatalf("bundle=%+v", first)
	}
	if first.ResourceID != f.repository {
		t.Fatalf("resource id must be the workflow scope, got %q", first.ResourceID)
	}

	f.project(t, event, configuration)
	second, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(event, event.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Unchanged {
		t.Fatal("re-publishing the identical event must be unchanged")
	}
	firstBytes, err := json.Marshal(first.EntityEvent)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := json.Marshal(second.EntityEvent)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBytes) != string(submitted) || string(secondBytes) != string(submitted) {
		t.Fatal("the preparer must publish the caller's exact bytes")
	}
	var result map[string]any
	if err := json.Unmarshal(second.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["entity_event_id"] != event.ID.Hex() || result["scope"] != f.repository || result["unchanged"] != true {
		t.Fatalf("result=%v", result)
	}
}

func TestWorkflowPublishConcurrencyAndLineage(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowFixture(t)
	first := f.configuration("", "")
	firstEvent := f.signedEvent(t, first, f.ownerKey, f.at)
	f.project(t, firstEvent, first)

	next := f.configuration("", firstEvent.ID.Hex())
	next.States = append(next.States, protocol.WorkflowStateDefinition{ID: "done", Name: "Done", Category: protocol.StatusCompleted})
	nextEvent := f.signedEvent(t, next, f.ownerKey, f.at.Add(time.Minute))
	bundle, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(nextEvent, firstEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Unchanged {
		t.Fatal("a new revision is not unchanged")
	}

	var conflict *ConflictError
	if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(nextEvent, "")); !errors.As(err, &conflict) || conflict.Reason != "stale_projection" {
		t.Fatalf("missing expected_event_id must conflict, got %v", err)
	}

	orphan := f.configuration("", strings.Repeat("9", 64))
	orphanEvent := f.signedEvent(t, orphan, f.ownerKey, f.at.Add(time.Minute))
	if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(orphanEvent, firstEvent.ID.Hex())); !errors.As(err, &conflict) || conflict.Reason != "stale_revision" {
		t.Fatalf("a lineage claim that disagrees with the projection must conflict, got %v", err)
	}

	backdated := f.configuration("", firstEvent.ID.Hex())
	backdated.States = append(backdated.States, protocol.WorkflowStateDefinition{ID: "done", Name: "Done", Category: protocol.StatusCompleted})
	backdatedEvent := f.signedEvent(t, backdated, f.ownerKey, f.at.Add(-time.Minute))
	if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(backdatedEvent, firstEvent.ID.Hex())); !errors.As(err, &conflict) || conflict.Reason != "stale_timestamp" {
		t.Fatalf("a revision that could never win replaceable resolution must conflict, got %v", err)
	}

	regressed := f.configuration("", firstEvent.ID.Hex())
	regressed.States = regressed.States[:1]
	regressed.Transitions = nil
	regressedEvent := f.signedEvent(t, regressed, f.ownerKey, f.at.Add(time.Minute))
	if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(regressedEvent, firstEvent.ID.Hex())); err == nil {
		t.Fatal("removing a state that checkpoints already record must be refused")
	}
}

func TestWorkflowPublishFirstRevisionRefusesUnverifiablePredecessor(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowFixture(t)
	configuration := f.configuration("", strings.Repeat("8", 64))
	event := f.signedEvent(t, configuration, f.ownerKey, f.at)
	var conflict *ConflictError
	if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(event, "")); !errors.As(err, &conflict) || conflict.Reason != "unknown_previous_revision" {
		t.Fatalf("err=%v", err)
	}
}

func TestWorkflowPublishRefusesForgedAndMismatchedSubmissions(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowFixture(t)
	configuration := f.configuration(f.team, "")
	event := f.signedEvent(t, configuration, f.ownerKey, f.at)

	t.Run("command signer must equal entity signer", func(t *testing.T) {
		request := f.request(event, "")
		request.CommandSigner = f.outsider
		if _, err := f.preparer().PrepareWorkflowPublish(ctx, request); err == nil {
			t.Fatal("a caller must not submit another author's configuration")
		}
	})

	t.Run("repository must match the signed body", func(t *testing.T) {
		request := f.request(event, "")
		request.Repository = "30617:" + f.outsider + ":other"
		if _, err := f.preparer().PrepareWorkflowPublish(ctx, request); err == nil {
			t.Fatal("a mismatched repository must be refused")
		}
	})

	t.Run("tampered signature", func(t *testing.T) {
		forged := *event
		forged.Content = strings.Replace(forged.Content, "Backlog", "Backlogg", 1)
		request := f.request(&forged, "")
		if _, err := f.preparer().PrepareWorkflowPublish(ctx, request); err == nil {
			t.Fatal("a tampered event must be refused")
		}
	})

	t.Run("wrong entity type", func(t *testing.T) {
		other, err := nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
			AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
			RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
		}, f.at)
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Sign(f.ownerKey); err != nil {
			t.Fatal(err)
		}
		if _, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(other, "")); err == nil {
			t.Fatal("only a workflow configuration may be published here")
		}
	})
}

func TestWorkflowQueryEvidenceAndScope(t *testing.T) {
	ctx := context.Background()
	f := newWorkflowFixture(t)
	configuration := f.configuration(f.team, "")
	event := f.signedEvent(t, configuration, f.ownerKey, f.at)
	f.project(t, event, configuration)
	get, _ := methodDescriptor("workflow/get")

	t.Run("unavailable index refuses", func(t *testing.T) {
		handler := &Handler{}
		if _, err := handler.dispatchWorkflowQuery(ctx, get, map[string]any{"repo_addr": f.repository}, f.owner, nil, f.at); err == nil {
			t.Fatal("a handler with no workflow projection must refuse, not report an empty configuration")
		}
	})

	handler := &Handler{WorkflowConfigurations: f.state}
	result, err := handler.dispatchWorkflowQuery(ctx, get, map[string]any{"repo_addr": f.repository, "team": f.team}, f.owner, nil, f.at)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := result.(WorkflowConfigurationReadResult)
	if !ok || !read.Found || read.Scope != f.team || read.Configuration.EventID != event.ID.Hex() {
		t.Fatalf("result=%#v", result)
	}

	if _, err := handler.dispatchWorkflowQuery(ctx, get, map[string]any{
		"repo_addr": f.repository, "team": f.team, "scope": f.repository,
	}, f.owner, nil, f.at); err == nil {
		t.Fatal("a scope that disagrees with the team must be refused")
	}

	f.state.record.Completeness = indexstore.CompletenessPendingParents
	f.state.record.Reason = indexstore.ReasonAuthorizationUnresolved
	if _, err := handler.dispatchWorkflowQuery(ctx, get, map[string]any{"repo_addr": f.repository, "team": f.team}, f.owner, nil, f.at); err == nil {
		t.Fatal("incomplete evidence must be refused unless explicitly accepted")
	}
	if _, err := handler.dispatchWorkflowQuery(ctx, get, map[string]any{
		"repo_addr": f.repository, "team": f.team, "allow_incomplete": true,
	}, f.owner, nil, f.at); err != nil {
		t.Fatalf("qualified evidence may be accepted explicitly: %v", err)
	}
}

func TestWorkflowRegistryDescriptors(t *testing.T) {
	for operation, method := range map[string]string{
		"workflow-publish":          "workflow/publish",
		"workflow-get":              "workflow/get",
		"workflow-list":             "workflow/list",
		"workflow-check-transition": "workflow/check-transition",
	} {
		resolved, ok := MethodNameForCLIOperation(operation)
		if !ok || resolved != method {
			t.Fatalf("CLI operation %q resolves to %q (ok=%t)", operation, resolved, ok)
		}
		descriptor, found := methodDescriptor(method)
		if !found {
			t.Fatalf("method %q is not registered", method)
		}
		if descriptor.Resource != ResourceWorkflow {
			t.Fatalf("method %q resource=%q", method, descriptor.Resource)
		}
		if descriptor.OfflineQueue != OfflineQueueNever {
			t.Fatalf("method %q must never be offline-queueable", method)
		}
		if !CanonicalMethodName(method) {
			t.Fatalf("method %q must be a canonical grant scope", method)
		}
	}
	publish, _ := methodDescriptor("workflow/publish")
	if publish.Mutation != MutationWorkflowConfiguration {
		t.Fatalf("workflow/publish mutation=%q", publish.Mutation)
	}
	check, _ := methodDescriptor("workflow/check-transition")
	if check.Mutation != MutationNone {
		t.Fatalf("a transition check must publish nothing, got mutation %q", check.Mutation)
	}
}
