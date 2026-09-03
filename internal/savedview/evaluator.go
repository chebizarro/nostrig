package savedview

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

// defaultSortKey is the frozen ordering a view with no explicit sort uses. It is
// followed by the mandatory task-id tie-break, which no view can override: two
// tasks that tie on every declared key must still come out in one order, or
// pagination over a stable generation would repeat and skip rows.
var defaultSortKey = protocol.ViewSortV1{
	Field:     protocol.ViewSortUpdatedAt,
	Direction: protocol.ViewSortDescending,
	Nulls:     protocol.ViewNullsLast,
}

// Evaluate answers one saved view against one fact snapshot at one instant.
//
// It is the reference semantics: every other path to an answer -- a SQL
// compilation, an FTS candidate scan, a cached projection -- is required to
// agree with this function, and must fall back to it wherever it cannot express
// the question. Results are three-valued underneath: a task matches, provably
// does not match, or cannot be settled by the facts in hand, and the third case
// is reported rather than rounded to the second.
func Evaluate(input EvaluationInput, options EvaluationOptions) (EvaluationResult, error) {
	canonical, err := CanonicalEvaluationInput(input)
	if err != nil {
		return EvaluationResult{}, err
	}
	view := canonical.View
	if view.Deleted() {
		return EvaluationResult{}, fmt.Errorf("a deleted saved view has no results")
	}
	if canonical.Facts.Repository != view.Repository {
		return EvaluationResult{}, fmt.Errorf("fact snapshot is for repository %s, not %s", canonical.Facts.Repository, view.Repository)
	}
	if canonical.ViewEventID == "" {
		return EvaluationResult{}, fmt.Errorf("evaluation must name the view revision it answers")
	}
	if canonical.EvaluatedAt <= 0 {
		return EvaluationResult{}, fmt.Errorf("evaluation requires an explicit evaluation instant")
	}
	if options.Limit < 0 {
		return EvaluationResult{}, fmt.Errorf("limit must not be negative")
	}
	location, err := protocol.SavedViewLocation(view.TimeZone)
	if err != nil {
		return EvaluationResult{}, err
	}

	state := &evaluator{
		view:     view,
		facts:    canonical.Facts,
		at:       time.Unix(canonical.EvaluatedAt, 0).UTC(),
		location: location,
		tasks:    make(map[string]*TaskFact, len(canonical.Facts.Tasks)),
		outgoing: make(map[string][]GraphEdgeFact),
		incoming: make(map[string][]GraphEdgeFact),
		ranges:   make(map[*protocol.ViewPredicateV1][2]*int64),
		reasons:  make(map[string]struct{}),
	}
	for index := range canonical.Facts.Tasks {
		task := &canonical.Facts.Tasks[index]
		state.tasks[task.TaskID] = task
	}
	for _, edge := range canonical.Facts.Graph.Edges {
		state.outgoing[edge.SourceTaskID] = append(state.outgoing[edge.SourceTaskID], edge)
		if edge.TargetIsTask {
			state.incoming[edge.Target] = append(state.incoming[edge.Target], edge)
		}
	}
	if err := state.resolveRanges(view.Filter); err != nil {
		return EvaluationResult{}, err
	}

	relevanceTerms, scored := protocol.SavedViewRelevanceTerms(view)
	matches := make([]Match, 0, len(canonical.Facts.Tasks))
	var unknown []string
	considered := 0
	for index := range canonical.Facts.Tasks {
		task := &canonical.Facts.Tasks[index]
		if task.State.DeletedAt != nil {
			// A deleted task is out of every view in v1. It is excluded before
			// evaluation rather than by a predicate so that no view has to
			// remember to say so, and so NOT never resurrects one.
			continue
		}
		considered++
		if !task.Complete {
			state.reasons[ReasonTaskIncomplete] = struct{}{}
			unknown = append(unknown, task.TaskID)
			continue
		}
		state.pending = make(map[string]struct{})
		switch state.evalNode(view.Filter, task) {
		case True:
			match := Match{TaskID: task.TaskID}
			if scored {
				score, fields := search.Score(task.Document, relevanceTerms)
				match.Score = score
				if len(fields) != 0 {
					match.MatchedFields = fields
					match.Snippet = search.Snippet(task.Document, fields)
				}
			}
			matches = append(matches, match)
		case Unknown:
			// Only a task whose membership actually stayed unsettled qualifies
			// the run. A missing edge under an AND whose sibling is already
			// false changed no answer, and reporting it would make a settled
			// result look doubtful.
			for reason := range state.pending {
				state.reasons[reason] = struct{}{}
			}
			unknown = append(unknown, task.TaskID)
		}
	}
	state.pending = nil
	state.notePresentationFacts()
	if len(canonical.Facts.OpenGaps) != 0 {
		state.reasons[ReasonOpenCoverageGaps] = struct{}{}
	}

	reasons := state.sortedReasons()
	complete := len(unknown) == 0 && len(reasons) == 0
	if !complete && !options.AllowIncomplete {
		return EvaluationResult{}, fmt.Errorf("%w: %s", ErrIncompleteEvidence, strings.Join(reasons, ","))
	}

	state.sortMatches(matches)
	total := len(matches)
	truncated := false
	if options.Limit > 0 && len(matches) > options.Limit {
		matches = matches[:options.Limit]
		truncated = true
	}
	groups := state.buildGroups(matches)

	sort.Strings(unknown)
	result := EvaluationResult{
		Matches:        matches,
		Groups:         groups,
		UnknownTaskIDs: unknown,
		Truncated:      truncated,
	}
	viewDigest, err := protocol.SavedViewPayloadDigest(view)
	if err != nil {
		return EvaluationResult{}, err
	}
	inputDigest, err := EvaluationInputDigest(canonical)
	if err != nil {
		return EvaluationResult{}, err
	}
	resultDigest, err := digestJSON(struct {
		Matches   []Match  `json:"matches"`
		Groups    []Group  `json:"groups"`
		Unknown   []string `json:"unknown_task_ids"`
		Truncated bool     `json:"truncated"`
	}{Matches: result.Matches, Groups: result.Groups, Unknown: result.UnknownTaskIDs, Truncated: truncated})
	if err != nil {
		return EvaluationResult{}, err
	}
	result.Evidence = EvaluationEvidence{
		Schema:            SchemaEvaluationEvidenceV1,
		Repository:        view.Repository,
		GenerationID:      canonical.Facts.GenerationID,
		ViewCoordinate:    view.ViewCoordinate,
		ViewEventID:       canonical.ViewEventID,
		ViewDigest:        viewDigest,
		EvaluatedAt:       canonical.EvaluatedAt,
		TimeZone:          view.TimeZone,
		TaskCount:         considered,
		MatchCount:        total,
		UnknownCount:      len(unknown),
		Complete:          complete,
		IncompleteReasons: reasons,
		InputDigest:       inputDigest,
		ResultDigest:      resultDigest,
	}
	return result, nil
}

