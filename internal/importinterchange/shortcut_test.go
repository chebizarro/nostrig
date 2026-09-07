package importinterchange

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func shortcutMapping(t *testing.T) Mapping {
	t.Helper()
	mapping := vendorMapping(t)
	// The fixture's uploaded file is served from a Shortcut origin and its
	// external link is not, so one attachment is referenced and one is named as
	// omitted -- the same discipline the other vendors are held to.
	mapping.AttachmentOrigins = append(mapping.AttachmentOrigins, "https://files.shortcut.example")
	return mapping
}

func shortcutFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/vendors/shortcut.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestShortcutJSONJoinsWorkflowEpicIterationMembersAliasesAndNotes is the
// mapper's whole contract in one fixture.
//
// A Shortcut story names its state, epic, iteration, owner, and comment authors
// by opaque id -- 500000010, 91, 44, and two UUIDs. None of those means
// anything without the collection that defines it, which is why this format was
// deferred rather than shipped as a single-file reader. What is asserted here is
// that each id came back as the thing it refers to.
func TestShortcutJSONJoinsWorkflowEpicIterationMembersAliasesAndNotes(t *testing.T) {
	mapping := shortcutMapping(t)
	result, err := DecodeShortcutJSON(bytes.NewReader(shortcutFixture(t)), "shortcut.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	doc := result.Document
	if doc.Source != ShortcutSource || len(doc.Tasks) != 3 {
		t.Fatalf("document=%+v", doc)
	}
	tasks := map[string]Task{}
	for _, task := range doc.Tasks {
		tasks[task.OriginalID] = task
	}
	parent, child, legacy := tasks["sc-123"], tasks["sc-124"], tasks["sc-125"]
	if parent.OriginalID == "" || child.OriginalID == "" || legacy.OriginalID == "" {
		t.Fatalf("stories are not scoped as sc-N: %+v", doc.Tasks)
	}

	// The workflow join: an integer state id became the state name the mapping
	// config targets.
	if parent.State != "Todo" || child.State != "Done" || legacy.State != "In Progress" {
		t.Fatalf("workflow states did not join: %q %q %q", parent.State, child.State, legacy.State)
	}
	// Epics are projects, iterations are cycles, and the legacy project is the
	// fallback only where there is no epic.
	if parent.Project != "shortcut-epic:91" || parent.Cycle != "shortcut-iteration:44" {
		t.Fatalf("parent catalogs=%+v", parent)
	}
	if legacy.Project != "shortcut-project:12" {
		t.Fatalf("legacy project fallback=%+v", legacy)
	}
	if child.Parent != "sc-123" {
		t.Fatalf("parent_story_id did not become the task parent: %+v", child)
	}
	// Priority comes from the workspace's Priority custom field, and the decoy
	// Severity field on the same story is not mistaken for one.
	if parent.Priority != 1 || legacy.Priority != 0 || child.Priority != 0 {
		t.Fatalf("priorities=%d %d %d", parent.Priority, legacy.Priority, child.Priority)
	}
	if len(result.PriorityMapping) != 2 || result.PriorityMapping[0].Source != "High" || result.PriorityMapping[1].Source != "Urgent" {
		t.Fatalf("priority mapping=%+v", result.PriorityMapping)
	}
	if parent.Estimate == nil || *parent.Estimate != 3 || child.Estimate != nil {
		t.Fatalf("estimates=%+v %+v", parent.Estimate, child.Estimate)
	}
	if len(parent.Labels) != 2 || parent.Labels[0] != "backend" || parent.Labels[1] != "bug" {
		t.Fatalf("labels=%+v", parent.Labels)
	}

	// Members: the owner is a principal placeholder, never a key.
	if parent.Assignee != "shortcut-user:aaaaaaaa-1111-2222-3333-444444444444" {
		t.Fatalf("assignee=%q", parent.Assignee)
	}
	if got := doc.Principals[parent.Assignee]; got.Placeholder != "shortcut-user:alice" || got.PubKey != "" {
		t.Fatalf("principal=%+v", got)
	}
	if child.Assignee != "" {
		t.Fatalf("a story with no owners must have no assignee: %+v", child)
	}

	// A deleted comment keeps its row in the export and loses its text; it must
	// not become an empty note attributed to its author.
	if len(parent.Comments) != 1 || parent.Comments[0].OriginalID != "shortcut-comment-9001" || parent.Comments[0].Author != "alice" {
		t.Fatalf("comments=%+v", parent.Comments)
	}
	if parent.Comments[0].CreatedAt != "2026-01-06T10:00:00Z" {
		t.Fatalf("comment time=%q", parent.Comments[0].CreatedAt)
	}

	// The link is stored on both stories and must be emitted once, from the
	// subject's side, so the relationship is not doubled.
	if len(parent.Relationships) != 1 || parent.Relationships[0].Type != "blocks" || parent.Relationships[0].Target != "sc-125" {
		t.Fatalf("parent relationships=%+v", parent.Relationships)
	}
	if len(legacy.Relationships) != 0 {
		t.Fatalf("the object side of a link must not restate it: %+v", legacy.Relationships)
	}

	// Iteration boundaries are calendar dates in Shortcut, not timestamps.
	if len(doc.Cycles) != 1 || doc.Cycles[0].StartsAt != "2026-01-05T00:00:00Z" || doc.Cycles[0].EndsAt != "2026-01-19T00:00:00Z" {
		t.Fatalf("cycles=%+v", doc.Cycles)
	}
	if len(doc.Projects) != 2 || doc.Projects[0].OriginalID != "shortcut-epic:91" || doc.Projects[0].Name != "Checkout rewrite" {
		t.Fatalf("projects=%+v", doc.Projects)
	}

	// Attachments: allowlisted origin referenced, everything else named as
	// omitted rather than silently dropped or fetched.
	if len(result.Attachments) != 2 {
		t.Fatalf("attachments=%+v", result.Attachments)
	}
	var referenced, omitted int
	for _, decision := range result.Attachments {
		switch decision.Disposition {
		case "referenced":
			referenced++
		case "omitted":
			omitted++
			if decision.Reason != "origin_not_allowlisted" {
				t.Fatalf("omission reason=%+v", decision)
			}
		}
	}
	if referenced != 1 || omitted != 1 {
		t.Fatalf("referenced=%d omitted=%d", referenced, omitted)
	}

	// Through the shared interchange: aliases are the sc-N identifiers and the
	// comments became imported notes with asserted author and time.
	prepared, plan := planVendor(t, result, mapping)
	if !plan.Executable || len(plan.Tasks) != 3 || len(plan.Comments) != 2 {
		t.Fatalf("plan=%+v", plan)
	}
	for _, comment := range plan.Comments {
		if comment.Payload.Mode != protocol.CommentModeNote {
			t.Fatalf("a vendor comment must import as a note: %+v", comment)
		}
	}
	wantAliases := []string{"sc-123", "sc-124", "sc-125"}
	if len(prepared.Exact.Aliases) != len(wantAliases) {
		t.Fatalf("aliases=%+v", prepared.Exact.Aliases)
	}
	for i, want := range wantAliases {
		if prepared.Exact.Aliases[i].OriginalID != want {
			t.Fatalf("alias %d = %q, want %q", i, prepared.Exact.Aliases[i].OriginalID, want)
		}
	}
}

// TestShortcutJSONRefusesEveryUnresolvableReference is the deferral's stated
// reason, held as a property.
//
// The skeleton refused this format because "treating one file as complete would
// silently lose references". Every one of those references is broken here in
// turn, and each must be a named refusal rather than an empty field.
func TestShortcutJSONRefusesEveryUnresolvableReference(t *testing.T) {
	mapping := shortcutMapping(t)
	for _, test := range []struct {
		name    string
		mutate  func(map[string]any)
		wantErr string
	}{
		{
			name:    "no workflow defines the story's state",
			mutate:  func(doc map[string]any) { doc["workflows"] = []any{} },
			wantErr: "Shortcut story sc-123 references workflow state 500000010, which no workflow in this export defines",
		},
		{
			name:    "the epic is missing",
			mutate:  func(doc map[string]any) { doc["epics"] = []any{} },
			wantErr: "Shortcut story sc-123 names epic 91, which is not in this export",
		},
		{
			name:    "the iteration is missing",
			mutate:  func(doc map[string]any) { doc["iterations"] = []any{} },
			wantErr: "Shortcut story sc-123 names iteration 44, which is not in this export",
		},
		{
			name:    "the legacy project is missing",
			mutate:  func(doc map[string]any) { doc["projects"] = []any{} },
			wantErr: "Shortcut story sc-125 names project 12, which is not in this export",
		},
		{
			name:    "the owner is not a member",
			mutate:  func(doc map[string]any) { doc["members"] = []any{} },
			wantErr: "Shortcut story sc-123 names owner aaaaaaaa-1111-2222-3333-444444444444, who is not a member in this export",
		},
		{
			name: "the parent story is missing",
			mutate: func(doc map[string]any) {
				stories := doc["stories"].([]any)
				doc["stories"] = []any{stories[1]}
			},
			wantErr: "Shortcut story sc-124 names parent story sc-123, which is not in this export",
		},
		{
			name: "a linked story is missing",
			mutate: func(doc map[string]any) {
				stories := doc["stories"].([]any)
				doc["stories"] = []any{stories[0], stories[1]}
			},
			wantErr: "Shortcut story sc-123 links to story sc-125, which is not in this export",
		},
		{
			name: "the comment author is not a member",
			mutate: func(doc map[string]any) {
				members := doc["members"].([]any)
				doc["members"] = []any{members[0]}
				stories := doc["stories"].([]any)
				first := stories[0].(map[string]any)
				first["owner_ids"] = []any{}
				comments := first["comments"].([]any)
				comment := comments[0].(map[string]any)
				comment["author_id"] = "bbbbbbbb-5555-6666-7777-888888888888"
				doc["stories"] = []any{first}
				first["story_links"] = []any{}
			},
			wantErr: "Shortcut comment 9001 names author bbbbbbbb-5555-6666-7777-888888888888, who is not a member in this export",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(shortcutFixture(t), &doc); err != nil {
				t.Fatal(err)
			}
			test.mutate(doc)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = DecodeShortcutJSON(bytes.NewReader(raw), "shortcut.json", mapping)
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("error=%v, want %q", err, test.wantErr)
			}
		})
	}
}

