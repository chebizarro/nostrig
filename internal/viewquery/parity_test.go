package viewquery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	lexical "github.com/chebizarro/nostrig/internal/search"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

const (
	parityGeneration = "generation"
	parityLimit      = 500
)

type corpus struct {
	repository string
	owner      string
	policy     string
	coordinate string
	project    string
	otherProj  string
	cycle      string
	team       string
	states     []protocol.TaskStateV3
	at         time.Time
}

func newCorpus(t *testing.T, tasks int) *corpus {
	t.Helper()
	c := &corpus{owner: strings.Repeat("a", 64), at: time.Unix(1_772_962_200, 0).UTC()}
	c.repository = "30617:" + c.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + c.owner + ":" + policyD
	if c.coordinate, err = protocol.SavedViewCoordinate(c.owner, protocol.ViewScopePersonal, c.repository, "parity"); err != nil {
		t.Fatal(err)
	}
	if c.project, err = protocol.ProjectCoordinate(protocol.EntityProject, c.owner, c.repository, "apollo"); err != nil {
		t.Fatal(err)
	}
	if c.otherProj, err = protocol.ProjectCoordinate(protocol.EntityProject, c.owner, c.repository, "borealis"); err != nil {
		t.Fatal(err)
	}
	if c.cycle, err = protocol.CycleCoordinate(c.owner, c.repository, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, c.owner, c.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if c.team, err = protocol.EntityCoordinate(protocol.EntityTeam, c.owner, organization, "fleet"); err != nil {
		t.Fatal(err)
	}

	// Statuses deliberately include a non-canonical spelling: the index stores a
	// normalized status column, so a reference evaluator that compared the raw
	// field would disagree with it on exactly this row.
	statuses := []string{"todo", "in-progress", "done", "Open", "blocked"}
	categories := []protocol.StatusCategory{
		protocol.StatusUnstarted, protocol.StatusStarted, protocol.StatusCompleted,
		protocol.StatusTriage, protocol.StatusBacklog,
	}
	assignees := []string{"", "alice", "bob", "carol"}
	issueTypes := []string{"", "bug", "task", "chore"}
	labelPool := []string{"ops", "ui", "infra", "urgent"}
	words := []string{"relay", "gap", "index", "cycle", "view", "fold"}

	random := rand.New(rand.NewSource(20260902))
	c.states = make([]protocol.TaskStateV3, 0, tasks)
	for index := 0; index < tasks; index++ {
		state := protocol.TaskStateV3{
			ID:             fmt.Sprintf("t-%03d", index),
			Repository:     c.repository,
			Title:          strings.Join(pick(random, words, 2), " "),
			Description:    strings.Join(pick(random, words, 3), " "),
			Status:         statuses[random.Intn(len(statuses))],
			StatusCategory: categories[random.Intn(len(categories))],
			Assignee:       assignees[random.Intn(len(assignees))],
			IssueType:      issueTypes[random.Intn(len(issueTypes))],
		}
		if random.Intn(4) != 0 {
			priority := int32(random.Intn(5))
			state.Priority = &priority
		}
		if random.Intn(3) != 0 {
			state.Labels = pick(random, labelPool, 1+random.Intn(2))
		}
		if random.Intn(3) != 0 {
			created := int64(1_772_000_000 + random.Intn(2_000_000))
			state.CreatedAt = &created
		}
		if random.Intn(3) != 0 {
			updated := int64(1_772_500_000 + random.Intn(2_000_000))
			state.UpdatedAt = &updated
		}
		if random.Intn(2) == 0 {
			due := int64(1_772_900_000 + random.Intn(200_000))
			state.DueAt = &due
		}
		switch random.Intn(4) {
		case 0:
			state.ProjectIDs = []string{c.project}
		case 1:
			state.ProjectIDs = []string{c.otherProj, c.project}
		case 2:
			state.ProjectIDs = []string{c.otherProj}
		}
		if random.Intn(3) == 0 {
			state.CycleID = c.cycle
		}
		if random.Intn(3) == 0 {
			state.TeamID = c.team
		}
		if random.Intn(11) == 0 {
			deleted := int64(1_772_999_999)
			state.DeletedAt = &deleted
		}
		if random.Intn(7) == 0 {
			parent := fmt.Sprintf("t-%03d", random.Intn(tasks))
			if parent != state.ID {
				state.ParentID = parent
			}
		}
		c.states = append(c.states, state)
	}
	return c
}

func pick(random *rand.Rand, pool []string, count int) []string {
	chosen := map[string]struct{}{}
	for len(chosen) < count {
		chosen[pool[random.Intn(len(pool))]] = struct{}{}
	}
	out := make([]string, 0, len(chosen))
	for value := range chosen {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func (c *corpus) facts() savedview.FactSnapshot {
	tasks := make([]savedview.TaskFact, 0, len(c.states))
	for _, state := range c.states {
		document, err := lexical.Build(state.Title, state.Description, state.Design, state.Notes, nil)
		if err != nil {
			panic(err)
		}
		tasks = append(tasks, savedview.TaskFact{
			TaskID: state.ID, State: state, Document: document, TextComplete: true, Complete: true,
		})
	}
	return savedview.FactSnapshot{
		Repository: c.repository, GenerationID: parityGeneration, Tasks: tasks,
		Projects: savedview.ScopeFacts{Complete: true},
		Cycles:   savedview.ScopeFacts{Complete: true},
		Teams:    savedview.ScopeFacts{Complete: true},
		Graph:    savedview.GraphFacts{Complete: true},
	}
}

// store writes every corpus task as a projection, so the two paths read one
// fact set rather than two hand-kept copies of it.
func (c *corpus) store(t *testing.T) *indexsqlite.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, t.TempDir()+"/index.db", indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: c.repository, GenerationID: parityGeneration,
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory,
			InputSetDigest: indexstore.DigestBytes([]byte(parityGeneration)),
		}); err != nil {
			return err
		}
		for _, state := range c.states {
			record, err := taskRecord(state)
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func taskRecord(state protocol.TaskStateV3) (indexstore.TaskRecord, error) {
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
		ProtocolVersion: "3", MaterializerVersion: "viewquery-parity", Task: state,
	})
	if err != nil {
		return indexstore.TaskRecord{}, err
	}
	return indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key:                      indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID},
		ProjectionGeneration:     parityGeneration,
		CheckpointJSON:           checkpoint,
		MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion:          "3", MaterializerVersion: "viewquery-parity",
	})
}

