package protocol

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
)

func templateTestRepository() string { return workflowTestRepository() }

func templateTestIssue(t *testing.T) TemplateV1 {
	t.Helper()
	return TemplateV1{
		Schema: SchemaTemplateV1, Repository: templateTestRepository(),
		TemplateID: "weekly-report", Variant: TemplateVariantIssue,
		Policy: workflowTestPolicy(t), PolicyEventID: workflowTestEvent,
		Name: "Weekly report",
		Issue: &TemplateIssueV1{
			TitlePattern: "Weekly report",
			Description:  "Summarize the week.",
			IssueType:    "task",
			Priority:     int32Ptr(2),
			LabelIDs:     []string{"reporting"},
		},
	}
}

func templateTestForm(t *testing.T) TemplateV1 {
	t.Helper()
	return TemplateV1{
		Schema: SchemaTemplateV1, Repository: templateTestRepository(),
		TemplateID: "bug-report", Variant: TemplateVariantIntakeForm,
		Policy: workflowTestPolicy(t), PolicyEventID: workflowTestEvent,
		Name: "Bug report",
		IntakeForm: &TemplateIntakeFormV1{Fields: []TemplateFormFieldV1{
			{Key: "severity", Name: "Severity", Type: TemplateFormFieldString, Required: true, Enum: []string{"high", "low"}},
			{Key: "affected", Name: "Affected users", Type: TemplateFormFieldInteger, Min: "0", Max: "1000000"},
			{Key: "regression", Name: "Regression", Type: TemplateFormFieldBoolean, Default: "false"},
			{Key: "noticed-on", Name: "Noticed on", Type: TemplateFormFieldDate, Min: "2020-01-01"},
		}},
	}
}

func int32Ptr(value int32) *int32 { return &value }

func TestTemplateCanonicalizationSortsAndRoundTrips(t *testing.T) {
	payload := templateTestForm(t)
	// Present the definition out of order; canonicalization must settle it.
	payload.IntakeForm.Fields = []TemplateFormFieldV1{
		payload.IntakeForm.Fields[2], payload.IntakeForm.Fields[0],
		payload.IntakeForm.Fields[3], payload.IntakeForm.Fields[1],
	}
	canonical, err := CanonicalTemplateV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(canonical.IntakeForm.Fields))
	for _, field := range canonical.IntakeForm.Fields {
		keys = append(keys, field.Key)
	}
	if strings.Join(keys, ",") != "affected,noticed-on,regression,severity" {
		t.Fatalf("form fields are not canonically sorted: %v", keys)
	}
	if err := ValidateTemplate(canonical); err != nil {
		t.Fatalf("canonical form is not valid: %v", err)
	}
	if err := ValidateTemplate(payload); err == nil {
		t.Fatal("a non-canonically ordered template must be refused")
	}

	entity, err := BuildTemplateEntity(canonical)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeTemplate(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, canonical) {
		t.Fatal("decode did not round-trip the canonical template")
	}
	expected, err := TemplateDValue(templateTestRepository(), canonical.TemplateID)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := EntityDValue(EntityTemplate, entity.Scope, entity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if actual != expected || !strings.HasPrefix(expected, "template:") {
		t.Fatalf("d value = %q, want %q", actual, expected)
	}
}

func TestTemplateIdentityMismatchIsRefused(t *testing.T) {
	canonical, err := CanonicalTemplateV1(templateTestIssue(t))
	if err != nil {
		t.Fatal(err)
	}
	entity, err := BuildTemplateEntity(canonical)
	if err != nil {
		t.Fatal(err)
	}
	entity.ID = "something-else"
	if _, err := DecodeTemplate(entity); err == nil {
		t.Fatal("an entity whose identity disagrees with its data must be refused")
	}
	entity, _ = BuildTemplateEntity(canonical)
	entity.Type = EntityWorkflowConfiguration
	if _, err := DecodeTemplate(entity); err == nil {
		t.Fatal("a non-template entity must be refused")
	}
	entity, _ = BuildTemplateEntity(canonical)
	entity.Data = []byte(`{"schema":"manifest.template.v1","unknown":true}`)
	if _, err := DecodeTemplate(entity); err == nil {
		t.Fatal("an unknown field must be refused by the strict decoder")
	}
}

