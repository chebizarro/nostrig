package graphql

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// queryResolver is the root of the read surface. It holds no per-request state:
// identity, authorization, and the cost budget travel in the request context, so
// two concurrent requests can never observe each other's authority.
type queryResolver struct {
	deps  Dependencies
	guard ReadConsistencyGuard
}

// readCall is one authorized delegation to a landed read service.
type readCall struct {
	// Method is the canonical registry method whose scope this field requires.
	Method     string
	Repository string
	Params     map[string]any
	Cost       int
	// RequireRepositoryWide marks a field that answers about the repository as
	// a whole rather than about one named resource. A grant narrowed to one
	// team or project cannot satisfy it.
	RequireRepositoryWide bool
}

// read authorizes one field, brackets it with an active-generation observation,
// and delegates to the landed dispatcher that owns the answer.
func (r *queryResolver) read(ctx context.Context, call readCall) (any, IndexSnapshotV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return nil, IndexSnapshotV1{}, err
	}
	if state.probing(call.Method, false) {
		return nil, IndexSnapshotV1{}, errProbeOnly
	}
	repository := strings.TrimSpace(call.Repository)
	if repository == "" {
		return nil, IndexSnapshotV1{}, badInput("repository is required")
	}
	if err := state.cost.charge(call.Cost); err != nil {
		return nil, IndexSnapshotV1{}, err
	}
	// The parameters are assembled ONCE, and the repository is among them,
	// because authorization and execution must be asked about the same request.
	//
	// They were previously assembled after authorization, which meant every
	// method whose repository is resolved from `repo_addr` -- that is, every
	// list field -- was authorized against a parameter map that did not name a
	// repository, and refused with `repo_unresolved` before any grant was
	// consulted. The GraphQL list surface was therefore unauthorizable under
	// signed grants. Nothing caught it because the package's own tests
	// authorize through stubs that ignore parameters; the Phase 3 API-ecosystem
	// acceptance walk caught it on its first real round trip.
	params := map[string]any{"repo_addr": repository}
	for key, value := range call.Params {
		params[key] = value
	}
	// Authorization happens per root field, against the method that field
	// actually calls, and before any deployment dependency is consulted:
	// otherwise an unauthenticated caller could learn which services a
	// deployment has attached by reading which fields report them missing.
	//
	// The authorizer comes from the request rather than from the server,
	// because it is bound to the identity this request authenticated as. A
	// deployment-wide authorizer would answer every caller with one authority.
	authorization, err := state.authorizer.Authorize(ctx, AuthorizationRequest{
		Method: call.Method, Repository: repository, Params: params,
		RequireRepositoryWide: call.RequireRepositoryWide,
	})
	if err != nil {
		return nil, IndexSnapshotV1{}, classify(err)
	}
	if strings.TrimSpace(authorization.RootPrincipal) == "" {
		// Every visibility rule below decides against the root principal. An
		// empty one would silently become "anonymous", which is a different
		// and much wider answer than "refused".
		return nil, IndexSnapshotV1{}, apiError(CodeIncompleteAuthorization,
			"the authorizer resolved no root principal for this request")
	}
	if r.deps.Reads == nil {
		return nil, IndexSnapshotV1{}, apiError(CodeUnavailable, "this deployment cannot answer projected reads")
	}
	snapshot, err := r.guard.Begin(ctx, repository)
	if err != nil {
		return nil, IndexSnapshotV1{}, err
	}
	result, err := r.deps.Reads.Execute(ctx, taskfabric.ProjectedReadRequest{
		Method: call.Method, Params: params,
		Caller: authorization.RootPrincipal, At: state.now,
		Visibility: taskfabric.ProjectionVisibility{
			TaskRestricted:    authorization.Role == string(taskfabric.RoleGuest) || len(authorization.TaskScopes) != 0,
			ProjectRestricted: authorization.Role == string(taskfabric.RoleGuest) || len(authorization.ProjectScopes) != 0,
			TaskIDs:           append([]string(nil), authorization.TaskScopes...), ProjectIDs: append([]string(nil), authorization.ProjectScopes...),
		},
	})
	if err != nil {
		return nil, IndexSnapshotV1{}, classify(err)
	}
	return result, snapshot, nil
}

// finish renders the evidence for a result whose landed service reported none
// of its own beyond the repository snapshot.
func (r *queryResolver) finish(ctx context.Context, snapshot IndexSnapshotV1, result ResultEvidence) (IndexEvidenceV1, error) {
	evidence, err := r.guard.Finish(ctx, snapshot, result)
	if err != nil {
		return IndexEvidenceV1{}, classify(err)
	}
	return evidence, nil
}

func mistyped(method string, result any) error {
	return apiError(CodeInternal, fmt.Sprintf("%s returned an unexpected result type %T", method, result))
}

// ---------------------------------------------------------------- catalogs

func (r *queryResolver) MutationCatalog(ctx context.Context) (MutationCatalogV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return MutationCatalogV1{}, err
	}
	if state.probing("mutationCatalog", false) {
		return MutationCatalogV1{}, errProbeOnly
	}
	if err := state.cost.charge(costCatalog); err != nil {
		return MutationCatalogV1{}, err
	}
	return MutationCatalog(), nil
}

