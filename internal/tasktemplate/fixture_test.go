package tasktemplate

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	fixtureOwner         = "1111111111111111111111111111111111111111111111111111111111111111"
	fixtureSigner        = "2222222222222222222222222222222222222222222222222222222222222222"
	fixturePolicyEvent   = "3333333333333333333333333333333333333333333333333333333333333333"
	fixtureTemplateEvent = "4444444444444444444444444444444444444444444444444444444444444444"
	fixtureWorkflowEvent = "5555555555555555555555555555555555555555555555555555555555555555"
)

type fixture struct {
	repository string
	policy     string
	project    string
	otherProj  string
	cycle      string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	repository := "30617:" + fixtureOwner + ":manifest"
	policy, err := protocol.EntityCoordinate(protocol.EntityPolicy, fixtureOwner, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	project, err := protocol.ProjectCoordinate(protocol.EntityProject, fixtureOwner, repository, "platform")
	if err != nil {
		t.Fatal(err)
	}
	other, err := protocol.ProjectCoordinate(protocol.EntityProject, fixtureOwner, repository, "growth")
	if err != nil {
		t.Fatal(err)
	}
	cycle, err := protocol.CycleCoordinate(fixtureOwner, repository, "2026-q1")
	if err != nil {
		t.Fatal(err)
	}
	return fixture{repository: repository, policy: policy, project: project, otherProj: other, cycle: cycle}
}

func (f fixture) coordinate(t *testing.T, templateID string) string {
	t.Helper()
	coordinate, err := protocol.TemplateCoordinate(fixtureSigner, f.repository, templateID)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func (f fixture) issueTemplate(t *testing.T, mutate func(*protocol.TemplateV1)) protocol.TemplateV1 {
	t.Helper()
	payload := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository,
		TemplateID: "weekly-report", Variant: protocol.TemplateVariantIssue,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent,
		Name: "Weekly report",
		Issue: &protocol.TemplateIssueV1{
			TitlePattern:       "Weekly report",
			Description:        "Summarize the week.",
			IssueType:          "task",
			AcceptanceCriteria: "A summary is published.",
			WorkflowStateID:    "backlog",
			Priority:           int32Ptr(2),
			LabelIDs:           []string{"reporting"},
		},
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalTemplateV1(payload)
	if err != nil {
		t.Fatalf("fixture template is invalid: %v", err)
	}
	return canonical
}

func (f fixture) formTemplate(t *testing.T, mutate func(*protocol.TemplateV1)) protocol.TemplateV1 {
	t.Helper()
	payload := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository,
		TemplateID: "bug-report", Variant: protocol.TemplateVariantIntakeForm,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent,
		Name: "Bug report",
		IntakeForm: &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
			{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString, Required: true, Enum: []string{"high", "low"}},
			{Key: "affected", Name: "Affected users", Type: protocol.TemplateFormFieldInteger, Min: "0"},
			{Key: "regression", Name: "Regression", Type: protocol.TemplateFormFieldBoolean, Default: "false"},
		}},
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalTemplateV1(payload)
	if err != nil {
		t.Fatalf("fixture form template is invalid: %v", err)
	}
	return canonical
}

func (f fixture) revision(t *testing.T, template protocol.TemplateV1, createdAt int64) TemplateRevisionResult {
	t.Helper()
	return TemplateRevisionResult{Status: RevisionResolved, Revision: &TemplateRevision{
		Coordinate: f.coordinate(t, template.TemplateID),
		EventID:    fixtureTemplateEvent,
		CreatedAt:  createdAt,
		Template:   template,
	}}
}

func (f fixture) workflow(t *testing.T) protocol.WorkflowConfigurationV1 {
	t.Helper()
	configuration := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent,
		InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "retired", Name: "Retired", Category: protocol.StatusCanceled, Disabled: true},
			{ID: "started", Name: "In Progress", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Urgent"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "None"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "feature", Name: "Feature", CompatibilityLabel: "feature"},
			{ID: "legacy", Name: "Legacy", CompatibilityLabel: "legacy", Disabled: true},
			{ID: "reporting", Name: "Reporting", CompatibilityLabel: "reporting"},
		},
		LabelGroups: []protocol.WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"bug", "feature"}},
		},
	}
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatalf("fixture workflow is invalid: %v", err)
	}
	return canonical
}

func (f fixture) facts(t *testing.T, mutate func(*InstantiationFacts)) InstantiationFacts {
	t.Helper()
	configuration := f.workflow(t)
	facts := InstantiationFacts{
		Repository: f.repository,
		Workflow: WorkflowFacts{
			Required: true, Complete: true, EventID: fixtureWorkflowEvent,
			Configuration: &configuration,
		},
		Projects: ScopeFacts{Complete: true, Coordinates: []string{f.otherProj, f.project}},
		Cycles:   ScopeFacts{Complete: true, Coordinates: []string{f.cycle}},
	}
	if mutate != nil {
		mutate(&facts)
	}
	return facts
}

func (f fixture) intakeRequest(t *testing.T, mutate func(*protocol.IntakeRequestV1)) protocol.IntakeRequestV1 {
	t.Helper()
	request := protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: fixtureSigner},
		Title:     "Login fails after upgrade",
		Form: protocol.IntakeFormV1{
			TemplateRef:     f.coordinate(t, "bug-report"),
			TemplateEventID: fixtureTemplateEvent,
			Fields: []protocol.IntakeFormFieldV1{
				{Key: "severity", Value: "high"},
			},
		},
	}
	if mutate != nil {
		mutate(&request)
	}
	canonical, err := protocol.CanonicalIntakeRequestV1(request)
	if err != nil {
		t.Fatalf("fixture intake request is invalid: %v", err)
	}
	return canonical
}

func int32Ptr(value int32) *int32    { return &value }
func stringPtr(value string) *string { return &value }
func stringsPtr(values ...string) *[]string {
	copied := append([]string(nil), values...)
	return &copied
}

func requireRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected refusal %q, got success", reason)
	}
	if got := RefusalReason(err); got != reason {
		t.Fatalf("refusal reason = %q, want %q (%v)", got, reason, err)
	}
	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("refusal message %q does not carry its reason code", err)
	}
}