type evaluator struct {
	view     protocol.SavedViewV1
	facts    FactSnapshot
	at       time.Time
	location *time.Location
	tasks    map[string]*TaskFact
	outgoing map[string][]GraphEdgeFact
	incoming map[string][]GraphEdgeFact
	// ranges holds every date bound resolved once, before any task is looked
	// at. Resolving per task would let one run answer "due today" against two
	// different todays if it straddled midnight.
	ranges map[*protocol.ViewPredicateV1][2]*int64
	// pending collects the reasons one task's predicates could not settle. It
	// is promoted into reasons only if that task ends unknown.
	pending map[string]struct{}
	reasons map[string]struct{}
}

func (e *evaluator) note(reason string) {
	if e.pending != nil {
		e.pending[reason] = struct{}{}
	}
}

func (e *evaluator) resolveRanges(node *protocol.ViewExpressionV1) error {
	if node == nil {
		return nil
	}
	if node.Kind == protocol.ViewNodePredicate && node.Predicate != nil {
		predicate := node.Predicate
		if predicate.Operator == protocol.ViewOperatorRange {
			var bounds [2]*int64
			for index, bound := range []*protocol.ViewDateBoundV1{predicate.From, predicate.To} {
				if bound == nil {
					continue
				}
				resolved, err := protocol.ResolveViewDateBound(*bound, e.at, e.location)
				if err != nil {
					return fmt.Errorf("%s range: %w", predicate.Field, err)
				}
				value := resolved
				bounds[index] = &value
			}
			if bounds[0] != nil && bounds[1] != nil && *bounds[0] >= *bounds[1] {
				return fmt.Errorf("%s range resolves to an empty interval at this instant", predicate.Field)
			}
			e.ranges[predicate] = bounds
		}
	}
	for index := range node.Children {
		if err := e.resolveRanges(&node.Children[index]); err != nil {
			return err
		}
	}
	return nil
}