// TestShortcutIdentifierNamespacesDoNotCollide is why stories, epics,
// iterations, and projects are prefixed at all.
//
// Shortcut numbers all four on independent sequences, so one workspace can hold
// epic 44, iteration 44, project 44, and story 44 at once. The canonical
// document keeps a single original-ID space and refuses duplicates, so an
// unprefixed mapper would either be rejected outright or -- worse -- bind a
// story's cycle to an epic that merely shares its number.
func TestShortcutIdentifierNamespacesDoNotCollide(t *testing.T) {
	const colliding = `{
	  "workflows":[{"id":1,"name":"W","states":[{"id":44,"name":"Todo","type":"Unstarted"}]}],
	  "epics":[{"id":44,"name":"Epic forty-four"}],
	  "projects":[{"id":44,"name":"Project forty-four"}],
	  "iterations":[{"id":44,"name":"Iteration forty-four","start_date":"2026-02-02","end_date":"2026-02-16"}],
	  "members":[],
	  "stories":[{"id":44,"name":"Story forty-four","workflow_state_id":44,"epic_id":44,"iteration_id":44,
	    "owner_ids":[],"labels":[],"comments":[],"story_links":[],"files":[],"external_links":[],
	    "created_at":"2026-02-02T00:00:00Z","updated_at":"2026-02-03T00:00:00Z"}]
	}`
	mapping := shortcutMapping(t)
	result, err := DecodeShortcutJSON(strings.NewReader(colliding), "shortcut.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(result.Document, mapping); err != nil {
		t.Fatalf("four entities numbered 44 collided in one ID space: %v", err)
	}
	task := result.Document.Tasks[0]
	if task.OriginalID != "sc-44" || task.Project != "shortcut-epic:44" || task.Cycle != "shortcut-iteration:44" {
		t.Fatalf("task=%+v", task)
	}
	if _, err := Prepare(context.Background(), result.Document, mapping, "shortcut.json", beads.DefaultInterchangeLimits()); err != nil {
		t.Fatal(err)
	}
}