func (r *queryResolver) ReadCatalog(ctx context.Context) (ReadCatalogV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return ReadCatalogV1{}, err
	}
	if state.probing("readCatalog", false) {
		return ReadCatalogV1{}, errProbeOnly
	}
	if err := state.cost.charge(costCatalog); err != nil {
		return ReadCatalogV1{}, err
	}
	return ReadCatalog(), nil
}

// ------------------------------------------------------------------- tasks

type taskArgs struct {
	Repository             string
	Task                   string
	IncludeDeletedComments bool
	AllowIncomplete        bool
}

func (r *queryResolver) Task(ctx context.Context, args taskArgs) (TaskResultV1, error) {
	params := map[string]any{
		"task_id":                  strings.TrimSpace(args.Task),
		"include_deleted_comments": args.IncludeDeletedComments,
		"allow_incomplete":         args.AllowIncomplete,
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/get", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return TaskResultV1{}, err
	}
	result, ok := raw.(taskfabric.TaskReadResult)
	if !ok {
		return TaskResultV1{}, mistyped("task/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Evidence))
	if err != nil {
		return TaskResultV1{}, err
	}
	answer := TaskResultV1{Evidence: evidence, Found: result.Found}
	if !result.Found || result.Task == nil {
		return answer, nil
	}
	task, err := taskDetailFrom(*result.Task)
	if err != nil {
		return TaskResultV1{}, err
	}
	answer.Task = &task
	return answer, nil
}

type tasksArgs struct {
	Repository      string
	Filter          *TaskFilterV1
	Limit           int32
	Cursor          string
	AllowIncomplete bool
}

func (r *queryResolver) Tasks(ctx context.Context, args tasksArgs) (TaskPageV1, error) {
	limit, err := pageSize(args.Limit, MaxTaskPageSize, "limit")
	if err != nil {
		return TaskPageV1{}, err
	}
	params, err := args.Filter.params()
	if err != nil {
		return TaskPageV1{}, err
	}
	params["limit"] = strconv.Itoa(limit)
	params["allow_incomplete"] = args.AllowIncomplete
	digest, err := queryDigest(struct {
		Field  string        `json:"field"`
		Filter *TaskFilterV1 `json:"filter"`
	}{"tasks", args.Filter})
	if err != nil {
		return TaskPageV1{}, err
	}
	// A cursor is validated against the generation this request observes, so a
	// cursor from a replaced generation is refused before any row is read
	// rather than resumed against a projection it never described.
	store, err := r.resumeCursor(ctx, args.Cursor, "tasks", args.Repository, digest)
	if err != nil {
		return TaskPageV1{}, err
	}
	if store != "" {
		params["cursor"] = store
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: args.Filter.unscoped(),
	})
	if err != nil {
		return TaskPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskListResult)
	if !ok {
		return TaskPageV1{}, mistyped("task/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Result.Evidence))
	if err != nil {
		return TaskPageV1{}, err
	}
	page := TaskPageV1{Evidence: evidence, Tasks: make([]TaskV1, 0, len(result.Result.Tasks))}
	for _, record := range result.Result.Tasks {
		task, err := taskFromRecord(record)
		if err != nil {
			return TaskPageV1{}, err
		}
		page.Tasks = append(page.Tasks, task)
	}
	page.NextCursor, err = encodeCursor("tasks", evidence.Repository, evidence.GenerationID, digest, result.Result.NextCursor)
	if err != nil {
		return TaskPageV1{}, err
	}
	return page, nil
}

type commentsArgs struct {
	Repository      string
	Task            string
	Limit           int32
	IncludeDeleted  bool
	AllowIncomplete bool
}

func (r *queryResolver) Comments(ctx context.Context, args commentsArgs) (CommentPageV1, error) {
	limit, err := pageSize(args.Limit, MaxCommentPageSize, "limit")
	if err != nil {
		return CommentPageV1{}, err
	}
	params := map[string]any{
		"task_id":                  strings.TrimSpace(args.Task),
		"include_deleted_comments": args.IncludeDeleted,
		"allow_incomplete":         args.AllowIncomplete,
	}
	// Comments are authorized as the task read they are part of, and answered
	// from the same validated task result, so a comment listing and a task read
	// can never describe different tasks.
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/get", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem,
	})
	if err != nil {
		return CommentPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskReadResult)
	if !ok {
		return CommentPageV1{}, mistyped("task/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Evidence))
	if err != nil {
		return CommentPageV1{}, err
	}
	if !result.Found || result.Task == nil {
		return CommentPageV1{}, apiError(CodeNotFound,
			fmt.Sprintf("task %s is not present in the active generation", strings.TrimSpace(args.Task)))
	}
	return CommentPageV1{Evidence: evidence, Comments: commentsFrom(result.Task.Comments, limit)}, nil
}

type searchArgs struct {
	Repository      string
	Text            string
	Filter          *TaskFilterV1
	Limit           int32
	Cursor          string
	AllowIncomplete bool
}

func (r *queryResolver) Search(ctx context.Context, args searchArgs) (SearchPageV1, error) {
	text := strings.TrimSpace(args.Text)
	if text == "" {
		return SearchPageV1{}, badInput("text is required")
	}
	limit, err := pageSize(args.Limit, MaxSearchPageSize, "limit")
	if err != nil {
		return SearchPageV1{}, err
	}
	params, err := args.Filter.params()
	if err != nil {
		return SearchPageV1{}, err
	}
	delete(params, "sort")
	delete(params, "direction")
	params["text"] = text
	params["limit"] = strconv.Itoa(limit)
	params["allow_incomplete"] = args.AllowIncomplete
	digest, err := queryDigest(struct {
		Field  string        `json:"field"`
		Text   string        `json:"text"`
		Filter *TaskFilterV1 `json:"filter"`
	}{"search", text, args.Filter})
	if err != nil {
		return SearchPageV1{}, err
	}
	store, err := r.resumeCursor(ctx, args.Cursor, "search", args.Repository, digest)
	if err != nil {
		return SearchPageV1{}, err
	}
	if store != "" {
		params["cursor"] = store
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/search", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: args.Filter.unscoped(),
	})
	if err != nil {
		return SearchPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskSearchResult)
	if !ok {
		return SearchPageV1{}, mistyped("task/search", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Result.Evidence))
	if err != nil {
		return SearchPageV1{}, err
	}
	page := SearchPageV1{
		Evidence: evidence, Terms: nonNilStrings(result.Result.Terms),
		Hits: make([]SearchHitV1, 0, len(result.Result.Hits)),
	}
	for _, hit := range result.Result.Hits {
		task, err := taskFromRecord(hit.Task)
		if err != nil {
			return SearchPageV1{}, err
		}
		page.Hits = append(page.Hits, SearchHitV1{
			Task: task, Score: Long(hit.Score),
			MatchedFields: nonNilStrings(hit.MatchedFields), Snippet: hit.Snippet,
		})
	}
	page.NextCursor, err = encodeCursor("search", evidence.Repository, evidence.GenerationID, digest, result.Result.NextCursor)
	if err != nil {
		return SearchPageV1{}, err
	}
	return page, nil
}

type taskHistoryArgs struct {
	Repository      string
	Task            string
	Limit           int32
	Cursor          string
	IncludePayload  bool
	AllowIncomplete bool
}

func (r *queryResolver) TaskHistory(ctx context.Context, args taskHistoryArgs) (TaskHistoryPageV1, error) {
	limit, err := pageSize(args.Limit, MaxHistoryPageSize, "limit")
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	task := strings.TrimSpace(args.Task)
	digest, err := queryDigest(struct {
		Field          string `json:"field"`
		Task           string `json:"task"`
		IncludePayload bool   `json:"include_payload"`
	}{"taskHistory", task, args.IncludePayload})
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	store, err := r.resumeCursor(ctx, args.Cursor, "taskHistory", args.Repository, digest)
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	params := map[string]any{
		"task_id": task, "limit": strconv.Itoa(limit),
		"include_payload": args.IncludePayload, "allow_incomplete": args.AllowIncomplete,
	}
	if store != "" {
		params["cursor"] = store
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/history", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem,
	})
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskHistoryResult)
	if !ok {
		return TaskHistoryPageV1{}, mistyped("task/history", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Evidence))
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	page := TaskHistoryPageV1{
		Evidence: evidence, RevisionEvidence: revisionEvidenceFrom(result.History.Evidence),
		Entries: make([]HistoryEntryV1, 0, len(result.History.Entries)),
	}
	for _, entry := range result.History.Entries {
		record, err := newJSON(entry)
		if err != nil {
			return TaskHistoryPageV1{}, err
		}
		page.Entries = append(page.Entries, HistoryEntryV1{
			EventID: entry.EventID, Actor: entry.Actor, OccurredAt: Long(entry.OccurredAt),
			Domain: string(entry.Domain), Operation: string(entry.Operation),
			Authorization: string(entry.Authorization), Disposition: string(entry.Disposition),
			Reason: string(entry.Reason), Effect: string(entry.Effect),
			Frontier: nonNilStrings(entry.Frontier), StateDigest: entry.StateDigest, Record: record,
		})
	}
	page.NextCursor, err = encodeCursor("taskHistory", evidence.Repository, evidence.GenerationID, digest, result.History.NextCursor)
	if err != nil {
		return TaskHistoryPageV1{}, err
	}
	return page, nil
}