// evalNode applies strong Kleene composition. An absent filter matches every
// task in the repository, which is the documented meaning of a view that asks
// no question.
func (e *evaluator) evalNode(node *protocol.ViewExpressionV1, task *TaskFact) Truth {
	if node == nil {
		return True
	}
	switch node.Kind {
	case protocol.ViewNodeAnd:
		result := True
		for index := range node.Children {
			switch e.evalNode(&node.Children[index], task) {
			case False:
				// A proven false settles a conjunction even when a sibling is
				// unknown: nothing the missing evidence could say would let it
				// match.
				return False
			case Unknown:
				result = Unknown
			}
		}
		return result
	case protocol.ViewNodeOr:
		result := False
		for index := range node.Children {
			switch e.evalNode(&node.Children[index], task) {
			case True:
				return True
			case Unknown:
				result = Unknown
			}
		}
		return result
	case protocol.ViewNodeNot:
		switch e.evalNode(&node.Children[0], task) {
		case True:
			return False
		case False:
			return True
		default:
			return Unknown
		}
	default:
		return e.evalPredicate(node.Predicate, task)
	}
}

func (e *evaluator) evalPredicate(predicate *protocol.ViewPredicateV1, task *TaskFact) Truth {
	if predicate == nil {
		return Unknown
	}
	state := task.State
	switch predicate.Field {
	case protocol.ViewFieldStatus:
		// Status is compared after the same trim-and-lowercase normalization the
		// disposable query document applies. A predicate value is required to be
		// canonical lowercase, so comparing it against a raw "Open" could only
		// ever be false -- the predicate would silently stop working on exactly
		// the data an index would still match.
		status := strings.ToLower(strings.TrimSpace(state.Status))
		return truth(status != "" && contains(predicate.Values, status))
	case protocol.ViewFieldStatusCategory:
		return truth(state.StatusCategory != "" && contains(predicate.Values, string(state.StatusCategory)))
	case protocol.ViewFieldAssignee:
		return e.scalarString(predicate, state.Assignee)
	case protocol.ViewFieldIssueType:
		return e.scalarString(predicate, state.IssueType)
	case protocol.ViewFieldCycle:
		return e.scalarString(predicate, state.CycleID)
	case protocol.ViewFieldTeam:
		return e.scalarString(predicate, state.TeamID)
	case protocol.ViewFieldPriority:
		if predicate.Operator == protocol.ViewOperatorIsMissing {
			return truth(state.Priority == nil)
		}
		if state.Priority == nil {
			return False
		}
		for _, candidate := range predicate.Numbers {
			if candidate == *state.Priority {
				return True
			}
		}
		return False
	case protocol.ViewFieldLabels:
		return e.collection(predicate, state.Labels)
	case protocol.ViewFieldProject:
		if predicate.Operator == protocol.ViewOperatorIsMissing {
			return truth(len(state.ProjectIDs) == 0)
		}
		return e.collection(predicate, state.ProjectIDs)
	case protocol.ViewFieldCreatedAt:
		return e.timestamp(predicate, state.CreatedAt)
	case protocol.ViewFieldUpdatedAt:
		return e.timestamp(predicate, state.UpdatedAt)
	case protocol.ViewFieldDueAt:
		return e.timestamp(predicate, state.DueAt)
	case protocol.ViewFieldFullText:
		if !task.TextComplete {
			// "I could not read the text" is not "the text does not say that".
			// This is the private-task rule: an encrypted body a reader holds no
			// key for leaves membership unsettled rather than silently excluded.
			e.note(ReasonTextIncomplete)
			return Unknown
		}
		return truth(search.ContainsAll(task.Document, predicate.Terms))
	case protocol.ViewFieldDependencyTo:
		return e.dependency(predicate, task, true)
	case protocol.ViewFieldDependencyFrom:
		return e.dependency(predicate, task, false)
	case protocol.ViewFieldDescendantOf:
		return e.hierarchy(predicate, task.TaskID, true)
	case protocol.ViewFieldAncestorOf:
		return e.hierarchy(predicate, task.TaskID, false)
	default:
		return Unknown
	}
}