func TestTemplateVariantBodyMatrix(t *testing.T) {
	base := templateTestIssue(t)

	cases := []struct {
		name    string
		mutate  func(*TemplateV1)
		wantErr string
	}{
		{"no body", func(p *TemplateV1) { p.Issue = nil }, "exactly the one body"},
		{"two bodies", func(p *TemplateV1) {
			p.Project = &TemplateProjectV1{Variant: ProjectVariantProject}
		}, "exactly the one body"},
		{"wrong body for variant", func(p *TemplateV1) {
			p.Variant = TemplateVariantProject
		}, "must carry a project body"},
		{"unknown variant", func(p *TemplateV1) { p.Variant = "epic" }, "unknown template variant"},
		{"unknown schema", func(p *TemplateV1) { p.Schema = "manifest.template.v2" }, "schema must be"},
		{"bad policy", func(p *TemplateV1) { p.Policy = workflowTestPolicy(t) + "x" }, "policy"},
		{"bad policy event", func(p *TemplateV1) { p.PolicyEventID = "NOTHEX" }, "policy_event_id"},
		{"bad previous event", func(p *TemplateV1) { p.PreviousEventID = "zz" }, "previous_event_id"},
		{"empty id", func(p *TemplateV1) { p.TemplateID = "" }, "template_id"},
		{"uppercase id", func(p *TemplateV1) { p.TemplateID = "Weekly" }, "template_id"},
		{"empty name", func(p *TemplateV1) { p.Name = "" }, "name"},
		{"oversized name", func(p *TemplateV1) { p.Name = strings.Repeat("n", MaxTemplateNameBytes+1) }, "name"},
		{"cross-repository project", func(p *TemplateV1) {
			p.Issue.ProjectIDs = []string{"30910:" + workflowTestSigner + ":project:30617%3A" + workflowTestSigner + "%3Aother:one"}
		}, "project"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			payload := base
			issue := *base.Issue
			payload.Issue = &issue
			testCase.mutate(&payload)
			_, err := CanonicalTemplateV1(payload)
			if err == nil {
				t.Fatalf("%s must be refused", testCase.name)
			}
			if !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("error %q does not mention %q", err, testCase.wantErr)
			}
		})
	}
}

func TestIntakeFormTemplateIsRepositoryScopedOnly(t *testing.T) {
	payload := templateTestForm(t)
	payload.Team = workflowTestTeam(t)
	if _, err := CanonicalTemplateV1(payload); err == nil {
		t.Fatal("a team-scoped intake form must be refused")
	}
	// An issue template, by contrast, is dual-scoped exactly like a workflow
	// configuration.
	issue := templateTestIssue(t)
	issue.Team = workflowTestTeam(t)
	canonical, err := CanonicalTemplateV1(issue)
	if err != nil {
		t.Fatalf("a team-scoped issue template must be accepted: %v", err)
	}
	scope, err := canonical.Scope()
	if err != nil {
		t.Fatal(err)
	}
	if scope != workflowTestTeam(t) {
		t.Fatalf("team-scoped template scope = %q", scope)
	}
	repository, team, err := TemplateAnchor(scope)
	if err != nil {
		t.Fatal(err)
	}
	if repository != templateTestRepository() || team != scope {
		t.Fatalf("anchor = (%q, %q)", repository, team)
	}
}

