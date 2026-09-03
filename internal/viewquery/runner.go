package viewquery

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
)

// MaxRunCandidates bounds how many task projections one run will load. It is a
// refusal rather than a truncation: a saved view that quietly answered from the
// first ten thousand tasks would be a different question with the same name.
const MaxRunCandidates = 10_000

// runPageSize is the store's maximum page, so a scan makes as few round trips as
// the query contract allows.
const runPageSize = 500

// RunPath is how a run found the tasks it evaluated.
type RunPath string

const (
	// RunPathIndexed used the compiled query to narrow candidates before
	// evaluating them.
	RunPathIndexed RunPath = "indexed"
	// RunPathReference evaluated every materialized task with no index
	// assistance at all. This is the path a relay-direct client has, so it is a
	// supported mode here rather than a debugging aid: if a view cannot be
	// answered this way, it cannot be answered in a browser either.
	RunPathReference RunPath = "reference"
)

// RunRequest is one authorized run of one exact view revision.
//
// The view payload and its revision are supplied by the caller because
// visibility is decided above this layer: the runner executes a view somebody
// else has already proven this reader may see.
type RunRequest struct {
	Repository  string
	View        protocol.SavedViewV1
	ViewEventID string
	// EvaluatedAt is the instant relative dates resolve against. It is explicit
	// so a rerun of the same revision is reproducible.
	EvaluatedAt time.Time
	Limit       int
	// AllowIncomplete returns proven matches plus the unsettled task IDs
	// instead of refusing.
	AllowIncomplete bool
	// ForceReference runs the pure-reference path even when the filter compiles.
	ForceReference bool
}

// RunResult is the answer plus everything needed to check how it was produced.
type RunResult struct {
	Path RunPath `json:"path"`
	// Plan is the compiled query analysis. It is reported even on the reference
	// path, so a caller can see what an index could have done for this view.
	Plan Plan `json:"plan"`
	// PathReason explains a forced reference path.
	PathReason string                     `json:"path_reason,omitempty"`
	Generation string                     `json:"generation"`
	Repository string                     `json:"repository"`
	Candidates int                        `json:"candidates"`
	TaskCount  int                        `json:"task_count"`
	Evaluation savedview.EvaluationResult `json:"evaluation"`
}

// Runner answers a saved view from one local index generation.
//
// Both paths end in the same place: `savedview.Evaluate` decides membership,
// ordering, grouping, and completeness. The compiled query only chooses which
// tasks are handed to it, and it is allowed to do that exactly because the
// compiler guarantees its candidate set is a superset of the matches -- so a
// task it excludes is a proven non-match rather than an unexamined one.
type Runner struct{ Store indexstore.Store }