// scalarString answers `in` and `is-missing` over one optional scalar. The two
// are deliberately not each other's negation: NOT(in) is also true for a value
// that is present and simply not listed.
func (e *evaluator) scalarString(predicate *protocol.ViewPredicateV1, value string) Truth {
	if predicate.Operator == protocol.ViewOperatorIsMissing {
		return truth(value == "")
	}
	return truth(value != "" && contains(predicate.Values, value))
}

func (e *evaluator) collection(predicate *protocol.ViewPredicateV1, values []string) Truth {
	switch predicate.Operator {
	case protocol.ViewOperatorIsMissing:
		return truth(len(values) == 0)
	case protocol.ViewOperatorContainsAll:
		for _, wanted := range predicate.Values {
			if !contains(values, wanted) {
				return False
			}
		}
		// The predicate's value list is never empty, so this is never vacuously
		// true over an empty collection.
		return truth(len(values) != 0)
	default:
		for _, wanted := range predicate.Values {
			if contains(values, wanted) {
				return True
			}
		}
		return False
	}
}

func (e *evaluator) timestamp(predicate *protocol.ViewPredicateV1, value *int64) Truth {
	if predicate.Operator == protocol.ViewOperatorIsMissing {
		return truth(value == nil)
	}
	if value == nil {
		return False
	}
	bounds := e.ranges[predicate]
	if bounds[0] != nil && *value < *bounds[0] {
		return False
	}
	// The interval is half-open, so two adjacent ranges partition time without
	// counting the boundary instant twice.
	if bounds[1] != nil && *value >= *bounds[1] {
		return False
	}
	return True
}