func TestShortcutUnmappedStatesAndPrioritiesRefuse(t *testing.T) {
	t.Run("states refuse as a canonical set", func(t *testing.T) {
		mapping := shortcutMapping(t)
		mapping.States = map[string]string{}
		result, err := DecodeShortcutJSON(bytes.NewReader(shortcutFixture(t)), "x", mapping)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Prepare(context.Background(), result.Document, mapping, "x", beads.DefaultInterchangeLimits())
		if err == nil || err.Error() != "unmapped states: Done, In Progress, Todo" {
			t.Fatalf("error=%v", err)
		}
	})
	t.Run("an unmapped priority names the story", func(t *testing.T) {
		mapping := shortcutMapping(t)
		delete(mapping.Priorities, "High")
		if _, err := DecodeShortcutJSON(bytes.NewReader(shortcutFixture(t)), "x", mapping); err == nil ||
			err.Error() != "Shortcut story sc-123: unmapped priorities: High" {
			t.Fatalf("error=%v", err)
		}
	})
}

func TestShortcutJSONRefusesTrailingJSON(t *testing.T) {
	raw := append(shortcutFixture(t), []byte("\n{\"stories\":[]}\n")...)
	if _, err := DecodeShortcutJSON(bytes.NewReader(raw), "x", shortcutMapping(t)); err == nil ||
		err.Error() != "decode Shortcut JSON export: trailing JSON" {
		t.Fatalf("error=%v", err)
	}
}

// TestShortcutRoutesThroughTheSharedVendorDispatch proves the format is reached
// by the same door as every other vendor rather than by a side path.
func TestShortcutRoutesThroughTheSharedVendorDispatch(t *testing.T) {
	result, err := DecodeVendor("shortcut-json", bytes.NewReader(shortcutFixture(t)), "shortcut.json", shortcutMapping(t))
	if err != nil {
		t.Fatal(err)
	}
	if result.Document.Source != ShortcutSource || len(result.Document.Tasks) != 3 {
		t.Fatalf("document=%+v", result.Document)
	}
}
