package savedview

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

type fixture struct {
	owner       string
	repository  string
	policy      string
	policyEvent string
	coordinate  string
	viewEventID string
	project     string
	otherProj   string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	f := fixture{
		owner:       strings.Repeat("a", 64),
		policyEvent: strings.Repeat("c", 64),
		viewEventID: strings.Repeat("d", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.coordinate, err = protocol.SavedViewCoordinate(f.owner, protocol.ViewScopePersonal, f.repository, "my-work"); err != nil {
		t.Fatal(err)
	}
	if f.project, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "apollo"); err != nil {
		t.Fatal(err)
	}
	if f.otherProj, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "borealis"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) view(t *testing.T, mutate func(*protocol.SavedViewV1)) protocol.SavedViewV1 {
	t.Helper()
	payload := protocol.SavedViewV1{
		Schema:         protocol.SchemaSavedViewV1,
		Repository:     f.repository,
		Scope:          protocol.ViewScopePersonal,
		ScopeToken:     f.repository,
		ID:             "my-work",
		ViewCoordinate: f.coordinate,
		Action:         protocol.SavedViewActionCreate,
		Owner:          f.owner,
		Visibility:     protocol.ViewVisibilityPersonal,
		Policy:         f.policy,
		PolicyEventID:  f.policyEvent,
		Name:           "My work",
		TimeZone:       "America/Vancouver",
		Display: &protocol.ViewDisplayV1{
			Layout:  protocol.ViewLayoutList,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
			Density: protocol.ViewDensityComfortable,
		},
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalSavedViewV1(payload)
	if err != nil {
		t.Fatalf("test view is not valid: %v", err)
	}
	return canonical
}

// evaluatedAt is 2026-03-08T09:30:00Z, which is 01:30 in America/Vancouver on
// the morning that zone springs forward. Every relative-date expectation below
// is computed independently in UTC, so a zone bug cannot agree with itself.
var evaluatedAt = time.Date(2026, 3, 8, 9, 30, 0, 0, time.UTC).Unix()

func (f fixture) input(view protocol.SavedViewV1, tasks []TaskFact) EvaluationInput {
	return EvaluationInput{
		View:        view,
		ViewEventID: f.viewEventID,
		EvaluatedAt: evaluatedAt,
		Facts: FactSnapshot{
			Repository:   f.repository,
			GenerationID: "gen-1",
			Tasks:        tasks,
			Projects:     ScopeFacts{Complete: true},
			Cycles:       ScopeFacts{Complete: true},
			Teams:        ScopeFacts{Complete: true},
			Graph:        GraphFacts{Complete: true},
		},
	}
}

func task(id string, mutate func(*protocol.TaskStateV3)) TaskFact {
	state := protocol.TaskStateV3{
		ID:             id,
		Title:          id,
		Status:         "todo",
		StatusCategory: protocol.StatusUnstarted,
	}
	if mutate != nil {
		mutate(&state)
	}
	document, err := search.Build(state.Title, state.Description, state.Design, state.Notes, nil)
	if err != nil {
		panic(err)
	}
	return TaskFact{TaskID: id, State: state, Document: document, TextComplete: true, Complete: true}
}

func predicate(p protocol.ViewPredicateV1) protocol.ViewExpressionV1 {
	return protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &p}
}

func statusIn(values ...string) protocol.ViewExpressionV1 {
	return predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: values})
}

func matchedIDs(result EvaluationResult) []string {
	ids := make([]string, 0, len(result.Matches))
	for _, match := range result.Matches {
		ids = append(ids, match.TaskID)
	}
	return ids
}

func mustEvaluate(t *testing.T, input EvaluationInput, options EvaluationOptions) EvaluationResult {
	t.Helper()
	result, err := Evaluate(input, options)
	if err != nil {
		t.Fatalf("evaluation failed: %v", err)
	}
	return result
}