type taskConflictsArgs struct {
	Repository      string
	Task            string
	AllowIncomplete bool
}

func (r *queryResolver) TaskConflicts(ctx context.Context, args taskConflictsArgs) (TaskConflictPageV1, error) {
	params := map[string]any{
		"task_id": strings.TrimSpace(args.Task), "allow_incomplete": args.AllowIncomplete,
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/get", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return TaskConflictPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskReadResult)
	if !ok {
		return TaskConflictPageV1{}, mistyped("task/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Evidence))
	if err != nil {
		return TaskConflictPageV1{}, err
	}
	if !result.Found || result.Task == nil {
		return TaskConflictPageV1{}, apiError(CodeNotFound,
			fmt.Sprintf("task %s is not present in the active generation", strings.TrimSpace(args.Task)))
	}
	return TaskConflictPageV1{Evidence: evidence, Conflicts: conflictsFrom(result.Task.Conflicts)}, nil
}

type taskGraphArgs struct {
	Repository      string
	Task            string
	Direction       string
	MaxDepth        int32
	Limit           int32
	Cursor          string
	IncludeDeleted  bool
	AllowIncomplete bool
}

func (r *queryResolver) TaskGraph(ctx context.Context, args taskGraphArgs) (TaskGraphPageV1, error) {
	limit, err := pageSize(args.Limit, MaxGraphPageSize, "limit")
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	depth, err := pageSize(args.MaxDepth, MaxGraphDepth, "maxDepth")
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	direction := strings.TrimSpace(args.Direction)
	task := strings.TrimSpace(args.Task)
	digest, err := queryDigest(struct {
		Field          string `json:"field"`
		Task           string `json:"task"`
		Direction      string `json:"direction"`
		MaxDepth       int    `json:"max_depth"`
		IncludeDeleted bool   `json:"include_deleted"`
	}{"taskGraph", task, direction, depth, args.IncludeDeleted})
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	store, err := r.resumeCursor(ctx, args.Cursor, "taskGraph", args.Repository, digest)
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	params := map[string]any{
		"task_id": task, "direction": direction, "max_depth": strconv.Itoa(depth),
		"limit": strconv.Itoa(limit), "include_deleted": args.IncludeDeleted,
		"allow_incomplete": args.AllowIncomplete,
	}
	if store != "" {
		params["cursor"] = store
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "task/graph", Repository: args.Repository, Params: params,
		// A traversal scans the repository, so it is charged for the depth it
		// asked for as well as the page it will emit.
		Cost: costRootField + limit*costPerGraphNode + depth*costPerGraphNode,
	})
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	result, ok := raw.(taskfabric.TaskGraphResult)
	if !ok {
		return TaskGraphPageV1{}, mistyped("task/graph", raw)
	}
	evidence, err := r.finish(ctx, snapshot, TaskResultEvidence(result.Result.Evidence))
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	root, err := taskFromState(result.Result.Root.Key, result.Result.Root.Task,
		result.Result.Root.ProjectionRevision, result.Result.Root.CompatibilityRevision)
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	page := TaskGraphPageV1{
		Evidence: evidence, Root: root, Proof: graphProofFrom(result.Result.Proof),
		Nodes: make([]TaskGraphNodeV1, 0, len(result.Result.Nodes)),
		Edges: traversedDependencies(result.Result.Edges),
	}
	for _, node := range result.Result.Nodes {
		task, err := taskFromState(node.Key, node.Task, node.ProjectionRevision, node.CompatibilityRevision)
		if err != nil {
			return TaskGraphPageV1{}, err
		}
		page.Nodes = append(page.Nodes, TaskGraphNodeV1{Depth: int32(node.Depth), Task: task})
	}
	page.NextCursor, err = encodeCursor("taskGraph", evidence.Repository, evidence.GenerationID, digest, result.Result.NextCursor)
	if err != nil {
		return TaskGraphPageV1{}, err
	}
	return page, nil
}

// ---------------------------------------------------------------- projects

type projectArgs struct {
	Repository      string
	Project         string
	AllowIncomplete bool
}

func (r *queryResolver) Project(ctx context.Context, args projectArgs) (ProjectResultV1, error) {
	params := map[string]any{
		"project": strings.TrimSpace(args.Project), "allow_incomplete": args.AllowIncomplete,
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "project/get", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return ProjectResultV1{}, err
	}
	result, ok := raw.(taskfabric.ProjectReadResult)
	if !ok {
		return ProjectResultV1{}, mistyped("project/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ProjectResultV1{}, err
	}
	answer := ProjectResultV1{Evidence: evidence, Found: result.Found}
	if !result.Found || result.Project == nil {
		return answer, nil
	}
	project, err := projectFrom(*result.Project)
	if err != nil {
		return ProjectResultV1{}, err
	}
	answer.Project = &project
	return answer, nil
}

type projectsArgs struct {
	Repository      string
	Team            string
	Parent          string
	Variant         string
	IncludeArchived bool
	Limit           int32
	AllowIncomplete bool
}

func (r *queryResolver) Projects(ctx context.Context, args projectsArgs) (ProjectPageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return ProjectPageV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "include_archived": args.IncludeArchived,
		"allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "team", args.Team)
	putIfSet(params, "parent", args.Parent)
	putIfSet(params, "variant", args.Variant)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "project/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: strings.TrimSpace(args.Team) == "",
	})
	if err != nil {
		return ProjectPageV1{}, err
	}
	result, ok := raw.(taskfabric.ProjectListResult)
	if !ok {
		return ProjectPageV1{}, mistyped("project/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ProjectPageV1{}, err
	}
	page := ProjectPageV1{Evidence: evidence, Projects: make([]ProjectV1, 0, len(result.Projects))}
	for _, view := range result.Projects {
		project, err := projectFrom(view)
		if err != nil {
			return ProjectPageV1{}, err
		}
		page.Projects = append(page.Projects, project)
	}
	return page, nil
}

type initiativesArgs struct {
	Repository      string
	Team            string
	Parent          string
	IncludeArchived bool
	Limit           int32
	AllowIncomplete bool
}

// Initiatives lists the repository's initiatives. Method: initiative/list.
//
// It is a separate field rather than `projects(variant: "initiative")` because
// the coordinator registers a separate method, and a grant scope names methods:
// folding the two into one field would have made "may list projects" and "may
// list initiatives" indistinguishable in a scope while looking like a filter.
func (r *queryResolver) Initiatives(ctx context.Context, args initiativesArgs) (ProjectPageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return ProjectPageV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "include_archived": args.IncludeArchived,
		"allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "team", args.Team)
	putIfSet(params, "parent", args.Parent)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "initiative/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: strings.TrimSpace(args.Team) == "",
	})
	if err != nil {
		return ProjectPageV1{}, err
	}
	result, ok := raw.(taskfabric.ProjectListResult)
	if !ok {
		return ProjectPageV1{}, mistyped("initiative/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ProjectPageV1{}, err
	}
	page := ProjectPageV1{Evidence: evidence, Projects: make([]ProjectV1, 0, len(result.Projects))}
	for _, view := range result.Projects {
		project, err := projectFrom(view)
		if err != nil {
			return ProjectPageV1{}, err
		}
		page.Projects = append(page.Projects, project)
	}
	return page, nil
}

type projectHealthArgs struct {
	Repository      string
	Project         string
	Limit           int32
	AllowIncomplete bool
}

// ProjectHealth lists one project's retained health updates and the fold over
// them. Method: project/health-list.
//
// The project is named, so a grant narrowed to that project satisfies this
// field exactly as it satisfies `project`. No repository-wide authority is
// required and none is implied.
func (r *queryResolver) ProjectHealth(ctx context.Context, args projectHealthArgs) (ProjectHealthPageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return ProjectHealthPageV1{}, err
	}
	params := map[string]any{
		"project": strings.TrimSpace(args.Project), "limit": strconv.Itoa(limit),
		"allow_incomplete": args.AllowIncomplete,
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "project/health-list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem,
	})
	if err != nil {
		return ProjectHealthPageV1{}, err
	}
	result, ok := raw.(taskfabric.ProjectHealthListResult)
	if !ok {
		return ProjectHealthPageV1{}, mistyped("project/health-list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ProjectHealthPageV1{}, err
	}
	fold, err := newJSON(result.Fold)
	if err != nil {
		return ProjectHealthPageV1{}, err
	}
	page := ProjectHealthPageV1{
		Evidence: evidence, Project: result.Project, Fold: fold,
		Updates: make([]ProjectHealthUpdateV1, 0, len(result.Updates)),
	}
	for _, update := range result.Updates {
		page.Updates = append(page.Updates, projectHealthUpdateFrom(update))
	}
	return page, nil
}

