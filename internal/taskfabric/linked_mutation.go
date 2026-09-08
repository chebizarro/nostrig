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
	// ExpectedPrimaryFrontierDigest and ExpectedReplacementFrontierDigest are
	// the optional strict-V3 bases, one per linked task.
	//
	// The two base event IDs above are compatibility revisions, and a supersede
	// writes V3-only state on BOTH sides -- `superseded_by` on the primary, a
	// `supersedes` edge on the replacement -- so neither revision moves across
	// the half of the write that matters. Without these a supersede has the same
	// silent last-writer-wins exposure nostrig-gsg6 closed for task/update, on
	// two tasks at once.
	//
	// They are a PAIR, not two independent options. One digest cannot express
	// two frontiers, and one HALF of the pair is worse than neither: it reads as
	// coverage while leaving the other task exactly as exposed as before. Citing
	// one without the other is refused rather than half-honoured
	// (nostrig-jarc).
	ExpectedPrimaryFrontierDigest     string
	ExpectedReplacementFrontierDigest string
	Reason                            string
	At                                time.Time
	Policy                            PolicyReference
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
	// The strict-V3 bases are checked as a pair or not at all.
	//
	// A caller that cites one frontier and omits the other has protected one
	// task and left the other exactly as exposed as it was, while believing it
	// asked for compare-and-set on the link. That is strictly worse than citing
	// neither: citing neither is a visible absence of protection, citing one is
	// an invisible absence of half of it. Refusing here -- before any state is
	// read, any lock taken, or any bundle prepared -- makes the half-protected
	// supersede unrepresentable rather than merely discouraged (nostrig-jarc).
	primaryDigest := strings.TrimSpace(request.ExpectedPrimaryFrontierDigest)
	replacementDigest := strings.TrimSpace(request.ExpectedReplacementFrontierDigest)
	if (primaryDigest == "") != (replacementDigest == "") {
		cited, omitted := "expected_primary_frontier_digest", "expected_replacement_frontier_digest"
		if primaryDigest == "" {
			cited, omitted = omitted, cited
		}
		return nil, fmt.Errorf(
			"supersede links two tasks and its strict-V3 bases are a pair: %s was cited without %s, "+
				"which would protect one task and leave the other silently unprotected; "+
				"send both frontier digests or neither", cited, omitted)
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
	oldFrontier, err := l.validateSupersedeState(ctx, repository, oldID, replacementID, true)
	if err != nil {
		return nil, err
	}
	replacementFrontier, err := l.validateSupersedeState(ctx, repository, replacementID, oldID, false)
	if err != nil {
		return nil, err
	}
	// Both strict-V3 bases are checked HERE: under both task locks, against
	// both current frontiers, before either bundle is prepared and therefore
	// before anything is signed. A refusal publishes nothing.
	//
	// Checking both up front rather than letting each bundle check its own is
	// what makes the protection symmetric. The replacement bundle is prepared
	// first, so a per-bundle-only check would notice a moved replacement
	// frontier before a moved primary one, and a caller whose primary had moved
	// could be refused by dependency validation on the replacement instead --
	// a refusal about the wrong task. The order below is fixed and documented
	// instead: primary first, then replacement, so a supersede racing a write
	// to both sides always refuses on the primary.
	//
	// A task with no checkpoint has no frontier to cite; a caller that cites
	// one anyway is refused rather than admitted, exactly as the single-task
	// check in prepareTaskMutationLocked does, because the alternative is to
	// silently drop the only protection it asked for.
	if primaryDigest != "" && primaryDigest != oldFrontier {
		return nil, &ConflictError{
			Resource: "task:" + oldID, Reason: "stale_frontier",
			ExpectedEventID: primaryDigest, ActualEventID: oldFrontier,
		}
	}
	if replacementDigest != "" && replacementDigest != replacementFrontier {
		return nil, &ConflictError{
			Resource: "task:" + replacementID, Reason: "stale_frontier",
			ExpectedEventID: replacementDigest, ActualEventID: replacementFrontier,
		}
	}

	policy := request.Policy
	if strings.TrimSpace(policy.Coordinate) == "" {
		policy = l.PolicyReferences[repository]
	}
	edgeID := supersedesEdgeID(replacementID, oldID)
	edge := protocol.DependencyEdge{ID: edgeID, Source: replacementID, Target: oldID, Type: "supersedes"}
	edgeDelta := dependency.EdgeDelta{Adds: []protocol.DependencyEdge{edge}}

	// Each bundle also carries its own side's token into the shared task-mutation
	// path, so the exact check nostrig-gsg6 built runs on each linked task under
	// the same lock as every other task write. Held under the same two locks as
	// the pre-flight above, it cannot disagree with it; it is here so the token
	// travels WITH the request it constrains rather than being enforced only by
	// a caller that remembered to look first.
	replacementBundle, err := l.prepareTaskMutationLocked(ctx, TaskMutationRequest{
		CommandID: request.CommandID, Repository: repository, TaskID: replacementID,
		At: request.At, Policy: policy, ExplicitDependencyDelta: &edgeDelta,
		ExpectedFrontierDigest: replacementDigest,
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
		ExpectedFrontierDigest: primaryDigest,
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

// validateSupersedeState checks one side of the link and returns that task's
// current causal frontier digest, which is the value the caller's strict-V3
// base for that side is compared against.
//
// It returns the digest because this is the one place, under the task locks,
// where the checkpoint for each linked task is already restored: computing it
// again separately would be a second read that could be made to disagree with
// this one.
//
// A task with no materializer state has no frontier, and the empty digest it
// returns is not a wildcard -- an empty actual never equals a non-empty
// expected, so a caller citing a frontier for a task that has none is refused.
func (l *RelayLedger) validateSupersedeState(ctx context.Context, repository, taskID, relatedID string, old bool) (string, error) {
	stored, err := l.MaterializerState.Load(ctx, repository, taskID)
	if err != nil {
		if errors.Is(err, ErrMaterializerStateNotFound) {
			return "", nil
		}
		return "", err
	}
	fold, err := stored.Restore()
	if err != nil {
		return "", err
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return "", err
	}
	state := checkpoint.Task
	if state.DeletedAt != nil || state.Status == "purged" {
		return "", &ConflictError{Resource: "task", Reason: "deleted_or_purged", Status: state.Status}
	}
	if old && state.SupersededBy != "" && state.SupersededBy != relatedID {
		return "", &ConflictError{Resource: "task", Reason: "supersede_target_conflict", Status: state.SupersededBy}
	}
	if !old {
		edgeID := stableMutationID("dependency-edge", taskID, "supersedes", relatedID)
		for _, edge := range state.Dependencies {
			if edge.EdgeID == edgeID && (edge.Source != taskID || edge.Target != relatedID || edge.Type != "supersedes") {
				return "", &ConflictError{Resource: "dependency", Reason: "edge_id_conflict", EdgeID: edgeID}
			}
		}
	}
	return checkpoint.FrontierDigest, nil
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
