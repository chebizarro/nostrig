package graphql

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// v1Field is one root field with a document that exercises it against the
// fixture corpus.
type v1Field struct {
	name     string
	document string
}

// v1Fields is the complete v1 read surface. It is written out rather than
// derived so that adding a field forces a deliberate decision about how it is
// proven, and so the acceptance rule below cannot quietly stop covering one.
func (f *fixture) v1Fields() []v1Field {
	view := f.savedViewCoordinate(fixtureReader, "my-work")
	intakeCoordinate := f.intakeCoordinate(fixtureStranger, strings.Repeat("1", 64))
	repository := f.repository
	quote := func(value string) string { return strconv.Quote(value) }
	return []v1Field{
		{"task", fmt.Sprintf(`{ task(repository:%s, task:"task-1") { evidence { %s } found task { task { id title status } frontier dependencies { edgeId targetTaskId } conflicts { field } comments { id } audit { total } } } }`, quote(repository), evidenceSelection)},
		{"tasks", fmt.Sprintf(`{ tasks(repository:%s, limit:2) { evidence { %s } tasks { id title status } nextCursor } }`, quote(repository), evidenceSelection)},
		{"comments", fmt.Sprintf(`{ comments(repository:%s, task:"task-1") { evidence { %s } comments { id body } } }`, quote(repository), evidenceSelection)},
		{"search", fmt.Sprintf(`{ search(repository:%s, text:"first") { evidence { %s } terms hits { task { id } score } nextCursor } }`, quote(repository), evidenceSelection)},
		{"taskHistory", fmt.Sprintf(`{ taskHistory(repository:%s, task:"task-1") { evidence { %s } revisionEvidence { generationId exact } entries { eventId } nextCursor } }`, quote(repository), evidenceSelection)},
		{"taskConflicts", fmt.Sprintf(`{ taskConflicts(repository:%s, task:"task-1") { evidence { %s } conflicts { field } } }`, quote(repository), evidenceSelection)},
		{"taskGraph", fmt.Sprintf(`{ taskGraph(repository:%s, task:"task-1", direction:"both", maxDepth:3) { evidence { %s } root { id } nodes { depth task { id } } edges { edgeId sourceTaskId targetTaskId direction depth targetPresent } proof { nodeCount edgeCount deepestReached completeness graphDigest } nextCursor } }`, quote(repository), evidenceSelection)},
		{"project", fmt.Sprintf(`{ project(repository:%s, project:%s) { evidence { %s } found } }`, quote(repository), quote(f.projectCoordinate()), evidenceSelection)},
		{"projects", fmt.Sprintf(`{ projects(repository:%s) { evidence { %s } projects { coordinate } } }`, quote(repository), evidenceSelection)},
		{"cycle", fmt.Sprintf(`{ cycle(repository:%s, cycle:%s) { evidence { %s } found evaluatedAt } }`, quote(repository), quote(f.cycleCoordinate()), evidenceSelection)},
		{"cycles", fmt.Sprintf(`{ cycles(repository:%s) { evidence { %s } evaluatedAt cycles { coordinate } } }`, quote(repository), evidenceSelection)},
		{"view", fmt.Sprintf(`{ view(repository:%s, view:%s) { evidence { %s } found view { coordinate owner scope name } } }`, quote(repository), quote(view), evidenceSelection)},
		{"views", fmt.Sprintf(`{ views(repository:%s) { evidence { %s } views { coordinate owner scope } } }`, quote(repository), evidenceSelection)},
		{"viewRun", fmt.Sprintf(`{ viewRun(repository:%s, view:%s) { evidence { %s } coordinate viewEventId generation matchCount matches { taskId } viewDigest resultDigest } }`, quote(repository), quote(view), evidenceSelection)},
		{"intake", fmt.Sprintf(`{ intake(repository:%s, intake:%s) { evidence { %s } authority found intake { coordinate submitter disposition } } }`, quote(repository), quote(intakeCoordinate), evidenceSelection)},
		{"intakes", fmt.Sprintf(`{ intakes(repository:%s) { evidence { %s } authority intakes { coordinate submitter disposition } } }`, quote(repository), evidenceSelection)},
		{"mutationCatalog", `{ mutationCatalog { version methods { method mutation resource } } }`},
		{"readCatalog", `{ readCatalog { version methods { method resource } } }`},
	}
}

