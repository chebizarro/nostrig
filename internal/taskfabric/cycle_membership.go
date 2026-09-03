package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable cycle membership conflict reasons.
const (
	// CycleConflictMembershipStaleCycle means the caller's expected cycle
	// revision is not the projected one.
	CycleConflictMembershipStaleCycle = "stale_cycle_revision"
	// CycleConflictMembershipUnexpectedCurrent means the task is not in the
	// cycle the caller believed it was in. A membership change decided against a
	// stale belief about the current cycle would move work out of a cycle whose
	// velocity the caller never looked at.
	CycleConflictMembershipUnexpectedCurrent = "unexpected_current_cycle"
	// CycleConflictMembershipScopeMismatch means the task and the cycle are
	// planned in different scopes.
	CycleConflictMembershipScopeMismatch = "cycle_scope_mismatch"
	// CycleConflictMembershipNotCurrent means the cycle is past or closed, so it
	// can no longer take on work.
	CycleConflictMembershipNotCurrent = "cycle_not_open"
)

// CycleMembershipRequest is one task's cycle membership change.
//
// The cycle coordinate is the stable one, not a revision coordinate: a task
// belongs to a cycle, not to a version of it, so a cycle revised after the
// membership was written must not orphan the task.
type CycleMembershipRequest struct {
	Repository string
	Cycle      string
	TaskID     string
	// ExpectedCycleEventID optionally pins the cycle revision the caller was
	// looking at. It is optimistic concurrency over the cycle, separate from the
	// task's own base revision.
	ExpectedCycleEventID string
	// ExpectedCurrentCycle optionally pins the cycle the caller believed the
	// task was already in. An empty string asserts nothing; the sentinel below
	// asserts the task is in no cycle at all.
	ExpectedCurrentCycle string
}

// CycleMembershipNone is the ExpectedCurrentCycle value that asserts a task is
// currently in no cycle. It is a sentinel rather than the empty string because
// empty already means "assert nothing", and a caller that means "this task must
// be unassigned" is making a real claim that must be checkable.
const CycleMembershipNone = "none"

// CycleTaskReader reads the task state a membership change is decided against.
// It is narrow on purpose: membership must not be able to reach into unrelated
// task machinery, and a deployment that cannot read tasks has to fail closed.
type CycleTaskReader interface {
	TaskCycle(ctx context.Context, repository, taskID string) (state protocol.TaskStateV3, complete bool, found bool, err error)
}

// CycleMembershipPreparer validates the cycle half of a membership change and
// produces the task delta that carries it.
//
// It deliberately does not sign, fold, checkpoint, or project anything: a cycle
// membership change is an ordinary task scalar write, and giving it a second
// mutation path would mean two places where a task's cycle converges.
type CycleMembershipPreparer struct {
	State CycleStateRepository
	Tasks CycleTaskReader
	// Now supplies the evaluation instant a cycle's phase is derived at.
	Now func() time.Time
}

// CycleMembershipPlan is the decided membership change: the delta to apply, and
// whether the task already satisfied the request.
type CycleMembershipPlan struct {
	Delta *TaskProtocolDelta
	// Unchanged reports that the task already holds exactly this membership, so
	// a retried command is idempotent rather than a second identical revision.
	Unchanged bool
	// PreviousCycle is the cycle the task is leaving, empty when it was in none.
	PreviousCycle string
}

// PrepareAddTask validates an assignment and returns its plan.
//
// A task already in another cycle is moved, not rejected: the field is a scalar,
// so one signed write both leaves the old cycle and joins the new one. That is
// the whole reason membership is a scalar -- a task cannot be in two cycles even
// for the instant between two operations.
func (p *CycleMembershipPreparer) PrepareAddTask(ctx context.Context, request CycleMembershipRequest) (*CycleMembershipPlan, error) {
	return p.prepare(ctx, request, true)
}

// PrepareRemoveTask validates a removal and returns its plan.
func (p *CycleMembershipPreparer) PrepareRemoveTask(ctx context.Context, request CycleMembershipRequest) (*CycleMembershipPlan, error) {
	return p.prepare(ctx, request, false)
}

