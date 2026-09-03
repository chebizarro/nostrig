package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// MutationGroupCycleRollover is the durable group one rollover journals before
// any child reaches a relay.
const MutationGroupCycleRollover MutationGroupKind = "cycle-rollover"

// Stable rollover conflict reasons.
const (
	// CycleConflictRolloverPlanMismatch means the caller signed a transition
	// this workspace does not derive from the same evidence.
	CycleConflictRolloverPlanMismatch = "rollover_plan_mismatch"
	// CycleConflictRolloverStaleTask means a task moved or changed between the
	// caller's preflight and this preparation, so the manifest no longer
	// describes the work it names.
	CycleConflictRolloverStaleTask = "rollover_stale_task"
)

// CycleClosePublishRequest carries one caller-signed terminal cycle revision.
type CycleClosePublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
	At              time.Time
}

// CycleRolloverRequest carries the two caller-signed entities one rollover
// publishes, plus the task moves between them.
//
// Both entities are signed before submission because both are statements about
// what an identified author decided; the task moves are ordinary coordinator-
// signed operations, exactly as any other task write is.
type CycleRolloverRequest struct {
	Repository      string
	ExpectedEventID string
	SuccessorEntity gonostr.Event
	ClosingEntity   gonostr.Event
	CommandID       string
	CommandSigner   string
	Policy          PolicyReference
	At              time.Time
}

// CycleClosePreparer verifies a caller-signed close against this workspace's own
// evidence before it can be published.
//
// Re-deriving rather than trusting is the whole point of a signed velocity
// record: the number a cycle publishes is one both the author and the service
// computed from the same events, so a caller cannot sign a flattering figure and
// have it accepted as history.
type CycleClosePreparer struct {
	State     CycleStateRepository
	Snapshots cycle.TaskSnapshotSource
}

// PrepareClose validates one signed terminal revision.
func (p *CycleClosePreparer) PrepareClose(ctx context.Context, request CycleClosePublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil || p.Snapshots == nil {
		return nil, fmt.Errorf("cycle close evidence is unavailable")
	}
	entity, payload, err := validateCycleEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if payload.Action != protocol.CycleActionClose {
		return nil, fmt.Errorf("cycle close requires a %q revision, got %q", protocol.CycleActionClose, payload.Action)
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("cycle repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal cycle signer")
	}
	current, err := currentCycleForClose(ctx, p.State, repository, payload.CycleCoordinate, request.ExpectedEventID, payload.PreviousEventID, request.SignedEntity)
	if err != nil {
		return nil, err
	}

	derived, err := cycle.PlanClose(ctx, p.Snapshots, current.Cycle, current.EventID,
		time.Unix(payload.CloseSnapshot.ClosedAt, 0).UTC(), request.At.UTC())
	if err != nil {
		return nil, err
	}
	if err := cycle.VerifyCloseFacts(*derived.Revision.CloseSnapshot, *payload.CloseSnapshot); err != nil {
		return nil, &ConflictError{
			Resource: cycleConflictResource(payload.CycleCoordinate),
			Reason:   CycleConflictRolloverPlanMismatch, ActualEventID: err.Error(),
		}
	}
	return cycleEntityBundle(request.CommandID, "close", repository, payload, entity, &request.SignedEntity), nil
}

// currentCycle reads the revision a terminal or rollover close replaces and
// applies the same compare-and-swap rules an ordinary update obeys.
func currentCycleForClose(ctx context.Context, state CycleStateRepository, repository, coordinate, expected, previous string, submitted gonostr.Event) (cycle.Revision, error) {
	current, found, err := state.LoadCycle(ctx, repository, coordinate)
	if err != nil {
		return cycle.Revision{}, err
	}
	if !found {
		return cycle.Revision{}, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictAbsent}
	}
	if current.Key.Coordinate != coordinate {
		return cycle.Revision{}, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictIdentityConflict,
			ActualEventID: current.EventID,
		}
	}
	if current.Cycle.Closed() {
		return cycle.Revision{}, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictClosed, ActualEventID: current.EventID,
		}
	}
	if current.Completeness != indexstore.CompletenessComplete {
		return cycle.Revision{}, fmt.Errorf("cycle %s evidence is %s: %s", coordinate, current.Completeness, current.Reason)
	}
	if trimmed := strings.TrimSpace(expected); trimmed == "" || trimmed != current.EventID {
		return cycle.Revision{}, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleProjection,
			ExpectedEventID: trimmed, ActualEventID: current.EventID,
		}
	}
	if previous != current.EventID {
		return cycle.Revision{}, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleRevision,
			ExpectedEventID: previous, ActualEventID: current.EventID,
		}
	}
	if int64(submitted.CreatedAt) <= current.CreatedAt {
		return cycle.Revision{}, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleTimestamp,
			ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
			ActualEventID:   fmt.Sprintf("created_at %d", int64(submitted.CreatedAt)),
		}
	}
	return current, nil
}