const evidenceSelection = "repository generationId indexRevision inputSetDigest generationStatus coverage completeness authoritative pendingCount openGaps { id }"

// projectCoordinate and cycleCoordinate name entities the corpus deliberately
// does not project. A read of an absent entity is still a real execution of the
// field: it proves the resolver reaches the landed dispatcher and reports the
// repository's evidence for the answer "there is no such project here".
func (f *fixture) projectCoordinate() string {
	f.t.Helper()
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, fixtureOwner, f.repository, "roadmap")
	if err != nil {
		f.t.Fatal(err)
	}
	return coordinate
}

func (f *fixture) cycleCoordinate() string {
	f.t.Helper()
	scope, err := protocol.CycleScope(f.repository, "")
	if err != nil {
		f.t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(fixtureOwner, scope, "sprint-1")
	if err != nil {
		f.t.Fatal(err)
	}
	return coordinate
}

// The acceptance rule.
//
// Every v1 query field executes against a real SQLite projection; every result
// is qualified by the generation the landed service actually read; and adding
// records the caller may not see -- another principal's personal view, another
// submitter's quarantined intake -- changes no visible row, count, order, or
// cursor anywhere in the surface.
func TestEveryV1FieldExecutesAndHiddenRecordsChangeNothing(t *testing.T) {
	visible := newFixture(t, false)
	withHidden := newFixture(t, true)

	for index, field := range visible.v1Fields() {
		hidden := withHidden.v1Fields()[index]
		t.Run(field.name, func(t *testing.T) {
			plain := visible.exec(t, field.document, nil)
			var response struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
				Data map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(plain, &response); err != nil {
				t.Fatal(err)
			}
			if fieldsWithoutReplayableAudit[field.name] {
				// The history service reconstructs a task from its signed audit
				// corpus and verifies the replay against the projection. This
				// fixture writes projections directly -- building a replayable
				// corpus is the materializer suite's subject, and duplicating
				// it here would prove that suite rather than this one -- so the
				// field is proven to be reached, classified, and equally
				// non-disclosing rather than to return rows.
				if len(response.Errors) == 0 {
					t.Fatalf("%s answered from a corpus with no audit inputs", field.name)
				}
				assertClassified(t, plain)
			} else {
				if len(response.Errors) != 0 {
					t.Fatalf("%s failed: %v", field.name, response.Errors)
				}
				if len(response.Data) != 1 {
					t.Fatalf("%s returned %d root values", field.name, len(response.Data))
				}
				if field.name != "mutationCatalog" && field.name != "readCatalog" {
					assertEvidenceMatchesTheStore(t, visible, response.Data[field.name])
				}
			}
			// The comparison is over the exact response bytes. A weaker check
			// -- comparing only lengths, or only the rows -- would miss the
			// failure this rule exists to catch: a hidden record shifting an
			// order, a count, or a page boundary without appearing in it.
			if hiddenResponse := withHidden.exec(t, hidden.document, nil); !bytes.Equal(plain, hiddenResponse) {
				t.Fatalf("%s differs once records the caller may not see exist\n visible: %s\n  hidden: %s",
					field.name, plain, hiddenResponse)
			}
		})
	}
}

// fieldsWithoutReplayableAudit names the fields this fixture cannot answer with
// rows. Naming them explicitly keeps the exception visible: a field that stops
// answering for some other reason fails the rule rather than joining this list
// by accident.
var fieldsWithoutReplayableAudit = map[string]bool{"taskHistory": true}

// assertClassified proves a refusal reached the stable error vocabulary rather
// than escaping as an unlabelled message.
func assertClassified(t *testing.T, body []byte) {
	t.Helper()
	var response struct {
		Errors []struct {
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	for _, queryError := range response.Errors {
		if code, _ := queryError.Extensions["code"].(string); code == "" {
			t.Fatalf("a refusal carried no stable code: %s", body)
		}
	}
}

// assertEvidenceMatchesTheStore proves the top-level evidence names the
// generation the store is actually serving, rather than a value this facade
// composed for itself.
func assertEvidenceMatchesTheStore(t *testing.T, f *fixture, raw json.RawMessage) {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	body, ok := envelope["evidence"]
	if !ok {
		t.Fatal("the result carries no evidence")
	}
	var evidence struct {
		Repository     string `json:"repository"`
		GenerationID   string `json:"generationId"`
		IndexRevision  string `json:"indexRevision"`
		InputSetDigest string `json:"inputSetDigest"`
		Status         string `json:"generationStatus"`
		Coverage       string `json:"coverage"`
		Completeness   string `json:"completeness"`
		Authoritative  bool   `json:"authoritative"`
	}
	if err := json.Unmarshal(body, &evidence); err != nil {
		t.Fatal(err)
	}
	switch {
	case evidence.Repository != f.repository:
		t.Fatalf("evidence repository = %q, want %q", evidence.Repository, f.repository)
	case evidence.GenerationID != f.generation:
		t.Fatalf("evidence generation = %q, want %q", evidence.GenerationID, f.generation)
	case evidence.IndexRevision != evidence.GenerationID:
		t.Fatalf("index revision %q must equal the generation %q in v1", evidence.IndexRevision, evidence.GenerationID)
	case evidence.InputSetDigest == "":
		t.Fatal("evidence carries no input set digest, so the projection's provenance is unproven")
	case evidence.Status != "active":
		t.Fatalf("evidence generation status = %q, want active", evidence.Status)
	case evidence.Coverage != "complete" || evidence.Completeness != "complete" || !evidence.Authoritative:
		t.Fatalf("the corpus is complete but evidence reports coverage=%q completeness=%q authoritative=%t",
			evidence.Coverage, evidence.Completeness, evidence.Authoritative)
	}
}

// A personal view belongs to its owner and to nobody else. The listing must not
// contain another principal's view, and the get must be indistinguishable from
// a view that does not exist.
func TestPersonalSavedViewsAreNotDisclosed(t *testing.T) {
	f := newFixture(t, true)
	theirs := f.savedViewCoordinate(fixtureStranger, "their-work")

	list := f.execData(t, fmt.Sprintf(`{ views(repository:%q) { views { coordinate owner } } }`, f.repository), nil)
	views := list["views"].(map[string]any)["views"].([]any)
	if len(views) != 1 {
		t.Fatalf("the caller sees %d views, want exactly their own", len(views))
	}
	if owner := views[0].(map[string]any)["owner"].(string); owner != fixtureReader {
		t.Fatalf("the listing exposed a view owned by %s", owner)
	}

	get := f.execData(t, fmt.Sprintf(`{ view(repository:%q, view:%q) { found view { coordinate } } }`, f.repository, theirs), nil)
	result := get["view"].(map[string]any)
	if result["found"].(bool) || result["view"] != nil {
		t.Fatal("another principal's personal view was disclosed by the get")
	}
}

// A quarantined request belongs to its submitter and the triagers. An ordinary
// caller must not see it, and must not be able to tell that it exists.
func TestQuarantinedIntakeIsNotDisclosed(t *testing.T) {
	f := newFixture(t, true)
	quarantined := f.intakeCoordinate(fixtureStranger, strings.Repeat("2", 64))

	list := f.execData(t, fmt.Sprintf(`{ intakes(repository:%q) { authority intakes { coordinate disposition } } }`, f.repository), nil)
	page := list["intakes"].(map[string]any)
	if authority := page["authority"].(string); authority != "ordinary" {
		t.Fatalf("the caller resolved %q authority, want ordinary", authority)
	}
	rows := page["intakes"].([]any)
	if len(rows) != 1 {
		t.Fatalf("the caller sees %d intake rows, want only the admitted one", len(rows))
	}
	if disposition := rows[0].(map[string]any)["disposition"].(string); disposition != "admitted" {
		t.Fatalf("the listing exposed a %s request", disposition)
	}

	show := f.execData(t, fmt.Sprintf(`{ intake(repository:%q, intake:%q) { found intake { coordinate } } }`, f.repository, quarantined), nil)
	result := show["intake"].(map[string]any)
	if result["found"].(bool) || result["intake"] != nil {
		t.Fatal("a quarantined request was disclosed")
	}
}

// A page boundary is only meaningful inside the query and generation it was
// drawn for. Paging must be exact rather than approximate: two pages of one
// must contain the whole set, once each, in the store's own order.
func TestTaskPagingIsExactAndCursorBound(t *testing.T) {
	f := newFixture(t, false)
	document := fmt.Sprintf(`{ tasks(repository:%q, limit:2, cursor:$c) { tasks { id } nextCursor } }`, f.repository)
	document = strings.Replace(document, "$c", `""`, 1)
	first := f.execData(t, document, nil)
	page := first["tasks"].(map[string]any)
	ids := taskIDs(page["tasks"].([]any))
	cursor := page["nextCursor"].(string)
	if len(ids) != 2 || cursor == "" {
		t.Fatalf("first page = %v cursor=%q", ids, cursor)
	}
	next := f.execData(t, fmt.Sprintf(`{ tasks(repository:%q, limit:2, cursor:%q) { tasks { id } nextCursor } }`, f.repository, cursor), nil)
	page = next["tasks"].(map[string]any)
	ids = append(ids, taskIDs(page["tasks"].([]any))...)
	if len(ids) != 3 {
		t.Fatalf("paging produced %v, want the three fixture tasks exactly once", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("task %s appeared twice across pages", id)
		}
		seen[id] = true
	}

	// A cursor from one query may not resume another. Presenting the tasks
	// cursor to search would otherwise answer from a boundary drawn over a
	// different ordering.
	codes := f.execErrors(t, fmt.Sprintf(`{ search(repository:%q, text:"first", cursor:%q) { nextCursor } }`, f.repository, cursor), nil)
	if len(codes) != 1 || codes[0] != CodeBadUserInput {
		t.Fatalf("a foreign cursor was accepted or misclassified: %v", codes)
	}
}

func taskIDs(rows []any) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.(map[string]any)["id"].(string))
	}
	return out
}

