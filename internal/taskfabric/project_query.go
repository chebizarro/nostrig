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
	ProjectReadSchema = "manifest.project-get.v1"
	ProjectListSchema = "manifest.project-list.v1"
)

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
func (h *Handler) dispatchProjectQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any) (any, error) {
	if h == nil || h.Projects == nil {
		return nil, fmt.Errorf("project projection is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	switch descriptor.Name {
	case "project/get":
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
	case "project/list", "initiative/list":
		query, err := projectListQuery(descriptor, params, repository)
		if err != nil {
			return nil, err
		}
		revisions, err := h.Projects.ListProjects(ctx, query)
		if err != nil {
			return nil, err
		}
		result := ProjectListResult{Schema: ProjectListSchema, Repository: repository, Projects: make([]ProjectView, 0, len(revisions))}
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