// dependency answers bounded reachability over the pinned graph snapshot.
//
// A positive answer stands even when the snapshot is incomplete: an edge that
// exists proves reachability, and no missing edge can un-prove it. A negative
// answer does not, because the missing edge is exactly the one that would have
// matched -- so an unproven negative over an incomplete graph is unknown.
func (e *evaluator) dependency(predicate *protocol.ViewPredicateV1, task *TaskFact, outgoing bool) Truth {
	targets := make(map[string]struct{}, len(predicate.Values))
	for _, value := range predicate.Values {
		targets[value] = struct{}{}
	}
	relations := make(map[protocol.ViewGraphRelation]struct{}, len(predicate.Relations))
	for _, relation := range predicate.Relations {
		relations[relation] = struct{}{}
	}
	frontier := []string{task.TaskID}
	visited := map[string]struct{}{task.TaskID: {}}
	for depth := 0; depth < int(predicate.Depth) && len(frontier) != 0; depth++ {
		var next []string
		for _, node := range frontier {
			edges := e.outgoing[node]
			if !outgoing {
				edges = e.incoming[node]
			}
			for _, edge := range edges {
				if _, ok := relations[edge.Relation]; !ok {
					continue
				}
				neighbour := edge.Target
				if !outgoing {
					neighbour = edge.SourceTaskID
				}
				if _, hit := targets[neighbour]; hit {
					return True
				}
				if outgoing && !edge.TargetIsTask {
					// An external coordinate is a leaf: this snapshot records
					// the edge that names it and nothing beyond it.
					continue
				}
				if _, seen := visited[neighbour]; seen {
					// A graph cycle terminates here rather than qualifying the
					// answer: revisiting a node can never reach anything new.
					continue
				}
				visited[neighbour] = struct{}{}
				next = append(next, neighbour)
			}
		}
		sort.Strings(next)
		frontier = next
	}
	if !e.facts.Graph.Complete {
		e.note(ReasonGraphIncomplete)
		return Unknown
	}
	return False
}

// hierarchy answers bounded parent-chain questions. The chain is walked through
// task state, so a chain that leaves the snapshot, or one that loops, leaves the
// question unsettled instead of answering it from a partial walk.
func (e *evaluator) hierarchy(predicate *protocol.ViewPredicateV1, taskID string, descendant bool) Truth {
	if descendant {
		return e.walkAncestors(taskID, int(predicate.Depth), func(ancestor string) bool {
			return contains(predicate.Values, ancestor)
		})
	}
	result := False
	for _, value := range predicate.Values {
		switch e.walkAncestors(value, int(predicate.Depth), func(ancestor string) bool { return ancestor == taskID }) {
		case True:
			return True
		case Unknown:
			result = Unknown
		}
	}
	return result
}

func (e *evaluator) walkAncestors(start string, depth int, hit func(string) bool) Truth {
	task, ok := e.tasks[start]
	if !ok {
		e.note(ReasonGraphTargetUnseen)
		return Unknown
	}
	visited := map[string]struct{}{start: {}}
	current := task
	for step := 0; step < depth; step++ {
		parent := current.State.ParentID
		if parent == "" {
			return False
		}
		if hit(parent) {
			return True
		}
		if _, seen := visited[parent]; seen {
			// A parent chain that loops is corrupt data, not a shape with an
			// answer: reporting false would present corruption as a fact.
			e.note(ReasonHierarchyCycle)
			return Unknown
		}
		visited[parent] = struct{}{}
		next, ok := e.tasks[parent]
		if !ok {
			e.note(ReasonGraphTargetUnseen)
			return Unknown
		}
		current = next
	}
	return False
}

// notePresentationFacts qualifies a run whose presentation depends on an entity
// projection that is itself qualified. Membership stays proven -- a task's
// project, cycle, and team are its own signed state -- but a grouping or an
// ordering built on an incomplete family is not something to report as settled.
func (e *evaluator) notePresentationFacts() {
	families := map[string]bool{}
	e.walkPredicates(e.view.Filter, func(predicate *protocol.ViewPredicateV1) {
		switch predicate.Field {
		case protocol.ViewFieldProject:
			families[ReasonProjectFacts] = true
		case protocol.ViewFieldCycle:
			families[ReasonCycleFacts] = true
		case protocol.ViewFieldTeam:
			families[ReasonTeamFacts] = true
		}
	})
	for _, key := range e.view.Sort {
		switch key.Field {
		case protocol.ViewSortProject:
			families[ReasonProjectFacts] = true
		case protocol.ViewSortCycle:
			families[ReasonCycleFacts] = true
		case protocol.ViewSortTeam:
			families[ReasonTeamFacts] = true
		}
	}
	if e.view.Group != nil {
		switch e.view.Group.Field {
		case protocol.ViewGroupProject:
			families[ReasonProjectFacts] = true
		case protocol.ViewGroupCycle:
			families[ReasonCycleFacts] = true
		case protocol.ViewGroupTeam:
			families[ReasonTeamFacts] = true
		}
	}
	for reason, facts := range map[string]ScopeFacts{
		ReasonProjectFacts: e.facts.Projects,
		ReasonCycleFacts:   e.facts.Cycles,
		ReasonTeamFacts:    e.facts.Teams,
	} {
		if families[reason] && !facts.Complete {
			e.reasons[reason] = struct{}{}
		}
	}
}

