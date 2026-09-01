package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type MoleculeLifecycleRequest struct {
	CommandID           string
	Repository          string
	RunID               string
	ExpectedRunEventID  string
	ExpectedRunRevision uint64
	ExpectedGeneration  string
	PlanDigest          string
	TaskBaseRevisions   map[string]string
	At                  time.Time
	Policy              PolicyReference
}

func decodeMoleculeLifecycleRequest(params map[string]any, commandID string) (MoleculeLifecycleRequest, error) {
	revision, err := moleculeInt64Param(params, "expected_run_revision", true)
	if err != nil || revision <= 0 {
		if err == nil {
			err = fmt.Errorf("expected_run_revision must be positive")
		}
		return MoleculeLifecycleRequest{}, err
	}
	evaluation, err := moleculeInt64Param(params, "evaluation_time", true)
	if err != nil || evaluation <= 0 {
		if err == nil {
			err = fmt.Errorf("evaluation_time must be positive")
		}
		return MoleculeLifecycleRequest{}, err
	}
	raw, ok := params["task_base_revisions"].(map[string]any)
	if !ok {
		return MoleculeLifecycleRequest{}, fmt.Errorf("task_base_revisions must be an object")
	}
	bases := make(map[string]string, len(raw))
	for id, value := range raw {
		base, ok := value.(string)
		if !ok || strings.TrimSpace(id) == "" || strings.TrimSpace(base) == "" {
			return MoleculeLifecycleRequest{}, fmt.Errorf("task_base_revisions must contain non-empty string values")
		}
		bases[strings.TrimSpace(id)] = strings.TrimSpace(base)
	}
	return MoleculeLifecycleRequest{CommandID: commandID, Repository: stringParam(params, "repo_addr"), RunID: stringParam(params, "run_id"),
		ExpectedRunEventID: stringParam(params, "expected_run_event_id"), ExpectedRunRevision: uint64(revision),
		ExpectedGeneration: stringParam(params, "expected_generation"), PlanDigest: stringParam(params, "plan_digest"), TaskBaseRevisions: bases,
		At: time.Unix(evaluation, 0).UTC(), Policy: PolicyReference{Coordinate: stringParam(params, "policy"), EventID: stringParam(params, "policy_event_id")}}, nil
}

type MoleculeLifecycleState struct {
	Generation string
	Run        indexstore.MoleculeRunRecord
	Tasks      map[string]protocol.TaskCheckpointV3
}

type MoleculeLifecycleStateRepository interface {
	LoadMoleculeLifecycleState(context.Context, string, string) (MoleculeLifecycleState, error)
}

type IndexstoreMoleculeLifecycleStateRepository struct{ Store indexstore.Store }

func (r IndexstoreMoleculeLifecycleStateRepository) LoadMoleculeLifecycleState(ctx context.Context, repository, runID string) (MoleculeLifecycleState, error) {
	if r.Store == nil {
		return MoleculeLifecycleState{}, fmt.Errorf("molecule lifecycle indexstore is unavailable")
	}
	result := MoleculeLifecycleState{Tasks: map[string]protocol.TaskCheckpointV3{}}
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("active molecule generation is unavailable")
		}
		run, found, err := tx.MoleculeRun(ctx, indexstore.MoleculeRunKey{Repository: repository, RunID: runID}, generation)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: molecule run %s", indexstore.ErrRevisionNotFound, runID)
		}
		result.Generation, result.Run = generation, run
		ids := []string{run.Run.RootTaskID}
		for _, step := range run.Run.Steps {
			ids = append(ids, step.TaskID)
		}
		for _, id := range ids {
			record, present, err := tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: id}, generation)
			if err != nil {
				return err
			}
			if !present {
				return fmt.Errorf("%w: molecule task %s", indexstore.ErrRevisionNotFound, id)
			}
			var checkpoint protocol.TaskCheckpointV3
			if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
				return fmt.Errorf("decode molecule task %s: %w", id, err)
			}
			if checkpoint.Task.ID != id || checkpoint.Repository != repository || checkpoint.CompatibilityRevision == "" {
				return fmt.Errorf("%w: molecule task %s proof mismatch", indexstore.ErrIntegrityViolation, id)
			}
			result.Tasks[id] = checkpoint
		}
		return nil
	})
	return result, err
}

