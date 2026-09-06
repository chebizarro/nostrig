package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/history"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable task read schemas.
const (
	TaskReadSchema     = "manifest.task-get.v1"
	TaskListSchema     = "manifest.task-list.v1"
	TaskSearchSchema   = "manifest.task-search.v1"
	TaskHistorySchema  = "manifest.task-history.v1"
	TaskGraphSchema    = "manifest.task-graph.v1"
	defaultTaskPage    = 100
	maxTaskPage        = 500
	defaultHistoryPage = 50
	maxHistoryPage     = 200
)

// TaskReadResult is the stable result of one task read.
type TaskReadResult struct {
	Schema     string                  `json:"schema"`
	Repository string                  `json:"repository"`
	Found      bool                    `json:"found"`
	Task       *indexer.TaskShowResult `json:"task,omitempty"`
	// Evidence is present even when the task is absent, because "this
	// repository has no such task" is only meaningful beside the evidence the
	// answer rests on.
	Evidence indexer.TaskReadEvidence `json:"evidence"`
}

// TaskListResult is the stable result of one task listing.
type TaskListResult struct {
	Schema     string                  `json:"schema"`
	Repository string                  `json:"repository"`
	Result     indexer.TaskQueryResult `json:"result"`
}

// TaskSearchResult is the stable result of one lexical task search.
type TaskSearchResult struct {
	Schema     string                   `json:"schema"`
	Repository string                   `json:"repository"`
	Result     indexer.TaskSearchResult `json:"result"`
}

// TaskHistoryResult is the stable result of one task timeline read.
type TaskHistoryResult struct {
	Schema     string                   `json:"schema"`
	Repository string                   `json:"repository"`
	Key        indexstore.TaskKey       `json:"key"`
	Evidence   indexer.TaskReadEvidence `json:"evidence"`
	History    history.HistoryResult    `json:"history"`
}

// TaskGraphResult is the stable result of one bounded dependency traversal.
type TaskGraphResult struct {
	Schema     string                        `json:"schema"`
	Repository string                        `json:"repository"`
	Result     indexer.DependencyGraphResult `json:"result"`
}

