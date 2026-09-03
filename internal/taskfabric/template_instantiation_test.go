package taskfabric

import (
	"context"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
	"github.com/chebizarro/nostrig/internal/workflow"
)

type stubWorkflowResolver struct {
	decision workflow.ResolutionDecision
	err      error
	request  workflow.ResolutionRequest
}

func (s *stubWorkflowResolver) ResolveCurrent(_ context.Context, request workflow.ResolutionRequest) (workflow.ResolutionDecision, error) {
	s.request = request
	return s.decision, s.err
}

type stubPolicyModes struct {
	resolved coordination.ResolvedPolicy
	err      error
}

func (s *stubPolicyModes) ResolveRevision(context.Context, string, string) (coordination.ResolvedPolicy, error) {
	return s.resolved, s.err
}

type stubScopeResolver struct {
	projects tasktemplate.ScopeFacts
	cycles   tasktemplate.ScopeFacts
}

func (s stubScopeResolver) ResolveProjects(context.Context, string, []string) (tasktemplate.ScopeFacts, error) {
	return s.projects, nil
}

func (s stubScopeResolver) ResolveCycles(context.Context, string, []string) (tasktemplate.ScopeFacts, error) {
	return s.cycles, nil
}

// instantiationFixture wires a template revision, a workflow revision, and a
// policy whose workflow_mode decides whether enforcement applies.
type instantiationFixture struct {
	*templateFixture
	workflows  *stubWorkflowResolver
	policies   *stubPolicyModes
	event      string
	coordinate string
}

func newInstantiationFixture(t *testing.T, mutate func(*protocol.TemplateV1)) *instantiationFixture {
	t.Helper()
	f := newTemplateFixture(t)
	payload := f.template("", "", "Weekly report")
	if mutate != nil {
		mutate(&payload)
	}
	event := f.signedTemplate(t, payload, f.ownerKey, f.at)
	f.project(t, event, payload)
	coordinate, err := protocol.TemplateCoordinate(f.owner, f.repository, payload.TemplateID)
	if err != nil {
		t.Fatal(err)
	}

	configuration := f.configuration("", "")
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key:           indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: f.repository},
		Configuration: canonical, EventID: f.policyEvent, Author: f.owner,
		CreatedAt: f.at.Unix(), Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &instantiationFixture{
		templateFixture: f,
		workflows: &stubWorkflowResolver{decision: workflow.ResolutionDecision{
			Resolution: indexstore.AuthorizationAllowed, Record: record,
		}},
		policies:   &stubPolicyModes{resolved: requiredWorkflowPolicy(f.repository)},
		event:      event.ID.Hex(),
		coordinate: coordinate,
	}
}

func requiredWorkflowPolicy(repository string) coordination.ResolvedPolicy {
	mode := protocol.WorkflowModeRequired
	return coordination.ResolvedPolicy{
		Repository: repository,
		Policy: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, WorkflowMode: mode,
		},
	}
}

func (f *instantiationFixture) instantiator() *TemplateInstantiator {
	return &TemplateInstantiator{
		Templates: f.templates, Workflows: f.workflows, Policies: f.policies,
		Scopes: stubScopeResolver{
			projects: tasktemplate.ScopeFacts{Complete: true},
			cycles:   tasktemplate.ScopeFacts{Complete: true},
		},
	}
}

func (f *instantiationFixture) request() TemplateInstantiationRequest {
	return TemplateInstantiationRequest{
		Repository: f.repository, TemplateRef: f.coordinate, TemplateEventID: f.event,
		Policy: PolicyReference{Coordinate: f.policy, EventID: f.policyEvent},
	}
}

// The happy path: an exact revision resolves and its values are validated
// against the workflow revision in force now, not against whatever was true
// when the template was signed.
func TestTemplateInstantiationValidatesAgainstTheCurrentWorkflow(t *testing.T) {
	ctx := context.Background()
	f := newInstantiationFixture(t, nil)
	result, err := f.instantiator().InstantiateIssue(ctx, f.request())
	if err != nil {
		t.Fatal(err)
	}
	if result.Title != "Weekly report" || result.WorkflowStateID != "backlog" {
		t.Fatalf("result=%+v", result)
	}
	if result.Evidence.WorkflowEventID != f.policyEvent {
		t.Fatalf("evidence must name the exact workflow revision it checked: %+v", result.Evidence)
	}
	coordinate, eventID, err := protocol.ParseTemplateTaskReferenceV1(result.TemplateReference)
	if err != nil || coordinate != f.coordinate || eventID != f.event {
		t.Fatalf("provenance=%q err=%v", result.TemplateReference, err)
	}
	// The configuration is resolved for the template's own scope, so a
	// team-scoped template is never checked against the repository's rules.
	if f.workflows.request.Team != "" || f.workflows.request.Repository != f.repository {
		t.Fatalf("resolution request=%#v", f.workflows.request)
	}
}