// The dependency traversal is the one graph this API computes rather than
// delegates, so its ordering, cycle handling, and bounds are proven directly.
func TestDependencyTraversalIsBoundedDeterministicAndProven(t *testing.T) {
	f := newFixture(t, false)
	data := f.execData(t, fmt.Sprintf(
		`{ taskGraph(repository:%q, task:"task-1", direction:"outbound", maxDepth:4) { nodes { depth task { id } } edges { sourceTaskId targetTaskId depth targetPresent } proof { nodeCount edgeCount deepestReached depthLimited scanTruncated completeness } } }`,
		f.repository), nil)
	graph := data["taskGraph"].(map[string]any)
	nodes := graph["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("outbound traversal reached %d nodes, want task-2 and task-3", len(nodes))
	}
	if id := nodes[0].(map[string]any)["task"].(map[string]any)["id"].(string); id != "task-2" {
		t.Fatalf("first node = %s, want the depth-1 neighbour task-2", id)
	}
	proof := graph["proof"].(map[string]any)
	if proof["completeness"].(string) != "complete" || proof["depthLimited"].(bool) || proof["scanTruncated"].(bool) {
		t.Fatalf("a fully traversed graph reported %v", proof)
	}

	// A shallower bound must say so rather than quietly return less -- and,
	// because saying so makes the evidence non-authoritative, it must refuse
	// entirely unless the caller explicitly accepted a qualified answer.
	codes := f.execErrors(t, fmt.Sprintf(
		`{ taskGraph(repository:%q, task:"task-1", direction:"outbound", maxDepth:1) { proof { depthLimited } } }`,
		f.repository), nil)
	if len(codes) != 1 || codes[0] != CodeIncompleteEvidence {
		t.Fatalf("a depth-limited traversal was returned as settled: %v", codes)
	}
	shallow := f.execData(t, fmt.Sprintf(
		`{ taskGraph(repository:%q, task:"task-1", direction:"outbound", maxDepth:1, allowIncomplete:true) { nodes { task { id } } proof { depthLimited completeness } } }`,
		f.repository), nil)
	shallowProof := shallow["taskGraph"].(map[string]any)["proof"].(map[string]any)
	if !shallowProof["depthLimited"].(bool) || shallowProof["completeness"].(string) == "complete" {
		t.Fatalf("a depth-limited traversal reported %v", shallowProof)
	}
}