// CycleRolloverPreparer assembles the one durable group a rollover publishes.
//
// The group is ordered successor first, task moves in task-id order, closing
// revision last. That order is what makes a partially published rollover
// readable: a reader that sees the closing revision knows every move it names
// was journaled before it, and a reader that sees only the successor knows the
// source has not closed yet.
type CycleRolloverPreparer struct {
	State     CycleStateRepository
	Snapshots cycle.TaskSnapshotSource
	Tasks     PreparingLedger
	// Members re-reads one task's membership immediately before its move is
	// prepared, which is how a task that left the cycle after the preflight is
	// caught rather than moved out of wherever somebody else just put it.
	Members CycleTaskReader
}

// PrepareRollover validates a caller-signed rollover and prepares its group.
//
// Everything is decided before anything is journaled. Publication itself is not
// atomic -- no relay offers that -- so what atomicity there is lives here: the
// group is journaled whole or not at all, and a retry of the same command
// resumes the byte-identical children rather than deciding again.
func (p *CycleRolloverPreparer) PrepareRollover(ctx context.Context, request CycleRolloverRequest) (*MutationGroup, error) {
	if p == nil || p.State == nil || p.Snapshots == nil || p.Tasks == nil || p.Members == nil {
		return nil, fmt.Errorf("cycle rollover evidence is unavailable")
	}
	successorEntity, successor, err := validateCycleEntity(request.SuccessorEntity)
	if err != nil {
		return nil, err
	}
	closingEntity, closing, err := validateCycleEntity(request.ClosingEntity)
	if err != nil {
		return nil, err
	}
	if successor.Action != protocol.CycleActionRolloverSuccessor {
		return nil, fmt.Errorf("rollover successor must be a %q revision, got %q", protocol.CycleActionRolloverSuccessor, successor.Action)
	}
	if closing.Action != protocol.CycleActionRolloverClose {
		return nil, fmt.Errorf("rollover closing revision must be a %q revision, got %q", protocol.CycleActionRolloverClose, closing.Action)
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || successor.Repository != repository || closing.Repository != repository {
		return nil, fmt.Errorf("cycle repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SuccessorEntity.PubKey.Hex() || signer != request.ClosingEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal both cycle signers")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("cycle rollover command ID is required")
	}
	if closing.CloseSnapshot.RolloverResult.SuccessorEventID != request.SuccessorEntity.ID.Hex() {
		// The two revisions point at each other. A closing revision naming
		// different bytes than the successor actually is would leave a reader
		// unable to tell which successor this rollover produced.
		return nil, fmt.Errorf("rollover closing revision names a different successor event than the one submitted")
	}

	current, err := currentCycleForClose(ctx, p.State, repository, closing.CycleCoordinate, request.ExpectedEventID, closing.PreviousEventID, request.ClosingEntity)
	if err != nil {
		return nil, err
	}
	derived, err := cycle.PlanRollover(ctx, p.Snapshots, current.Cycle, current.EventID, cycle.RolloverRequest{
		SuccessorID: successor.ID, SuccessorName: successor.Name, SuccessorAuthor: successorAuthor(successor),
		StartDate: successor.StartDate, EndDate: successor.EndDate,
		ClosedAt: time.Unix(closing.CloseSnapshot.ClosedAt, 0).UTC(), At: request.At.UTC(),
	})
	if err != nil {
		return nil, err
	}
	if err := protocol.ValidateCycleSequenceSuccessor(current.Cycle, successor); err != nil {
		// A successor the sequence fold would refuse must not be published: it
		// would leave the scope holding a cycle nothing can place.
		return nil, &ConflictError{
			Resource: cycleConflictResource(successor.CycleCoordinate),
			Reason:   CycleConflictRolloverPlanMismatch, ActualEventID: err.Error(),
		}
	}
	if err := cycle.VerifyRolloverPlan(derived, successor, closing); err != nil {
		return nil, &ConflictError{
			Resource: cycleConflictResource(closing.CycleCoordinate),
			Reason:   CycleConflictRolloverPlanMismatch, ActualEventID: err.Error(),
		}
	}

	bundles := []*MutationBundle{
		cycleEntityBundle(request.CommandID, "rollover-successor", repository, successor, successorEntity, &request.SuccessorEntity),
	}
	moved := append([]string(nil), derived.MovedTaskIDs...)
	sort.Strings(moved)
	for _, taskID := range moved {
		bundle, err := p.moveTask(ctx, request, derived, taskID)
		if err != nil {
			return nil, err
		}
		bundles = append(bundles, bundle)
	}
	closingBundle := cycleEntityBundle(request.CommandID, "rollover-close", repository, closing, closingEntity, &request.ClosingEntity)
	closingBundle.LegacyResult = cycleRolloverResultJSON(derived, request)
	bundles = append(bundles, closingBundle)

	ids := make([]string, len(bundles))
	for index, bundle := range bundles {
		ids[index] = bundle.BundleID
	}
	// The plan digest covers the signed events as well as the manifest. The
	// manifest identifies which transition this is; the digest identifies which
	// bytes carry it. Without the event IDs, re-signing the same transition would
	// produce a different group whose digest matched the journaled one, and a
	// resumed retry would look byte-identical when it is not.
	return canonicalMutationGroup(&MutationGroup{
		GroupID:    stableMutationID("cycle-rollover-group", request.CommandID, derived.ManifestDigest),
		Kind:       MutationGroupCycleRollover,
		Repository: repository, ResourceID: closing.CycleCoordinate,
		PlanDigest: stableMutationID(append([]string{
			"cycle-rollover-plan", derived.ManifestDigest,
			request.SuccessorEntity.ID.Hex(), request.ClosingEntity.ID.Hex(),
		}, ids...)...),
		BundleIDs: ids, Bundles: bundles,
	})
}

// moveTask prepares one task's scalar cycle move. It travels the ordinary task
// mutation path, so it is based on that task's own current revision and
// conflicts on the task like any other write.
func (p *CycleRolloverPreparer) moveTask(ctx context.Context, request CycleRolloverRequest, plan cycle.RolloverPlan, taskID string) (*MutationBundle, error) {
	// The membership is re-read here rather than trusted from the preflight. A
	// task reassigned, completed, or deleted since the plan was derived is no
	// longer the work this manifest names, and moving it anyway would take it
	// out of whatever cycle somebody else just put it in.
	state, complete, found, err := p.Members.TaskCycle(ctx, request.Repository, taskID)
	if err != nil {
		return nil, err
	}
	if !found || !complete {
		return nil, &ConflictError{
			Resource: cycleConflictResource(plan.Source.CycleCoordinate),
			Reason:   CycleConflictRolloverStaleTask, ExpectedEventID: taskID,
		}
	}
	if state.CycleID != plan.Source.CycleCoordinate {
		return nil, &ConflictError{
			Resource: cycleConflictResource(plan.Source.CycleCoordinate),
			Reason:   CycleConflictRolloverStaleTask, ExpectedEventID: taskID, ActualEventID: state.CycleID,
		}
	}
	if reason := (cycle.MemberTask{State: state}).ExclusionReason(); reason != "" {
		// It stopped being unfinished work after the preflight, so it is no
		// longer eligible to move.
		return nil, &ConflictError{
			Resource: cycleConflictResource(plan.Source.CycleCoordinate),
			Reason:   CycleConflictRolloverStaleTask, ExpectedEventID: taskID, ActualEventID: string(reason),
		}
	}
	value, err := json.Marshal(plan.Successor.CycleCoordinate)
	if err != nil {
		return nil, err
	}
	delta := &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{
		Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarSet, Value: value,
	}}}
	delta, err = normalizeTaskProtocolDelta(delta)
	if err != nil {
		return nil, err
	}
	bundle, err := p.Tasks.PrepareTaskMutation(ctx, TaskMutationRequest{
		CommandID: request.CommandID, Repository: request.Repository, TaskID: taskID,
		At: request.At.UTC(), Policy: request.Policy,
		// Every child of one rollover carries the same batch, so a reader
		// recognises them as one transition rather than as unrelated moves that
		// happened to be adjacent.
		Import: &protocol.ImportMetadata{
			BatchID: plan.ManifestDigest, Source: protocol.CycleRolloverGroupSource,
		},
	}, func(current *TaskRecord) (TaskMutationResult, error) {
		if current == nil || current.Issue == nil {
			return TaskMutationResult{}, &ConflictError{
				Resource: cycleConflictResource(plan.Source.CycleCoordinate),
				Reason:   CycleConflictRolloverStaleTask, ActualEventID: taskID,
			}
		}
		// Membership staleness is decided by the fresh snapshot this preparation
		// re-derived a moment ago, not here: the mutation callback sees the
		// compatibility document, which carries no cycle. A task that leaves the
		// cycle after that point makes the prepared group incomplete rather than
		// silently moving work somebody else just reassigned; recovering from
		// that needs a new command, not a regenerated plan.
		return TaskMutationResult{
			Issue: cloneIssue(current.Issue), ProtocolDelta: cloneTaskProtocolDelta(delta),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return bundle, nil
}

// cycleEntityBundle wraps one caller-signed cycle entity for publication. The
// caller's bytes travel unchanged; the service never re-signs a statement it did
// not make.
func cycleEntityBundle(commandID, label, repository string, payload protocol.CycleV1, entity *protocol.CollaborationEntity, event *gonostr.Event) *MutationBundle {
	return &MutationBundle{
		BundleID:               stableMutationID("cycle-bundle", commandID, label, payload.CycleCoordinate, event.ID.Hex()),
		Repository:             repository,
		ResourceKind:           ResourceKindCycle,
		ResourceID:             payload.CycleCoordinate,
		EntityEvent:            cloneBundleEventPointer(event),
		LegacyResult:           cycleResult(payload, payload.CycleCoordinate, event.ID.Hex(), cycleMutationMode(label), false),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
}

func successorAuthor(payload protocol.CycleV1) string {
	_, author, _, _ := splitCycleCoordinate(payload.CycleCoordinate)
	return author
}

// splitCycleCoordinate recovers the root author a coordinate names. The author
// is the middle field of an addressable coordinate; parsing it here keeps the
// rollover planner from having to know coordinate syntax.
func splitCycleCoordinate(coordinate string) (kind, author, d string, ok bool) {
	parts := strings.SplitN(coordinate, ":", 3)
	if len(parts) != 3 {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func cycleRolloverResultJSON(plan cycle.RolloverPlan, request CycleRolloverRequest) json.RawMessage {
	skipped := make([]map[string]string, 0, len(plan.SkippedTaskIDs))
	for _, id := range plan.SkippedTaskIDs {
		skipped = append(skipped, map[string]string{"task_id": id, "reason": string(plan.Skipped[id])})
	}
	result := map[string]any{
		"repository": request.Repository, "source_cycle": plan.Source.CycleCoordinate,
		"source_event_id": plan.SourceEventID, "successor_cycle": plan.Successor.CycleCoordinate,
		"successor_event_id": request.SuccessorEntity.ID.Hex(), "close_event_id": request.ClosingEntity.ID.Hex(),
		"manifest_digest": plan.ManifestDigest, "policy": string(plan.Source.RolloverPolicy),
		"moved_task_ids": plan.MovedTaskIDs, "skipped": skipped,
		"evidence_generation": plan.Snapshot.Generation, "evidence_digest": plan.Snapshot.Digest,
	}
	if plan.MovedTaskIDs == nil {
		result["moved_task_ids"] = []string{}
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