// Composition is strong Kleene: a proven false settles a conjunction even when a
// sibling is unknown, and a proven true settles a disjunction the same way. This
// is what keeps one unreadable task from poisoning a whole result.
func TestBooleanCompositionIsThreeValued(t *testing.T) {
	f := newFixture(t)
	graph := predicate(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldDependencyTo, Operator: protocol.ViewOperatorTraverse,
		Values: []string{"absent"}, Relations: []protocol.ViewGraphRelation{protocol.ViewRelationBlocks}, Depth: 1,
	})
	tasks := []TaskFact{
		task("t-1", func(s *protocol.TaskStateV3) { s.Status = "todo" }),
		task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" }),
	}

	// AND with an unknown graph predicate: t-2 is settled false by its status,
	// t-1 stays unknown.
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{statusIn("todo"), graph}}
		v.Filter = &node
	})
	input := f.input(view, tasks)
	input.Facts.Graph.Complete = false
	result := mustEvaluate(t, input, EvaluationOptions{AllowIncomplete: true})
	if len(result.Matches) != 0 || !reflect.DeepEqual(result.UnknownTaskIDs, []string{"t-1"}) {
		t.Fatalf("and: matches=%v unknown=%v", matchedIDs(result), result.UnknownTaskIDs)
	}
	if result.Evidence.Complete || !contains(result.Evidence.IncompleteReasons, ReasonGraphIncomplete) {
		t.Fatalf("evidence did not report the missing graph: %+v", result.Evidence)
	}

	// OR with an unknown graph predicate: t-1 is settled true by its status.
	orView := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{statusIn("todo"), graph}}
		v.Filter = &node
	})
	orInput := f.input(orView, tasks)
	orInput.Facts.Graph.Complete = false
	orResult := mustEvaluate(t, orInput, EvaluationOptions{AllowIncomplete: true})
	if !reflect.DeepEqual(matchedIDs(orResult), []string{"t-1"}) ||
		!reflect.DeepEqual(orResult.UnknownTaskIDs, []string{"t-2"}) {
		t.Fatalf("or: matches=%v unknown=%v", matchedIDs(orResult), orResult.UnknownTaskIDs)
	}

	// NOT of unknown is unknown, never true.
	notView := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{graph}}
		v.Filter = &node
	})
	notInput := f.input(notView, tasks)
	notInput.Facts.Graph.Complete = false
	notResult := mustEvaluate(t, notInput, EvaluationOptions{AllowIncomplete: true})
	if len(notResult.Matches) != 0 || len(notResult.UnknownTaskIDs) != 2 {
		t.Fatalf("not: matches=%v unknown=%v", matchedIDs(notResult), notResult.UnknownTaskIDs)
	}
}

