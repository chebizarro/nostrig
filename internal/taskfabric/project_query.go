package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable project read schemas.
const (
	ProjectReadSchema       = "manifest.project-get.v1"
	ProjectListSchema       = "manifest.project-list.v1"
	InitiativeListSchema    = "manifest.initiative-list.v1"
	ProjectHealthListSchema = "manifest.project-health-list.v1"
	ProjectRollupSchema     = "manifest.project-rollup.v1"
	RoadmapListSchema       = "manifest.roadmap-list.v1"
)

// ProjectHealthListResult is one project's ordered health history plus the fold
// that ordered it. The fold travels with the list because the order is the
// fold's, not the store's: two readers who sorted the same rows themselves
// could disagree about which update is current.
type ProjectHealthListResult struct {
	Schema     string                                   `json:"schema"`
	Repository string                                   `json:"repository"`
	Project    string                                   `json:"project"`
	Updates    []ProjectHealthUpdateView                `json:"updates"`
	Fold       indexstore.ProjectHealthProjectionRecord `json:"fold"`
}

// ProjectHealthUpdateView is one retained update as a reader needs it.
type ProjectHealthUpdateView struct {
	EventID        string                      `json:"event_id"`
	Project        string                      `json:"project"`
	ProjectEventID string                      `json:"project_event_id"`
	Author         string                      `json:"author"`
	RecordedAt     int64                       `json:"recorded_at"`
	Health         protocol.ProjectHealth      `json:"health"`
	Narrative      string                      `json:"narrative"`
	Parents        []string                    `json:"parents,omitempty"`
	Disposition    indexstore.EventDisposition `json:"disposition"`
	Completeness   indexstore.Completeness     `json:"completeness"`
	Reason         indexstore.ReasonCode       `json:"reason,omitempty"`
}

func newProjectHealthUpdateView(record indexstore.ProjectHealthRecord) ProjectHealthUpdateView {
	clone := record.Clone()
	return ProjectHealthUpdateView{
		EventID: clone.EventID, Project: clone.Project, ProjectEventID: clone.ProjectEventID,
		Author: clone.Author, RecordedAt: clone.CreatedAt, Health: clone.Health,
		Narrative: clone.Narrative, Parents: clone.Parents, Disposition: clone.Disposition,
		Completeness: clone.Completeness, Reason: clone.Reason,
	}
}

// ProjectRollupResult is one project's computed progress.
type ProjectRollupResult struct {
	Schema     string               `json:"schema"`
	Repository string               `json:"repository"`
	Rollup     project.RollupResult `json:"rollup"`
}

// RoadmapListResult is one deterministically ordered roadmap.
type RoadmapListResult struct {
	Schema     string                `json:"schema"`
	Repository string                `json:"repository"`
	Roadmap    project.RoadmapResult `json:"roadmap"`
}

