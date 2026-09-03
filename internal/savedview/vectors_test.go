package savedview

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

var updateVectors = flag.Bool("update-saved-view-vectors", false, "rewrite the saved-view golden vectors")

// vector is one frozen cross-language evaluation case: a complete question, the
// tolerances it was asked under, and the exact answer it must produce.
//
// These files are the contract a TypeScript port is proven against. The web
// client evaluates views relay-direct, so "the same view means the same thing in
// the browser" cannot be a claim -- it has to be a corpus both implementations
// run.
type vector struct {
	Name    string            `json:"name"`
	About   string            `json:"about"`
	Options vectorOptions     `json:"options"`
	Input   EvaluationInput   `json:"input"`
	Error   string            `json:"error,omitempty"`
	Result  *EvaluationResult `json:"result,omitempty"`
}

type vectorOptions struct {
	AllowIncomplete bool `json:"allow_incomplete,omitempty"`
	Limit           int  `json:"limit,omitempty"`
}

func (o vectorOptions) evaluation() EvaluationOptions {
	return EvaluationOptions{AllowIncomplete: o.AllowIncomplete, Limit: o.Limit}
}

const vectorDir = "testdata/v1"

func vectorCorpus(t *testing.T) []vector {
	t.Helper()
	f := newFixture(t)
	blocks := []protocol.ViewGraphRelation{protocol.ViewRelationBlocks}
	priority := int32(1)
	due := func(at int64) func(*protocol.TaskStateV3) {
		return func(s *protocol.TaskStateV3) { value := at; s.DueAt = &value }
	}

	basicTasks := []TaskFact{
		task("t-1", func(s *protocol.TaskStateV3) { s.Status = "todo"; s.Assignee = "alice"; s.UpdatedAt = int64Ptr(300) }),
		task("t-2", func(s *protocol.TaskStateV3) { s.Status = "in-progress"; s.UpdatedAt = int64Ptr(200) }),
		task("t-3", func(s *protocol.TaskStateV3) { s.Status = "done"; s.UpdatedAt = int64Ptr(100) }),
	}

	nested := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
			protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{
				statusIn("todo"),
				predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0, 1}}),
			}},
			protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{
				predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing}),
			}},
		}}
		v.Filter = &node
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortTaskID, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	})

	relativeFrom, relativeTo := int32(0), int32(1)
	dates := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorRange,
			From: &protocol.ViewDateBoundV1{RelativeDays: &relativeFrom},
			To:   &protocol.ViewDateBoundV1{RelativeDays: &relativeTo},
		})
		v.Filter = &node
	})

	graph := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDependencyTo, Operator: protocol.ViewOperatorTraverse,
			Values: []string{"t-3"}, Relations: blocks, Depth: 2,
		})
		v.Filter = &node
	})
	graphInput := f.input(graph, []TaskFact{task("t-1", nil), task("t-2", nil), task("t-3", nil)})
	graphInput.Facts.Graph.Edges = []GraphEdgeFact{
		{SourceTaskID: "t-1", Relation: protocol.ViewRelationBlocks, Target: "t-2", TargetIsTask: true},
		{SourceTaskID: "t-2", Relation: protocol.ViewRelationBlocks, Target: "t-3", TargetIsTask: true},
	}

	relevance := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"gap", "relay"},
		})
		v.Filter = &node
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortRelevance, Direction: protocol.ViewSortDescending, Nulls: protocol.ViewNullsLast}}
	})

	grouped := f.view(t, func(v *protocol.SavedViewV1) {
		v.Group = &protocol.ViewGroupV1{Field: protocol.ViewGroupProject, Direction: protocol.ViewSortAscending}
		v.Display.Layout = protocol.ViewLayoutBoard
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortTaskID, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	})

	unknownGraph := f.input(graph, []TaskFact{task("t-1", nil), task("t-2", nil), task("t-3", nil)})
	unknownGraph.Facts.Graph = GraphFacts{Complete: false, Reason: "coverage gap"}

	return []vector{
		{
			Name:  "status-in-default-sort",
			About: "A flat status filter under the frozen default ordering: updated-at descending, nulls last, task id breaking ties.",
			Input: f.input(f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("in-progress", "todo"); v.Filter = &node }), basicTasks),
		},
		{
			Name:  "nested-or-not",
			About: "Nested Boolean logic no flat conjunctive query can express: (status OR priority) AND NOT is-missing.",
			Input: f.input(nested, []TaskFact{
				task("t-1", func(s *protocol.TaskStateV3) { s.Status = "todo"; s.Assignee = "alice" }),
				task("t-2", func(s *protocol.TaskStateV3) { s.Status = "todo" }),
				task("t-3", func(s *protocol.TaskStateV3) { s.Status = "done"; s.Assignee = "bob"; s.Priority = &priority }),
			}),
		},
		{
			Name:  "relative-dates-across-a-dst-boundary",
			About: "Relative day bounds resolved once, in the view's zone, on a spring-forward morning: the local day is 23 hours long and the interval is half-open.",
			Input: f.input(dates, []TaskFact{
				task("t-before", due(1772956799)),
				task("t-start", due(1772956800)),
				task("t-inside", due(1772960400)),
				task("t-end", due(1773039600)),
				task("t-undated", nil),
			}),
		},
		{
			Name:  "graph-bounded-traversal",
			About: "Bounded transitive reachability over a pinned dependency snapshot.",
			Input: graphInput,
		},
		{
			Name:    "graph-incomplete-is-unknown",
			About:   "An incomplete graph cannot prove a negative: unproven tasks are unknown, and the run is qualified rather than exhaustive.",
			Options: vectorOptions{AllowIncomplete: true},
			Input:   unknownGraph,
		},
		{
			Name:  "full-text-relevance",
			About: "Full-text matching and ranking through the landed tokenizer: all terms must occur, and field weights order the result.",
			Input: f.input(relevance, []TaskFact{
				task("t-title", func(s *protocol.TaskStateV3) { s.Title = "Relay gap detected" }),
				task("t-body", func(s *protocol.TaskStateV3) {
					s.Title = "Something else"
					s.Description = "the relay reported a gap"
				}),
				task("t-miss", func(s *protocol.TaskStateV3) { s.Title = "unrelated" }),
			}),
		},
		{
			Name:  "grouping-by-project",
			About: "Grouping is presentation: a task in two projects appears in both buckets, membership is unchanged, and the missing bucket sorts last.",
			Input: f.input(grouped, []TaskFact{
				task("t-1", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{f.otherProj, f.project} }),
				task("t-2", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{f.otherProj} }),
				task("t-3", nil),
			}),
		},
		{
			Name:    "limit-truncates-the-ordered-page",
			About:   "A limit cuts the ordered answer and says so; the evidence still reports the full match count.",
			Options: vectorOptions{Limit: 2},
			Input:   f.input(f.view(t, nil), basicTasks),
		},
	}
}