// An unsettled result is never presented as a complete one. A caller either
// asks for the qualified answer explicitly or gets a refusal.
func TestIncompleteEvidenceRefusesUnlessAsked(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("todo"); v.Filter = &node })
	tasks := []TaskFact{task("t-1", nil), task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" })}

	input := f.input(view, tasks)
	input.Facts.Tasks[1].Complete = false
	input.Facts.Tasks[1].IncompleteReason = "projection pending"
	if _, err := Evaluate(input, EvaluationOptions{}); !errors.Is(err, ErrIncompleteEvidence) {
		t.Fatalf("an incomplete run was not refused: %v", err)
	}
	result := mustEvaluate(t, input, EvaluationOptions{AllowIncomplete: true})
	if !reflect.DeepEqual(matchedIDs(result), []string{"t-1"}) || !reflect.DeepEqual(result.UnknownTaskIDs, []string{"t-2"}) {
		t.Fatalf("qualified run = %v / %v", matchedIDs(result), result.UnknownTaskIDs)
	}
	if result.Evidence.Complete {
		t.Fatal("a qualified run labelled itself complete")
	}

	// An open coverage gap qualifies a run even when every task in hand is
	// settled: the task that has not arrived cannot be shown to be absent.
	gapped := f.input(view, []TaskFact{task("t-1", nil)})
	gapped.Facts.OpenGaps = []string{"gap-1"}
	if _, err := Evaluate(gapped, EvaluationOptions{}); !errors.Is(err, ErrIncompleteEvidence) {
		t.Fatalf("an open coverage gap did not qualify the run: %v", err)
	}

	// A settled run says so.
	settled := []TaskFact{task("t-1", nil), task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" })}
	clean := mustEvaluate(t, f.input(view, settled), EvaluationOptions{})
	if !clean.Evidence.Complete || len(clean.Evidence.IncompleteReasons) != 0 {
		t.Fatalf("a settled run reported %+v", clean.Evidence)
	}
}

// is-missing and NOT(in) are different questions. Conflating them is the classic
// filter bug: "not assigned to me" silently dropping every unassigned task.
func TestMissingIsNotTheNegationOfMembership(t *testing.T) {
	f := newFixture(t)
	assigned := task("t-1", func(s *protocol.TaskStateV3) { s.Assignee = "alice" })
	somebodyElse := task("t-2", func(s *protocol.TaskStateV3) { s.Assignee = "bob" })
	unassigned := task("t-3", nil)
	tasks := []TaskFact{assigned, somebodyElse, unassigned}

	missing := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing})
		v.Filter = &node
	})
	if got := matchedIDs(mustEvaluate(t, f.input(missing, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-3"}) {
		t.Fatalf("is-missing matched %v", got)
	}

	negated := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{
			predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIn, Values: []string{"alice"}}),
		}}
		v.Filter = &node
	})
	got := matchedIDs(mustEvaluate(t, f.input(negated, tasks), EvaluationOptions{}))
	if !reflect.DeepEqual(got, []string{"t-2", "t-3"}) {
		t.Fatalf("not(in) matched %v, so it does not include unassigned work", got)
	}

	// A collection predicate over an empty collection is false, never vacuously
	// true, because its value list can never be empty.
	labelled := task("t-4", func(s *protocol.TaskStateV3) { s.Labels = []string{"ops"} })
	all := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldLabels, Operator: protocol.ViewOperatorContainsAll, Values: []string{"ops"}})
		v.Filter = &node
	})
	if got := matchedIDs(mustEvaluate(t, f.input(all, []TaskFact{unassigned, labelled}), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-4"}) {
		t.Fatalf("contains-all over an empty label set matched %v", got)
	}
}

// A relative bound is one local day in the view's zone, resolved once against
// one explicit instant. On a spring-forward morning that day is 23 hours long,
// and a filter that quietly used UTC would include an hour that is not in it.
func TestRelativeDatesResolveInTheViewZone(t *testing.T) {
	f := newFixture(t)
	from := int32(0)
	to := int32(1)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorRange,
			From: &protocol.ViewDateBoundV1{RelativeDays: &from},
			To:   &protocol.ViewDateBoundV1{RelativeDays: &to},
		})
		v.Filter = &node
	})
	// Local midnight on 2026-03-08 in Vancouver is 08:00Z (PST); local midnight
	// the next day is 07:00Z (PDT). The interval is [08:00Z, 07:00Z+1d).
	dayStart := time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC).Unix()
	nextStart := time.Date(2026, 3, 9, 7, 0, 0, 0, time.UTC).Unix()
	if nextStart-dayStart != 23*3600 {
		t.Fatalf("the fixture is not a spring-forward day: %d seconds", nextStart-dayStart)
	}
	due := func(id string, at int64) TaskFact {
		return task(id, func(s *protocol.TaskStateV3) { value := at; s.DueAt = &value })
	}
	tasks := []TaskFact{
		due("t-before", dayStart-1),
		due("t-start", dayStart),
		due("t-inside", dayStart+3600),
		due("t-end", nextStart),
		due("t-undated", 0),
	}
	tasks[4] = task("t-undated", nil)
	got := matchedIDs(mustEvaluate(t, f.input(view, tasks), EvaluationOptions{}))
	if !reflect.DeepEqual(got, []string{"t-inside", "t-start"}) {
		t.Fatalf("relative day matched %v; the interval must be [from,to) in the view zone", got)
	}

	// Two instants inside the same local day resolve the same bounds, so a run
	// that straddles a minute boundary does not change its own question.
	later := f.input(view, tasks)
	later.EvaluatedAt = time.Date(2026, 3, 8, 20, 0, 0, 0, time.UTC).Unix()
	if again := matchedIDs(mustEvaluate(t, later, EvaluationOptions{})); !reflect.DeepEqual(again, got) {
		t.Fatalf("the same local day produced %v then %v", got, again)
	}
}

