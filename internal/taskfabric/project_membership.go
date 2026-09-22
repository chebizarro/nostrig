package taskfabric

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable membership conflict reasons.
const (
	// ProjectConflictMembershipStaleProject means the caller's expected project
	// revision is not the projected one.
	ProjectConflictMembershipStaleProject = "stale_project_revision"
)

// ProjectMembershipRequest is one task's membership change.
//
// The project coordinate is the stable one, not a revision coordinate: a task
// belongs to a project, not to a version of it, so a project revised after the
// membership was written must not orphan the task.
type ProjectMembershipRequest struct {
	Repository string
	Project    string
	TaskID     string
	// ExpectedProjectEventID optionally pins the project revision the caller
	// was looking at. It is optimistic concurrency over the project, separate
	// from the task's own base revision.
	ExpectedProjectEventID string
}

// ProjectMembershipPreparer validates the project half of a membership change
// and produces the task delta that carries it.
//
// It deliberately does not sign, fold, checkpoint, or project anything: a
// membership change is an ordinary task mutation, and giving it a second
// mutation path would mean two places where a task's set state converges.
type ProjectMembershipPreparer struct {
	State ProjectStateRepository
}

// PrepareAddTask validates an addition and returns its delta.
func (p *ProjectMembershipPreparer) PrepareAddTask(ctx context.Context, request ProjectMembershipRequest) (*TaskProtocolDelta, error) {
	return p.prepare(ctx, request, true)
}

// PrepareRemoveTask validates a removal and returns its delta.
//
// A removal names the same coordinate as the addition; the observed add dots
// are supplied by the materializer's own set reducer, which is the only thing
// that knows which adds this workspace has actually seen.
func (p *ProjectMembershipPreparer) PrepareRemoveTask(ctx context.Context, request ProjectMembershipRequest) (*TaskProtocolDelta, error) {
	return p.prepare(ctx, request, false)
}

func (p *ProjectMembershipPreparer) prepare(ctx context.Context, request ProjectMembershipRequest, add bool) (*TaskProtocolDelta, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("project membership state is unavailable")
	}
	repository := strings.TrimSpace(request.Repository)
	coordinate := strings.TrimSpace(request.Project)
	if repository == "" || coordinate == "" {
		return nil, fmt.Errorf("project membership requires a repository and a project coordinate")
	}
	if strings.TrimSpace(request.TaskID) == "" {
		return nil, fmt.Errorf("project membership requires a task id")
	}
	anchor, err := protocol.ProjectCoordinateRepository(coordinate)
	if err != nil {
		return nil, fmt.Errorf("project: %w", err)
	}
	if anchor != repository {
		return nil, fmt.Errorf("project %s is not anchored in repository %s", coordinate, repository)
	}

	current, found, err := p.State.LoadProject(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	if !found || current.Key.Coordinate != coordinate {
		return nil, &ConflictError{Resource: projectConflictResource(coordinate), Reason: ProjectConflictAbsent}
	}
	if current.Completeness != indexstore.CompletenessComplete {
		// A membership change decided against unsettled project evidence could
		// be attaching a task to a project that is about to change or vanish.
		return nil, fmt.Errorf("project %s evidence is %s: %s", coordinate, current.Completeness, current.Reason)
	}
	if current.Project.Archived() {
		return nil, &ConflictError{
			Resource: projectConflictResource(coordinate), Reason: ProjectConflictArchived,
			ActualEventID: current.EventID,
		}
	}
	if expected := strings.TrimSpace(request.ExpectedProjectEventID); expected != "" && expected != current.EventID {
		return nil, &ConflictError{
			Resource: projectConflictResource(coordinate), Reason: ProjectConflictMembershipStaleProject,
			ExpectedEventID: expected, ActualEventID: current.EventID,
		}
	}

	mutation := protocol.TaskStringSetMutation{Field: protocol.TaskFieldProjectIDs}
	if add {
		mutation.Adds = []string{coordinate}
	} else {
		mutation.Removes = []string{coordinate}
	}
	return &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{mutation}}, nil
}

// projectMembershipSettled reports whether the projected membership already
// satisfies the request.
//
// The answer comes from the project graph because that is where membership is
// projected; a project entity never lists its members, so there is nowhere else
// to ask. A workspace with no graph reader cannot answer, and proceeds: the
// OR-set converges on a duplicate add regardless, so the only cost is one
// revision nobody needed.
func (h *Handler) projectMembershipSettled(ctx context.Context, request ProjectMembershipRequest, add bool) (bool, error) {
	if h == nil || h.ProjectGraph == nil {
		return false, nil
	}
	snapshot, err := h.projectGraph(ctx, request.Repository)
	if err != nil {
		return false, err
	}
	present := false
	for _, member := range snapshot.Members[request.Project] {
		if member.TaskID == request.TaskID {
			present = true
			break
		}
	}
	return present == add, nil
}

// membershipResult renders the deterministic add/remove command result shared by
// cycle and project membership. scopeKey is "cycle" or "project" and scope is
// the coordinate the task moved into or out of.
func membershipResult(repository, scopeKey, scope, taskID, revision string, add, unchanged bool) map[string]any {
	operation := "remove"
	if add {
		operation = "add"
	}
	result := map[string]any{
		"repository": repository, scopeKey: scope, "task_id": taskID,
		"operation": operation, "unchanged": unchanged,
	}
	if revision != "" {
		result["task_revision"] = revision
	}
	return result
}

// projectMembershipResult renders the deterministic command result.
func projectMembershipResult(request ProjectMembershipRequest, revision string, add, unchanged bool) map[string]any {
	return membershipResult(request.Repository, "project", request.Project, request.TaskID, revision, add, unchanged)
}

// projectResourceContext derives the team and project a request acts on.
//
// It is derived rather than asserted: the coordinate comes from the signed
// entity or the named parameter, and is accepted only when it is anchored in
// the repository the caller was already authorized for. A caller-supplied scope
// that named another repository's project would otherwise widen a grant by
// pointing it somewhere else.
func projectResourceContext(method string, params map[string]any, repository string) (team, project string) {
	descriptor, ok := methodDescriptor(method)
	if !ok || descriptor.Resource != ResourceProject {
		return "", ""
	}
	if descriptor.Mutation == MutationProject {
		event, err := decodeSignedEventParam(params, "project_event")
		if err != nil {
			return "", ""
		}
		_, payload, err := validateProjectEntity(*event)
		if err != nil || payload.Repository != repository {
			return "", ""
		}
		// A create names a project that does not exist yet, so it carries no
		// project scope: creating requires repository-wide project authority.
		if payload.PreviousEventID == "" {
			return payload.Team, ""
		}
		return payload.Team, payload.ProjectCoordinate
	}
	if descriptor.Mutation == MutationProjectHealth {
		event, err := decodeSignedEventParam(params, "health_event")
		if err != nil {
			return "", ""
		}
		operation, payload, err := validateProjectHealthOperation(*event)
		if err != nil || operation.Repository != repository {
			return "", ""
		}
		return "", payload.Project
	}
	coordinate := strings.TrimSpace(stringParam(params, "project"))
	if coordinate == "" {
		return strings.TrimSpace(stringParam(params, "team")), ""
	}
	if anchor, err := protocol.ProjectCoordinateRepository(coordinate); err != nil || anchor != repository {
		return "", ""
	}
	return strings.TrimSpace(stringParam(params, "team")), coordinate
}