type projectRollupArgs struct {
	Repository      string
	Project         string
	AllowIncomplete bool
}

// ProjectRollup computes one project's progress under its own signed policy.
// Method: project/rollup.
func (r *queryResolver) ProjectRollup(ctx context.Context, args projectRollupArgs) (ProjectRollupV1, error) {
	params := map[string]any{
		"project": strings.TrimSpace(args.Project), "allow_incomplete": args.AllowIncomplete,
	}
	// A rollup walks the project's whole membership subtree, so it is charged as
	// a full bounded page rather than as a single object read.
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "project/rollup", Repository: args.Repository, Params: params,
		Cost: costRootField + MaxBoundedListSize*costPerPageItem,
	})
	if err != nil {
		return ProjectRollupV1{}, err
	}
	result, ok := raw.(taskfabric.ProjectRollupResult)
	if !ok {
		return ProjectRollupV1{}, mistyped("project/rollup", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ProjectRollupV1{}, err
	}
	return ProjectRollupV1{Evidence: evidence, Rollup: projectRollupDetailFrom(result.Rollup)}, nil
}

type roadmapArgs struct {
	Repository      string
	Team            string
	Variant         string
	IncludeArchived bool
	IncludeRollup   bool
	Limit           int32
	AllowIncomplete bool
}