func (p *CycleMembershipPreparer) prepare(ctx context.Context, request CycleMembershipRequest, add bool) (*CycleMembershipPlan, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("cycle membership state is unavailable")
	}
	if p.Tasks == nil {
		// Without the task's own current membership there is no way to tell an
		// idempotent repeat from a move, or to name the cycle a departure leaves.
		return nil, fmt.Errorf("cycle membership task reader is unavailable")
	}
	repository := strings.TrimSpace(request.Repository)
	coordinate := strings.TrimSpace(request.Cycle)
	taskID := strings.TrimSpace(request.TaskID)
	if repository == "" || coordinate == "" {
		return nil, fmt.Errorf("cycle membership requires a repository and a cycle coordinate")
	}
	if taskID == "" {
		return nil, fmt.Errorf("cycle membership requires a task id")
	}
	anchor, err := protocol.CycleCoordinateRepository(coordinate)
	if err != nil {
		return nil, fmt.Errorf("cycle: %w", err)
	}
	if anchor != repository {
		return nil, fmt.Errorf("cycle %s is not anchored in repository %s", coordinate, repository)
	}

	current, found, err := p.State.LoadCycle(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	if !found || current.Key.Coordinate != coordinate {
		return nil, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictAbsent}
	}
	if current.Completeness != indexstore.CompletenessComplete {
		// A membership change decided against unsettled cycle evidence could be
		// attaching work to a cycle whose place in its scope is still contested.
		return nil, fmt.Errorf("cycle %s evidence is %s: %s", coordinate, current.Completeness, current.Reason)
	}
	if expected := strings.TrimSpace(request.ExpectedCycleEventID); expected != "" && expected != current.EventID {
		return nil, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictMembershipStaleCycle,
			ExpectedEventID: expected, ActualEventID: current.EventID,
		}
	}
	task, complete, taskFound, err := p.Tasks.TaskCycle(ctx, repository, taskID)
	if err != nil {
		return nil, err
	}
	if !taskFound {
		return nil, fmt.Errorf("task %s not found", taskID)
	}
	if !complete {
		return nil, fmt.Errorf("task %s evidence has not settled", taskID)
	}
	// A no-op is decided before any admission rule, so a retried command stays
	// idempotent as the cycle ages: re-adding a task the cycle already holds is
	// the same statement whether the cycle is current, past, or closed, and
	// refusing it would make a retry look like a failure.
	if add && task.CycleID == coordinate {
		return &CycleMembershipPlan{Unchanged: true, PreviousCycle: task.CycleID}, nil
	}
	if !add && task.CycleID == "" {
		return &CycleMembershipPlan{Unchanged: true}, nil
	}
	if current.Cycle.Closed() {
		return nil, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictClosed,
			ActualEventID: current.EventID,
		}
	}
	if expected := strings.TrimSpace(request.ExpectedCurrentCycle); expected != "" {
		want := expected
		if want == CycleMembershipNone {
			want = ""
		}
		if task.CycleID != want {
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictMembershipUnexpectedCurrent,
				ExpectedEventID: expected, ActualEventID: task.CycleID,
			}
		}
	}

	if add {
		// A task naming a team may join only that team's cycles, and a teamless
		// task only repository-scoped ones. The scope rule is the same one the
		// entity is addressed by; letting a task cross it would put one team's
		// work into another team's velocity.
		taskScope, err := protocol.CycleScope(repository, task.TeamID)
		if err != nil {
			return nil, err
		}
		cycleScope, err := current.Cycle.Scope()
		if err != nil {
			return nil, err
		}
		if taskScope != cycleScope {
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictMembershipScopeMismatch,
				ExpectedEventID: cycleScope, ActualEventID: taskScope,
			}
		}
		phase := protocol.CyclePhaseAt(current.Cycle, p.now())
		if phase != protocol.CyclePhaseUpcoming && phase != protocol.CyclePhaseCurrent {
			// A past cycle's velocity is about to be recorded, or already has
			// been. Admitting work into it would change a number that describes
			// a timebox nobody is working in.
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictMembershipNotCurrent,
				ActualEventID: string(phase),
			}
		}
		value, err := json.Marshal(coordinate)
		if err != nil {
			return nil, err
		}
		return &CycleMembershipPlan{
			PreviousCycle: task.CycleID,
			Delta: &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{
				Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarSet, Value: value,
			}}},
		}, nil
	}

	if task.CycleID != coordinate {
		// Removing a task from a cycle it is not in would clear a membership the
		// caller never looked at.
		return nil, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictMembershipUnexpectedCurrent,
			ExpectedEventID: coordinate, ActualEventID: task.CycleID,
		}
	}
	return &CycleMembershipPlan{
		PreviousCycle: task.CycleID,
		Delta: &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{
			Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarClear,
		}}},
	}, nil
}

func (p *CycleMembershipPreparer) now() time.Time {
	if p != nil && p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// IndexstoreCycleTaskReader reads one task's membership-relevant state from the
// active generation of the same index the indexer writes.
type IndexstoreCycleTaskReader struct{ Store indexstore.Store }

func (r IndexstoreCycleTaskReader) TaskCycle(ctx context.Context, repository, taskID string) (protocol.TaskStateV3, bool, bool, error) {
	if r.Store == nil {
		return protocol.TaskStateV3{}, false, false, fmt.Errorf("cycle task reader is unavailable")
	}
	var record indexstore.TaskRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: taskID}, generation)
		return e
	})
	if err != nil || !found {
		return protocol.TaskStateV3{}, false, false, err
	}
	state, err := cycle.TaskStateFromRecord(record)
	if err != nil {
		return protocol.TaskStateV3{}, false, false, err
	}
	return state, record.MaterializerCompleteness == indexstore.CompletenessComplete, true, nil
}

// cycleMembershipResult renders the deterministic command result.
func cycleMembershipResult(request CycleMembershipRequest, revision string, plan *CycleMembershipPlan, add bool) map[string]any {
	operation := "remove"
	if add {
		operation = "add"
	}
	result := map[string]any{
		"repository": request.Repository, "cycle": request.Cycle, "task_id": request.TaskID,
		"operation": operation, "unchanged": plan.Unchanged,
	}
	if revision != "" {
		result["task_revision"] = revision
	}
	if plan.PreviousCycle != "" && plan.PreviousCycle != request.Cycle {
		// A move names what it left, because the cycle losing the task has a
		// velocity record that just changed too.
		result["previous_cycle"] = plan.PreviousCycle
	}
	return result
}
