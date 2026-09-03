package tasktemplate

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestInstantiateIssueAppliesTemplateDefaults(t *testing.T) {
	f := newFixture(t)
	template := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.ProjectIDs = []string{f.project}
		p.Issue.CycleID = f.cycle
	})
	result, err := InstantiateIssue(IssueInstantiationInput{
		Revision: f.revision(t, template, 1000),
		Facts:    f.facts(t, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Title != "Weekly report" || result.Description != "Summarize the week." ||
		result.IssueType != "task" || result.WorkflowStateID != "backlog" ||
		result.Priority == nil || *result.Priority != 2 ||
		strings.Join(result.LabelIDs, ",") != "reporting" ||
		strings.Join(result.ProjectIDs, ",") != f.project || result.CycleID != f.cycle {
		t.Fatalf("defaults were not applied: %+v", result)
	}
	coordinate, eventID, err := protocol.ParseTemplateTaskReferenceV1(result.TemplateReference)
	if err != nil {
		t.Fatalf("provenance is not an exact reference: %v", err)
	}
	if coordinate != f.coordinate(t, "weekly-report") || eventID != fixtureTemplateEvent {
		t.Fatalf("provenance names %q@%q", coordinate, eventID)
	}
	if result.Evidence.TemplateEventID != fixtureTemplateEvent ||
		result.Evidence.WorkflowEventID != fixtureWorkflowEvent ||
		result.Evidence.Schema != SchemaTemplateEvaluationV1 ||
		result.Evidence.InputDigest == "" || result.Evidence.ResultDigest == "" {
		t.Fatalf("evidence is incomplete: %+v", result.Evidence)
	}
	// A recurrence-free instantiation carries no recurrence state.
	if result.TaskID != "" || result.RecurrenceRule != "" || result.NextOccurrence != nil {
		t.Fatal("a non-recurring instantiation must not fabricate recurrence state")
	}
}

// The frozen override precedence, proven as a truth table rather than asserted
// in prose: stated wins, stated-empty clears, unstated defaults, collections
// replace wholesale.
func TestInstantiateIssueOverridePrecedence(t *testing.T) {
	f := newFixture(t)
	template := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.LabelIDs = []string{"reporting"}
		p.Issue.ProjectIDs = []string{f.project}
	})
	facts := f.facts(t, nil)

	cases := []struct {
		name      string
		overrides IssueOverrides
		check     func(*testing.T, IssueInstantiation)
	}{
		{
			name:      "unstated takes the default",
			overrides: IssueOverrides{},
			check: func(t *testing.T, r IssueInstantiation) {
				if r.Description != "Summarize the week." {
					t.Fatalf("description = %q", r.Description)
				}
			},
		},
		{
			name:      "stated replaces the default",
			overrides: IssueOverrides{Description: stringPtr("Different")},
			check: func(t *testing.T, r IssueInstantiation) {
				if r.Description != "Different" {
					t.Fatalf("description = %q", r.Description)
				}
			},
		},
		{
			name:      "stated empty clears the default",
			overrides: IssueOverrides{Description: stringPtr("")},
			check: func(t *testing.T, r IssueInstantiation) {
				if r.Description != "" {
					t.Fatalf("an explicitly empty description must clear, got %q", r.Description)
				}
			},
		},
		{
			name:      "a stated collection replaces wholesale",
			overrides: IssueOverrides{LabelIDs: stringsPtr("bug")},
			check: func(t *testing.T, r IssueInstantiation) {
				if strings.Join(r.LabelIDs, ",") != "bug" {
					t.Fatalf("labels = %v; a stated set replaces rather than merges", r.LabelIDs)
				}
			},
		},
		{
			name:      "an empty stated collection clears",
			overrides: IssueOverrides{LabelIDs: stringsPtr()},
			check: func(t *testing.T, r IssueInstantiation) {
				if len(r.LabelIDs) != 0 {
					t.Fatalf("labels = %v", r.LabelIDs)
				}
			},
		},
		{
			name:      "a stated collection is canonically sorted",
			overrides: IssueOverrides{LabelIDs: stringsPtr("feature", "reporting")},
			check: func(t *testing.T, r IssueInstantiation) {
				if strings.Join(r.LabelIDs, ",") != "feature,reporting" {
					t.Fatalf("labels = %v", r.LabelIDs)
				}
			},
		},
		{
			name:      "a stated priority replaces the default",
			overrides: IssueOverrides{Priority: int32Ptr(0)},
			check: func(t *testing.T, r IssueInstantiation) {
				if r.Priority == nil || *r.Priority != 0 {
					t.Fatalf("priority = %v", r.Priority)
				}
			},
		},
		{
			name:      "a stated title replaces the pattern",
			overrides: IssueOverrides{Title: stringPtr("Ad-hoc report")},
			check: func(t *testing.T, r IssueInstantiation) {
				if r.Title != "Ad-hoc report" {
					t.Fatalf("title = %q", r.Title)
				}
			},
		},
		{
			name:      "a stated project set replaces membership",
			overrides: IssueOverrides{ProjectIDs: stringsPtr(f.otherProj)},
			check: func(t *testing.T, r IssueInstantiation) {
				if strings.Join(r.ProjectIDs, ",") != f.otherProj {
					t.Fatalf("projects = %v", r.ProjectIDs)
				}
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := InstantiateIssue(IssueInstantiationInput{
				Revision: f.revision(t, template, 1000), Overrides: testCase.overrides, Facts: facts,
			})
			if err != nil {
				t.Fatal(err)
			}
			testCase.check(t, result)
		})
	}
}