// Roadmap lists a repository's projects in deterministic roadmap order.
// Method: roadmap/list.
//
// An unscoped roadmap answers about the repository as a whole, so it requires
// repository-wide authority exactly as `projects` does; a team-scoped one is
// answered under a team grant. Project-scope narrowing is applied by the landed
// dispatcher, so a grant naming one project sees one row.
func (r *queryResolver) Roadmap(ctx context.Context, args roadmapArgs) (RoadmapV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return RoadmapV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "include_archived": args.IncludeArchived,
		"include_rollup": args.IncludeRollup, "allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "team", args.Team)
	putIfSet(params, "variant", args.Variant)
	// A rollup per entry is a subtree walk per entry, so asking for them costs
	// what it actually costs rather than what a bare listing costs.
	cost := costRootField + limit*costPerPageItem
	if args.IncludeRollup {
		cost = costRootField + limit*costRollupPerItem
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "roadmap/list", Repository: args.Repository, Params: params,
		Cost: cost, RequireRepositoryWide: strings.TrimSpace(args.Team) == "",
	})
	if err != nil {
		return RoadmapV1{}, err
	}
	result, ok := raw.(taskfabric.RoadmapListResult)
	if !ok {
		return RoadmapV1{}, mistyped("roadmap/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return RoadmapV1{}, err
	}
	return roadmapFrom(result.Roadmap, evidence), nil
}

