package tasktemplate

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

var updateVectors = flag.Bool("update-task-template-vectors", false, "rewrite the template golden vectors")

const vectorDir = "testdata/v1"

// vector is one frozen cross-language case: a complete question and the exact
// answer it must produce.
//
// These files are the contract a TypeScript port is proven against. A
// relay-direct client instantiates templates, validates its own intake form,
// and computes what is due without asking a coordinator, so "the same template
// means the same thing in the browser" cannot be a claim -- it has to be a
// corpus both implementations run.
type vector struct {
	Name  string `json:"name"`
	About string `json:"about"`
	Kind  string `json:"kind"`

	Issue      *IssueInstantiationInput   `json:"issue,omitempty"`
	Project    *ProjectInstantiationInput `json:"project,omitempty"`
	Form       *formVector                `json:"form,omitempty"`
	Recurrence *RecurrenceRequest         `json:"recurrence,omitempty"`

	Error            string                `json:"error,omitempty"`
	IssueResult      *IssueInstantiation   `json:"issue_result,omitempty"`
	ProjectResult    *ProjectInstantiation `json:"project_result,omitempty"`
	FormResult       *FormValidation       `json:"form_result,omitempty"`
	RecurrenceResult *RecurrencePlan       `json:"recurrence_result,omitempty"`
}

type formVector struct {
	Revision TemplateRevisionResult   `json:"revision"`
	Request  protocol.IntakeRequestV1 `json:"request"`
}

// evaluate runs the one evaluator this vector names and records its answer.
func (v *vector) evaluate(t *testing.T) {
	t.Helper()
	v.Error = ""
	v.IssueResult, v.ProjectResult, v.FormResult, v.RecurrenceResult = nil, nil, nil, nil
	switch v.Kind {
	case "instantiate-issue":
		result, err := InstantiateIssue(*v.Issue)
		if err != nil {
			v.Error = err.Error()
			return
		}
		v.IssueResult = &result
	case "instantiate-project":
		result, err := InstantiateProject(*v.Project)
		if err != nil {
			v.Error = err.Error()
			return
		}
		v.ProjectResult = &result
	case "intake-form":
		result := ValidateIntakeForm(v.Form.Revision, v.Form.Request)
		v.FormResult = &result
	case "recurrence":
		result, err := EvaluateRecurrence(*v.Recurrence)
		if err != nil {
			v.Error = err.Error()
			return
		}
		v.RecurrenceResult = &result
	default:
		t.Fatalf("vector %q names unknown kind %q", v.Name, v.Kind)
	}
}