// Run evaluates one view revision against the active generation.
func (r Runner) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	if r.Store == nil {
		return RunResult{}, fmt.Errorf("saved view index is unavailable")
	}
	view, err := protocol.CanonicalSavedViewV1(request.View)
	if err != nil {
		return RunResult{}, err
	}
	if view.Deleted() {
		return RunResult{}, fmt.Errorf("saved view %s is deleted and cannot be run", view.ViewCoordinate)
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || repository != view.Repository {
		return RunResult{}, fmt.Errorf("saved view %s is not anchored in repository %s", view.ViewCoordinate, repository)
	}
	if strings.TrimSpace(request.ViewEventID) == "" {
		return RunResult{}, fmt.Errorf("a run must name the view revision it answers")
	}
	at := request.EvaluatedAt.UTC().Truncate(time.Second)
	if at.IsZero() || at.Unix() <= 0 {
		return RunResult{}, fmt.Errorf("a run requires an explicit evaluation instant")
	}

	plan, err := Compile(view, at)
	if err != nil {
		return RunResult{}, err
	}
	path := RunPathIndexed
	reason := ""
	switch {
	case request.ForceReference:
		path, reason = RunPathReference, "caller requested the reference path"
	case HasGraphPredicate(view.Filter):
		// A graph question reaches outside whatever the candidate query
		// selected: an edge from a task the filter excludes is still the edge
		// that decides a match. Narrowing first would answer it from a partial
		// graph, so this view is evaluated over the whole materialized set.
		path, reason = RunPathReference, "the filter asks a graph question, which needs the whole graph"
	case plan.Capability == CapabilityReferenceOnly:
		path, reason = RunPathReference, "no narrowing predicate could be extracted soundly"
	}

	result := RunResult{Path: path, Plan: plan, PathReason: reason, Repository: repository}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository %s has no active index generation", repository)
		}
		result.Generation = generation

		records, e := scanTasks(ctx, tx, generation, indexstore.TaskQuery{Repository: repository})
		if e != nil {
			return e
		}
		result.TaskCount = len(records)

		facts, e := factsFromRecords(ctx, tx, generation, repository, records)
		if e != nil {
			return e
		}
		if path == RunPathIndexed {
			candidates, e := r.candidates(ctx, tx, generation, plan)
			if e != nil {
				return e
			}
			facts.Tasks = narrowFacts(facts.Tasks, candidates)
		}
		result.Candidates = len(facts.Tasks)

		evaluation, e := savedview.Evaluate(savedview.EvaluationInput{
			View: view, ViewEventID: request.ViewEventID, Facts: facts, EvaluatedAt: at.Unix(),
		}, savedview.EvaluationOptions{AllowIncomplete: request.AllowIncomplete, Limit: request.Limit})
		if e != nil {
			return e
		}
		result.Evaluation = evaluation
		return nil
	})
	if err != nil {
		return RunResult{}, err
	}
	return result, nil
}

// candidates runs the compiled plan and returns the task IDs it selected.
func (r Runner) candidates(ctx context.Context, tx indexstore.ReadTx, generation string, plan Plan) (map[string]struct{}, error) {
	selected := map[string]struct{}{}
	if plan.Search != nil {
		cursor := ""
		for {
			search := *plan.Search
			search.Limit, search.Cursor = runPageSize, cursor
			page, err := tx.SearchTasks(ctx, generation, search)
			if err != nil {
				return nil, err
			}
			for _, hit := range page.Hits {
				selected[hit.Task.Key.TaskID] = struct{}{}
			}
			if len(selected) > MaxRunCandidates {
				return nil, fmt.Errorf("saved view run exceeds %d candidates", MaxRunCandidates)
			}
			if page.NextCursor == "" {
				return selected, nil
			}
			cursor = page.NextCursor
		}
	}
	records, err := scanTasks(ctx, tx, generation, plan.Query)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		selected[record.Key.TaskID] = struct{}{}
	}
	return selected, nil
}

// narrowFacts keeps the candidates plus every task whose own projection is
// unsettled.
//
// The second half is the honest part. A task the index could not fully
// materialize might have matched, and a candidate query cannot know that
// because it filtered on exactly the fields that are in doubt. Keeping it makes
// the evaluator report it as unknown, which is what the reference path over the
// whole repository would have said.
func narrowFacts(tasks []savedview.TaskFact, candidates map[string]struct{}) []savedview.TaskFact {
	out := make([]savedview.TaskFact, 0, len(candidates))
	for _, task := range tasks {
		if _, selected := candidates[task.TaskID]; selected || !task.Complete {
			out = append(out, task)
		}
	}
	return out
}