// This is the decision the whole adapter exists to implement. A template
// naming a state that a later workflow revision disabled was perfectly valid
// when it was published, and is refused now -- which is only possible because
// the check happens at instantiation.
func TestTemplateInstantiationRefusesAStateDisabledAfterPublication(t *testing.T) {
	ctx := context.Background()
	f := newInstantiationFixture(t, func(p *protocol.TemplateV1) { p.Issue.WorkflowStateID = "started" })

	// The template published cleanly: `started` existed and was enabled.
	if _, err := f.instantiator().InstantiateIssue(ctx, f.request()); err != nil {
		t.Fatalf("the template was valid when published: %v", err)
	}

	// A later workflow revision disables it. Nothing about the template's
	// signed bytes changed, and nothing could: it is the evidence in force that
	// moved.
	configuration := f.configuration("", "")
	configuration.States = []protocol.WorkflowStateDefinition{
		{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		{ID: "started", Name: "Started", Category: protocol.StatusStarted, Disabled: true},
	}
	// Retiring a state retires the edges into it too: a configuration may not
	// keep a transition whose destination is disabled.
	configuration.Transitions = nil
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key:           indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: f.repository},
		Configuration: canonical, EventID: f.policyEvent, Author: f.owner,
		CreatedAt: f.at.Unix(), Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.workflows.decision = workflow.ResolutionDecision{Resolution: indexstore.AuthorizationAllowed, Record: record}

	_, err = f.instantiator().InstantiateIssue(ctx, f.request())
	if tasktemplate.RefusalReason(err) != tasktemplate.ReasonStateDisabled {
		t.Fatalf("err=%v want %s", err, tasktemplate.ReasonStateDisabled)
	}
}

// Missing or qualified workflow evidence fails closed. "I cannot tell whether
// this state is enabled" is never read as "it is".
func TestTemplateInstantiationFailsClosedOnWorkflowEvidence(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		decision workflow.ResolutionDecision
		reason   string
	}{
		"no configuration under required mode": {
			decision: workflow.ResolutionDecision{Resolution: indexstore.AuthorizationDenied, Detail: "none published"},
			reason:   tasktemplate.ReasonWorkflowUnavailable,
		},
		"qualified projection": {
			decision: workflow.ResolutionDecision{Resolution: indexstore.AuthorizationUnresolved, Detail: "predecessor pending"},
			reason:   tasktemplate.ReasonWorkflowIncomplete,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			f := newInstantiationFixture(t, nil)
			f.workflows.decision = test.decision
			_, err := f.instantiator().InstantiateIssue(ctx, f.request())
			if tasktemplate.RefusalReason(err) != test.reason {
				t.Fatalf("err=%v want %s", err, test.reason)
			}
		})
	}

	// An unreadable policy revision means the activation statement itself is
	// unknown, which is not the same as enforcement being off.
	f := newInstantiationFixture(t, nil)
	f.policies.err = context.DeadlineExceeded
	_, err := f.instantiator().InstantiateIssue(ctx, f.request())
	if tasktemplate.RefusalReason(err) != tasktemplate.ReasonWorkflowIncomplete {
		t.Fatalf("err=%v", err)
	}
}

// A repository that has not activated workflow enforcement behaves exactly as
// it did before configurable workflows existed.
func TestTemplateInstantiationWithoutWorkflowEnforcement(t *testing.T) {
	ctx := context.Background()
	f := newInstantiationFixture(t, func(p *protocol.TemplateV1) {
		p.Issue.WorkflowStateID = "anything-goes"
		p.Issue.LabelIDs = nil
	})
	f.policies.resolved = coordination.ResolvedPolicy{
		Repository: f.repository,
		Policy:     protocol.RepositoryPolicy{Schema: protocol.SchemaRepositoryPolicyV1},
	}
	f.workflows.decision = workflow.ResolutionDecision{
		Resolution: indexstore.AuthorizationDenied, Detail: "no workflow configuration is projected for this scope",
	}
	result, err := f.instantiator().InstantiateIssue(ctx, f.request())
	if err != nil {
		t.Fatal(err)
	}
	if result.WorkflowStateID != "anything-goes" || result.Evidence.WorkflowEventID != "" {
		t.Fatalf("result=%+v", result)
	}
}

