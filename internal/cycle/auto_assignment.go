package cycle

import (
	"context"
	"fmt"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// AutoAssignmentSkipReason is the closed vocabulary of why an enabled hook did
// not assign a cycle. Every skip is reported, never silent: a team that turned
// auto-assignment on and never sees it fire needs to be told which condition it
// is failing.
type AutoAssignmentSkipReason string

const (
	// AutoAssignSkipNotEnteringStarted means the mutation did not cross into
	// started. Work that was already started is not entering anything.
	AutoAssignSkipNotEnteringStarted AutoAssignmentSkipReason = "not_entering_started"
	// AutoAssignSkipExplicitMembership means the caller set or cleared cycle_id
	// itself. An explicit statement always wins over a derived one.
	AutoAssignSkipExplicitMembership AutoAssignmentSkipReason = "explicit_membership"
	// AutoAssignSkipAlreadyAssigned means the task is already in a cycle.
	AutoAssignSkipAlreadyAssigned AutoAssignmentSkipReason = "already_assigned"
	// AutoAssignSkipNoCurrentCycle means the task's scope is running no cycle at
	// this instant. It is a decided no, not missing evidence.
	AutoAssignSkipNoCurrentCycle AutoAssignmentSkipReason = "no_current_cycle"
	// AutoAssignSkipDisabled means the current cycle's rule is disabled.
	AutoAssignSkipDisabled AutoAssignmentSkipReason = "auto_assignment_disabled"
)

// AutoAssignmentRequest is one task mutation the hook is consulted about.
type AutoAssignmentRequest struct {
	Repository string
	TaskID     string
	// TeamID is the task's team, which selects the cycle scope exactly as it
	// selects the workflow configuration.
	TeamID string
	// FromCategory and ToCategory are the categories workflow enforcement
	// already decided. The hook never re-derives them: one lifecycle decision,
	// one place.
	FromCategory protocol.StatusCategory
	ToCategory   protocol.StatusCategory
	// CurrentCycle is the task's existing membership.
	CurrentCycle string
	// ExplicitMembership reports that the caller's own mutation already writes
	// cycle_id.
	ExplicitMembership bool
	At                 time.Time
}

// AutoAssignmentDecision is the hook's answer.
type AutoAssignmentDecision struct {
	// Assign is the cycle to add to the same mutation, empty when none.
	Assign string
	// Skipped names why nothing was assigned. It is empty exactly when Assign is
	// set.
	Skipped AutoAssignmentSkipReason
	// Evidence is the cycle revision the decision rests on, for the command
	// response.
	EventID string
	Detail  string
}

// AutoAssignmentResolver reads the cycle a scope is currently running.
type AutoAssignmentResolver interface {
	CurrentForScope(ctx context.Context, repository, team string, at time.Time, requireComplete bool) (ResolutionDecision, error)
}

// AutoAssignmentHook decides whether a task entering started joins its scope's
// current cycle.
//
// The assignment it returns becomes an ordinary signed cycle_id write in the
// same mutation, not a projection side effect. That is the whole design: a
// reader verifying why a task is in a cycle sees one signed statement, whether a
// person or this hook decided it.
type AutoAssignmentHook struct {
	Cycles AutoAssignmentResolver
}

// Evaluate answers whether to assign, or why not.
//
// Incomplete evidence is an error rather than a skip. An enabled rule that
// silently did nothing because the index had not caught up would put the task
// outside the cycle it belongs to, and nothing downstream would ever notice.
func (h *AutoAssignmentHook) Evaluate(ctx context.Context, request AutoAssignmentRequest) (AutoAssignmentDecision, error) {
	if request.ExplicitMembership {
		return AutoAssignmentDecision{Skipped: AutoAssignSkipExplicitMembership}, nil
	}
	if request.ToCategory != protocol.StatusStarted || request.FromCategory == protocol.StatusStarted {
		return AutoAssignmentDecision{Skipped: AutoAssignSkipNotEnteringStarted}, nil
	}
	if request.CurrentCycle != "" {
		// A task already in a cycle keeps it. Reassigning on every start would
		// move work between cycles behind whoever put it there.
		return AutoAssignmentDecision{Skipped: AutoAssignSkipAlreadyAssigned}, nil
	}
	if h == nil || h.Cycles == nil {
		return AutoAssignmentDecision{}, fmt.Errorf("cycle auto-assignment resolver is unavailable")
	}
	decision, err := h.Cycles.CurrentForScope(ctx, request.Repository, request.TeamID, request.At, true)
	if err != nil {
		return AutoAssignmentDecision{}, err
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		// The scope has been read and is running nothing. That is a real answer.
		return AutoAssignmentDecision{Skipped: AutoAssignSkipNoCurrentCycle, Detail: decision.Evidence.Detail}, nil
	default:
		return AutoAssignmentDecision{}, fmt.Errorf(
			"cycle auto-assignment evidence has not settled: %s", decision.Evidence.Detail)
	}
	if decision.Cycle.AutoAssignment != protocol.CycleAutoAssignmentOnEnterStarted {
		return AutoAssignmentDecision{
			Skipped: AutoAssignSkipDisabled, EventID: decision.EventID,
		}, nil
	}
	return AutoAssignmentDecision{Assign: decision.Coordinate, EventID: decision.EventID}, nil
}