func TestTemplateFormFieldBounds(t *testing.T) {
	base := templateTestForm(t)
	field := func(mutate func(*TemplateFormFieldV1)) error {
		payload := base
		definition := TemplateFormFieldV1{Key: "k", Name: "K", Type: TemplateFormFieldString}
		mutate(&definition)
		payload.IntakeForm = &TemplateIntakeFormV1{Fields: []TemplateFormFieldV1{definition}}
		_, err := CanonicalTemplateV1(payload)
		return err
	}

	if err := field(func(f *TemplateFormFieldV1) {}); err != nil {
		t.Fatalf("a plain string field must be accepted: %v", err)
	}
	for name, mutate := range map[string]func(*TemplateFormFieldV1){
		"required with default":  func(f *TemplateFormFieldV1) { f.Required = true; f.Default = "x" },
		"unknown type":           func(f *TemplateFormFieldV1) { f.Type = "float" },
		"uppercase key":          func(f *TemplateFormFieldV1) { f.Key = "Key" },
		"string with min":        func(f *TemplateFormFieldV1) { f.Min = "1" },
		"integer with min_bytes": func(f *TemplateFormFieldV1) { f.Type = TemplateFormFieldInteger; f.MinBytes = int32Ptr(1) },
		"boolean with enum": func(f *TemplateFormFieldV1) {
			f.Type = TemplateFormFieldBoolean
			f.Enum = []string{"true"}
		},
		"date with bad min": func(f *TemplateFormFieldV1) { f.Type = TemplateFormFieldDate; f.Min = "2026-1-1" },
		"date min after max": func(f *TemplateFormFieldV1) {
			f.Type = TemplateFormFieldDate
			f.Min = "2026-02-01"
			f.Max = "2026-01-01"
		},
		"enum plus bounds":      func(f *TemplateFormFieldV1) { f.Enum = []string{"a"}; f.MaxBytes = int32Ptr(4) },
		"enum duplicate":        func(f *TemplateFormFieldV1) { f.Enum = []string{"a", "a"} },
		"non-canonical integer": func(f *TemplateFormFieldV1) { f.Type = TemplateFormFieldInteger; f.Min = "+1" },
		"integer leading zero":  func(f *TemplateFormFieldV1) { f.Type = TemplateFormFieldInteger; f.Max = "007" },
		"min_bytes over max":    func(f *TemplateFormFieldV1) { f.MinBytes = int32Ptr(10); f.MaxBytes = int32Ptr(2) },
		"bad default":           func(f *TemplateFormFieldV1) { f.Type = TemplateFormFieldBoolean; f.Default = "yes" },
	} {
		if err := field(mutate); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}

	empty := base
	empty.IntakeForm = &TemplateIntakeFormV1{}
	if _, err := CanonicalTemplateV1(empty); err == nil {
		t.Fatal("an empty form definition must be refused")
	}
	duplicate := base
	duplicate.IntakeForm = &TemplateIntakeFormV1{Fields: []TemplateFormFieldV1{
		{Key: "k", Name: "K", Type: TemplateFormFieldString},
		{Key: "k", Name: "K2", Type: TemplateFormFieldString},
	}}
	if _, err := CanonicalTemplateV1(duplicate); err == nil {
		t.Fatal("a repeated form key must be refused")
	}
}

func TestTemplateFormAnswerTypeMatrix(t *testing.T) {
	cases := []struct {
		name  string
		field TemplateFormFieldV1
		value string
		valid bool
	}{
		{"string ok", TemplateFormFieldV1{Type: TemplateFormFieldString}, "hello", true},
		{"string untrimmed", TemplateFormFieldV1{Type: TemplateFormFieldString}, " hello", false},
		{"string too short", TemplateFormFieldV1{Type: TemplateFormFieldString, MinBytes: int32Ptr(6)}, "hello", false},
		{"string too long", TemplateFormFieldV1{Type: TemplateFormFieldString, MaxBytes: int32Ptr(4)}, "hello", false},
		{"string enum member", TemplateFormFieldV1{Type: TemplateFormFieldString, Enum: []string{"a", "b"}}, "b", true},
		{"string enum outsider", TemplateFormFieldV1{Type: TemplateFormFieldString, Enum: []string{"a", "b"}}, "c", false},
		{"integer ok", TemplateFormFieldV1{Type: TemplateFormFieldInteger}, "-42", true},
		{"integer negative zero", TemplateFormFieldV1{Type: TemplateFormFieldInteger}, "-0", false},
		{"integer plus", TemplateFormFieldV1{Type: TemplateFormFieldInteger}, "+1", false},
		{"integer leading zero", TemplateFormFieldV1{Type: TemplateFormFieldInteger}, "01", false},
		{"integer below min", TemplateFormFieldV1{Type: TemplateFormFieldInteger, Min: "0"}, "-1", false},
		{"integer above max", TemplateFormFieldV1{Type: TemplateFormFieldInteger, Max: "10"}, "11", false},
		{"integer at bounds", TemplateFormFieldV1{Type: TemplateFormFieldInteger, Min: "0", Max: "10"}, "10", true},
		{"boolean true", TemplateFormFieldV1{Type: TemplateFormFieldBoolean}, "true", true},
		{"boolean mixed case", TemplateFormFieldV1{Type: TemplateFormFieldBoolean}, "True", false},
		{"date ok", TemplateFormFieldV1{Type: TemplateFormFieldDate}, "2026-02-29", false},
		{"leap date ok", TemplateFormFieldV1{Type: TemplateFormFieldDate}, "2028-02-29", true},
		{"date sloppy", TemplateFormFieldV1{Type: TemplateFormFieldDate}, "2026-1-01", false},
		{"date below min", TemplateFormFieldV1{Type: TemplateFormFieldDate, Min: "2026-01-01"}, "2025-12-31", false},
		{"date above max", TemplateFormFieldV1{Type: TemplateFormFieldDate, Max: "2026-01-01"}, "2026-01-02", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := ValidateTemplateFormAnswer(testCase.field, testCase.value)
			if testCase.valid != (err == nil) {
				t.Fatalf("valid = %v, err = %v", testCase.valid, err)
			}
		})
	}
}