func TestInstantiateIssueFailsClosedOnEvidence(t *testing.T) {
	f := newFixture(t)
	template := f.issueTemplate(t, nil)

	cases := []struct {
		name     string
		input    func() IssueInstantiationInput
		expected string
	}{
		{
			name: "unresolved revision",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision: TemplateRevisionResult{Status: RevisionUnresolved, Reason: "not seen"},
					Facts:    f.facts(t, nil),
				}
			},
			expected: ReasonTemplateUnresolved,
		},
		{
			name: "qualified revision",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision: TemplateRevisionResult{Status: RevisionIncomplete, Reason: "predecessor pending"},
					Facts:    f.facts(t, nil),
				}
			},
			expected: ReasonTemplateIncomplete,
		},
		{
			name: "wrong variant",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision: f.revision(t, f.formTemplate(t, nil), 1000), Facts: f.facts(t, nil),
				}
			},
			expected: ReasonTemplateVariant,
		},
		{
			name: "coordinate does not name its own template",
			input: func() IssueInstantiationInput {
				revision := f.revision(t, template, 1000)
				revision.Revision.Coordinate = f.coordinate(t, "something-else")
				return IssueInstantiationInput{Revision: revision, Facts: f.facts(t, nil)}
			},
			expected: ReasonTemplateScope,
		},
		{
			name: "facts describe another repository",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, nil)
				facts.Repository = "30617:" + fixtureSigner + ":other"
				return IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts}
			},
			expected: ReasonTemplateScope,
		},
		{
			name: "qualified workflow evidence",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) {
					facts.Workflow.Complete = false
					facts.Workflow.Reason = "predecessor pending"
				})
				return IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts}
			},
			expected: ReasonWorkflowIncomplete,
		},
		{
			name: "required workflow with no configuration",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) { facts.Workflow.Configuration = nil })
				return IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts}
			},
			expected: ReasonWorkflowUnavailable,
		},
		{
			name: "workflow governs a different scope",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) {
					configuration := *facts.Workflow.Configuration
					configuration.Repository = "30617:" + fixtureSigner + ":other"
					facts.Workflow.Configuration = &configuration
				})
				return IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts}
			},
			expected: ReasonWorkflowScope,
		},
		{
			name: "unknown state",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{WorkflowStateID: stringPtr("nowhere")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonStateUnknown,
		},
		{
			name: "disabled state",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{WorkflowStateID: stringPtr("retired")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonStateDisabled,
		},
		{
			name: "unknown label",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{LabelIDs: stringsPtr("nonexistent")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonLabelUnknown,
		},
		{
			name: "disabled label",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{LabelIDs: stringsPtr("legacy")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonLabelDisabled,
		},
		{
			name: "exclusive label group",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{LabelIDs: stringsPtr("bug", "feature")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonLabelGroupExclusive,
		},
		{
			name: "priority outside the canonical range",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{Priority: int32Ptr(9)},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonPriorityInvalid,
		},
		{
			name: "unknown project under complete facts",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) {
					facts.Projects = ScopeFacts{Complete: true}
				})
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{ProjectIDs: stringsPtr(f.project)},
					Facts:     facts,
				}
			},
			expected: ReasonProjectUnknown,
		},
		{
			name: "unproven project under qualified facts",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) {
					facts.Projects = ScopeFacts{Complete: false, Reason: "coverage gap"}
				})
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{ProjectIDs: stringsPtr(f.project)},
					Facts:     facts,
				}
			},
			expected: ReasonProjectFactsIncomplete,
		},
		{
			name: "unknown cycle",
			input: func() IssueInstantiationInput {
				facts := f.facts(t, func(facts *InstantiationFacts) {
					facts.Cycles = ScopeFacts{Complete: true}
				})
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{CycleID: stringPtr(f.cycle)},
					Facts:     facts,
				}
			},
			expected: ReasonCycleUnknown,
		},
		{
			name: "a title stated as empty",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{Title: stringPtr("")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonTitleMissing,
		},
		{
			name: "an occurrence token with no occurrence",
			input: func() IssueInstantiationInput {
				recurring := f.issueTemplate(t, func(p *protocol.TemplateV1) {
					p.Issue.TitlePattern = "Report for ${occurrence.date}"
				})
				return IssueInstantiationInput{Revision: f.revision(t, recurring, 1000), Facts: f.facts(t, nil)}
			},
			expected: ReasonTitleContext,
		},
		{
			name: "an occurrence with no recurrence definition",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:   f.revision(t, template, 1000),
					Facts:      f.facts(t, nil),
					Occurrence: &OccurrenceContext{UTC: 1767276000, Local: "2026-01-01T09:00", Index: 0},
				}
			},
			expected: ReasonRecurrenceMissing,
		},
		{
			name: "a non-canonical override identifier",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{IssueType: stringPtr("Task")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonOverrideInvalid,
		},
		{
			name: "a repeated override value",
			input: func() IssueInstantiationInput {
				return IssueInstantiationInput{
					Revision:  f.revision(t, template, 1000),
					Overrides: IssueOverrides{LabelIDs: stringsPtr("bug", "bug")},
					Facts:     f.facts(t, nil),
				}
			},
			expected: ReasonOverrideInvalid,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := InstantiateIssue(testCase.input())
			requireRefusal(t, err, testCase.expected)
		})
	}
}

