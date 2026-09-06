package importinterchange

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
)

func fixtureDocument() Document {
	est := int64(8)
	return Document{Schema: Schema, Source: "linear/workspace", Principals: map[string]Principal{
		"alice": {Placeholder: "linear-user:alice"}, "bob": {Placeholder: "linear-user:bob"},
	}, Projects: []Project{{OriginalID: "project-a", Name: "Alpha"}}, Cycles: []Cycle{{OriginalID: "cycle-1", Name: "Cycle 1"}}, Tasks: []Task{
		{OriginalID: "LIN-1", Title: "Parent", State: "Todo", Priority: 1, Estimate: &est, Labels: []string{"backend"}, Assignee: "alice", Project: "project-a", Cycle: "cycle-1", CreatedAt: "2026-01-01T00:00:00Z", Links: []Link{{Title: "source", URL: "https://linear.example/LIN-1"}}},
		{OriginalID: "LIN-2", Title: "Child\nwith detail", State: "Done", Priority: 2, Assignee: "bob", Parent: "LIN-1", Project: "project-a", Cycle: "cycle-1", Relationships: []Relationship{{Type: "blocks", Target: "LIN-1"}}},
	}}
}

func fixtureMapping() Mapping {
	return Mapping{Schema: MappingSchema, States: map[string]string{"Todo": "open", "Done": "closed"}}
}

type importStateFunc func(context.Context, string /* avoid drift in the test body */, time.Time, bool) (beads.ExportSnapshot, error)

func (f importStateFunc) Snapshot(ctx context.Context, r string, at time.Time, full bool) (beads.ExportSnapshot, error) {
	return f(ctx, r, at, full)
}

func TestPrepareUsesBatchCoreKeysAliasesReferencesAndOriginalTimesAsData(t *testing.T) {
	prepared, err := Prepare(context.Background(), fixtureDocument(), fixtureMapping(), "fixture.json", beads.DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Scanned.Close()
	plan, err := beads.PlanImport(context.Background(), importStateFunc(func(context.Context, string, time.Time, bool) (beads.ExportSnapshot, error) {
		return beads.ExportSnapshot{Repository: "repo", GenerationID: "g", TaskRevisions: map[string]string{}, TaskDeleted: map[string]bool{}}, nil
	}), prepared.Scanned, beads.ImportPlanOptions{Repository: "repo", Limits: beads.DefaultInterchangeLimits()})
	if err != nil {
		t.Fatal(err)
	}
	BindPlan(&plan, prepared)
	if !plan.Executable || len(plan.Tasks) != 2 {
		t.Fatalf("plan=%+v", plan)
	}
	for _, task := range plan.Tasks {
		var aliases []string
		if err := json.Unmarshal([]byte(task.Desired.Metadata[beads.AliasMetadataKey]), &aliases); err != nil {
			t.Fatal(err)
		}
		if len(aliases) != 1 || aliases[0] != task.SourceID {
			t.Fatalf("aliases=%v source=%s", aliases, task.SourceID)
		}
		if task.Desired.Created != "" {
			t.Fatalf("original timestamp forged into event document: %q", task.Desired.Created)
		}
		if task.Desired.Metadata[metadataOriginalCreated] != "" && task.SourceID != "LIN-1" {
			t.Fatal("timestamp attached to wrong task")
		}
		if task.Desired.Assignee != "" {
			t.Fatalf("placeholder became assignee grant: %q", task.Desired.Assignee)
		}
	}
	if len(prepared.Exact.Aliases) != 2 || len(prepared.Exact.StateMapping) != 2 || len(prepared.Exact.Placeholders) != 2 {
		t.Fatalf("dry-run plan does not name everything: %+v", prepared.Exact)
	}
	if plan.Tasks[0].CommandID == plan.Tasks[1].CommandID {
		t.Fatal("per-item keys are not distinct")
	}
}

func TestStrictRefusalsAreStable(t *testing.T) {
	doc := fixtureDocument()
	doc.Tasks[1].State = "Mystery"
	if _, err := Prepare(context.Background(), doc, fixtureMapping(), "x", beads.DefaultInterchangeLimits()); err == nil || err.Error() != "unmapped states: Mystery" {
		t.Fatalf("error=%v", err)
	}
	doc = fixtureDocument()
	doc.Tasks[1].Parent = "missing"
	doc.Tasks[1].Relationships = []Relationship{{Type: "blocks", Target: "also-missing"}}
	if _, err := Prepare(context.Background(), doc, fixtureMapping(), "x", beads.DefaultInterchangeLimits()); err == nil || err.Error() != "dangling references: LIN-2 parent missing, LIN-2 relationship also-missing" {
		t.Fatalf("error=%v", err)
	}
	raw := `{"schema":"manifest.import-interchange.v1","source":"x","tasks":[],"projects":[],"cycles":[],"principals":{},"surprise":true}`
	if _, err := Decode(strings.NewReader(raw)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("error=%v", err)
	}
}

func TestCSVQuotedMultilineAndDuplicateColumns(t *testing.T) {
	m := fixtureMapping()
	m.Columns = map[string]string{"original_id": "ID", "title": "Title", "description": "Description", "state": "State", "priority": "Priority"}
	doc, err := DecodeCSV(strings.NewReader("ID,Title,Description,State,Priority\r\nLIN-7,Quoted,\"first line\nsecond, line\",Todo,3\r\n"), "csv-source", m)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Tasks[0].Description; got != "first line\nsecond, line" {
		t.Fatalf("description=%q", got)
	}
	prepared, err := Prepare(context.Background(), doc, m, "x.csv", beads.DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Scanned.Close()
	if len(prepared.Exact.Aliases) != 1 || prepared.Exact.Aliases[0].OriginalID != "LIN-7" {
		t.Fatalf("plan=%+v", prepared.Exact)
	}
	if _, err := DecodeCSV(strings.NewReader("ID,Title,Title,State\n1,a,b,Todo\n"), "x", m); err == nil || err.Error() != "CSV column \"Title\" is duplicated at columns 2 and 3" {
		t.Fatalf("error=%v", err)
	}
}

func TestCheckedInAcceptanceFixtures(t *testing.T) {
	mappingFile, err := os.Open("testdata/mapping.json")
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := DecodeMapping(mappingFile)
	_ = mappingFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nested.json", "unmapped.json", "dangling.json"} {
		file, err := os.Open("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := Decode(file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		_, err = Prepare(context.Background(), doc, mapping, name, beads.DefaultInterchangeLimits())
		switch name {
		case "nested.json":
			if err != nil {
				t.Fatal(err)
			}
		case "unmapped.json":
			if err == nil || err.Error() != "unmapped states: Mystery" {
				t.Fatalf("%s error=%v", name, err)
			}
		case "dangling.json":
			if err == nil || err.Error() != "dangling references: LIN-2 parent missing, LIN-2 relationship also-missing" {
				t.Fatalf("%s error=%v", name, err)
			}
		}
	}
	csvFile, err := os.Open("testdata/multiline.csv")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := DecodeCSV(csvFile, "csv-source", mapping)
	_ = csvFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Tasks[0].Description != "first line\nsecond, line" {
		t.Fatalf("CSV description=%q", doc.Tasks[0].Description)
	}
}

func TestCanonicalJSONRoundTripNormalization(t *testing.T) {
	doc := normalize(fixtureDocument())
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	left, _ := json.Marshal(doc)
	right, _ := json.Marshal(decoded)
	if string(left) != string(right) {
		t.Fatalf("round trip differs\n%s\n%s", left, right)
	}
}
