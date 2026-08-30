package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// LinkedTaskMutationRequest binds the two exact task revisions participating in
// a supersede command. Both bases are checked under both task locks before any
// signed publication bundle is returned.
type LinkedTaskMutationRequest struct {
	CommandID              string
	Repository             string
	OldTaskID              string
	OldBaseEventID         string
	ReplacementTaskID      string
	ReplacementBaseEventID string
	Reason                 string
	At                     time.Time
	Policy                 PolicyReference
}

// LinkedTaskMutationResult orders child bundles by their durable execution
// dependency: replacement supersedes edge first, old-task close second.
type LinkedTaskMutationResult struct {
	BundleIDs []string
	Bundles   []*MutationBundle
}

// LinkedTaskMutationService is the durable preparation seam used by the RPC
// handler. Implementations must prepare every child or return no group.
type LinkedTaskMutationService interface {
	ExecuteLinkedTaskMutation(context.Context, LinkedTaskMutationRequest) (*LinkedTaskMutationResult, error)
}

func (h *Handler) ExecuteLinkedTaskMutation(ctx context.Context, request LinkedTaskMutationRequest) (*LinkedTaskMutationResult, error) {
	service, ok := h.Ledger.(LinkedTaskMutationService)
	if !ok {
		return nil, fmt.Errorf("handler ledger does not support linked task mutations")
	}
	return service.ExecuteLinkedTaskMutation(ctx, request)
}

func (l *RelayLedger) ExecuteLinkedTaskMutation(ctx context.Context, request LinkedTaskMutationRequest) (*LinkedTaskMutationResult, error) {
	oldID := strings.TrimPrefix(strings.TrimSpace(request.OldTaskID), "task:")
	replacementID := strings.TrimPrefix(strings.TrimSpace(request.ReplacementTaskID), "task:")
	if oldID == "" || replacementID == "" || oldID == replacementID {
		return nil, fmt.Errorf("supersede requires distinct old and replacement task IDs")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("supersede command ID is required")
	}
	if l.MaterializerState == nil || l.Signer == nil {
		return nil, fmt.Errorf("supersede requires materializer state and signer")
	}

	ids := []string{oldID, replacementID}
	sort.Strings(ids)
	locks := make([]interface {
		Lock()
		Unlock()
	}, 0, 2)
	for _, id := range ids {
		lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|task|" + id)
		lock.Lock()
		locks = append(locks, lock)
	}
	defer func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
	}()

	oldRecord, err := l.getTaskRecord(ctx, oldID)
	if err != nil {
		return nil, err
	}
	replacementRecord, err := l.getTaskRecord(ctx, replacementID)
	if err != nil {
		return nil, err
	}
	if oldRecord == nil || oldRecord.Issue == nil {
		return nil, fmt.Errorf("task %s not found", oldID)
	}
	if replacementRecord == nil || replacementRecord.Issue == nil {
		return nil, fmt.Errorf("task %s not found", replacementID)
	}
	if err := checkTaskBase(oldRecord, strings.TrimSpace(request.OldBaseEventID)); err != nil {
		return nil, err
	}
	if err := checkTaskBase(replacementRecord, strings.TrimSpace(request.ReplacementBaseEventID)); err != nil {
		return nil, err
	}

	repository := strings.TrimSpace(request.Repository)
	oldRepository := taskRepository(oldRecord.Issue)
	replacementRepository := taskRepository(replacementRecord.Issue)
	if repository == "" {
		repository = oldRepository
	}
	if repository == "" || oldRepository != repository || replacementRepository != repository {
		return nil, &ConflictError{Resource: "task", Reason: "cross_repository_supersede"}
	}
	if err := l.validateSupersedeState(ctx, repository, oldID, replacementID, true); err != nil {
		return nil, err
	}
	if err := l.validateSupersedeState(ctx, repository, replacementID, oldID, false); err != nil {
		return nil, err
	}

	policy := request.Policy
	if strings.TrimSpace(policy.Coordinate) == "" {
		policy = l.PolicyReferences[repository]
	}
	edgeID := supersedesEdgeID(replacementID, oldID)
	edge := protocol.DependencyEdge{ID: edgeID, Source: replacementID, Target: oldID, Type: "supersedes"}
	edgeDelta := dependency.EdgeDelta{Adds: []protocol.DependencyEdge{edge}}

	replacementBundle, err := l.prepareTaskMutationLocked(ctx, TaskMutationRequest{
		CommandID: request.CommandID, Repository: repository, TaskID: replacementID,
		At: request.At, Policy: policy, ExplicitDependencyDelta: &edgeDelta,
	}, func(current *TaskRecord) (TaskMutationResult, error) {
		if current == nil || current.Issue == nil {
			return TaskMutationResult{}, fmt.Errorf("task %s not found", replacementID)
		}
		if err := checkTaskBase(current, request.ReplacementBaseEventID); err != nil {
			return TaskMutationResult{}, err
		}
		return TaskMutationResult{Issue: cloneIssue(current.Issue)}, nil
	})
	if err != nil {
		return nil, err
	}

	oldBundle, err := l.prepareTaskMutationLocked(ctx, TaskMutationRequest{
		CommandID: request.CommandID, Repository: repository, TaskID: oldID, At: request.At, Policy: policy,
	}, func(current *TaskRecord) (TaskMutationResult, error) {
		if current == nil || current.Issue == nil {
			return TaskMutationResult{}, fmt.Errorf("task %s not found", oldID)
		}
		if err := checkTaskBase(current, request.OldBaseEventID); err != nil {
			return TaskMutationResult{}, err
		}
		issue := cloneIssue(current.Issue)
		issue.Status = beadspb.Status_STATUS_CLOSED
		return TaskMutationResult{Issue: issue, ProtocolDelta: &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{
			Action: materializer.LifecycleActionSupersede, Status: "superseded",
			StatusCategory: protocol.StatusCanceled, Reason: strings.TrimSpace(request.Reason), RelatedTaskID: replacementID,
		}}}, nil
	})
	if err != nil {
		return nil, err
	}

	replacementIssue := replacementBundle.ResultIssue
	if replacementIssue == nil {
		replacementIssue = replacementRecord.Issue
	}
	replacementResult := taskResult(replacementIssue, compatibilityEventID(replacementBundle))
	replacementResult["supersedes"] = oldID
	replacementResult["dependency_edge_id"] = edgeID
	replacementBundle.LegacyResult = mustResultJSON(replacementResult)
	oldIssue := oldBundle.ResultIssue
	if oldIssue == nil {
		oldIssue = oldRecord.Issue
	}
	oldResult := taskResult(oldIssue, compatibilityEventID(oldBundle))
	oldResult["superseded_by"] = replacementID
	oldResult["replacement_task_id"] = replacementID
	oldBundle.LegacyResult = mustResultJSON(oldResult)

	bundles := []*MutationBundle{replacementBundle, oldBundle}
	return &LinkedTaskMutationResult{
		BundleIDs: []string{replacementBundle.BundleID, oldBundle.BundleID},
		Bundles:   bundles,
	}, nil
}