// Graph answers are bounded, deterministic, and honest: a positive stands over
// an incomplete snapshot, a negative does not, a cycle terminates, and a chain
// that leaves the snapshot is unknown rather than false.
func TestGraphTraversalIsBoundedAndHonest(t *testing.T) {
	f := newFixture(t)
	blocks := []protocol.ViewGraphRelation{protocol.ViewRelationBlocks}
	reaches := func(depth uint8, targets ...string) protocol.ViewExpressionV1 {
		return predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDependencyTo, Operator: protocol.ViewOperatorTraverse,
			Values: targets, Relations: blocks, Depth: depth,
		})
	}
	tasks := []TaskFact{task("t-1", nil), task("t-2", nil), task("t-3", nil)}
	edges := []GraphEdgeFact{
		{SourceTaskID: "t-1", Relation: protocol.ViewRelationBlocks, Target: "t-2", TargetIsTask: true},
		{SourceTaskID: "t-2", Relation: protocol.ViewRelationBlocks, Target: "t-3", TargetIsTask: true},
		{SourceTaskID: "t-3", Relation: protocol.ViewRelationBlocks, Target: "t-1", TargetIsTask: true},
	}

	direct := f.view(t, func(v *protocol.SavedViewV1) { node := reaches(1, "t-3"); v.Filter = &node })
	input := f.input(direct, tasks)
	input.Facts.Graph.Edges = edges
	if got := matchedIDs(mustEvaluate(t, input, EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-2"}) {
		t.Fatalf("a direct edge matched %v", got)
	}

	transitive := f.view(t, func(v *protocol.SavedViewV1) { node := reaches(3, "t-3"); v.Filter = &node })
	deep := f.input(transitive, tasks)
	deep.Facts.Graph.Edges = edges
	// The cycle t-1 -> t-2 -> t-3 -> t-1 terminates rather than looping, and
	// every task reaches t-3 within three hops.
	if got := matchedIDs(mustEvaluate(t, deep, EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-1", "t-2", "t-3"}) {
		t.Fatalf("bounded transitive traversal matched %v", got)
	}

	shallow := f.view(t, func(v *protocol.SavedViewV1) { node := reaches(1, "t-3"); v.Filter = &node })
	bounded := f.input(shallow, tasks)
	bounded.Facts.Graph.Edges = edges
	if got := matchedIDs(mustEvaluate(t, bounded, EvaluationOptions{})); len(got) != 1 {
		t.Fatalf("depth 1 matched %v, so the bound is not enforced", got)
	}

	// An incomplete snapshot cannot prove a negative, but a found edge is still
	// a found edge.
	qualified := f.input(direct, tasks)
	qualified.Facts.Graph = GraphFacts{Complete: false, Reason: "scan pending", Edges: edges}
	result := mustEvaluate(t, qualified, EvaluationOptions{AllowIncomplete: true})
	if !reflect.DeepEqual(matchedIDs(result), []string{"t-2"}) {
		t.Fatalf("a proven edge was lost over an incomplete graph: %v", matchedIDs(result))
	}
	if !reflect.DeepEqual(result.UnknownTaskIDs, []string{"t-1", "t-3"}) {
		t.Fatalf("unproven tasks over an incomplete graph = %v", result.UnknownTaskIDs)
	}

	// An external coordinate is reachable directly and is a leaf.
	external := f.view(t, func(v *protocol.SavedViewV1) { node := reaches(1, f.project); v.Filter = &node })
	externalInput := f.input(external, tasks)
	externalInput.Facts.Graph.Edges = append(append([]GraphEdgeFact(nil), edges...),
		GraphEdgeFact{SourceTaskID: "t-1", Relation: protocol.ViewRelationBlocks, Target: f.project})
	if got := matchedIDs(mustEvaluate(t, externalInput, EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-1"}) {
		t.Fatalf("an external target matched %v", got)
	}
}

func TestHierarchyTraversalReportsCorruptionRatherThanFalse(t *testing.T) {
	f := newFixture(t)
	descendantOf := func(depth uint8, ids ...string) protocol.ViewExpressionV1 {
		return predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDescendantOf, Operator: protocol.ViewOperatorTraverse, Values: ids, Depth: depth,
		})
	}
	tasks := []TaskFact{
		task("t-root", nil),
		task("t-child", func(s *protocol.TaskStateV3) { s.ParentID = "t-root" }),
		task("t-grandchild", func(s *protocol.TaskStateV3) { s.ParentID = "t-child" }),
	}
	view := f.view(t, func(v *protocol.SavedViewV1) { node := descendantOf(4, "t-root"); v.Filter = &node })
	if got := matchedIDs(mustEvaluate(t, f.input(view, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-child", "t-grandchild"}) {
		t.Fatalf("descendant-of matched %v", got)
	}

	ancestor := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldAncestorOf, Operator: protocol.ViewOperatorTraverse,
			Values: []string{"t-grandchild"}, Depth: 4,
		})
		v.Filter = &node
	})
	if got := matchedIDs(mustEvaluate(t, f.input(ancestor, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-child", "t-root"}) {
		t.Fatalf("ancestor-of matched %v", got)
	}

	// A parent that is not in the snapshot leaves the question unsettled.
	orphaned := []TaskFact{task("t-child", func(s *protocol.TaskStateV3) { s.ParentID = "t-missing" })}
	orphanResult, err := Evaluate(f.input(view, orphaned), EvaluationOptions{AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(orphanResult.UnknownTaskIDs, []string{"t-child"}) ||
		!contains(orphanResult.Evidence.IncompleteReasons, ReasonGraphTargetUnseen) {
		t.Fatalf("an orphaned parent chain reported %+v", orphanResult.Evidence)
	}

	// A looping parent chain is corrupt data, not an answer.
	looped := []TaskFact{
		task("t-a", func(s *protocol.TaskStateV3) { s.ParentID = "t-b" }),
		task("t-b", func(s *protocol.TaskStateV3) { s.ParentID = "t-a" }),
	}
	loopResult, err := Evaluate(f.input(view, looped), EvaluationOptions{AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(loopResult.Evidence.IncompleteReasons, ReasonHierarchyCycle) {
		t.Fatalf("a hierarchy cycle was answered rather than reported: %+v", loopResult.Evidence)
	}
}

// Ordering is total and deterministic: null placement is absolute, direction
// applies only to present values, and the task id breaks every remaining tie.
func TestOrderingIsTotalAndNullPlacementIsAbsolute(t *testing.T) {
	f := newFixture(t)
	due := func(id string, at *int64) TaskFact {
		return task(id, func(s *protocol.TaskStateV3) { s.DueAt = at })
	}
	early := int64(1_000)
	late := int64(2_000)
	tasks := []TaskFact{due("t-c", nil), due("t-a", &late), due("t-b", &early), due("t-d", nil)}

	ascending := f.view(t, func(v *protocol.SavedViewV1) {
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortDueAt, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	})
	if got := matchedIDs(mustEvaluate(t, f.input(ascending, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-b", "t-a", "t-c", "t-d"}) {
		t.Fatalf("ascending nulls-last = %v", got)
	}
	descending := f.view(t, func(v *protocol.SavedViewV1) {
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortDueAt, Direction: protocol.ViewSortDescending, Nulls: protocol.ViewNullsLast}}
	})
	if got := matchedIDs(mustEvaluate(t, f.input(descending, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-a", "t-b", "t-c", "t-d"}) {
		t.Fatalf("descending nulls-last = %v; reversing direction must not move the nulls", got)
	}
	first := f.view(t, func(v *protocol.SavedViewV1) {
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortDueAt, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsFirst}}
	})
	if got := matchedIDs(mustEvaluate(t, f.input(first, tasks), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-c", "t-d", "t-b", "t-a"}) {
		t.Fatalf("ascending nulls-first = %v", got)
	}

	// With no explicit sort the frozen default applies, and the mandatory
	// task-id tie-break makes the order total even when every key ties.
	tied := []TaskFact{task("t-2", nil), task("t-1", nil), task("t-3", nil)}
	if got := matchedIDs(mustEvaluate(t, f.input(f.view(t, nil), tied), EvaluationOptions{})); !reflect.DeepEqual(got, []string{"t-1", "t-2", "t-3"}) {
		t.Fatalf("tie-break order = %v", got)
	}
}

// Grouping is presentation. It never changes which tasks matched, a task in two
// projects appears in both buckets exactly once, and the missing bucket is last
// in either direction.
func TestGroupingDoesNotChangeMembership(t *testing.T) {
	f := newFixture(t)
	tasks := []TaskFact{
		task("t-1", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{f.project, f.otherProj} }),
		task("t-2", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{f.otherProj} }),
		task("t-3", nil),
	}
	view := f.view(t, func(v *protocol.SavedViewV1) {
		v.Group = &protocol.ViewGroupV1{Field: protocol.ViewGroupProject, Direction: protocol.ViewSortAscending}
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortTaskID, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	})
	result := mustEvaluate(t, f.input(view, tasks), EvaluationOptions{})
	if got := matchedIDs(result); !reflect.DeepEqual(got, []string{"t-1", "t-2", "t-3"}) {
		t.Fatalf("grouping changed membership: %v", got)
	}
	if len(result.Groups) != 3 {
		t.Fatalf("groups = %+v", result.Groups)
	}
	if result.Groups[len(result.Groups)-1].Key != missingGroupKey || !result.Groups[2].Missing {
		t.Fatalf("the missing bucket is not last: %+v", result.Groups)
	}
	counted := map[string]int{}
	for _, group := range result.Groups {
		for _, id := range group.TaskIDs {
			counted[id]++
		}
	}
	if counted["t-1"] != 2 || counted["t-2"] != 1 || counted["t-3"] != 1 {
		t.Fatalf("project buckets counted %v", counted)
	}

	descending := f.view(t, func(v *protocol.SavedViewV1) {
		v.Group = &protocol.ViewGroupV1{Field: protocol.ViewGroupProject, Direction: protocol.ViewSortDescending}
	})
	reversed := mustEvaluate(t, f.input(descending, tasks), EvaluationOptions{})
	if !reversed.Groups[len(reversed.Groups)-1].Missing {
		t.Fatalf("the missing bucket moved when the direction flipped: %+v", reversed.Groups)
	}
}

// Full text is the landed tokenizer's answer, not a second one. Text a reader
// cannot read leaves membership unsettled rather than excluded.
func TestFullTextReusesTheLandedTokenizer(t *testing.T) {
	f := newFixture(t)
	terms, err := search.NormalizeQuery("Relay Gap")
	if err != nil {
		t.Fatal(err)
	}
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: terms})
		v.Filter = &node
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortRelevance, Direction: protocol.ViewSortDescending, Nulls: protocol.ViewNullsLast}}
	})
	hitTitle := task("t-title", func(s *protocol.TaskStateV3) { s.Title = "Relay gap detected" })
	hitBody := task("t-body", func(s *protocol.TaskStateV3) {
		s.Title = "Something else"
		s.Description = "the relay reported a gap"
	})
	miss := task("t-miss", func(s *protocol.TaskStateV3) { s.Title = "unrelated" })
	result := mustEvaluate(t, f.input(view, []TaskFact{hitBody, hitTitle, miss}), EvaluationOptions{})
	if got := matchedIDs(result); !reflect.DeepEqual(got, []string{"t-title", "t-body"}) {
		t.Fatalf("full text matched %v; title weight must outrank description", got)
	}
	if result.Matches[0].Snippet == "" || len(result.Matches[0].MatchedFields) == 0 {
		t.Fatalf("a relevance match carried no evidence: %+v", result.Matches[0])
	}

	// An unreadable body is not an absent one.
	private := f.input(view, []TaskFact{hitTitle, miss})
	private.Facts.Tasks[1].TextComplete = false
	qualified, err := Evaluate(private, EvaluationOptions{AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(qualified.Evidence.IncompleteReasons, ReasonTextIncomplete) {
		t.Fatalf("undecryptable text was silently excluded: %+v", qualified.Evidence)
	}
}

// A deleted task is out of every view, and NOT never resurrects one.
func TestDeletedTasksAreOutOfEveryView(t *testing.T) {
	f := newFixture(t)
	deletedAt := int64(1_700_000_000)
	tasks := []TaskFact{
		task("t-1", nil),
		task("t-2", func(s *protocol.TaskStateV3) { s.DeletedAt = &deletedAt }),
	}
	negated := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{statusIn("done")}}
		v.Filter = &node
	})
	result := mustEvaluate(t, f.input(negated, tasks), EvaluationOptions{})
	if got := matchedIDs(result); !reflect.DeepEqual(got, []string{"t-1"}) {
		t.Fatalf("a deleted task appeared in a view: %v", got)
	}
	if result.Evidence.TaskCount != 1 {
		t.Fatalf("evidence counted %d considered tasks", result.Evidence.TaskCount)
	}
}