// An exact pin resolves exactly, or not at all. There is no path through this
// resolver that answers from the current revision.
func TestTemplateInstantiationResolvesOnlyTheExactRevision(t *testing.T) {
	ctx := context.Background()
	f := newInstantiationFixture(t, nil)

	t.Run("unknown revision is unresolved", func(t *testing.T) {
		request := f.request()
		request.TemplateEventID = "0000000000000000000000000000000000000000000000000000000000000000"
		_, err := f.instantiator().InstantiateIssue(ctx, request)
		if tasktemplate.RefusalReason(err) != tasktemplate.ReasonTemplateUnresolved {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("a revision of another template is not a substitute", func(t *testing.T) {
		other := f.template("", "", "Other")
		other.TemplateID = "bug-triage"
		otherEvent := f.signedTemplate(t, other, f.ownerKey, f.at.Add(time.Minute))
		f.templates.revisions[otherEvent.ID.Hex()] = f.record(t, otherEvent, other)

		request := f.request()
		request.TemplateEventID = otherEvent.ID.Hex()
		_, err := f.instantiator().InstantiateIssue(ctx, request)
		if tasktemplate.RefusalReason(err) != tasktemplate.ReasonTemplateUnresolved {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("a qualified revision is unproven", func(t *testing.T) {
		record := f.templates.revisions[f.event]
		record.Completeness = indexstore.CompletenessPendingParents
		record.Reason = indexstore.ReasonMissingParent
		f.templates.revisions[f.event] = record
		t.Cleanup(func() {
			record.Completeness, record.Reason = indexstore.CompletenessComplete, ""
			f.templates.revisions[f.event] = record
		})
		_, err := f.instantiator().InstantiateIssue(ctx, f.request())
		if tasktemplate.RefusalReason(err) != tasktemplate.ReasonTemplateIncomplete {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("a coordinate alone is refused", func(t *testing.T) {
		request := f.request()
		request.TemplateEventID = ""
		if _, err := f.instantiator().InstantiateIssue(ctx, request); err == nil {
			t.Fatal("a reference without an exact event id must be refused")
		}
	})
}

// Project and cycle references are proven against the index, and unproven
// evidence refuses rather than being read as absence.
func TestTemplateInstantiationProvesScopeReferences(t *testing.T) {
	ctx := context.Background()
	f := newInstantiationFixture(t, nil)
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "platform")
	if err != nil {
		t.Fatal(err)
	}
	instantiator := f.instantiator()
	instantiator.Scopes = stubScopeResolver{
		projects: tasktemplate.ScopeFacts{Complete: true},
		cycles:   tasktemplate.ScopeFacts{Complete: true},
	}
	request := f.request()
	request.Overrides.ProjectIDs = &[]string{coordinate}
	if _, err := instantiator.InstantiateIssue(ctx, request); tasktemplate.RefusalReason(err) != tasktemplate.ReasonProjectUnknown {
		t.Fatalf("err=%v", err)
	}

	instantiator.Scopes = stubScopeResolver{
		projects: tasktemplate.ScopeFacts{Reason: "coverage gap"},
		cycles:   tasktemplate.ScopeFacts{Complete: true},
	}
	if _, err := instantiator.InstantiateIssue(ctx, request); tasktemplate.RefusalReason(err) != tasktemplate.ReasonProjectFactsIncomplete {
		t.Fatalf("err=%v", err)
	}

	instantiator.Scopes = stubScopeResolver{
		projects: tasktemplate.ScopeFacts{Complete: true, Coordinates: []string{coordinate}},
		cycles:   tasktemplate.ScopeFacts{Complete: true},
	}
	result, err := instantiator.InstantiateIssue(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ProjectIDs) != 1 || result.ProjectIDs[0] != coordinate {
		t.Fatalf("result projects=%v", result.ProjectIDs)
	}
}