func (c *corpus) view(t *testing.T, filter *protocol.ViewExpressionV1) protocol.SavedViewV1 {
	t.Helper()
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: c.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: c.repository, ID: "parity",
		ViewCoordinate: c.coordinate, Action: protocol.SavedViewActionCreate,
		Owner: c.owner, Visibility: protocol.ViewVisibilityPersonal,
		Policy: c.policy, PolicyEventID: strings.Repeat("c", 64),
		Name: "Parity", TimeZone: "America/Vancouver", Filter: filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
	canonical, err := protocol.CanonicalSavedViewV1(payload)
	if err != nil {
		t.Fatalf("generated view is not valid: %v", err)
	}
	return canonical
}

func predicateNode(p protocol.ViewPredicateV1) protocol.ViewExpressionV1 {
	return protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &p}
}

// generator produces predicates across the whole AST vocabulary, including the
// shapes no flat query can express. Half the value of this corpus is the cases
// that must degrade rather than the ones that must compile.
func (c *corpus) predicates(random *rand.Rand) []protocol.ViewExpressionV1 {
	relative := func(days int32) *protocol.ViewDateBoundV1 { return &protocol.ViewDateBoundV1{RelativeDays: &days} }
	absolute := func(at int64) *protocol.ViewDateBoundV1 { return &protocol.ViewDateBoundV1{At: &at} }
	pool := []protocol.ViewExpressionV1{
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo", "open"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"done"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatusCategory, Operator: protocol.ViewOperatorIn, Values: []string{string(protocol.StatusStarted), string(protocol.StatusUnstarted)}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIn, Values: []string{"alice", "bob"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0, 1, 2}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIsMissing}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldIssueType, Operator: protocol.ViewOperatorIn, Values: []string{"bug"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldLabels, Operator: protocol.ViewOperatorContainsAll, Values: []string{"ops"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldLabels, Operator: protocol.ViewOperatorContainsAny, Values: []string{"ui", "urgent"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldLabels, Operator: protocol.ViewOperatorIsMissing}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldCreatedAt, Operator: protocol.ViewOperatorRange, From: absolute(1_772_400_000), To: absolute(1_773_400_000)}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldUpdatedAt, Operator: protocol.ViewOperatorRange, From: absolute(1_773_000_000)}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorRange, From: relative(-1), To: relative(2)}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorIsMissing}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldProject, Operator: protocol.ViewOperatorIn, Values: []string{c.project}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldProject, Operator: protocol.ViewOperatorIsMissing}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldCycle, Operator: protocol.ViewOperatorIn, Values: []string{c.cycle}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldTeam, Operator: protocol.ViewOperatorIn, Values: []string{c.team}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"relay"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"gap", "index"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldDescendantOf, Operator: protocol.ViewOperatorTraverse, Values: []string{"t-001"}, Depth: 3}),
	}
	random.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	return pool
}