// The answer and its evidence are a pure function of the canonical inputs, so a
// reader that assembled the same facts in another order proves the same thing.
func TestEvaluationIsPermutationIndependent(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{
			statusIn("todo"),
			predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0, 1}}),
		}}
		v.Filter = &node
		v.Group = &protocol.ViewGroupV1{Field: protocol.ViewGroupStatus, Direction: protocol.ViewSortAscending}
	})
	priority := int32(1)
	forward := []TaskFact{
		task("t-1", nil),
		task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done"; s.Priority = &priority }),
		task("t-3", func(s *protocol.TaskStateV3) { s.Status = "done" }),
	}
	backward := []TaskFact{forward[2], forward[1], forward[0]}

	left := mustEvaluate(t, f.input(view, forward), EvaluationOptions{})
	right := mustEvaluate(t, f.input(view, backward), EvaluationOptions{})
	if !reflect.DeepEqual(left, right) {
		t.Fatal("two orderings of one fact set produced different results")
	}
	if left.Evidence.InputDigest != right.Evidence.InputDigest ||
		left.Evidence.ResultDigest != right.Evidence.ResultDigest {
		t.Fatal("evidence digests depend on fact arrival order")
	}

	// The evidence bytes are canonical and self-describing.
	encoded, digest, err := CanonicalEvaluationEvidence(left.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) == 0 || len(digest) != 64 {
		t.Fatalf("evidence encoding = %q / %q", encoded, digest)
	}
}