// dispatchTaskQuery answers the canonical non-mutating task reads from the
// local projection.
//
// It owns no task semantics. Every answer here is produced by the landed
// indexer and history services and returned with the evidence they proved it
// against; this function only translates parameters and enforces the same
// completeness rule the native command surface enforces.
func (h *Handler) dispatchTaskQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, visibilityArg ...ProjectionVisibility) (any, error) {
	visibility := ProjectionVisibility{}
	if len(visibilityArg) != 0 {
		visibility = visibilityArg[0]
	}
	repository := strings.TrimSpace(stringParam(params, "repo_addr"))
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")

	// The method name is switched on before the projection dependency is
	// checked, so a registered read this handler does not answer reaches the
	// default case. Gating on the dependency first would make an unhandled name
	// report a missing projection instead -- indistinguishable from an
	// unconfigured deployment, and invisible to the reachability rule.
	switch descriptor.Name {
	case "task/get":
		if err := h.requireTaskReads(); err != nil {
			return nil, err
		}
		key, err := h.resolveTaskReadKey(ctx, repository, params)
		if err != nil {
			return nil, err
		}
		show, found, err := indexer.ReadTaskShow(ctx, h.TaskReads, key)
		if err != nil {
			return nil, err
		}
		result := TaskReadResult{Schema: TaskReadSchema, Repository: repository, Found: found, Evidence: show.Evidence}
		if !found {
			return result, nil
		}
		if !boolParam(params, "include_deleted_comments") {
			show.Comments = visibleComments(show.Comments)
		}
		result.Task = &show
		return result, requireAuthoritativeTaskEvidence(show.Evidence, allowIncomplete)
	case "task/list":
		if err := h.requireTaskReads(); err != nil {
			return nil, err
		}
		query, err := taskListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		applyTaskProjectionVisibility(&query, visibility)
		page, err := indexer.ReadTasks(ctx, h.TaskReads, query)
		if err != nil {
			return nil, err
		}
		result := TaskListResult{Schema: TaskListSchema, Repository: repository, Result: page}
		return result, requireAuthoritativeTaskEvidence(page.Evidence, allowIncomplete)
	case "task/search":
		if err := h.requireTaskReads(); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(stringParam(params, "text"))
		if text == "" {
			return nil, fmt.Errorf("text is required")
		}
		filter, err := taskListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		applyTaskProjectionVisibility(&filter, visibility)
		limit, cursor := filter.Limit, filter.Cursor
		filter.Limit, filter.Cursor = 0, ""
		page, err := indexer.SearchTasks(ctx, h.TaskReads, indexstore.SearchQuery{
			Text: text, Filter: filter, Limit: limit, Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		result := TaskSearchResult{Schema: TaskSearchSchema, Repository: repository, Result: page}
		return result, requireAuthoritativeTaskEvidence(page.Evidence, allowIncomplete)
	case "task/history":
		if err := h.requireTaskReads(); err != nil {
			return nil, err
		}
		key, err := h.resolveTaskReadKey(ctx, repository, params)
		if err != nil {
			return nil, err
		}
		// The task is proven readable before any audit payload is loaded. A
		// timeline is a stronger disclosure than a task read, so it must never
		// be answerable for a task the read itself would refuse.
		show, found, err := indexer.ReadTaskShow(ctx, h.TaskReads, key)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, key.TaskID)
		}
		if err := requireAuthoritativeTaskEvidence(show.Evidence, allowIncomplete); err != nil {
			return nil, err
		}
		limit, err := boundedIntParam(params, "limit", defaultHistoryPage, maxHistoryPage)
		if err != nil {
			return nil, err
		}
		page, err := (history.Service{Store: h.TaskReads}).Timeline(ctx, key, history.HistoryQuery{
			Key: key, Limit: limit, Cursor: strings.TrimSpace(stringParam(params, "cursor")),
			IncludePayload: boolParam(params, "include_payload"), AllowIncomplete: allowIncomplete,
		})
		if err != nil {
			return nil, err
		}
		return TaskHistoryResult{
			Schema: TaskHistorySchema, Repository: repository, Key: key,
			Evidence: show.Evidence, History: page,
		}, nil
	case "task/graph":
		if err := h.requireTaskReads(); err != nil {
			return nil, err
		}
		query, err := taskGraphQuery(params, repository)
		if err != nil {
			return nil, err
		}
		graph, err := indexer.ReadTaskDependencies(ctx, h.TaskReads, query)
		if err != nil {
			return nil, err
		}
		result := TaskGraphResult{Schema: TaskGraphSchema, Repository: repository, Result: graph}
		return result, requireAuthoritativeTaskEvidence(graph.Evidence, allowIncomplete)
	default:
		return nil, fmt.Errorf("unsupported task query %q", descriptor.Name)
	}
}

func applyTaskProjectionVisibility(query *indexstore.TaskQuery, visibility ProjectionVisibility) {
	if query == nil || !visibility.TaskRestricted {
		return
	}
	query.VisibilityRestricted = true
	query.VisibleTaskIDs = append([]string(nil), visibility.TaskIDs...)
}

// requireTaskReads refuses when this deployment does not index tasks. A nil
// reader refuses rather than reporting an empty repository: "this deployment
// does not index tasks" and "this repository has none" are different answers.
func (h *Handler) requireTaskReads() error {
	if h == nil || h.TaskReads == nil {
		return fmt.Errorf("task projection is unavailable")
	}
	return nil
}