// ProjectView is the projected project a reader needs, with the evidence that
// projection rests on. Completeness travels with the view rather than beside it
// so a caller cannot render the project and forget the qualification.
type ProjectView struct {
	Coordinate      string                  `json:"coordinate"`
	Variant         protocol.ProjectVariant `json:"variant"`
	ID              string                  `json:"id"`
	Repository      string                  `json:"repository"`
	Team            string                  `json:"team,omitempty"`
	EventID         string                  `json:"event_id"`
	PreviousEventID string                  `json:"previous_event_id,omitempty"`
	Author          string                  `json:"author"`
	CreatedAt       int64                   `json:"created_at"`
	Name            string                  `json:"name"`
	Owner           string                  `json:"owner"`
	Lead            string                  `json:"lead,omitempty"`
	Status          protocol.ProjectStatus  `json:"status"`
	// Health is the effective health. Until the health stream is folded it is
	// the entity's immutable seed, which is what an unreported project's health
	// genuinely is.
	Health       protocol.ProjectHealth  `json:"health"`
	Priority     int32                   `json:"priority"`
	RoadmapRank  int64                   `json:"roadmap_rank"`
	Parent       string                  `json:"parent,omitempty"`
	DependsOn    []string                `json:"depends_on,omitempty"`
	Archived     bool                    `json:"archived"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	Project      protocol.ProjectV1      `json:"definition"`
}

// NewProjectView renders one projected revision.
func NewProjectView(revision project.Revision) ProjectView {
	payload := revision.Project
	return ProjectView{
		Coordinate: revision.Key.Coordinate, Variant: payload.Variant, ID: payload.ID,
		Repository: payload.Repository, Team: payload.Team,
		EventID: revision.EventID, PreviousEventID: revision.PreviousEventID,
		Author: revision.Author, CreatedAt: revision.CreatedAt,
		Name: payload.Name, Owner: payload.Owner, Lead: payload.Lead,
		Status: payload.Status, Health: payload.Health, Priority: payload.Priority,
		RoadmapRank: payload.RoadmapRank, Parent: payload.Parent,
		DependsOn: append([]string(nil), payload.DependsOn...), Archived: payload.Archived(),
		Completeness: revision.Completeness, Reason: revision.Reason, Project: payload,
	}
}

// ProjectReadResult is the stable result of one project read.
type ProjectReadResult struct {
	Schema     string       `json:"schema"`
	Repository string       `json:"repository"`
	Coordinate string       `json:"coordinate"`
	Found      bool         `json:"found"`
	Project    *ProjectView `json:"project,omitempty"`
}

// ProjectListResult is the stable result of one project listing.
type ProjectListResult struct {
	Schema     string        `json:"schema"`
	Repository string        `json:"repository"`
	Projects   []ProjectView `json:"projects"`
}

// dispatchProjectQuery answers the read half of the project surface from the
// local projection. Reads never publish and never sign, so they are routed
// directly rather than through durable execution.
//
// An incomplete projection is refused unless the caller explicitly accepted
// qualified evidence: a partially projected project read as settled would be
// indistinguishable from one that genuinely has no parent and no dependencies.
func (h *Handler) dispatchProjectQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, visibilityArg ...ProjectionVisibility) (any, error) {
	visibility := ProjectionVisibility{}
	if len(visibilityArg) != 0 {
		visibility = visibilityArg[0]
	}
	if h == nil {
		return nil, fmt.Errorf("project projection is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	// The method name is switched on before any dependency is checked, so a
	// registered read this handler does not answer reaches the default case.
	// Gating on dependencies first would have made an unhandled name report a
	// missing projection instead -- indistinguishable from an unconfigured
	// deployment, and invisible to the reachability rule.
	switch descriptor.Name {
	case "project/get":
		if h.Projects == nil {
			return nil, fmt.Errorf("project projection is unavailable")
		}
		coordinate := strings.TrimSpace(stringParam(params, "project"))
		anchor, err := protocol.ProjectCoordinateRepository(coordinate)
		if err != nil {
			return nil, fmt.Errorf("project: %w", err)
		}
		if anchor != repository {
			return nil, fmt.Errorf("project is not anchored in repository %s", repository)
		}
		revision, found, err := h.Projects.LoadProject(ctx, repository, coordinate)
		if err != nil {
			return nil, err
		}
		result := ProjectReadResult{Schema: ProjectReadSchema, Repository: repository, Coordinate: coordinate, Found: found}
		if !found {
			return result, nil
		}
		view := NewProjectView(revision)
		result.Project = &view
		return result, requireCompleteProjectEvidence(view, allowIncomplete)
	case "project/health-list":
		coordinate, err := projectQueryCoordinate(params, repository)
		if err != nil {
			return nil, err
		}
		if h.ProjectResolver == nil {
			return nil, fmt.Errorf("project health projection is unavailable")
		}
		request := project.ResolutionRequest{Repository: repository, Coordinate: coordinate}
		if raw := stringParam(params, "limit"); raw != "" {
			limit, convErr := strconv.Atoi(raw)
			if convErr != nil || limit <= 0 {
				return nil, fmt.Errorf("limit must be a positive integer")
			}
			request.Limit = limit
		}
		updates, fold, err := h.ProjectResolver.ListHealth(ctx, request)
		if err != nil {
			return nil, err
		}
		result := ProjectHealthListResult{
			Schema: ProjectHealthListSchema, Repository: repository, Project: coordinate,
			Updates: make([]ProjectHealthUpdateView, 0, len(updates)), Fold: fold,
		}
		for _, update := range updates {
			result.Updates = append(result.Updates, newProjectHealthUpdateView(update))
		}
		if !allowIncomplete && fold.Completeness != "" && fold.Completeness != indexstore.CompletenessComplete {
			return result, fmt.Errorf("project %s health evidence is %s: %s", coordinate, fold.Completeness, fold.Reason)
		}
		return result, nil
	case "project/rollup":
		coordinate, err := projectQueryCoordinate(params, repository)
		if err != nil {
			return nil, err
		}
		snapshot, err := h.projectGraph(ctx, repository)
		if err != nil {
			return nil, err
		}
		result := ProjectRollupResult{
			Schema: ProjectRollupSchema, Repository: repository,
			Rollup: project.ComputeRollup(snapshot, coordinate),
		}
		if !allowIncomplete && !result.Rollup.Proof.Authoritative {
			return result, fmt.Errorf("project %s rollup evidence is %s: %s",
				coordinate, result.Rollup.Proof.Completeness, result.Rollup.Proof.Reason)
		}
		return result, nil
	case "project/list", "initiative/list":
		if h.Projects == nil {
			return nil, fmt.Errorf("project projection is unavailable")
		}
		query, err := projectListQuery(descriptor, params, repository)
		if err != nil {
			return nil, err
		}
		if visibility.ProjectRestricted {
			query.VisibilityRestricted = true
			query.Coordinates = append([]string(nil), visibility.ProjectIDs...)
		}
		revisions, err := h.Projects.ListProjects(ctx, query)
		if err != nil {
			return nil, err
		}
		schema := ProjectListSchema
		if descriptor.Name == "initiative/list" {
			schema = InitiativeListSchema
		}
		result := ProjectListResult{Schema: schema, Repository: repository, Projects: make([]ProjectView, 0, len(revisions))}
		for _, revision := range revisions {
			view := NewProjectView(revision)
			result.Projects = append(result.Projects, view)
			if err := requireCompleteProjectEvidence(view, allowIncomplete); err != nil {
				return result, err
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported project query %q", descriptor.Name)
	}
}

// dispatchRoadmapQuery answers a roadmap listing from the project graph.
//
// It takes the caller's projection visibility for the same reason
// dispatchProjectQuery does: a roadmap is a project listing in rank order, and
// a listing that ignored project-scope narrowing would be a way to read every
// project through a grant that names one.
func (h *Handler) dispatchRoadmapQuery(ctx context.Context, params map[string]any, visibility ProjectionVisibility) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	snapshot, err := h.projectGraph(ctx, repository)
	if err != nil {
		return nil, err
	}
	query := project.RoadmapQuery{
		Repository: repository, Team: strings.TrimSpace(stringParam(params, "team")),
		IncludeArchived: boolParam(params, "include_archived"),
		IncludeRollup:   boolParam(params, "include_rollup"),
	}
	if raw := strings.TrimSpace(stringParam(params, "variant")); raw != "" {
		variant := protocol.ProjectVariant(raw)
		if !variant.Valid() {
			return nil, fmt.Errorf("variant must be one of project, initiative, or milestone")
		}
		query.Variant = variant
	}
	if raw := stringParam(params, "limit"); raw != "" {
		limit, convErr := strconv.Atoi(raw)
		if convErr != nil || limit <= 0 {
			return nil, fmt.Errorf("limit must be a positive integer")
		}
		query.Limit = limit
	}
	if visibility.ProjectRestricted {
		query.VisibilityRestricted = true
		query.Coordinates = append([]string(nil), visibility.ProjectIDs...)
	}
	result := RoadmapListResult{
		Schema: RoadmapListSchema, Repository: repository,
		Roadmap: project.ListRoadmap(snapshot, query),
	}
	if !boolParam(params, "allow_incomplete") && !result.Roadmap.Proof.Authoritative {
		return result, fmt.Errorf("roadmap evidence is %s: %s",
			result.Roadmap.Proof.Completeness, result.Roadmap.Proof.Reason)
	}
	return result, nil
}

// projectGraph builds one graph snapshot for a repository.
func (h *Handler) projectGraph(ctx context.Context, repository string) (project.GraphSnapshot, error) {
	if h == nil || h.ProjectGraph == nil {
		return project.GraphSnapshot{}, fmt.Errorf("project graph is unavailable")
	}
	input, err := h.ProjectGraph.Snapshot(ctx, repository)
	if err != nil {
		return project.GraphSnapshot{}, err
	}
	return project.BuildGraph(input), nil
}

// projectQueryCoordinate reads and proves the project coordinate a read names.
func projectQueryCoordinate(params map[string]any, repository string) (string, error) {
	coordinate := strings.TrimSpace(stringParam(params, "project"))
	anchor, err := protocol.ProjectCoordinateRepository(coordinate)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	if anchor != repository {
		return "", fmt.Errorf("project is not anchored in repository %s", repository)
	}
	return coordinate, nil
}

func projectListQuery(descriptor MethodDescriptor, params map[string]any, repository string) (project.ListQuery, error) {
	query := project.ListQuery{
		Repository:      repository,
		Team:            strings.TrimSpace(stringParam(params, "team")),
		Parent:          strings.TrimSpace(stringParam(params, "parent")),
		IncludeArchived: boolParam(params, "include_archived"),
	}
	if descriptor.Name == "initiative/list" {
		// The initiative listing is the project listing with its variant fixed
		// by the method, not by a caller-supplied filter that could disagree.
		query.Variant = protocol.ProjectVariantInitiative
	} else if raw := strings.TrimSpace(stringParam(params, "variant")); raw != "" {
		variant := protocol.ProjectVariant(raw)
		if !variant.Valid() {
			return project.ListQuery{}, fmt.Errorf("variant must be one of project, initiative, or milestone")
		}
		query.Variant = variant
	}
	if raw := stringParam(params, "limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			return project.ListQuery{}, fmt.Errorf("limit must be a positive integer")
		}
		query.Limit = limit
	}
	if query.Parent != "" {
		anchor, err := protocol.ProjectCoordinateRepository(query.Parent)
		if err != nil {
			return project.ListQuery{}, fmt.Errorf("parent: %w", err)
		}
		if anchor != repository {
			return project.ListQuery{}, fmt.Errorf("parent is not anchored in repository %s", repository)
		}
	}
	return query, nil
}

func requireCompleteProjectEvidence(view ProjectView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("project %s evidence is %s: %s", view.Coordinate, view.Completeness, view.Reason)
}