// scanTasks pages one query to completion, refusing rather than truncating.
func scanTasks(ctx context.Context, tx indexstore.ReadTx, generation string, query indexstore.TaskQuery) ([]indexstore.TaskRecord, error) {
	records := make([]indexstore.TaskRecord, 0, runPageSize)
	cursor := ""
	for {
		page := query
		page.Limit, page.Cursor = runPageSize, cursor
		// Ordering is fixed so paging is stable; the evaluator imposes the
		// view's own order afterwards.
		page.Sort, page.Direction = indexstore.TaskSortTaskID, indexstore.SortAscending
		result, err := tx.QueryTasks(ctx, generation, page)
		if err != nil {
			return nil, err
		}
		records = append(records, result.Tasks...)
		if len(records) > MaxRunCandidates {
			return nil, fmt.Errorf("saved view run exceeds %d tasks", MaxRunCandidates)
		}
		if result.NextCursor == "" {
			return records, nil
		}
		cursor = result.NextCursor
	}
}

// factsFromRecords assembles the pure fact snapshot the reference evaluator
// consumes, from one transaction and one generation.
//
// Everything here is materialized state: the task's own canonical checkpoint,
// the lexical document the index already derived from it, the edges the task
// itself records, and the entity catalogs. Nothing is a second copy of a fact
// the task does not carry, which is what lets a client that holds the same
// checkpoints reproduce this snapshot without the index.
func factsFromRecords(ctx context.Context, tx indexstore.ReadTx, generation, repository string, records []indexstore.TaskRecord) (savedview.FactSnapshot, error) {
	snapshot := savedview.FactSnapshot{Repository: repository, GenerationID: generation}
	edges := make([]savedview.GraphEdgeFact, 0, len(records))
	graphComplete := true
	graphReason := ""
	for _, record := range records {
		state, err := taskState(record)
		if err != nil {
			return savedview.FactSnapshot{}, err
		}
		document, _, _, err := indexstore.CanonicalTaskQueryDocument(record)
		if err != nil {
			return savedview.FactSnapshot{}, err
		}
		complete := record.MaterializerCompleteness == indexstore.CompletenessComplete
		snapshot.Tasks = append(snapshot.Tasks, savedview.TaskFact{
			TaskID: record.Key.TaskID, State: state, Document: document.Search,
			// Text is as complete as the projection is: this deployment stores
			// no ciphertext it cannot read, so an unreadable body would be an
			// incomplete projection rather than a decryptable one withheld.
			TextComplete: complete, Complete: complete,
			IncompleteReason:   incompleteReason(record),
			ProjectionRevision: record.ProjectionRevision, FrontierDigest: record.FrontierDigest,
		})
		if !complete {
			graphComplete = false
			graphReason = "a task projection is incomplete"
		}
		for _, dependency := range state.Dependencies {
			relation := protocol.ViewGraphRelation(dependency.Type)
			if !relation.Valid() {
				// An edge outside the frozen relation vocabulary is not dropped
				// silently: the graph it belongs to is reported as incomplete,
				// so a graph predicate answers unknown rather than false.
				graphComplete = false
				graphReason = "the graph carries a relation outside the frozen vocabulary"
				continue
			}
			target, local := graphTarget(dependency.Target)
			edges = append(edges, savedview.GraphEdgeFact{
				SourceTaskID: record.Key.TaskID, Relation: relation,
				Target: target, TargetIsTask: local,
			})
		}
	}
	snapshot.Graph = savedview.GraphFacts{Complete: graphComplete, Reason: graphReason, Edges: edges}

	gaps, err := tx.OpenGaps(ctx, repository)
	if err != nil {
		return savedview.FactSnapshot{}, err
	}
	for _, gap := range gaps {
		snapshot.OpenGaps = append(snapshot.OpenGaps, gap.ID)
	}

	projects, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: repository, IncludeArchived: true})
	if err != nil {
		return savedview.FactSnapshot{}, err
	}
	snapshot.Projects = savedview.ScopeFacts{Complete: true}
	for _, project := range projects {
		snapshot.Projects.Coordinates = append(snapshot.Projects.Coordinates, project.Coordinate)
		if project.Completeness != indexstore.CompletenessComplete {
			snapshot.Projects.Complete = false
			snapshot.Projects.Reason = string(project.Reason)
		}
	}
	cycles, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: repository, IncludeClosed: true})
	if err != nil {
		return savedview.FactSnapshot{}, err
	}
	snapshot.Cycles = savedview.ScopeFacts{Complete: true}
	for _, cycle := range cycles {
		snapshot.Cycles.Coordinates = append(snapshot.Cycles.Coordinates, cycle.Coordinate)
		if cycle.Completeness != indexstore.CompletenessComplete {
			snapshot.Cycles.Complete = false
			snapshot.Cycles.Reason = string(cycle.Reason)
		}
	}
	teams, err := tx.ListTeams(ctx, generation, indexstore.TeamQuery{Repository: repository})
	if err != nil {
		return savedview.FactSnapshot{}, err
	}
	snapshot.Teams = savedview.ScopeFacts{Complete: true}
	for _, team := range teams {
		snapshot.Teams.Coordinates = append(snapshot.Teams.Coordinates, team.Key.Coordinate)
		if team.Completeness != indexstore.CompletenessComplete {
			snapshot.Teams.Complete = false
			snapshot.Teams.Reason = string(team.Reason)
		}
	}
	return savedview.CanonicalFactSnapshot(snapshot)
}