// resolveTaskReadKey resolves the identifier a task read names through the same
// store resolver every other task read uses, so an alias and a canonical ID
// cannot name different tasks on different surfaces.
func (h *Handler) resolveTaskReadKey(ctx context.Context, repository string, params map[string]any) (indexstore.TaskKey, error) {
	identifier := strings.TrimSpace(stringParam(params, "task_id"))
	if identifier == "" {
		return indexstore.TaskKey{}, fmt.Errorf("task_id is required")
	}
	identifier = strings.TrimPrefix(identifier, "task:")
	var key indexstore.TaskKey
	err := h.TaskReads.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
		}
		resolved, found, err := tx.ResolveTaskIdentifier(ctx, generation, repository, identifier)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, identifier)
		}
		key = resolved
		return nil
	})
	return key, err
}

// visibleComments drops deleted comments unless the caller asked for them,
// matching the native comment listing rather than inventing a second rule.
func visibleComments(comments []indexstore.CommentProjection) []indexstore.CommentProjection {
	out := make([]indexstore.CommentProjection, 0, len(comments))
	for _, comment := range comments {
		if comment.Current.Deleted {
			continue
		}
		out = append(out, comment)
	}
	return out
}

// requireAuthoritativeTaskEvidence is the same completeness rule the native
// command surface applies. Unproven evidence is an explicit refusal unless the
// caller asked for qualified output: rendering it silently would let an
// integration act on a partial index as though it were the whole repository.
func requireAuthoritativeTaskEvidence(evidence indexer.TaskReadEvidence, allowIncomplete bool) error {
	if evidence.Authoritative || allowIncomplete {
		return nil
	}
	return fmt.Errorf("%w: task evidence is not authoritative (coverage %s, completeness %s)",
		indexstore.ErrHistoryIncomplete, evidence.CoverageState, evidence.Completeness)
}

func taskListQuery(params map[string]any, repository string) (indexstore.TaskQuery, error) {
	query := indexstore.TaskQuery{
		Repository:     repository,
		TaskIDs:        cleanTaskIDs(stringListParam(params, "task_id")),
		Statuses:       stringListParam(params, "status"),
		Assignees:      stringListParam(params, "assignee"),
		IssueTypes:     stringListParam(params, "issue_type"),
		Queues:         stringListParam(params, "queue"),
		ParentIDs:      cleanTaskIDs(stringListParam(params, "parent")),
		CycleIDs:       stringListParam(params, "cycle"),
		ProjectIDs:     stringListParam(params, "project"),
		TeamIDs:        stringListParam(params, "team"),
		RootOnly:       boolParam(params, "root_only"),
		IncludeDeleted: boolParam(params, "include_deleted"),
		Cursor:         strings.TrimSpace(stringParam(params, "cursor")),
	}
	if labels := stringListParam(params, "label"); len(labels) != 0 {
		query.Labels = indexstore.StringSetPredicate{All: labels}
	}
	for _, raw := range stringListParam(params, "status_category") {
		category := protocol.StatusCategory(strings.ToLower(strings.TrimSpace(raw)))
		if !category.Valid() {
			return indexstore.TaskQuery{}, fmt.Errorf("unknown status category %q", raw)
		}
		query.StatusCategories = append(query.StatusCategories, category)
	}
	for _, raw := range stringListParam(params, "priority") {
		parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32)
		if err != nil {
			return indexstore.TaskQuery{}, fmt.Errorf("priority must be an integer")
		}
		query.Priorities = append(query.Priorities, int32(parsed))
	}
	if raw := strings.TrimSpace(stringParam(params, "sort")); raw != "" {
		sort := indexstore.TaskSortField(raw)
		switch sort {
		case indexstore.TaskSortTaskID, indexstore.TaskSortTitle, indexstore.TaskSortCreatedAt,
			indexstore.TaskSortUpdatedAt, indexstore.TaskSortDueAt, indexstore.TaskSortPriority:
			query.Sort = sort
		default:
			return indexstore.TaskQuery{}, fmt.Errorf("unknown sort field %q", raw)
		}
	}
	if raw := strings.TrimSpace(stringParam(params, "direction")); raw != "" {
		direction := indexstore.SortDirection(raw)
		if direction != indexstore.SortAscending && direction != indexstore.SortDescending {
			return indexstore.TaskQuery{}, fmt.Errorf("direction must be asc or desc")
		}
		query.Direction = direction
	}
	limit, err := boundedIntParam(params, "limit", defaultTaskPage, maxTaskPage)
	if err != nil {
		return indexstore.TaskQuery{}, err
	}
	query.Limit = limit
	return query, nil
}