func TestTemplateTitlePatternLanguageIsClosed(t *testing.T) {
	if err := ValidateTemplateTitlePattern("Report for ${occurrence.date}"); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{
		"${occurrence.week}", "${", "prefix ${occurrence.date", "${occurrence.date",
		"${ occurrence.date }", "${OCCURRENCE.DATE}", "",
	} {
		if err := ValidateTemplateTitlePattern(pattern); err == nil {
			t.Fatalf("pattern %q must be refused", pattern)
		}
	}
	// A lone dollar is ordinary text.
	if err := ValidateTemplateTitlePattern("cost $5 report"); err != nil {
		t.Fatalf("a literal dollar must be text: %v", err)
	}

	values := map[string]string{
		TemplateTokenOccurrenceDate:     "2026-03-08",
		TemplateTokenOccurrenceDateTime: "2026-03-08T09:00",
		TemplateTokenOccurrenceUTC:      "1772974800",
		TemplateTokenOccurrenceIndex:    "3",
	}
	expanded, err := ExpandTemplateTitlePattern("R ${occurrence.date} #${occurrence.index}", values)
	if err != nil {
		t.Fatal(err)
	}
	if expanded != "R 2026-03-08 #3" {
		t.Fatalf("expansion = %q", expanded)
	}
	// One pass, no recursion: a substituted value that looks like a token is
	// inserted literally.
	nested, err := ExpandTemplateTitlePattern("${occurrence.date}", map[string]string{
		TemplateTokenOccurrenceDate: "${occurrence.index}",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nested != "${occurrence.index}" {
		t.Fatalf("expansion recursed: %q", nested)
	}
	if _, err := ExpandTemplateTitlePattern("${occurrence.date}", nil); err == nil {
		t.Fatal("expansion without a context must be refused")
	}
	if !TemplateTitlePatternUsesOccurrence("x ${occurrence.utc}") || TemplateTitlePatternUsesOccurrence("plain") {
		t.Fatal("occurrence-token detection is wrong")
	}
}

func TestTemplateRevisionSuccession(t *testing.T) {
	previous, err := CanonicalTemplateV1(templateTestIssue(t))
	if err != nil {
		t.Fatal(err)
	}
	next := previous
	issue := *previous.Issue
	issue.Description = "Changed"
	next.Issue = &issue
	if err := ValidateTemplateRevisionSuccession(previous, next); err != nil {
		t.Fatalf("changing a default must be legal: %v", err)
	}
	moved := next
	moved.TemplateID = "other"
	if err := ValidateTemplateRevisionSuccession(previous, moved); err == nil {
		t.Fatal("changing template_id must be refused")
	}
	scoped := next
	scoped.Team = workflowTestTeam(t)
	if err := ValidateTemplateRevisionSuccession(previous, scoped); err == nil {
		t.Fatal("changing scope must be refused")
	}
	retyped := next
	retyped.Variant = TemplateVariantProject
	if err := ValidateTemplateRevisionSuccession(previous, retyped); err == nil {
		t.Fatal("changing variant must be refused")
	}
}

func TestTemplateTaskReferenceRoundTrip(t *testing.T) {
	coordinate, err := TemplateCoordinate(workflowTestSigner, workflowTestTeam(t), "weekly-report")
	if err != nil {
		t.Fatal(err)
	}
	reference, err := BuildTemplateTaskReferenceV1(coordinate, workflowTestEvent)
	if err != nil {
		t.Fatal(err)
	}
	if !IsTemplateTaskReferenceV1(reference) {
		t.Fatal("a built reference must be recognized as one")
	}
	gotCoordinate, gotEvent, err := ParseTemplateTaskReferenceV1(reference)
	if err != nil {
		t.Fatal(err)
	}
	if gotCoordinate != coordinate || gotEvent != workflowTestEvent {
		t.Fatalf("round trip = (%q, %q)", gotCoordinate, gotEvent)
	}

	// A legacy formula template_id is not a reference and must stay readable
	// rather than being refused.
	if IsTemplateTaskReferenceV1("formula@revision/step") {
		t.Fatal("a legacy template_id must not be mistaken for a reference")
	}
	if _, _, err := ParseTemplateTaskReferenceV1("formula@revision/step"); err == nil {
		t.Fatal("parsing a legacy value as a reference must fail")
	}

	// Padding is length-dependent, so it is only a distinct spelling when the
	// coordinate is not a multiple of three bytes. Where it is distinct it must
	// be refused: two spellings of one reference would be two provenance values
	// for one revision.
	// Padding is length-dependent, so a coordinate whose byte length is not a
	// multiple of three is chosen deliberately: there the padded spelling is a
	// second encoding of one reference, and a second encoding of one reference
	// is a second provenance value for one revision.
	var uneven string
	for _, id := range []string{"a", "ab", "abc"} {
		candidate, buildErr := TemplateCoordinate(workflowTestSigner, templateTestRepository(), id)
		if buildErr != nil {
			t.Fatal(buildErr)
		}
		if len(candidate)%3 != 0 {
			uneven = candidate
			break
		}
	}
	if uneven == "" {
		t.Fatal("no fixture coordinate exercises base64 padding")
	}
	padded := TemplateTaskReferencePrefixV1 +
		base64.URLEncoding.EncodeToString([]byte(uneven)) + ":" + workflowTestEvent
	if _, _, err := ParseTemplateTaskReferenceV1(padded); err == nil {
		t.Fatal("a padded base64 spelling must be refused as non-canonical")
	}
	for _, bad := range []string{
		TemplateTaskReferencePrefixV1 + "!!!:" + workflowTestEvent,
		TemplateTaskReferencePrefixV1 + base64.RawURLEncoding.EncodeToString([]byte(coordinate)),
		TemplateTaskReferencePrefixV1 + base64.RawURLEncoding.EncodeToString([]byte(coordinate)) + ":NOTHEX",
		TemplateTaskReferencePrefixV1 + base64.RawURLEncoding.EncodeToString([]byte("30910:x:template:y:z")) + ":" + workflowTestEvent,
	} {
		if _, _, err := ParseTemplateTaskReferenceV1(bad); err == nil {
			t.Fatalf("malformed reference %q must be refused", bad)
		}
	}
}

// A task field that claims exact provenance has to carry exact provenance;
// a legacy opaque value keeps working untouched.
func TestTemplateProvenanceIsCheckedOnTheTaskField(t *testing.T) {
	coordinate, err := TemplateCoordinate(workflowTestSigner, templateTestRepository(), "weekly-report")
	if err != nil {
		t.Fatal(err)
	}
	reference, err := BuildTemplateTaskReferenceV1(coordinate, workflowTestEvent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldTemplateID, Action: TaskScalarSet, Value: []byte(`"` + reference + `"`),
	}); err != nil {
		t.Fatalf("a valid reference must be accepted: %v", err)
	}
	if _, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldTemplateID, Action: TaskScalarSet, Value: []byte(`"formula@revision/step"`),
	}); err != nil {
		t.Fatalf("a legacy template_id must remain acceptable: %v", err)
	}
	if _, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldTemplateID, Action: TaskScalarSet,
		Value: []byte(`"` + TemplateTaskReferencePrefixV1 + `not-a-reference"`),
	}); err == nil {
		t.Fatal("a forged exact-provenance value must be refused")
	}
}