// ----------------------------------------------------------- notifications
//
// Both fields answer about the AUTHENTICATED PRINCIPAL'S OWN state. The owner
// is never taken from the request: the landed dispatcher resolves it from the
// root principal this request authorized as, and refuses an `owner` argument
// naming anybody else. An installed app therefore reads the inbox of the person
// who installed it, and no one else's.
//
// Both require repository-wide authority. A notification stream is not scoped to
// a team or a project -- it is one person's whole stream across the repository,
// and no filter exists that could narrow it faithfully -- so a grant that names
// only a team or a project cannot describe authority over it, and is refused
// rather than answered with a page nothing narrowed.

type inboxArgs struct {
	Repository       string
	Owner            string
	AfterCursor      string
	IncludeRead      bool
	IncludeSnoozed   bool
	IncludeDismissed bool
	Limit            int32
	EvaluatedAt      string
	AllowIncomplete  bool
}

// Inbox lists the authenticated principal's notifications. Method: inbox/list.
func (r *queryResolver) Inbox(ctx context.Context, args inboxArgs) (InboxPageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return InboxPageV1{}, err
	}
	params := map[string]any{
		"limit": strconv.Itoa(limit), "include_read": args.IncludeRead,
		"include_snoozed": args.IncludeSnoozed, "include_dismissed": args.IncludeDismissed,
		"allow_incomplete": args.AllowIncomplete,
	}
	putIfSet(params, "owner", args.Owner)
	putIfSet(params, "after_cursor", args.AfterCursor)
	putIfSet(params, "evaluated_at", args.EvaluatedAt)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "inbox/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: true,
	})
	if err != nil {
		return InboxPageV1{}, err
	}
	result, ok := raw.(taskfabric.InboxListResult)
	if !ok {
		return InboxPageV1{}, mistyped("inbox/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return InboxPageV1{}, err
	}
	page := InboxPageV1{
		Evidence: evidence, Owner: result.Owner, EvaluatedAt: Long(result.EvaluatedAt),
		Entries:  make([]InboxEntryV1, 0, len(result.Entries)),
		Complete: result.Complete, Reasons: nonNilStrings(result.Reasons),
	}
	if result.LastSeen != nil {
		page.LastSeen = taskfabric.FormatInboxCursor(*result.LastSeen)
	}
	if result.NextCursor != nil {
		page.NextCursor = taskfabric.FormatInboxCursor(*result.NextCursor)
	}
	for _, entry := range result.Entries {
		page.Entries = append(page.Entries, inboxEntryFrom(entry))
	}
	return page, nil
}

type notificationPreferencesArgs struct {
	Repository      string
	Owner           string
	EventID         string
	AllowIncomplete bool
}

// NotificationPreferences reads the preference document governing the
// authenticated principal. Method: notify-prefs/get.
//
// The method's `policy` and `policy_event_id` pins are deliberately NOT
// arguments here. They choose the repository-policy revision the virtual
// default is derived under, and that is a fact the coordinator owns: letting a
// third-party integration pick it would let the integration choose which
// defaults it is told about.
func (r *queryResolver) NotificationPreferences(ctx context.Context, args notificationPreferencesArgs) (NotificationPreferencesResultV1, error) {
	params := map[string]any{"allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "owner", args.Owner)
	putIfSet(params, "event_id", args.EventID)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "notify-prefs/get", Repository: args.Repository, Params: params,
		Cost: costRootField, RequireRepositoryWide: true,
	})
	if err != nil {
		return NotificationPreferencesResultV1{}, err
	}
	result, ok := raw.(taskfabric.NotificationPreferencesReadResult)
	if !ok {
		return NotificationPreferencesResultV1{}, mistyped("notify-prefs/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return NotificationPreferencesResultV1{}, err
	}
	answer := NotificationPreferencesResultV1{Evidence: evidence, Owner: result.Owner, Found: result.Found}
	if result.Preferences == nil {
		return answer, nil
	}
	preferences, err := notificationPreferencesFrom(*result.Preferences)
	if err != nil {
		return NotificationPreferencesResultV1{}, err
	}
	answer.Preferences = &preferences
	return answer, nil
}

