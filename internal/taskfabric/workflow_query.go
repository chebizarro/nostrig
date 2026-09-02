package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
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
func (h *Handler) dispatchWorkflowQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, caller string, ev *gonostr.Event, now time.Time) (any, error) {
	if h == nil {
		return nil, fmt.Errorf("workflow configuration index is unavailable")
	}
	// A transition check reads through the resolver; the projection reads go
	// through the state repository. Each branch requires only what it uses.
	if descriptor.Name == "workflow/check-transition" {
		return h.checkWorkflowTransition(ctx, params, caller, ev, now)
	}
	if h.WorkflowConfigurations == nil {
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

// WorkflowTransitionCheckSchema is the stable result schema of a read-only
// transition explanation.
const WorkflowTransitionCheckSchema = "manifest.workflow-check-transition.v1"

// WorkflowTransitionCheckResult explains one proposed transition. It answers
// the operator question directly -- may this caller move this task to this
// state, and if not, why -- and it names the exact evidence the answer rests
// on, so a later refusal by the coordinator is the same answer, not a surprise.
//
// It deliberately carries no grant payload, no overlay contents, and no signer
// material: an explanation is about the transition, not about the authority
// system's internals.
type WorkflowTransitionCheckResult struct {
	Schema              string                            `json:"schema"`
	Repository          string                            `json:"repository"`
	Scope               string                            `json:"scope"`
	Team                string                            `json:"team,omitempty"`
	TaskID              string                            `json:"task_id"`
	Allowed             bool                              `json:"allowed"`
	Outcome             string                            `json:"outcome"`
	Reason              string                            `json:"reason,omitempty"`
	Detail              string                            `json:"detail,omitempty"`
	Enforced            bool                              `json:"enforced"`
	WorkflowMode        string                            `json:"workflow_mode"`
	WorkflowCoordinate  string                            `json:"workflow_coordinate,omitempty"`
	WorkflowEventID     string                            `json:"workflow_event_id,omitempty"`
	Generation          string                            `json:"generation,omitempty"`
	Completeness        string                            `json:"completeness,omitempty"`
	SourceStateID       string                            `json:"source_state_id,omitempty"`
	DestinationStateID  string                            `json:"destination_state_id,omitempty"`
	DestinationStatus   string                            `json:"destination_status,omitempty"`
	DestinationCategory protocol.StatusCategory           `json:"destination_category,omitempty"`
	MatchedActor        protocol.WorkflowActorRequirement `json:"matched_actor,omitempty"`
	RequiredActors      []string                          `json:"required_actors,omitempty"`
	LegalDestinations   []string                          `json:"legal_destinations,omitempty"`
	BaseEventID         string                            `json:"base_event_id,omitempty"`
}

// checkWorkflowTransition answers whether one caller may move one task to one
// state, without publishing anything.
func (h *Handler) checkWorkflowTransition(ctx context.Context, params map[string]any, caller string, ev *gonostr.Event, now time.Time) (any, error) {
	if h.WorkflowResolver == nil {
		return nil, fmt.Errorf("workflow configuration index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	taskID := strings.TrimPrefix(strings.TrimSpace(stringParam(params, "task_id")), "task:")
	destination := strings.TrimSpace(stringParam(params, "to_state_id"))
	if repository == "" || taskID == "" || destination == "" {
		return nil, fmt.Errorf("repo_addr, task_id, and to_state_id are required")
	}
	if h.Ledger == nil {
		return nil, fmt.Errorf("task ledger is unavailable")
	}
	record, err := h.Ledger.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, fmt.Errorf("task %s not found", taskID)
	}
	status, category, err := v3Lifecycle(record.Status)
	if err != nil {
		return nil, err
	}
	result := WorkflowTransitionCheckResult{
		Schema: WorkflowTransitionCheckSchema, Repository: repository, TaskID: taskID,
		Outcome: string(workflow.OutcomeUnresolved), WorkflowMode: string(protocol.WorkflowModeUnset),
		BaseEventID: strings.TrimSpace(stringParam(params, "base_event_id")),
	}
	if h.WorkflowPolicies != nil {
		policy := PolicyReference{}
		if h.DualWrite != nil {
			policy = h.DualWrite.PolicyReferences[repository]
		}
		resolved, policyErr := h.WorkflowPolicies.ResolveRevision(ctx, repository, policy.EventID)
		if policyErr != nil {
			result.Reason = string(workflow.ReasonConfigUnavailable)
			result.Detail = fmt.Sprintf("pinned repository policy revision is unresolved: %v", policyErr)
			return result, nil
		}
		result.WorkflowMode = string(resolved.Policy.ResolvedWorkflowMode())
	}

	team := strings.TrimSpace(stringParam(params, "team"))
	decision, err := h.WorkflowResolver.ResolveCurrent(ctx, workflow.ResolutionRequest{
		Repository: repository, Team: team, RequireComplete: true,
	})
	if err != nil {
		return nil, err
	}
	result.Scope, result.Team, result.Generation = decision.Scope, team, decision.Generation
	result.Completeness = string(decision.Completeness)
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		result.Outcome = string(workflow.OutcomeDeny)
		result.Reason, result.Detail = string(workflow.ReasonConfigRequired), decision.Detail
		if result.WorkflowMode != string(protocol.WorkflowModeRequired) {
			// Without activation there is nothing to enforce, so an absent
			// configuration is not a refusal of anything.
			result.Allowed, result.Outcome, result.Reason = true, string(workflow.OutcomeAllow), ""
		}
		return result, nil
	default:
		result.Reason, result.Detail = string(workflow.ReasonConfigIncomplete), decision.Detail
		return result, nil
	}
	result.Enforced = result.WorkflowMode == string(protocol.WorkflowModeRequired)
	result.WorkflowCoordinate, result.WorkflowEventID = decision.Record.Coordinate, decision.Record.EventID

	configuration := decision.Configuration()
	current := protocol.TaskStateV3{
		ID: taskID, Status: status, StatusCategory: category, Assignee: record.Assignee,
		Labels:          append([]string(nil), record.Labels...),
		WorkflowStateID: strings.TrimSpace(stringParam(params, "from_state_id")),
	}
	// The task's existing labels are stated in their compatibility spelling, so
	// the check sees the group membership the task actually has rather than
	// reporting a group violation the caller never asked for.
	existing := append([]string(nil), current.Labels...)
	request := workflow.MutationRequest{
		Task: current, DestinationStateID: destination,
		Labels: workflow.LabelDelta{CompatibilityLabels: &existing},
	}
	engineDecision := workflow.ValidateMutation(configuration, request, h.requestWorkflowActor(ctx, ev, "workflow/check-transition", params, caller, now).context())
	result.Allowed = engineDecision.Allowed()
	result.Outcome = string(engineDecision.Outcome)
	result.Reason, result.Detail = string(engineDecision.Reason), engineDecision.Detail
	result.SourceStateID, result.DestinationStateID = engineDecision.SourceStateID, engineDecision.DestinationStateID
	result.DestinationStatus, result.DestinationCategory = engineDecision.DestinationStatus, engineDecision.DestinationCategory
	result.MatchedActor, result.LegalDestinations = engineDecision.MatchedActor, engineDecision.LegalDestinations
	if transition, found := configuration.WorkflowTransition(engineDecision.SourceStateID, destination); found {
		required := make([]string, 0, len(transition.Actors))
		for _, actor := range transition.Actors {
			required = append(required, string(actor))
		}
		result.RequiredActors = required
	}
	return result, nil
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