// randomFilter builds a bounded random AST: conjunctions, disjunctions, and
// negations over the predicate pool.
func (c *corpus) randomFilter(random *rand.Rand, depth int) *protocol.ViewExpressionV1 {
	pool := c.predicates(random)
	var node protocol.ViewExpressionV1
	switch shape := random.Intn(6); {
	case shape == 0 && depth > 0:
		node = protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{pool[0], pool[1]}}
	case shape == 1 && depth > 0:
		node = protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{pool[0]}}
	case shape == 2 && depth > 0:
		inner := c.randomFilter(random, depth-1)
		node = protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{pool[0], *inner}}
	case shape == 3:
		node = protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{pool[0], pool[1], pool[2]}}
	case shape == 4:
		node = protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{pool[0], pool[1]}}
	default:
		node = pool[0]
	}
	return &node
}

// candidates runs the compiled plan against the index and returns the task IDs
// it selected.
func candidates(t *testing.T, store *indexsqlite.Store, plan viewquery.Plan) []string {
	t.Helper()
	ctx := context.Background()
	var ids []string
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		if plan.Search != nil {
			search := *plan.Search
			search.Limit = parityLimit
			page, err := tx.SearchTasks(ctx, parityGeneration, search)
			if err != nil {
				return err
			}
			if page.NextCursor != "" {
				return fmt.Errorf("parity corpus overflowed one search page")
			}
			for _, hit := range page.Hits {
				ids = append(ids, hit.Task.Key.TaskID)
			}
			return nil
		}
		query := plan.Query
		query.Limit = parityLimit
		page, err := tx.QueryTasks(ctx, parityGeneration, query)
		if err != nil {
			return err
		}
		if page.NextCursor != "" {
			return fmt.Errorf("parity corpus overflowed one query page")
		}
		for _, task := range page.Tasks {
			ids = append(ids, task.Key.TaskID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("candidate query failed: %v", err)
	}
	sort.Strings(ids)
	return ids
}

func referenceMatches(t *testing.T, c *corpus, view protocol.SavedViewV1) []string {
	t.Helper()
	result, err := savedview.Evaluate(savedview.EvaluationInput{
		View: view, ViewEventID: strings.Repeat("d", 64),
		Facts: c.facts(), EvaluatedAt: c.at.Unix(),
	}, savedview.EvaluationOptions{})
	if err != nil {
		t.Fatalf("reference evaluation failed: %v", err)
	}
	ids := make([]string, 0, len(result.Matches))
	for _, match := range result.Matches {
		ids = append(ids, match.TaskID)
	}
	sort.Strings(ids)
	return ids
}

// The agreement guarantee, checked over a generated corpus: the compiled query
// never loses a real match, and when it claims to be exact it is exactly right.
//
// This is the property the whole optimization rests on. A prefilter that
// dropped one match would make a saved view quietly answer a different question
// on the server than in a browser, and no unit test of either side alone could
// see it.
func TestCompiledQueryAgreesWithTheReferenceEvaluator(t *testing.T) {
	c := newCorpus(t, 60)
	store := c.store(t)
	random := rand.New(rand.NewSource(6060842))

	exact, prefilter, referenceOnly := 0, 0, 0
	for round := 0; round < 240; round++ {
		filter := c.randomFilter(random, 2)
		view := c.view(t, filter)
		plan, err := viewquery.Compile(view, c.at)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if (plan.Capability == viewquery.CapabilityExact) == plan.RequiresReference {
			t.Fatalf("plan %+v disagrees with itself about needing the evaluator", plan)
		}
		if (len(plan.Reasons) == 0) != (plan.Capability == viewquery.CapabilityExact) {
			t.Fatalf("plan %+v reports capability and reasons inconsistently", plan)
		}
		selected := candidates(t, store, plan)
		matches := referenceMatches(t, c, view)
		if missing := missingFrom(selected, matches); len(missing) != 0 {
			body, _ := json.Marshal(view.Filter)
			t.Fatalf("round %d: candidates lost real matches %v\nplan=%+v\nfilter=%s", round, missing, plan, body)
		}
		switch plan.Capability {
		case viewquery.CapabilityExact:
			exact++
			if !equalIDs(selected, matches) {
				body, _ := json.Marshal(view.Filter)
				t.Fatalf("round %d: exact plan selected %v, reference matched %v\nfilter=%s", round, selected, matches, body)
			}
		case viewquery.CapabilityPrefilter:
			prefilter++
		default:
			referenceOnly++
			if len(plan.Query.Statuses)+len(plan.Query.Assignees)+len(plan.Query.Priorities) != 0 {
				t.Fatalf("round %d: a reference-only plan still narrowed: %+v", round, plan.Query)
			}
		}
	}
	// A corpus that never produced all three capabilities would be proving much
	// less than it looks like it is.
	if exact == 0 || prefilter == 0 || referenceOnly == 0 {
		t.Fatalf("capability coverage exact=%d prefilter=%d reference-only=%d", exact, prefilter, referenceOnly)
	}
}

// Single-edit mutants of one view are where a compiler that hard-codes an
// assumption shows up: flipping an operator, a bound, or a Boolean shape must
// change the plan honestly rather than keeping a stale narrowing.
func TestSingleEditMutantsPreserveAgreement(t *testing.T) {
	c := newCorpus(t, 40)
	store := c.store(t)
	base := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	})
	other := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0, 1},
	})
	missing := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing,
	})
	text := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"relay"},
	})
	graph := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldDescendantOf, Operator: protocol.ViewOperatorTraverse,
		Values: []string{"t-001"}, Depth: 4,
	})
	conjunction := func(children ...protocol.ViewExpressionV1) *protocol.ViewExpressionV1 {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: children}
		return &node
	}

	mutants := map[string]struct {
		filter *protocol.ViewExpressionV1
		want   viewquery.Capability
	}{
		"single predicate":        {filter: &base, want: viewquery.CapabilityExact},
		"two compilable fields":   {filter: conjunction(base, other), want: viewquery.CapabilityExact},
		"one field twice":         {filter: conjunction(base, mutate(base, "done")), want: viewquery.CapabilityPrefilter},
		"with an is-missing":      {filter: conjunction(base, missing), want: viewquery.CapabilityPrefilter},
		"with a graph predicate":  {filter: conjunction(base, graph), want: viewquery.CapabilityPrefilter},
		"full text alone":         {filter: &text, want: viewquery.CapabilityExact},
		"full text plus a status": {filter: conjunction(base, text), want: viewquery.CapabilityExact},
		"two full-text questions": {filter: conjunction(text, mutateTerms(text, "gap")), want: viewquery.CapabilityPrefilter},
		"negated": {filter: func() *protocol.ViewExpressionV1 {
			node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{base}}
			return &node
		}(), want: viewquery.CapabilityReferenceOnly},
		"disjunction": {filter: func() *protocol.ViewExpressionV1 {
			node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{base, other}}
			return &node
		}(), want: viewquery.CapabilityReferenceOnly},
		"conjunction containing a disjunction": {filter: conjunction(base, protocol.ViewExpressionV1{
			Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{other, missing},
		}), want: viewquery.CapabilityPrefilter},
		"no filter at all": {filter: nil, want: viewquery.CapabilityExact},
	}
	for name, mutant := range mutants {
		t.Run(name, func(t *testing.T) {
			view := c.view(t, mutant.filter)
			plan, err := viewquery.Compile(view, c.at)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Capability != mutant.want {
				t.Fatalf("capability = %q (%v), want %q", plan.Capability, plan.Reasons, mutant.want)
			}
			selected := candidates(t, store, plan)
			matches := referenceMatches(t, c, view)
			if lost := missingFrom(selected, matches); len(lost) != 0 {
				t.Fatalf("candidates lost real matches %v", lost)
			}
			if plan.Capability == viewquery.CapabilityExact && !equalIDs(selected, matches) {
				t.Fatalf("exact plan selected %v, reference matched %v", selected, matches)
			}
		})
	}
}