func taskRepository(issue *beadspb.Issue) string {
	if issue == nil {
		return ""
	}
	if repository := strings.TrimSpace(issue.Repository); repository != "" {
		return repository
	}
	return strings.TrimSpace(issue.GetMetadata().GetCustom()["nip34.repo_addr"])
}

func (l *RelayLedger) validateSupersedeState(ctx context.Context, repository, taskID, relatedID string, old bool) error {
	stored, err := l.MaterializerState.Load(ctx, repository, taskID)
	if err != nil {
		if errors.Is(err, ErrMaterializerStateNotFound) {
			return nil
		}
		return err
	}
	fold, err := stored.Restore()
	if err != nil {
		return err
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return err
	}
	state := checkpoint.Task
	if state.DeletedAt != nil || state.Status == "purged" {
		return &ConflictError{Resource: "task", Reason: "deleted_or_purged", Status: state.Status}
	}
	if old && state.SupersededBy != "" && state.SupersededBy != relatedID {
		return &ConflictError{Resource: "task", Reason: "supersede_target_conflict", Status: state.SupersededBy}
	}
	if !old {
		edgeID := stableMutationID("dependency-edge", taskID, "supersedes", relatedID)
		for _, edge := range state.Dependencies {
			if edge.EdgeID == edgeID && (edge.Source != taskID || edge.Target != relatedID || edge.Type != "supersedes") {
				return &ConflictError{Resource: "dependency", Reason: "edge_id_conflict", EdgeID: edgeID}
			}
		}
	}
	return nil
}

func supersedesEdgeID(replacementTaskID, oldTaskID string) string {
	return stableMutationID("dependency-edge", strings.TrimPrefix(strings.TrimSpace(replacementTaskID), "task:"), "supersedes", strings.TrimPrefix(strings.TrimSpace(oldTaskID), "task:"))
}

func compatibilityEventID(bundle *MutationBundle) string {
	if bundle != nil && bundle.CompatibilityEvent != nil {
		return bundle.CompatibilityEvent.ID.Hex()
	}
	return ""
}

func mustResultJSON(result map[string]any) []byte {
	raw, _ := json.Marshal(result)
	return raw
}