// A required label group is satisfied by the resolved set, not by the caller's
// intent: the check runs after defaults and overrides have both been applied.
func TestInstantiateIssueRequiredLabelGroup(t *testing.T) {
	f := newFixture(t)
	facts := f.facts(t, func(facts *InstantiationFacts) {
		configuration := *facts.Workflow.Configuration
		groups := append([]protocol.WorkflowLabelGroup(nil), configuration.LabelGroups...)
		groups[0].RequiredOne = true
		configuration.LabelGroups = groups
		facts.Workflow.Configuration = &configuration
	})
	template := f.issueTemplate(t, nil)
	_, err := InstantiateIssue(IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts})
	requireRefusal(t, err, ReasonLabelGroupRequired)

	satisfied := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.LabelIDs = []string{"bug", "reporting"}
	})
	if _, err := InstantiateIssue(IssueInstantiationInput{Revision: f.revision(t, satisfied, 1000), Facts: facts}); err != nil {
		t.Fatalf("a satisfied required group must be accepted: %v", err)
	}
}

// A repository with no configured workflow behaves exactly as it did before
// configurable workflows: the template's values pass through uninterpreted.
func TestInstantiateIssueWithoutWorkflowConfiguration(t *testing.T) {
	f := newFixture(t)
	facts := f.facts(t, func(facts *InstantiationFacts) {
		facts.Workflow = WorkflowFacts{Required: false, Complete: true}
	})
	template := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.WorkflowStateID = "anything-goes"
		p.Issue.LabelIDs = []string{"unconfigured"}
	})
	result, err := InstantiateIssue(IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	if result.WorkflowStateID != "anything-goes" || result.Evidence.WorkflowEventID != "" {
		t.Fatalf("unconfigured repository result = %+v", result)
	}
}