func vectorCorpus(t *testing.T) []vector {
	t.Helper()
	f := newFixture(t)

	issueTemplate := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.ProjectIDs = []string{f.project}
		p.Issue.CycleID = f.cycle
	})
	recurring := f.recurringTemplate(t, nil)
	dstRecurring := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) {
		s.TimeZone = "America/New_York"
		s.LocalTime = "02:30"
		s.StartDate = "2026-03-07"
		s.Count = int32Ptr(3)
	})
	monthly := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.TemplateID = "month-end"
		p.Issue.TitlePattern = "Month end ${occurrence.date}"
		p.Issue.Recurrence = &protocol.RecurrenceScheduleV1{
			Enabled: true, Frequency: protocol.RecurrenceMonthly, Interval: 1,
			StartDate: "2026-01-31", LocalTime: "18:00", TimeZone: "UTC",
			Count: int32Ptr(4), Missed: protocol.RecurrenceMissedCatchUp,
		}
	})
	projectTemplate, err := protocol.CanonicalTemplateV1(protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository,
		TemplateID: "launch", Variant: protocol.TemplateVariantProject,
		Policy: f.policy, PolicyEventID: fixturePolicyEvent, Name: "Launch",
		Project: &protocol.TemplateProjectV1{
			Variant: protocol.ProjectVariantProject, Name: "Launch",
			Status: protocol.ProjectStatusPlanned, Health: protocol.ProjectHealthOnTrack,
			Priority: int32Ptr(1),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	formTemplate := f.formTemplate(t, nil)

	return []vector{
		{
			Name:  "issue-defaults-and-provenance",
			About: "An issue template with no overrides: every default is applied and the created task records exact, revision-pinned provenance.",
			Kind:  "instantiate-issue",
			Issue: &IssueInstantiationInput{Revision: f.revision(t, issueTemplate, 1000), Facts: f.facts(t, nil)},
		},
		{
			Name:  "issue-override-precedence",
			About: "Stated wins, stated-empty clears, unstated defaults, and a stated collection replaces the template's set wholesale rather than merging with it.",
			Kind:  "instantiate-issue",
			Issue: &IssueInstantiationInput{
				Revision: f.revision(t, issueTemplate, 1000),
				Overrides: IssueOverrides{
					Title: stringPtr("Ad-hoc report"), Description: stringPtr(""),
					LabelIDs: stringsPtr("bug"), ProjectIDs: stringsPtr(f.otherProj),
					Priority: int32Ptr(0),
				},
				Facts: f.facts(t, nil),
			},
		},
		{
			Name:  "issue-refused-on-disabled-state",
			About: "Workflow values are authoritative at instantiation: a template naming a state the current revision disabled fails closed with a stable reason.",
			Kind:  "instantiate-issue",
			Issue: &IssueInstantiationInput{
				Revision:  f.revision(t, issueTemplate, 1000),
				Overrides: IssueOverrides{WorkflowStateID: stringPtr("retired")},
				Facts:     f.facts(t, nil),
			},
		},
		{
			Name:  "issue-refused-on-incomplete-workflow-evidence",
			About: "Qualified workflow evidence is never read as 'no constraint'; an instantiation that cannot prove its destination refuses.",
			Kind:  "instantiate-issue",
			Issue: &IssueInstantiationInput{
				Revision: f.revision(t, issueTemplate, 1000),
				Facts: f.facts(t, func(facts *InstantiationFacts) {
					facts.Workflow.Complete = false
					facts.Workflow.Reason = "predecessor pending"
				}),
			},
		},
		{
			Name:    "project-prefill",
			About:   "A project template prefills the ordinary caller-signed project entity; fields no signer chose stay unset rather than being invented.",
			Kind:    "instantiate-project",
			Project: &ProjectInstantiationInput{Revision: f.revision(t, projectTemplate, 1000), Overrides: ProjectOverrides{Name: stringPtr("Launch 2.0")}, Facts: f.facts(t, nil)},
		},
		{
			Name:  "form-conforms-with-derived-default",
			About: "A request conforming to the exact revision it pinned; the definition's default appears in the derived effective answers and never in the signed request.",
			Kind:  "intake-form",
			Form:  &formVector{Revision: f.revision(t, formTemplate, 1000), Request: f.intakeRequest(t, nil)},
		},
		{
			Name:  "form-invalid-enum",
			About: "A stated answer outside the definition's enumeration is invalid: a settled fact about signed bytes that waiting will not change.",
			Kind:  "intake-form",
			Form: &formVector{Revision: f.revision(t, formTemplate, 1000), Request: f.intakeRequest(t, func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = []protocol.IntakeFormFieldV1{{Key: "severity", Value: "critical"}}
			})},
		},
		{
			Name:  "form-incomplete-without-the-pinned-revision",
			About: "The pinned revision is unavailable, so conformance is unproven. There is no fallback to the current revision anywhere in this contract.",
			Kind:  "intake-form",
			Form:  &formVector{Revision: TemplateRevisionResult{Status: RevisionUnresolved, Reason: "not seen"}, Request: f.intakeRequest(t, nil)},
		},
		{
			Name:  "recurrence-catch-up",
			About: "Three missed daily occurrences, ordered oldest first, each with a derived occurrence key and deterministic task ID.",
			Kind:  "recurrence",
			Recurrence: &RecurrenceRequest{
				Repository: f.repository,
				Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, recurring, 1)},
				At:         utcInstant(t, "2026-01-03T12:00:00Z"),
			},
		},
		{
			Name:  "recurrence-latest-only-after-an-outage",
			About: "The same missed window under latest-only: one occurrence, because whether an unrun nightly job is seven pieces of work or one is the team's decision, not the worker's.",
			Kind:  "recurrence",
			Recurrence: &RecurrenceRequest{
				Repository: f.repository,
				Templates: []RecurrenceTemplate{f.recurrenceCandidate(t, f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) {
					s.Missed = protocol.RecurrenceMissedLatestOnly
				}), 1)},
				At: utcInstant(t, "2026-01-04T12:00:00Z"),
			},
		},
		{
			Name:  "recurrence-across-a-spring-forward-gap",
			About: "A 02:30 local schedule over a day where 02:30 does not exist: the occurrence happens, shifted forward by the zone's exact gap, and keeps its series index.",
			Kind:  "recurrence",
			Recurrence: &RecurrenceRequest{
				Repository: f.repository,
				Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, dstRecurring, 1)},
				At:         utcInstant(t, "2026-03-10T12:00:00Z"),
			},
		},
		{
			Name:  "recurrence-monthly-skips-absent-days",
			About: "A monthly schedule on the 31st: months without a 31st are skipped and do not consume the count, so the dates are the ones its author wrote.",
			Kind:  "recurrence",
			Recurrence: &RecurrenceRequest{
				Repository: f.repository,
				Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, monthly, 1)},
				At:         utcInstant(t, "2026-08-01T00:00:00Z"),
			},
		},
	}
}

// The golden vectors are regenerated from the corpus and then re-verified from
// disk, so a stored file always describes an evaluation this implementation
// actually performs -- and a port can be held to the same file.
func TestTaskTemplateGoldenVectors(t *testing.T) {
	corpus := vectorCorpus(t)
	if *updateVectors {
		if err := os.MkdirAll(vectorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, candidate := range corpus {
			candidate.evaluate(t)
			encoded, err := json.MarshalIndent(candidate, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(vectorDir, candidate.Name+".json"), append(encoded, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	paths, err := filepath.Glob(filepath.Join(vectorDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != len(corpus) {
		t.Fatalf("found %d vectors on disk, want %d; run go test ./internal/tasktemplate -update-task-template-vectors", len(paths), len(corpus))
	}
	names := map[string]bool{}
	for _, candidate := range corpus {
		names[candidate.Name] = true
	}
	sort.Strings(paths)
	for _, path := range paths {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var stored vector
			decoder := json.NewDecoder(strings.NewReader(string(raw)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&stored); err != nil {
				t.Fatalf("vector is not a strict %T: %v", stored, err)
			}
			if !names[stored.Name] {
				t.Fatalf("vector %q is not in the corpus", stored.Name)
			}
			if stored.About == "" {
				t.Fatal("a vector must say what it proves")
			}
			expected := stored
			replayed := stored
			replayed.evaluate(t)
			if !reflect.DeepEqual(replayed, expected) {
				got, _ := json.MarshalIndent(replayed, "", "  ")
				t.Fatalf("evaluation drifted from the frozen vector:\n%s", got)
			}
		})
	}
}