func taskGraphQuery(params map[string]any, repository string) (indexer.DependencyGraphQuery, error) {
	root := strings.TrimPrefix(strings.TrimSpace(stringParam(params, "task_id")), "task:")
	if root == "" {
		return indexer.DependencyGraphQuery{}, fmt.Errorf("task_id is required")
	}
	query := indexer.DependencyGraphQuery{
		Repository: repository, RootTaskID: root,
		Direction:      indexer.DependencyOutbound,
		IncludeDeleted: boolParam(params, "include_deleted"),
		Cursor:         strings.TrimSpace(stringParam(params, "cursor")),
	}
	if raw := strings.TrimSpace(stringParam(params, "direction")); raw != "" {
		direction := indexer.DependencyDirection(raw)
		if !direction.Valid() {
			return indexer.DependencyGraphQuery{}, fmt.Errorf("direction must be outbound, inbound, or both")
		}
		query.Direction = direction
	}
	depth, err := boundedIntParam(params, "max_depth", 4, indexer.MaxDependencyGraphDepth)
	if err != nil {
		return indexer.DependencyGraphQuery{}, err
	}
	query.MaxDepth = depth
	limit, err := boundedIntParam(params, "limit", defaultTaskPage, indexer.MaxDependencyGraphNodes)
	if err != nil {
		return indexer.DependencyGraphQuery{}, err
	}
	query.Limit = limit
	return query, nil
}

// boundedIntParam reads an optional positive integer and refuses anything above
// the family's ceiling rather than silently clamping it. A silently clamped page
// size is a caller believing it received everything it asked for.
func boundedIntParam(params map[string]any, key string, fallback, maximum int) (int, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return fallback, nil
	}
	var value int
	switch typed := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return fallback, nil
		}
		parsed, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, fmt.Errorf("%s must be a positive integer", key)
		}
		value = parsed
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s must be a positive integer", key)
		}
		value = int(parsed)
	case float64:
		if typed != float64(int(typed)) {
			return 0, fmt.Errorf("%s must be a positive integer", key)
		}
		value = int(typed)
	case int:
		value = typed
	case int32:
		value = int(typed)
	case int64:
		value = int(typed)
	default:
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	if value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	if value > maximum {
		return 0, fmt.Errorf("%s must not exceed %d", key, maximum)
	}
	return value, nil
}

// stringListParam reads a parameter a caller may send once or as a list. Both
// spellings mean the same predicate, so both are accepted rather than one being
// silently dropped.
func stringListParam(params map[string]any, key string) []string {
	raw, present := params[key]
	if !present || raw == nil {
		return nil
	}
	appendValue := func(out []string, value string) []string {
		value = strings.TrimSpace(value)
		if value == "" {
			return out
		}
		return append(out, value)
	}
	switch typed := raw.(type) {
	case string:
		return appendValue(nil, typed)
	case []string:
		out := make([]string, 0, len(typed))
		for _, value := range typed {
			out = appendValue(out, value)
		}
		return out
	case []any:
		out := make([]string, 0, len(typed))
		for _, value := range typed {
			if text, ok := value.(string); ok {
				out = appendValue(out, text)
				continue
			}
			out = appendValue(out, fmt.Sprint(value))
		}
		return out
	default:
		return appendValue(nil, fmt.Sprint(typed))
	}
}