func (e *evaluator) walkPredicates(node *protocol.ViewExpressionV1, visit func(*protocol.ViewPredicateV1)) {
	if node == nil {
		return
	}
	if node.Kind == protocol.ViewNodePredicate && node.Predicate != nil {
		visit(node.Predicate)
	}
	for index := range node.Children {
		e.walkPredicates(&node.Children[index], visit)
	}
}

func (e *evaluator) sortedReasons() []string {
	if len(e.reasons) == 0 {
		return nil
	}
	out := make([]string, 0, len(e.reasons))
	for reason := range e.reasons {
		out = append(out, reason)
	}
	sort.Strings(out)
	return out
}

func (e *evaluator) sortKeys() []protocol.ViewSortV1 {
	if len(e.view.Sort) == 0 {
		return []protocol.ViewSortV1{defaultSortKey}
	}
	return e.view.Sort
}

func (e *evaluator) sortMatches(matches []Match) {
	keys := e.sortKeys()
	sort.SliceStable(matches, func(i, j int) bool {
		left, right := matches[i], matches[j]
		for _, key := range keys {
			comparison := compareSortValues(
				e.sortValue(key.Field, left),
				e.sortValue(key.Field, right),
				key,
			)
			if comparison != 0 {
				return comparison < 0
			}
		}
		// The mandatory final tie-break. Without it two tasks equal on every
		// declared key would be ordered by whatever order the facts arrived in.
		return left.TaskID < right.TaskID
	})
}

type sortValue struct {
	null    bool
	numeric bool
	text    string
	number  int64
}

func (e *evaluator) sortValue(field protocol.ViewSortField, match Match) sortValue {
	task := e.tasks[match.TaskID]
	if task == nil {
		return sortValue{null: true}
	}
	state := task.State
	switch field {
	case protocol.ViewSortRelevance:
		return sortValue{numeric: true, number: match.Score}
	case protocol.ViewSortTitle:
		return textValue(state.Title)
	case protocol.ViewSortStatus:
		return textValue(state.Status)
	case protocol.ViewSortStatusCategory:
		return textValue(string(state.StatusCategory))
	case protocol.ViewSortAssignee:
		return textValue(state.Assignee)
	case protocol.ViewSortPriority:
		return numberValue(state.Priority)
	case protocol.ViewSortCreatedAt:
		return timeValue(state.CreatedAt)
	case protocol.ViewSortUpdatedAt:
		return timeValue(state.UpdatedAt)
	case protocol.ViewSortDueAt:
		return timeValue(state.DueAt)
	case protocol.ViewSortProject:
		projects := append([]string(nil), state.ProjectIDs...)
		sort.Strings(projects)
		if len(projects) == 0 {
			return sortValue{null: true}
		}
		return textValue(projects[0])
	case protocol.ViewSortCycle:
		return textValue(state.CycleID)
	case protocol.ViewSortTeam:
		return textValue(state.TeamID)
	default:
		return sortValue{text: match.TaskID}
	}
}

func textValue(value string) sortValue {
	if value == "" {
		return sortValue{null: true}
	}
	return sortValue{text: value}
}

func numberValue(value *int32) sortValue {
	if value == nil {
		return sortValue{null: true}
	}
	return sortValue{numeric: true, number: int64(*value)}
}