func int64Ptr(value int64) *int64 { return &value }

// The golden vectors are regenerated from the corpus and then re-verified from
// disk, so a stored file always describes an evaluation this implementation
// actually performs -- and a port can be held to the same file.
func TestSavedViewGoldenVectors(t *testing.T) {
	corpus := vectorCorpus(t)
	if *updateVectors {
		if err := os.MkdirAll(vectorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, candidate := range corpus {
			result, err := Evaluate(candidate.Input, candidate.Options.evaluation())
			if err != nil {
				candidate.Error = err.Error()
			} else {
				candidate.Result = &result
			}
			canonical, err := CanonicalEvaluationInput(candidate.Input)
			if err != nil {
				t.Fatal(err)
			}
			candidate.Input = canonical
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
		t.Fatalf("found %d vectors on disk, want %d; run go test ./internal/savedview -update-saved-view-vectors", len(paths), len(corpus))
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
			result, err := Evaluate(stored.Input, stored.Options.evaluation())
			if stored.Error != "" {
				if err == nil || err.Error() != stored.Error {
					t.Fatalf("vector error = %v, want %q", err, stored.Error)
				}
				return
			}
			if err != nil {
				t.Fatalf("stored vector no longer evaluates: %v", err)
			}
			if stored.Result == nil {
				t.Fatal("a non-error vector must carry its result")
			}
			if !reflect.DeepEqual(result, *stored.Result) {
				got, _ := json.MarshalIndent(result, "", "  ")
				t.Fatalf("evaluation drifted from the frozen vector:\n%s", got)
			}

			// The stored input is already canonical, so a port can hash the
			// file's own bytes rather than reproducing the canonicalizer first.
			canonical, err := CanonicalEvaluationInput(stored.Input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(canonical, stored.Input) {
				t.Fatal("the stored vector input is not canonical")
			}
			digest, err := EvaluationInputDigest(stored.Input)
			if err != nil {
				t.Fatal(err)
			}
			if digest != stored.Result.Evidence.InputDigest {
				t.Fatal("the stored evidence does not name its own input digest")
			}
		})
	}
}