// The default destination comes from the configuration, not from this package:
// a template that names no state resolves to the configured initial state.
func TestInstantiateIssueDefaultsToConfiguredInitialState(t *testing.T) {
	f := newFixture(t)
	template := f.issueTemplate(t, func(p *protocol.TemplateV1) { p.Issue.WorkflowStateID = "" })
	result, err := InstantiateIssue(IssueInstantiationInput{Revision: f.revision(t, template, 1000), Facts: f.facts(t, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if result.WorkflowStateID != "backlog" {
		t.Fatalf("state = %q, want the configured initial state", result.WorkflowStateID)
	}
}

func TestInstantiateProjectPrefill(t *testing.T) {
	f := newFixture(t)
	template := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository,
		TemplateID: "launch", Variant: protocol.TemplateVariantProject,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent,
		Name: "Launch",
		Project: &protocol.TemplateProjectV1{
			Variant: protocol.ProjectVariantProject,
			Name:    "Launch",
			Status:  protocol.ProjectStatusPlanned,
			Health:  protocol.ProjectHealthOnTrack,
		},
	}
	canonical, err := protocol.CanonicalTemplateV1(template)
	if err != nil {
		t.Fatal(err)
	}
	result, err := InstantiateProject(ProjectInstantiationInput{
		Revision:  f.revision(t, canonical, 1000),
		Overrides: ProjectOverrides{Name: stringPtr("Launch 2.0"), Priority: int32Ptr(1)},
		Facts:     f.facts(t, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Name != "Launch 2.0" || result.Status != protocol.ProjectStatusPlanned ||
		result.Priority == nil || *result.Priority != 1 {
		t.Fatalf("project prefill = %+v", result)
	}
	// Unset members stay unset: a template that chose no roadmap rank has not
	// chosen one, and this package must not invent it.
	if result.RoadmapRank != nil || result.RollupPolicy != nil {
		t.Fatal("a project prefill must not invent values no signer chose")
	}
	if result.Evidence.Variant != protocol.TemplateVariantProject {
		t.Fatalf("evidence variant = %q", result.Evidence.Variant)
	}

	_, err = InstantiateProject(ProjectInstantiationInput{
		Revision:  f.revision(t, canonical, 1000),
		Overrides: ProjectOverrides{Parent: stringPtr(f.project)},
		Facts: f.facts(t, func(facts *InstantiationFacts) {
			facts.Projects = ScopeFacts{Complete: true}
		}),
	})
	requireRefusal(t, err, ReasonProjectUnknown)

	_, err = InstantiateProject(ProjectInstantiationInput{
		Revision: f.revision(t, f.issueTemplate(t, nil), 1000), Facts: f.facts(t, nil),
	})
	requireRefusal(t, err, ReasonTemplateVariant)
}