type MoleculeLifecyclePreparingLedger interface {
	PrepareMoleculePromote(context.Context, MoleculeLifecycleRequest) (*MutationGroup, error)
	PrepareMoleculeBurn(context.Context, MoleculeLifecycleRequest) (*MutationGroup, error)
}

func (p *MoleculeMutationPreparer) PrepareMoleculePromote(ctx context.Context, request MoleculeLifecycleRequest) (*MutationGroup, error) {
	return p.prepareMoleculeLifecycle(ctx, request, true)
}

func (p *MoleculeMutationPreparer) PrepareMoleculeBurn(ctx context.Context, request MoleculeLifecycleRequest) (*MutationGroup, error) {
	return p.prepareMoleculeLifecycle(ctx, request, false)
}

func (p *MoleculeMutationPreparer) prepareMoleculeLifecycle(ctx context.Context, request MoleculeLifecycleRequest, promote bool) (*MutationGroup, error) {
	if p == nil || p.LifecycleState == nil || p.Tasks == nil || p.Signer == nil {
		return nil, fmt.Errorf("molecule lifecycle services are incomplete")
	}
	if request.CommandID == "" || request.Repository == "" || request.RunID == "" || request.At.IsZero() || request.Policy.Coordinate == "" || request.Policy.EventID == "" {
		return nil, fmt.Errorf("molecule lifecycle command identity and policy are required")
	}
	lock := relayMutationLock("molecule|" + strings.ToLower(request.Repository) + "|" + request.RunID)
	lock.Lock()
	defer lock.Unlock()
	state, err := p.LifecycleState.LoadMoleculeLifecycleState(ctx, request.Repository, request.RunID)
	if err != nil {
		return nil, err
	}
	run := state.Run.Run
	if promote && run.Lifecycle == protocol.MoleculeLifecyclePromoted {
		return lifecycleReceiptGroup(state.Run, MutationGroupMoleculePromote, "nostrig.molecule-promote.v1")
	}
	if !promote && run.Lifecycle == protocol.MoleculeLifecycleBurned {
		return lifecycleReceiptGroup(state.Run, MutationGroupMoleculeBurn, "nostrig.molecule-burn.v1")
	}
	if request.ExpectedGeneration != state.Generation || request.ExpectedRunEventID != state.Run.EventID || request.ExpectedRunRevision != state.Run.RowRevision || request.PlanDigest != run.PlanDigest {
		return nil, &ConflictError{Resource: "molecule:" + run.RunID, Reason: "molecule_proof_conflict", ExpectedEventID: request.ExpectedRunEventID, ActualEventID: state.Run.EventID}
	}
	if len(request.TaskBaseRevisions) != len(state.Tasks) {
		return nil, &ConflictError{Resource: "molecule:" + run.RunID, Reason: "molecule_task_proof_conflict"}
	}
	for id, checkpoint := range state.Tasks {
		if request.TaskBaseRevisions[id] != checkpoint.CompatibilityRevision {
			return nil, &ConflictError{Resource: "task:" + id, Reason: "stale_base_event", ExpectedEventID: request.TaskBaseRevisions[id], ActualEventID: checkpoint.CompatibilityRevision}
		}
	}
	if promote {
		if run.Mode != protocol.MoleculeModeWisp || run.Lifecycle == protocol.MoleculeLifecycleBurning || run.Lifecycle == protocol.MoleculeLifecycleBurned {
			return nil, &ConflictError{Resource: "molecule:" + run.RunID, Reason: "molecule_lifecycle_conflict", ActualEventID: state.Run.EventID}
		}
		return p.planPromotion(ctx, request, state)
	}
	if run.Lifecycle == protocol.MoleculeLifecycleBurning {
		return nil, &ConflictError{Resource: "molecule:" + run.RunID, Reason: "molecule_in_progress", ActualEventID: state.Run.EventID}
	}
	return p.planBurn(ctx, request, state)
}

