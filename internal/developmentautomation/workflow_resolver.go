package developmentautomation

import (
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// WorkflowPlanningRecord is the active signed workflow projection governing one
// repository or team scope in the planner's single generation.
type WorkflowPlanningRecord struct {
	Scope         string                           `json:"scope"`
	Coordinate    string                           `json:"coordinate"`
	EventID       string                           `json:"event_id"`
	Configuration protocol.WorkflowConfigurationV1 `json:"configuration"`
	Completeness  indexstore.Completeness          `json:"completeness"`
}

func resolvePlanningWorkflowRecord(snapshot MagicWordSnapshot, task TaskPlanningRecord) (WorkflowPlanningRecord, SuppressionCode) {
	scope, err := protocol.WorkflowConfigurationScope(snapshot.Repository, task.State.TeamID)
	if err != nil {
		return WorkflowPlanningRecord{}, SuppressionWorkflowIncomplete
	}
	var record WorkflowPlanningRecord
	found := false
	for _, candidate := range snapshot.Workflows {
		if candidate.Scope != scope {
			continue
		}
		if found {
			return WorkflowPlanningRecord{}, SuppressionWorkflowIncomplete
		}
		record, found = candidate, true
	}
	if !found || record.Completeness != indexstore.CompletenessComplete || strings.TrimSpace(record.Coordinate) == "" || !lowerHex(record.EventID, 64) {
		return WorkflowPlanningRecord{}, SuppressionWorkflowIncomplete
	}
	return record, ""
}

func resolvePlanningWorkflow(snapshot MagicWordSnapshot, task TaskPlanningRecord, config MagicWordsConfig) (WorkflowPlanningRecord, protocol.WorkflowStateDefinition, SuppressionCode) {
	record, code := resolvePlanningWorkflowRecord(snapshot, task)
	if code != "" {
		return WorkflowPlanningRecord{}, protocol.WorkflowStateDefinition{}, code
	}
	completed := make([]protocol.WorkflowStateDefinition, 0)
	for _, state := range record.Configuration.States {
		if state.Category == protocol.StatusCompleted && !state.Disabled {
			completed = append(completed, state)
		}
	}
	if len(completed) == 0 {
		return record, protocol.WorkflowStateDefinition{}, SuppressionTransitionForbidden
	}
	target := completed[0]
	if len(completed) > 1 {
		wanted := strings.TrimSpace(config.TargetStateByWorkflow[record.Coordinate])
		if wanted == "" {
			return record, protocol.WorkflowStateDefinition{}, SuppressionTransitionForbidden
		}
		found := false
		for _, state := range completed {
			if state.ID == wanted {
				target, found = state, true
				break
			}
		}
		if !found {
			return record, protocol.WorkflowStateDefinition{}, SuppressionTransitionForbidden
		}
	} else if wanted, configured := config.TargetStateByWorkflow[record.Coordinate]; configured && strings.TrimSpace(wanted) != target.ID {
		return record, protocol.WorkflowStateDefinition{}, SuppressionTransitionForbidden
	}
	evidence := taskEvidence(snapshot, task)
	decision := workflow.ValidateMutation(record.Configuration, workflow.MutationRequest{Task: task.State, DestinationStateID: target.ID}, workflow.ActorContext{
		Caller: evidence.GrantPrincipal, RootPrincipal: evidence.GrantPrincipal,
		Roles: append([]string(nil), evidence.GrantRoles...), WorkerIdentity: evidence.WorkerIdentity,
		ReviewerIdentity: evidence.ReviewerIdentity,
	})
	if !decision.Allowed() {
		return record, protocol.WorkflowStateDefinition{}, SuppressionTransitionForbidden
	}
	return record, target, ""
}

func lowerHex(value string, size int) bool {
	if len(value) != size || strings.ToLower(value) != value {
		return false
	}
	for i := range value {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}