// incompleteReason names why a task projection is unsettled, in the store's own
// vocabulary, so a run's evidence can say which kind of gap it hit.
func incompleteReason(record indexstore.TaskRecord) string {
	if record.MaterializerCompleteness == indexstore.CompletenessComplete {
		return ""
	}
	if record.MissingSeedProvenance {
		return string(indexstore.CompletenessBoundedIncomplete) + ":missing-seed-provenance"
	}
	return string(record.MaterializerCompleteness)
}

// taskState decodes the canonical materialized state out of a projected
// checkpoint. It is the same envelope the query document is derived from, so
// the two can never describe different tasks.
func taskState(record indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	state := protocol.TaskStateV3{ID: record.Key.TaskID, Repository: record.Key.Repository}
	if len(record.CheckpointJSON) == 0 {
		return state, nil
	}
	var envelope struct {
		Schema string          `json:"schema"`
		Task   json.RawMessage `json:"task"`
	}
	if err := json.Unmarshal(record.CheckpointJSON, &envelope); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task %s: %v", indexstore.ErrCorruptCanonicalJSON, record.Key.TaskID, err)
	}
	if envelope.Schema != protocol.SchemaTaskCheckpointV3 || len(envelope.Task) == 0 {
		return state, nil
	}
	if err := json.Unmarshal(envelope.Task, &state); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task %s state: %v", indexstore.ErrCorruptCanonicalJSON, record.Key.TaskID, err)
	}
	if state.ID != record.Key.TaskID {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: task %s carries state for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID, state.ID)
	}
	return state, nil
}

// graphTarget classifies a dependency target the same way the AST does: a local
// task id, or an addressable coordinate that is a leaf.
func graphTarget(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "task:") {
		return strings.TrimPrefix(trimmed, "task:"), true
	}
	if strings.Contains(trimmed, ":") {
		return trimmed, false
	}
	return trimmed, true
}

// HasGraphPredicate reports whether a filter asks a dependency or hierarchy
// question anywhere, including under a negation or a disjunct where the
// compiler stops looking.
func HasGraphPredicate(node *protocol.ViewExpressionV1) bool {
	if node == nil {
		return false
	}
	if node.Kind == protocol.ViewNodePredicate {
		return node.Predicate != nil && node.Predicate.Field.Graph()
	}
	for index := range node.Children {
		if HasGraphPredicate(&node.Children[index]) {
			return true
		}
	}
	return false
}

// SortedTaskIDs renders a match list as plain task IDs, sorted, for evidence
// that has to be compared rather than rendered.
func SortedTaskIDs(matches []savedview.Match) []string {
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		out = append(out, match.TaskID)
	}
	sort.Strings(out)
	return out
}