func (p *MoleculeMutationPreparer) planPromotion(ctx context.Context, request MoleculeLifecycleRequest, state MoleculeLifecycleState) (*MutationGroup, error) {
	run := state.Run.Run
	groupID := stableMutationID("molecule-promote-group", run.RunID, request.CommandID, state.Run.EventID)
	ids := sortedMoleculeTaskIDs(run)
	bundles := make([]*MutationBundle, 0, len(ids)+1)
	for _, id := range ids {
		checkpoint := state.Tasks[id]
		if checkpoint.Task.DeletedAt != nil {
			continue
		}
		bundle, err := p.Tasks.PrepareTaskMutation(ctx, TaskMutationRequest{CommandID: groupID, Repository: request.Repository, TaskID: id,
			ExpectedBaseEventID: checkpoint.CompatibilityRevision, At: request.At.UTC(), Policy: request.Policy}, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s is unavailable", id)
			}
			return TaskMutationResult{Issue: cloneIssue(current.Issue), ProtocolDelta: &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{Field: protocol.TaskFieldExpiresAt, Action: protocol.TaskScalarClear}}}}, nil
		})
		if err != nil {
			return nil, err
		}
		bundle.BundleID = stableMutationID("molecule-promote-task", groupID, id)
		bundles = append(bundles, bundle)
	}
	promoted := run
	promoted.Mode, promoted.ExpiresAt, promoted.Lifecycle = protocol.MoleculeModePersistent, nil, protocol.MoleculeLifecyclePromoted
	promoted.LifecycleRevision, promoted.CommandID, promoted.GroupID = run.LifecycleRevision+1, request.CommandID, groupID
	at := request.At.UTC().Unix()
	promoted.PromotedAt = &at
	runBundle, err := p.planRunEntity(ctx, promoted, request.At.UTC(), groupID, "promoted", "nostrig.molecule-promote.v1")
	if err != nil {
		return nil, err
	}
	bundles = append(bundles, runBundle)
	return moleculeLifecycleGroup(groupID, MutationGroupMoleculePromote, run, state, bundles)
}

func (p *MoleculeMutationPreparer) planBurn(ctx context.Context, request MoleculeLifecycleRequest, state MoleculeLifecycleState) (*MutationGroup, error) {
	run := state.Run.Run
	groupID := stableMutationID("molecule-burn-group", run.RunID, request.CommandID, state.Run.EventID)
	burning := run
	burning.Lifecycle, burning.LifecycleRevision, burning.CommandID, burning.GroupID = protocol.MoleculeLifecycleBurning, run.LifecycleRevision+1, request.CommandID, groupID
	burningBundle, err := p.planRunEntity(ctx, burning, request.At.UTC(), groupID, "burning", "")
	if err != nil {
		return nil, err
	}
	bundles := []*MutationBundle{burningBundle}
	for _, id := range sortedMoleculeTaskIDs(run) {
		checkpoint := state.Tasks[id]
		if checkpoint.Task.DeletedAt != nil || checkpoint.Task.StatusCategory == protocol.StatusCompleted || checkpoint.Task.StatusCategory == protocol.StatusCanceled {
			continue
		}
		bundle, err := p.Tasks.PrepareTaskMutation(ctx, TaskMutationRequest{CommandID: groupID, Repository: request.Repository, TaskID: id,
			ExpectedBaseEventID: checkpoint.CompatibilityRevision, At: request.At.UTC(), Policy: request.Policy}, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s is unavailable", id)
			}
			issue := cloneIssue(current.Issue)
			issue.Status = beadspb.Status_STATUS_CLOSED
			return TaskMutationResult{Issue: issue, ProtocolDelta: &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{Action: materializer.LifecycleActionTransition,
				Status: "canceled", StatusCategory: protocol.StatusCanceled, Reason: "molecule burn"}}}, nil
		})
		if err != nil {
			return nil, err
		}
		bundle.BundleID = stableMutationID("molecule-burn-task", groupID, id)
		bundles = append(bundles, bundle)
	}
	burned := burning
	burned.Lifecycle, burned.LifecycleRevision = protocol.MoleculeLifecycleBurned, burning.LifecycleRevision+1
	at := request.At.UTC().Unix()
	burned.BurnedAt = &at
	burnedBundle, err := p.planRunEntity(ctx, burned, request.At.UTC().Add(time.Second), groupID, "burned", "nostrig.molecule-burn.v1")
	if err != nil {
		return nil, err
	}
	bundles = append(bundles, burnedBundle)
	return moleculeLifecycleGroup(groupID, MutationGroupMoleculeBurn, run, state, bundles)
}

