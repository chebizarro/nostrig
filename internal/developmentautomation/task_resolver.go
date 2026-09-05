package developmentautomation

import (
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskPlanningRecord is one task read from the same complete local generation
// as every other planning fact.
type TaskPlanningRecord struct {
	Reference        TaskReference                 `json:"reference"`
	State            protocol.TaskStateV3          `json:"state"`
	Checkpoint       string                        `json:"checkpoint"`
	Complete         bool                          `json:"complete"`
	Evidence         RepositoryEvidence            `json:"evidence"`
	EvidenceByMethod map[string]RepositoryEvidence `json:"evidence_by_method,omitempty"`
}

func resolvePlanningTask(snapshot MagicWordSnapshot, canonicalID string) (TaskPlanningRecord, bool) {
	canonicalID = strings.TrimSpace(canonicalID)
	var match TaskPlanningRecord
	found := false
	for _, task := range snapshot.Tasks {
		if task.State.ID != canonicalID && task.Reference.CanonicalTaskID != canonicalID {
			continue
		}
		if found {
			return TaskPlanningRecord{}, false
		}
		match, found = task, true
	}
	if !found || !match.Complete || strings.TrimSpace(match.Checkpoint) == "" || match.State.ID != canonicalID {
		return TaskPlanningRecord{}, false
	}
	return match, true
}

func taskTerminal(state protocol.TaskStateV3) bool {
	return state.DeletedAt != nil || state.StatusCategory == protocol.StatusCompleted || state.StatusCategory == protocol.StatusCanceled
}