// A limit truncates the ordered answer and says so; it never changes the match
// count the evidence reports.
func TestLimitTruncatesWithoutRewritingEvidence(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		v.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortTaskID, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	})
	tasks := []TaskFact{task("t-1", nil), task("t-2", nil), task("t-3", nil)}
	result := mustEvaluate(t, f.input(view, tasks), EvaluationOptions{Limit: 2})
	if !reflect.DeepEqual(matchedIDs(result), []string{"t-1", "t-2"}) || !result.Truncated {
		t.Fatalf("limited run = %v truncated=%v", matchedIDs(result), result.Truncated)
	}
	if result.Evidence.MatchCount != 3 {
		t.Fatalf("evidence reported %d matches for a truncated page", result.Evidence.MatchCount)
	}
}

// A view with no filter is every task in the repository, which is a documented
// meaning rather than an accident of an empty conjunction.
func TestAbsentFilterMatchesEveryTask(t *testing.T) {
	f := newFixture(t)
	tasks := []TaskFact{task("t-1", nil), task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" })}
	if got := matchedIDs(mustEvaluate(t, f.input(f.view(t, nil), tasks), EvaluationOptions{})); len(got) != 2 {
		t.Fatalf("an unfiltered view matched %v", got)
	}
}

// A deleted view has no results at all: running one would invite a reader to
// act on an identity everyone has been told is spent.
func TestDeletedViewsRefuseToRun(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		v.Action = protocol.SavedViewActionDelete
		v.PreviousEventID = strings.Repeat("e", 64)
		v.Filter = nil
		v.Sort = nil
		v.Display = nil
	})
	if _, err := Evaluate(f.input(view, []TaskFact{task("t-1", nil)}), EvaluationOptions{}); err == nil {
		t.Fatal("a deleted view produced results")
	}
}