func (p *MoleculeMutationPreparer) planRunEntity(ctx context.Context, run protocol.MoleculeRunV1, at time.Time, groupID, stage, schema string) (*MutationBundle, error) {
	event, err := nip34.BuildMoleculeRunEntityEvent(run, at)
	if err != nil {
		return nil, err
	}
	if err := p.Signer.SignEvent(ctx, event); err != nil {
		return nil, err
	}
	bundle := &MutationBundle{BundleID: stableMutationID("molecule-lifecycle-run", groupID, stage), Repository: run.Repository,
		ResourceKind: ResourceKindMoleculeRun, ResourceID: run.RunID, EntityEvent: cloneBundleEventPointer(event), ResultMolecule: cloneMoleculeRun(&run),
		ExpectedSnapshotDigest: indexstore.DigestBytes([]byte(event.Content))}
	if schema != "" {
		bundle.LegacyResult = mustResultJSON(map[string]any{"schema": schema, "run_id": run.RunID, "group_id": groupID, "lifecycle": run.Lifecycle, "run_event_id": event.ID.Hex()})
	}
	return bundle, nil
}

func sortedMoleculeTaskIDs(run protocol.MoleculeRunV1) []string {
	ids := []string{run.RootTaskID}
	for _, step := range run.Steps {
		ids = append(ids, step.TaskID)
	}
	sort.Strings(ids)
	return ids
}

func moleculeLifecycleGroup(groupID string, kind MutationGroupKind, run protocol.MoleculeRunV1, state MoleculeLifecycleState, bundles []*MutationBundle) (*MutationGroup, error) {
	ids := make([]string, len(bundles))
	for i, bundle := range bundles {
		ids[i] = bundle.BundleID
	}
	return canonicalMutationGroup(&MutationGroup{GroupID: groupID, Kind: kind, Repository: run.Repository, ResourceID: run.RunID,
		PlanDigest: run.PlanDigest, SnapshotToken: state.Generation, BundleIDs: ids, Bundles: bundles})
}

func lifecycleReceiptGroup(record indexstore.MoleculeRunRecord, kind MutationGroupKind, schema string) (*MutationGroup, error) {
	bundle := &MutationBundle{BundleID: stableMutationID("molecule-lifecycle-replay", record.Run.GroupID, record.EventID), Repository: record.Key.Repository,
		ResourceKind: ResourceKindMoleculeRun, ResourceID: record.Key.RunID, Unchanged: true, ResultMolecule: cloneMoleculeRun(&record.Run),
		LegacyResult: mustResultJSON(map[string]any{"schema": schema, "run_id": record.Key.RunID, "group_id": record.Run.GroupID, "lifecycle": record.Run.Lifecycle, "run_event_id": record.EventID})}
	return canonicalMutationGroup(&MutationGroup{GroupID: record.Run.GroupID, Kind: kind, Repository: record.Key.Repository, ResourceID: record.Key.RunID,
		PlanDigest: record.Run.PlanDigest, BundleIDs: []string{bundle.BundleID}, Bundles: []*MutationBundle{bundle}})
}
