package importinterchange

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func vendorMapping(t *testing.T) Mapping {
	t.Helper()
	file, err := os.Open("testdata/vendors/mapping.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	m, err := DecodeMapping(file)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func planVendor(t *testing.T, result VendorResult, mapping Mapping) (Prepared, beads.ImportPlan) {
	t.Helper()
	prepared, err := Prepare(context.Background(), result.Document, mapping, "fixture", beads.DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Scanned.Close() })
	AttachVendorPlan(&prepared, result)
	plan, err := beads.PlanImport(context.Background(), importStateFunc(func(context.Context, string, time.Time, bool) (beads.ExportSnapshot, error) {
		return beads.ExportSnapshot{Repository: "repo", GenerationID: "g", TaskRevisions: map[string]string{}, TaskDeleted: map[string]bool{}}, nil
	}), prepared.Scanned, beads.ImportPlanOptions{Repository: "repo", Limits: beads.DefaultInterchangeLimits()})
	if err != nil {
		t.Fatal(err)
	}
	BindPlan(&plan, prepared)
	return prepared, plan
}

func TestLinearJSONFixtureMapsNestedCatalogsNotesAliasesAndAttachments(t *testing.T) {
	mapping := vendorMapping(t)
	file, err := os.Open("testdata/vendors/linear.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result, err := DecodeLinearJSON(file, "ignored-name.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if result.Document.Source != LinearSource || len(result.Document.Tasks) != 2 || len(result.Document.Projects) != 1 || len(result.Document.Cycles) != 1 {
		t.Fatalf("document=%+v", result.Document)
	}
	child := result.Document.Tasks[1]
	if child.OriginalID != "LIN-124" || child.Parent != "LIN-123" || len(child.Relationships) != 1 {
		t.Fatalf("child=%+v", child)
	}
	if len(result.Attachments) != 2 || result.Attachments[0].Disposition != "referenced" || result.Attachments[1].Disposition != "omitted" || result.Attachments[1].Reason != "origin_not_allowlisted" {
		t.Fatalf("attachments=%+v", result.Attachments)
	}
	prepared, plan := planVendor(t, result, mapping)
	if !plan.Executable || len(plan.Tasks) != 2 || len(plan.Comments) != 1 {
		t.Fatalf("plan=%+v", plan)
	}
	if plan.Comments[0].Payload.Mode != protocol.CommentModeNote || plan.Comments[0].Payload.AssertedAuthor != "Alice Example" {
		t.Fatalf("comment=%+v", plan.Comments[0])
	}
	if len(prepared.Exact.Aliases) != 2 || prepared.Exact.Aliases[0].OriginalID != "LIN-123" || len(prepared.Exact.Attachments) != 2 || len(prepared.Exact.PriorityMapping) != 2 {
		t.Fatalf("dry run=%+v", prepared.Exact)
	}
}

func TestLinearCSVFixtureUsesRFC4180MultilineAndNotes(t *testing.T) {
	mapping := vendorMapping(t)
	file, err := os.Open("testdata/vendors/linear.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result, err := DecodeLinearCSV(file, "ignored.csv", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Document.Tasks) != 2 || result.Document.Tasks[0].Description != "first line\nsecond, line" || result.Document.Tasks[1].Parent != "LIN-200" {
		t.Fatalf("tasks=%+v", result.Document.Tasks)
	}
	_, plan := planVendor(t, result, mapping)
	if len(plan.Comments) != 1 || plan.Comments[0].Payload.Mode != protocol.CommentModeNote || plan.Comments[0].Payload.Body != "CSV comment\ncontinued" {
		t.Fatalf("comments=%+v", plan.Comments)
	}
}

func TestJiraJSONFixtureMapsEpicSprintSubtaskADFNotesAndOmission(t *testing.T) {
	mapping := vendorMapping(t)
	file, err := os.Open("testdata/vendors/jira.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result, err := DecodeJiraJSON(file, "ignored.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if result.Document.Source != JiraSource || len(result.Document.Tasks) != 3 || len(result.Document.Cycles) != 1 {
		t.Fatalf("document=%+v", result.Document)
	}
	var parent, child Task
	for _, task := range result.Document.Tasks {
		if task.OriginalID == "PROJ-456" {
			parent = task
		}
		if task.OriginalID == "PROJ-457" {
			child = task
		}
	}
	if parent.Description != "ADF parent body" || parent.Project != "jira-epic:PROJ-1" || parent.Cycle != "jira-sprint:77" {
		t.Fatalf("parent=%+v", parent)
	}
	if child.Parent != "PROJ-456" {
		t.Fatalf("child=%+v", child)
	}
	if len(result.Attachments) != 1 || result.Attachments[0].Disposition != "omitted" || result.Attachments[0].Reason != "origin_not_allowlisted" {
		t.Fatalf("attachments=%+v", result.Attachments)
	}
	prepared, plan := planVendor(t, result, mapping)
	if !plan.Executable || len(plan.Tasks) != 3 || len(plan.Comments) != 1 {
		t.Fatalf("plan=%+v", plan)
	}
	if plan.Comments[0].Payload.Mode != protocol.CommentModeNote || plan.Comments[0].Payload.AssertedAuthor != "Bob Example" {
		t.Fatalf("note=%+v", plan.Comments[0])
	}
	seen := map[string]bool{}
	for _, a := range prepared.Exact.Aliases {
		seen[a.OriginalID] = true
	}
	if !seen["PROJ-456"] || !seen["PROJ-457"] {
		t.Fatalf("aliases=%+v", prepared.Exact.Aliases)
	}
}

func TestVendorUnmappedStatesRefuseAsCanonicalSet(t *testing.T) {
	mapping := vendorMapping(t)
	mapping.States = map[string]string{}
	file, err := os.Open("testdata/vendors/linear.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result, err := DecodeLinearJSON(file, "x", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(context.Background(), result.Document, mapping, "x", beads.DefaultInterchangeLimits()); err == nil || err.Error() != "unmapped states: Done, Todo" {
		t.Fatalf("error=%v", err)
	}
}

func TestLinearCSVRefusesEmptyAndDuplicateColumns(t *testing.T) {
	mapping := vendorMapping(t)
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "Identifier,,Status\nLIN-1,Title,Todo\n", want: "vendor CSV column 2 is empty"},
		{name: "duplicate", input: "Identifier,Title,title,Status\nLIN-1,One,Two,Todo\n", want: "vendor CSV column \"title\" is duplicated at columns 2 and 3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeLinearCSV(strings.NewReader(test.input), "x", mapping); err == nil || err.Error() != test.want {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestVendorPriorityMappingRefusesUnknown(t *testing.T) {
	mapping := vendorMapping(t)
	delete(mapping.Priorities, "High")
	file, err := os.Open("testdata/vendors/jira.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := DecodeJiraJSON(file, "x", mapping); err == nil || err.Error() != "Jira issue PROJ-1: unmapped priorities: High" {
		t.Fatalf("error=%v", err)
	}
}