// Facts must be one repository and one generation, and the instant must be
// supplied: an evaluation that reached for a clock would answer a different
// question on every run.
func TestEvaluationRequiresPinnedInputs(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, nil)
	tasks := []TaskFact{task("t-1", nil)}

	noInstant := f.input(view, tasks)
	noInstant.EvaluatedAt = 0
	if _, err := Evaluate(noInstant, EvaluationOptions{}); err == nil {
		t.Fatal("an evaluation without an instant was accepted")
	}
	noRevision := f.input(view, tasks)
	noRevision.ViewEventID = ""
	if _, err := Evaluate(noRevision, EvaluationOptions{}); err == nil {
		t.Fatal("an evaluation that named no view revision was accepted")
	}
	foreign := f.input(view, tasks)
	foreign.Facts.Repository = "30617:" + f.owner + ":other"
	if _, err := Evaluate(foreign, EvaluationOptions{}); err == nil {
		t.Fatal("facts from another repository were accepted")
	}
	noGeneration := f.input(view, tasks)
	noGeneration.Facts.GenerationID = ""
	if _, err := Evaluate(noGeneration, EvaluationOptions{}); err == nil {
		t.Fatal("facts with no generation were accepted")
	}
	duplicated := f.input(view, []TaskFact{task("t-1", nil), task("t-1", nil)})
	if _, err := Evaluate(duplicated, EvaluationOptions{}); err == nil {
		t.Fatal("a fact snapshot with two copies of one task was accepted")
	}
}