// A relative bound is compiled against the instant the plan was made, in the
// view's zone, and the half-open interval survives the conversion to the
// store's inclusive one.
func TestRelativeBoundsCompileToTheSameHalfOpenInterval(t *testing.T) {
	c := newCorpus(t, 4)
	from, to := int32(0), int32(1)
	filter := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorRange,
		From: &protocol.ViewDateBoundV1{RelativeDays: &from},
		To:   &protocol.ViewDateBoundV1{RelativeDays: &to},
	})
	view := c.view(t, &filter)
	at := time.Date(2026, 3, 8, 9, 30, 0, 0, time.UTC)
	plan, err := viewquery.Compile(view, at)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Capability != viewquery.CapabilityExact {
		t.Fatalf("capability = %q %v", plan.Capability, plan.Reasons)
	}
	dayStart := time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC).Unix()
	nextStart := time.Date(2026, 3, 9, 7, 0, 0, 0, time.UTC).Unix()
	if plan.Query.DueAt.Min == nil || *plan.Query.DueAt.Min != dayStart {
		t.Fatalf("min = %v, want %d", plan.Query.DueAt.Min, dayStart)
	}
	// The store's range is inclusive, so the exclusive upper bound becomes the
	// last second inside the interval rather than the first second outside it.
	if plan.Query.DueAt.Max == nil || *plan.Query.DueAt.Max != nextStart-1 {
		t.Fatalf("max = %v, want %d", plan.Query.DueAt.Max, nextStart-1)
	}
	if plan.EvaluatedAt != at.Unix() {
		t.Fatalf("plan instant = %d", plan.EvaluatedAt)
	}
}

// A tombstone has no question, so it has no query either.
func TestDeletedViewsDoNotCompile(t *testing.T) {
	c := newCorpus(t, 1)
	view := c.view(t, nil)
	view.Action = protocol.SavedViewActionDelete
	view.PreviousEventID = strings.Repeat("e", 64)
	view.Filter, view.Sort, view.Display = nil, nil, nil
	if _, err := viewquery.Compile(view, c.at); err == nil {
		t.Fatal("a deleted view compiled to a query")
	}
}

func mutate(node protocol.ViewExpressionV1, value string) protocol.ViewExpressionV1 {
	predicate := *node.Predicate
	predicate.Values = []string{value}
	return protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &predicate}
}

func mutateTerms(node protocol.ViewExpressionV1, term string) protocol.ViewExpressionV1 {
	predicate := *node.Predicate
	predicate.Terms = []string{term}
	return protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &predicate}
}

func missingFrom(selected, matches []string) []string {
	have := map[string]struct{}{}
	for _, id := range selected {
		have[id] = struct{}{}
	}
	var missing []string
	for _, id := range matches {
		if _, ok := have[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

func equalIDs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
