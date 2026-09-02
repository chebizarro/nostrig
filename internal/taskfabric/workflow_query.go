package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable result schemas for the workflow read surface.
const (
	WorkflowConfigurationReadSchema = "manifest.workflow-get.v1"
	WorkflowConfigurationListSchema = "manifest.workflow-list.v1"
)

// WorkflowConfigurationView is the deterministic projection of one configuration
// returned by a read. Counts are included so a text renderer never has to walk
// the configuration, and the typed configuration is included so a client can
// render states and transitions without a second call.
type WorkflowConfigurationView struct {
	Repository      string                           `json:"repository"`
	Scope           string                           `json:"scope"`
	Team            string                           `json:"team,omitempty"`
	Coordinate      string                           `json:"coordinate"`
	EventID         string                           `json:"event_id"`
	PreviousEventID string                           `json:"previous_event_id,omitempty"`
	Author          string                           `json:"author"`
	CreatedAt       int64                            `json:"created_at"`
	Generation      string                           `json:"generation,omitempty"`
	InitialStateID  string                           `json:"initial_state_id"`
	States          int                              `json:"states"`
	Transitions     int                              `json:"transitions"`
	Labels          int                              `json:"labels"`
	LabelGroups     int                              `json:"label_groups"`
	Completeness    indexstore.Completeness          `json:"completeness"`
	Reason          indexstore.ReasonCode            `json:"reason,omitempty"`
	Configuration   protocol.WorkflowConfigurationV1 `json:"configuration"`
}

// WorkflowConfigurationReadResult is the answer to workflow/get.
type WorkflowConfigurationReadResult struct {
	Schema        string                    `json:"schema"`
	Repository    string                    `json:"repository"`
	Scope         string                    `json:"scope"`
	Found         bool                      `json:"found"`
	Configuration WorkflowConfigurationView `json:"configuration"`
}

// WorkflowConfigurationListResult is the answer to workflow/list.
type WorkflowConfigurationListResult struct {
	Schema         string                      `json:"schema"`
	Repository     string                      `json:"repository"`
	Configurations []WorkflowConfigurationView `json:"configurations"`
}

// NewWorkflowConfigurationView renders one projected record.
func NewWorkflowConfigurationView(record indexstore.WorkflowConfigurationRecord) WorkflowConfigurationView {
	clone := record.Clone()
	return WorkflowConfigurationView{
		Repository: clone.Key.Repository, Scope: clone.Key.Scope, Team: clone.Configuration.Team,
		Coordinate: clone.Coordinate, EventID: clone.EventID, PreviousEventID: clone.PreviousEventID,
		Author: clone.Author, CreatedAt: clone.CreatedAt, Generation: clone.ProjectionGeneration,
		InitialStateID: clone.Configuration.InitialStateID,
		States:         len(clone.Configuration.States), Transitions: len(clone.Configuration.Transitions),
		Labels: len(clone.Configuration.Labels), LabelGroups: len(clone.Configuration.LabelGroups),
		Completeness: clone.Completeness, Reason: clone.Reason, Configuration: clone.Configuration,
	}
}

// dispatchWorkflowQuery answers the read half of the workflow surface from the
// local index. Reads never publish and never sign, so they are routed directly
// rather than through durable execution.
//
// An incomplete projection is refused unless the caller explicitly accepted
// qualified evidence: a partially projected configuration read as settled would
// be indistinguishable from one that genuinely has fewer states.
func (h *Handler) dispatchWorkflowQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any) (any, error) {
	if h == nil || h.WorkflowConfigurations == nil {
		return nil, fmt.Errorf("workflow configuration index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	switch descriptor.Name {
	case "workflow/get":
		scope, err := workflowQueryScope(params, repository)
		if err != nil {
			return nil, err
		}
		record, found, err := h.WorkflowConfigurations.LoadWorkflowConfiguration(ctx, repository, scope)
		if err != nil {
			return nil, err
		}
		result := WorkflowConfigurationReadResult{
			Schema: WorkflowConfigurationReadSchema, Repository: repository, Scope: scope, Found: found,
		}
		if !found {
			return result, nil
		}
		result.Configuration = NewWorkflowConfigurationView(record)
		return result, requireCompleteWorkflowEvidence(result.Configuration, allowIncomplete)
	case "workflow/list":
		query := indexstore.WorkflowConfigurationQuery{Repository: repository, Team: stringParam(params, "team")}
		if raw := stringParam(params, "limit"); raw != "" {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit <= 0 {
				return nil, fmt.Errorf("limit must be a positive integer")
			}
			query.Limit = limit
		}
		records, err := h.WorkflowConfigurations.ListWorkflowConfigurations(ctx, query)
		if err != nil {
			return nil, err
		}
		result := WorkflowConfigurationListResult{
			Schema: WorkflowConfigurationListSchema, Repository: repository,
			Configurations: make([]WorkflowConfigurationView, 0, len(records)),
		}
		for _, record := range records {
			view := NewWorkflowConfigurationView(record)
			result.Configurations = append(result.Configurations, view)
			if err := requireCompleteWorkflowEvidence(view, allowIncomplete); err != nil {
				return result, err
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported workflow query %q", descriptor.Name)
	}
}

// workflowQueryScope resolves the single scope a read addresses. A caller may
// name the team, or the scope directly, but never both with different meanings.
func workflowQueryScope(params map[string]any, repository string) (string, error) {
	scope := strings.TrimSpace(stringParam(params, "scope"))
	team := strings.TrimSpace(stringParam(params, "team"))
	if scope != "" && team != "" {
		derived, err := protocol.WorkflowConfigurationScope(repository, team)
		if err != nil {
			return "", err
		}
		if derived != scope {
			return "", fmt.Errorf("scope and team select different workflow configurations")
		}
		return derived, nil
	}
	if scope != "" {
		anchor, _, err := protocol.WorkflowConfigurationAnchor(scope)
		if err != nil {
			return "", err
		}
		if anchor != repository {
			return "", fmt.Errorf("workflow scope is not anchored in repository %s", repository)
		}
		return scope, nil
	}
	return protocol.WorkflowConfigurationScope(repository, team)
}

func requireCompleteWorkflowEvidence(view WorkflowConfigurationView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("workflow configuration evidence is %s: %s", view.Completeness, view.Reason)
}