// ------------------------------------------------------------------ cycles

type cycleArgs struct {
	Repository      string
	Cycle           string
	At              string
	AllowIncomplete bool
}

func (r *queryResolver) Cycle(ctx context.Context, args cycleArgs) (CycleResultV1, error) {
	params := map[string]any{
		"cycle": strings.TrimSpace(args.Cycle), "allow_incomplete": args.AllowIncomplete,
	}
	putIfSet(params, "at", args.At)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "cycle/get", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return CycleResultV1{}, err
	}
	result, ok := raw.(taskfabric.CycleReadResult)
	if !ok {
		return CycleResultV1{}, mistyped("cycle/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return CycleResultV1{}, err
	}
	answer := CycleResultV1{Evidence: evidence, Found: result.Found, EvaluatedAt: Long(result.EvaluatedAt)}
	if !result.Found || result.Cycle == nil {
		return answer, nil
	}
	cycle, err := cycleFrom(*result.Cycle)
	if err != nil {
		return CycleResultV1{}, err
	}
	answer.Cycle = &cycle
	return answer, nil
}

type cyclesArgs struct {
	Repository      string
	Team            string
	Phase           string
	At              string
	IncludeClosed   bool
	Limit           int32
	AllowIncomplete bool
}

func (r *queryResolver) Cycles(ctx context.Context, args cyclesArgs) (CyclePageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return CyclePageV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "include_closed": args.IncludeClosed,
		"allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "team", args.Team)
	putIfSet(params, "phase", args.Phase)
	putIfSet(params, "at", args.At)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "cycle/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: strings.TrimSpace(args.Team) == "",
	})
	if err != nil {
		return CyclePageV1{}, err
	}
	result, ok := raw.(taskfabric.CycleListResult)
	if !ok {
		return CyclePageV1{}, mistyped("cycle/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return CyclePageV1{}, err
	}
	page := CyclePageV1{Evidence: evidence, EvaluatedAt: Long(result.EvaluatedAt),
		Cycles: make([]CycleV1, 0, len(result.Cycles))}
	for _, view := range result.Cycles {
		cycle, err := cycleFrom(view)
		if err != nil {
			return CyclePageV1{}, err
		}
		page.Cycles = append(page.Cycles, cycle)
	}
	return page, nil
}

// ------------------------------------------------------------- saved views

type viewArgs struct {
	Repository      string
	View            string
	EventID         string
	IncludeDeleted  bool
	AllowIncomplete bool
}

func (r *queryResolver) View(ctx context.Context, args viewArgs) (ViewResultV1, error) {
	params := map[string]any{
		"view": strings.TrimSpace(args.View), "include_deleted": args.IncludeDeleted,
		"allow_incomplete": args.AllowIncomplete,
	}
	putIfSet(params, "event_id", args.EventID)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "view/get", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return ViewResultV1{}, err
	}
	result, ok := raw.(taskfabric.SavedViewReadResult)
	if !ok {
		return ViewResultV1{}, mistyped("view/get", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ViewResultV1{}, err
	}
	// A view the caller may not see is reported as absent, exactly as the
	// landed dispatcher reports it. Distinguishing the two here would undo the
	// non-disclosure rule the dispatcher exists to enforce.
	answer := ViewResultV1{Evidence: evidence, Found: result.Found}
	if !result.Found || result.View == nil {
		return answer, nil
	}
	view, err := savedViewFrom(*result.View)
	if err != nil {
		return ViewResultV1{}, err
	}
	answer.View = &view
	return answer, nil
}

type viewsArgs struct {
	Repository      string
	Scope           string
	Team            string
	Owner           string
	IncludeDeleted  bool
	Limit           int32
	AllowIncomplete bool
}

func (r *queryResolver) Views(ctx context.Context, args viewsArgs) (ViewPageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return ViewPageV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "include_deleted": args.IncludeDeleted,
		"allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "scope", args.Scope)
	putIfSet(params, "team", args.Team)
	putIfSet(params, "owner", args.Owner)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "view/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem, RequireRepositoryWide: strings.TrimSpace(args.Team) == "",
	})
	if err != nil {
		return ViewPageV1{}, err
	}
	result, ok := raw.(taskfabric.SavedViewListResult)
	if !ok {
		return ViewPageV1{}, mistyped("view/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return ViewPageV1{}, err
	}
	page := ViewPageV1{Evidence: evidence, Views: make([]SavedViewV1, 0, len(result.Views))}
	for _, record := range result.Views {
		view, err := savedViewFrom(record)
		if err != nil {
			return ViewPageV1{}, err
		}
		page.Views = append(page.Views, view)
	}
	return page, nil
}

type viewRunArgs struct {
	Repository      string
	View            string
	EventID         string
	EvaluationAt    string
	Limit           int32
	Reference       bool
	AllowIncomplete bool
}