// Filtering, sorting, or grouping by an entity family whose projection is
// qualified produces proven matches under a qualified presentation -- and says
// so, rather than reporting a settled answer built on a partial catalog.
func TestQualifiedEntityFactsQualifyTheRun(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{Field: protocol.ViewFieldProject, Operator: protocol.ViewOperatorIn, Values: []string{f.project}})
		v.Filter = &node
	})
	tasks := []TaskFact{
		task("t-1", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{f.project} }),
		task("t-2", nil),
	}
	input := f.input(view, tasks)
	input.Facts.Projects = ScopeFacts{Complete: false, Reason: "projection pending"}
	if _, err := Evaluate(input, EvaluationOptions{}); !errors.Is(err, ErrIncompleteEvidence) {
		t.Fatalf("an incomplete project catalog did not qualify the run: %v", err)
	}
	result := mustEvaluate(t, input, EvaluationOptions{AllowIncomplete: true})
	if !reflect.DeepEqual(matchedIDs(result), []string{"t-1"}) {
		t.Fatalf("membership was not proven from task state: %v", matchedIDs(result))
	}
	if !contains(result.Evidence.IncompleteReasons, ReasonProjectFacts) || len(result.UnknownTaskIDs) != 0 {
		t.Fatalf("qualified presentation reported %+v", result.Evidence)
	}

	// A view that never mentions projects is unaffected by an incomplete
	// project catalog.
	unrelated := f.input(f.view(t, nil), tasks)
	unrelated.Facts.Projects = ScopeFacts{Complete: false}
	if _, err := Evaluate(unrelated, EvaluationOptions{}); err != nil {
		t.Fatalf("an unrelated catalog gap qualified the run: %v", err)
	}
}