func TestTemplateCoordinateParsing(t *testing.T) {
	coordinate, err := TemplateCoordinate(workflowTestSigner, templateTestRepository(), "weekly-report")
	if err != nil {
		t.Fatal(err)
	}
	author, scope, repository, team, id, err := ParseTemplateCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if author != workflowTestSigner || scope != templateTestRepository() ||
		repository != templateTestRepository() || team != "" || id != "weekly-report" {
		t.Fatalf("parse = (%q, %q, %q, %q, %q)", author, scope, repository, team, id)
	}
	for _, bad := range []string{
		"30910:" + workflowTestSigner + ":workflow:x:current",
		"30617:" + workflowTestSigner + ":manifest",
		"",
	} {
		if _, _, _, _, _, err := ParseTemplateCoordinate(bad); err == nil {
			t.Fatalf("coordinate %q must be refused", bad)
		}
	}
	if _, err := TemplateDValue(templateTestRepository(), "Weekly"); err == nil {
		t.Fatal("a non-canonical template id must be refused")
	}
	if _, err := TemplateDValue("not-a-coordinate", "weekly"); err == nil {
		t.Fatal("a non-coordinate scope must be refused")
	}
}

func TestTemplateOversizedPayloadIsRefused(t *testing.T) {
	payload := templateTestIssue(t)
	issue := *payload.Issue
	issue.Description = strings.Repeat("x", MaxTemplateTextBytes+1)
	payload.Issue = &issue
	if _, err := CanonicalTemplateV1(payload); err == nil {
		t.Fatal("an oversized description must be refused")
	}
}