func (r *queryResolver) ViewRun(ctx context.Context, args viewRunArgs) (ViewRunV1, error) {
	limit, err := pageSize(args.Limit, MaxViewRunResults, "limit")
	if err != nil {
		return ViewRunV1{}, err
	}
	params := map[string]any{
		"view": strings.TrimSpace(args.View), "limit": strconv.Itoa(limit),
		"reference": args.Reference, "allow_incomplete": args.AllowIncomplete,
	}
	putIfSet(params, "event_id", args.EventID)
	putIfSet(params, "evaluation_at", args.EvaluationAt)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "view/run", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costViewRunPerItem,
	})
	if err != nil {
		return ViewRunV1{}, err
	}
	result, ok := raw.(taskfabric.SavedViewRunResult)
	if !ok {
		return ViewRunV1{}, mistyped("view/run", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{GenerationID: result.Generation})
	if err != nil {
		return ViewRunV1{}, err
	}
	return viewRunFrom(result, evidence)
}

// ------------------------------------------------------------------ intake

type intakeArgs struct {
	Repository      string
	Intake          string
	AllowIncomplete bool
}

func (r *queryResolver) Intake(ctx context.Context, args intakeArgs) (IntakeResultV1, error) {
	params := map[string]any{
		"intake": strings.TrimSpace(args.Intake), "allow_incomplete": args.AllowIncomplete,
	}
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "intake/show", Repository: args.Repository, Params: params, Cost: costRootField,
	})
	if err != nil {
		return IntakeResultV1{}, err
	}
	result, ok := raw.(taskfabric.IntakeShowResult)
	if !ok {
		return IntakeResultV1{}, mistyped("intake/show", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return IntakeResultV1{}, err
	}
	answer := IntakeResultV1{Evidence: evidence, Authority: result.Authority, Found: result.Found}
	if !result.Found || result.Intake == nil {
		return answer, nil
	}
	intake, err := intakeFrom(*result.Intake)
	if err != nil {
		return IntakeResultV1{}, err
	}
	answer.Intake = &intake
	return answer, nil
}

type intakesArgs struct {
	Repository      string
	State           string
	Disposition     string
	Submitter       string
	LinkedTask      string
	Limit           int32
	AllowIncomplete bool
}

func (r *queryResolver) Intakes(ctx context.Context, args intakesArgs) (IntakePageV1, error) {
	limit, err := pageSize(args.Limit, MaxBoundedListSize, "limit")
	if err != nil {
		return IntakePageV1{}, err
	}
	params := map[string]any{"limit": strconv.Itoa(limit), "allow_incomplete": args.AllowIncomplete}
	putIfSet(params, "state", args.State)
	putIfSet(params, "disposition", args.Disposition)
	putIfSet(params, "submitter", args.Submitter)
	putIfSet(params, "linked_task", args.LinkedTask)
	raw, snapshot, err := r.read(ctx, readCall{
		Method: "intake/list", Repository: args.Repository, Params: params,
		Cost: costRootField + limit*costPerPageItem,
	})
	if err != nil {
		return IntakePageV1{}, err
	}
	result, ok := raw.(taskfabric.IntakeListResult)
	if !ok {
		return IntakePageV1{}, mistyped("intake/list", raw)
	}
	evidence, err := r.finish(ctx, snapshot, ResultEvidence{})
	if err != nil {
		return IntakePageV1{}, err
	}
	page := IntakePageV1{Evidence: evidence, Authority: result.Authority,
		Intakes: make([]IntakeV1, 0, len(result.Intakes))}
	for _, view := range result.Intakes {
		intake, err := intakeFrom(view)
		if err != nil {
			return IntakePageV1{}, err
		}
		page.Intakes = append(page.Intakes, intake)
	}
	return page, nil
}

// ----------------------------------------------------------------- helpers

// resumeCursor validates a presented cursor and returns the landed store cursor
// inside it.
//
// The generation a cursor must belong to is observed here rather than taken
// from the caller, so a cursor issued against a replaced projection is refused
// before any page is read. An absent cursor costs nothing: the store is only
// consulted when there is a boundary to validate.
func (r *queryResolver) resumeCursor(ctx context.Context, encoded, field, repository, digest string) (string, error) {
	if strings.TrimSpace(encoded) == "" {
		return "", nil
	}
	repository = strings.TrimSpace(repository)
	snapshot, err := r.guard.Begin(ctx, repository)
	if err != nil {
		return "", err
	}
	return decodeCursor(encoded, field, repository, snapshot.GenerationID, digest)
}

func putIfSet(params map[string]any, key, value string) {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		params[key] = trimmed
	}
}

func taskDetailFrom(show indexer.TaskShowResult) (TaskDetailV1, error) {
	task, err := taskFromState(show.Key, show.Task, show.ProjectionRevision, show.CompatibilityRevision)
	if err != nil {
		return TaskDetailV1{}, err
	}
	return TaskDetailV1{
		Task: task, Frontier: nonNilStrings(show.Frontier),
		Dependencies: projectedDependencies(show.Dependencies),
		Conflicts:    conflictsFrom(show.Conflicts),
		Comments:     commentsFrom(show.Comments, 0),
		Audit:        auditSummaryFrom(show.History),
	}, nil
}
