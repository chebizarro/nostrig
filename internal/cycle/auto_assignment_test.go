package cycle

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubCurrentCycle struct {
	decision ResolutionDecision
	err      error
	team     string
}

func (s *stubCurrentCycle) CurrentForScope(_ context.Context, _, team string, _ time.Time, _ bool) (ResolutionDecision, error) {
	s.team = team
	return s.decision, s.err
}

func allowedCurrent(t *testing.T, rule protocol.CycleAutoAssignmentRule) ResolutionDecision {
	t.Helper()
	payload, _ := lifecycleFixture(t)
	payload.AutoAssignment = rule
	return ResolutionDecision{
		Resolution: indexstore.AuthorizationAllowed, Found: true,
		Coordinate: payload.CycleCoordinate, Cycle: payload, EventID: strings.Repeat("1", 64),
		Phase: protocol.CyclePhaseCurrent,
	}
}

// The hook assigns exactly when an enabled cycle is current and the task is
// entering started with no cycle of its own.
func TestAutoAssignmentAssignsOnEnteringStarted(t *testing.T) {
	current := allowedCurrent(t, protocol.CycleAutoAssignmentOnEnterStarted)
	resolver := &stubCurrentCycle{decision: current}
	hook := &AutoAssignmentHook{Cycles: resolver}

	decision, err := hook.Evaluate(context.Background(), AutoAssignmentRequest{
		Repository: current.Cycle.Repository, TaskID: "t-1", TeamID: "",
		FromCategory: protocol.StatusUnstarted, ToCategory: protocol.StatusStarted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Assign != current.Coordinate || decision.Skipped != "" {
		t.Fatalf("decision=%#v", decision)
	}
	// The scope is the task's own team, exactly as it selects the workflow.
	if resolver.team != "" {
		t.Fatalf("resolver was asked for team %q", resolver.team)
	}
}

// Every reason not to assign is named, so a team that turned the rule on and
// never sees it fire can find out which condition it is failing.
func TestAutoAssignmentNamesEverySkip(t *testing.T) {
	enabled := allowedCurrent(t, protocol.CycleAutoAssignmentOnEnterStarted)
	disabled := allowedCurrent(t, protocol.CycleAutoAssignmentDisabled)
	absent := ResolutionDecision{
		Resolution: indexstore.AuthorizationDenied,
		Evidence:   Evidence{Reason: ReasonCycleAbsent, Detail: "scope is running no cycle"},
	}
	base := AutoAssignmentRequest{
		Repository: enabled.Cycle.Repository, TaskID: "t-1",
		FromCategory: protocol.StatusUnstarted, ToCategory: protocol.StatusStarted,
	}
	for name, test := range map[string]struct {
		current ResolutionDecision
		mutate  func(*AutoAssignmentRequest)
		want    AutoAssignmentSkipReason
	}{
		"already started": {
			current: enabled,
			mutate:  func(r *AutoAssignmentRequest) { r.FromCategory = protocol.StatusStarted },
			want:    AutoAssignSkipNotEnteringStarted,
		},
		"not entering started": {
			current: enabled,
			mutate:  func(r *AutoAssignmentRequest) { r.ToCategory = protocol.StatusCompleted },
			want:    AutoAssignSkipNotEnteringStarted,
		},
		"caller stated the cycle": {
			current: enabled,
			mutate:  func(r *AutoAssignmentRequest) { r.ExplicitMembership = true },
			want:    AutoAssignSkipExplicitMembership,
		},
		"task already in a cycle": {
			current: enabled,
			mutate:  func(r *AutoAssignmentRequest) { r.CurrentCycle = enabled.Coordinate },
			want:    AutoAssignSkipAlreadyAssigned,
		},
		"rule disabled":    {current: disabled, mutate: func(*AutoAssignmentRequest) {}, want: AutoAssignSkipDisabled},
		"no current cycle": {current: absent, mutate: func(*AutoAssignmentRequest) {}, want: AutoAssignSkipNoCurrentCycle},
	} {
		t.Run(name, func(t *testing.T) {
			hook := &AutoAssignmentHook{Cycles: &stubCurrentCycle{decision: test.current}}
			request := base
			test.mutate(&request)
			decision, err := hook.Evaluate(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if decision.Assign != "" || decision.Skipped != test.want {
				t.Fatalf("decision=%#v want skip %q", decision, test.want)
			}
		})
	}
}

// Unsettled evidence aborts rather than silently skipping. An enabled rule that
// quietly did nothing would leave the task outside the cycle it belongs to, and
// nothing downstream would ever notice.
func TestAutoAssignmentAbortsOnUnsettledEvidence(t *testing.T) {
	base := AutoAssignmentRequest{
		Repository: "30617:" + strings.Repeat("a", 64) + ":manifest", TaskID: "t-1",
		FromCategory: protocol.StatusUnstarted, ToCategory: protocol.StatusStarted,
	}
	unresolved := &stubCurrentCycle{decision: ResolutionDecision{
		Resolution: indexstore.AuthorizationUnresolved,
		Evidence:   Evidence{Reason: ReasonCycleSequenceConflict, Detail: "scope has not settled"},
	}}
	if _, err := (&AutoAssignmentHook{Cycles: unresolved}).Evaluate(context.Background(), base); err == nil {
		t.Fatal("an enabled rule silently skipped unsettled evidence")
	}
	failing := &stubCurrentCycle{err: fmt.Errorf("index unavailable")}
	if _, err := (&AutoAssignmentHook{Cycles: failing}).Evaluate(context.Background(), base); err == nil {
		t.Fatal("a failed read was treated as no current cycle")
	}
	// A hook with no resolver cannot answer an enabled question either.
	if _, err := (&AutoAssignmentHook{}).Evaluate(context.Background(), base); err == nil {
		t.Fatal("a hook with no resolver assigned nothing and reported success")
	}
}