func timeValue(value *int64) sortValue {
	if value == nil {
		return sortValue{null: true}
	}
	return sortValue{numeric: true, number: *value}
}

// compareSortValues orders two values under one key. Null placement is absolute:
// nulls-last means last whichever direction the values sort in, so reversing an
// ordering does not move "no due date" to the top of the list.
func compareSortValues(left, right sortValue, key protocol.ViewSortV1) int {
	switch {
	case left.null && right.null:
		return 0
	case left.null:
		if key.Nulls == protocol.ViewNullsFirst {
			return -1
		}
		return 1
	case right.null:
		if key.Nulls == protocol.ViewNullsFirst {
			return 1
		}
		return -1
	}
	comparison := 0
	if left.numeric || right.numeric {
		switch {
		case left.number < right.number:
			comparison = -1
		case left.number > right.number:
			comparison = 1
		}
	} else {
		comparison = strings.Compare(left.text, right.text)
	}
	if key.Direction == protocol.ViewSortDescending {
		return -comparison
	}
	return comparison
}

// buildGroups buckets the ordered matches. Grouping is presentation: it never
// adds, removes, or reorders a match within its bucket, and a project grouping
// places one task in every project it belongs to without counting it twice in
// the match list.
func (e *evaluator) buildGroups(matches []Match) []Group {
	if e.view.Group == nil {
		return nil
	}
	ordered := make([]string, 0, len(matches))
	buckets := map[string]*Group{}
	for index := range matches {
		keys, missing := e.groupKeys(matches[index].TaskID)
		matches[index].GroupKeys = keys
		for _, key := range keys {
			bucket, ok := buckets[key]
			if !ok {
				bucket = &Group{Key: key, Missing: missing}
				buckets[key] = bucket
				ordered = append(ordered, key)
			}
			bucket.TaskIDs = append(bucket.TaskIDs, matches[index].TaskID)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		left, right := buckets[ordered[i]], buckets[ordered[j]]
		if left.Missing != right.Missing {
			// The missing bucket is always last, in either direction.
			return right.Missing
		}
		if e.view.Group.Direction == protocol.ViewSortDescending {
			return left.Key > right.Key
		}
		return left.Key < right.Key
	})
	groups := make([]Group, 0, len(ordered))
	for _, key := range ordered {
		groups = append(groups, *buckets[key])
	}
	return groups
}

// missingGroupKey is the reserved key of the bucket for matches with no value
// for the group field. It is a distinct bucket rather than an empty string key
// so a reader never confuses "unassigned" with a value that happens to be blank.
const missingGroupKey = "(none)"

func (e *evaluator) groupKeys(taskID string) ([]string, bool) {
	task := e.tasks[taskID]
	if task == nil {
		return []string{missingGroupKey}, true
	}
	state := task.State
	scalar := func(value string) ([]string, bool) {
		if value == "" {
			return []string{missingGroupKey}, true
		}
		return []string{value}, false
	}
	switch e.view.Group.Field {
	case protocol.ViewGroupStatus:
		return scalar(state.Status)
	case protocol.ViewGroupStatusCategory:
		return scalar(string(state.StatusCategory))
	case protocol.ViewGroupAssignee:
		return scalar(state.Assignee)
	case protocol.ViewGroupIssueType:
		return scalar(state.IssueType)
	case protocol.ViewGroupCycle:
		return scalar(state.CycleID)
	case protocol.ViewGroupTeam:
		return scalar(state.TeamID)
	case protocol.ViewGroupPriority:
		if state.Priority == nil {
			return []string{missingGroupKey}, true
		}
		return []string{strconv.FormatInt(int64(*state.Priority), 10)}, false
	default:
		if len(state.ProjectIDs) == 0 {
			return []string{missingGroupKey}, true
		}
		projects := append([]string(nil), state.ProjectIDs...)
		sort.Strings(projects)
		return projects, false
	}
}

func truth(value bool) Truth {
	if value {
		return True
	}
	return False
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
