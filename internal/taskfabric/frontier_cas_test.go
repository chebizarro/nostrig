package taskfabric

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TestV3OnlyWriteRefusesAStaleFrontierBase closes the gap recorded in
// docs/designs/compatibility-revision-cas-contract.md ("Known gap: V3-native
// writers citing a compatibility base", nostrig-gsg6).
//
// A task mutation carries one concurrency token, base_event_id, and
// internal/cliapp cites the V2 compatibility revision for it. That revision is
// deliberately blind to V3-only state -- that is the whole point of it, and
// materializer.TestV2CompatibilityRevisionIgnoresV3OnlyState pins it. So two
// clients holding the same compatibility revision could both write `design`,
// and the second write would causally descend from the first and discard it as
// a last-writer-wins register. No `Conflicts` entry is produced, because
// operations are applied with parents = fold.Frontier(): the second write is
// not concurrent with the first, it simply supersedes it. The same sequence on
// a V2-visible field such as `title` is refused `stale_revision`.
//
// The remedy is the optional strict-V3 base: expected_frontier_digest, checked
// when present and ignored when absent. This test walks the exact losing
// sequence and asserts both halves of the fix -- that citing it refuses, and
// that omitting it still admits, so no existing V2 client changes behaviour.
func TestV3OnlyWriteRefusesAStaleFrontierBase(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)

	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("create was refused: %v", err)
	}
	f.commit(t, created)

	// The two tokens both clients hold, read once, at the same revision.
	baseRevision := created.Bundle.CompatibilityRevision
	frontier := created.Bundle.ResultCheckpoint.FrontierDigest
	if baseRevision == "" || frontier == "" {
		t.Fatalf("the create published no base tokens: revision=%q frontier=%q", baseRevision, frontier)
	}

	// A writes a V3-only field, citing both tokens.
	//
	// That this is admitted at all is itself load-bearing: the frontier digest
	// A cites came off the published checkpoint, and the coordinator checked it
	// against a digest recomputed from its own restored fold. The two agreeing
	// is what makes the token a usable compare-and-set rather than a value only
	// one side can produce.
	first, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier,
		"design": "A's design",
	})
	if err != nil {
		t.Fatalf("the first V3-only write was refused on a current frontier: %v", err)
	}
	f.commit(t, first)

	// The precondition that makes this defect possible, asserted rather than
	// assumed: A's write moved the causal frontier but left the compatibility
	// revision exactly where it was. If this ever stops holding, the two-half
	// contract has been broken somewhere else and this test is no longer
	// exercising the sequence it claims to.
	if got := first.Bundle.CompatibilityRevision; got != baseRevision {
		t.Fatalf("a V3-only write moved the compatibility revision from %q to %q; "+
			"half one of the compatibility-revision contract no longer holds", baseRevision, got)
	}
	if got := first.Bundle.ResultCheckpoint.FrontierDigest; got == frontier {
		t.Fatalf("a V3-only write left the causal frontier at %q, so the frontier digest "+
			"cannot distinguish it from no write at all", got)
	}

	// B still holds the revision it read before A wrote. base_event_id alone
	// cannot refuse it -- the compatibility revision is genuinely unchanged --
	// so the strict-V3 base is the only thing standing between B and silently
	// discarding A's design.
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier,
		"design": "B's design",
	})
	if err == nil {
		t.Fatal("REGRESSION (nostrig-gsg6): a second V3-only write citing a stale frontier digest was " +
			"admitted, and silently overwrote the first with no conflict reported")
	}
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("the stale V3-only write failed with %T (%v), want a *ConflictError the caller can act on", err, err)
	}
	if conflict.Reason != "stale_frontier" {
		t.Fatalf("the stale V3-only write was refused %q, want stale_frontier", conflict.Reason)
	}
	// The refusal has to name both sides, or an operator cannot tell a stale
	// base from a malformed one.
	if conflict.ExpectedEventID != frontier || conflict.ActualEventID == "" || conflict.ActualEventID == frontier {
		t.Fatalf("the refusal does not identify the two frontiers: %+v", conflict)
	}
}

// TestV3OnlyWriteWithoutAFrontierBaseIsStillAdmitted is the backward-compatibility
// half of nostrig-gsg6, and it is deliberately the mirror image of the test
// above: the same losing sequence, minus the new parameter.
//
// expected_frontier_digest is optional in the strong sense. A V2 client, an
// older bd, or any caller that has never heard of the parameter must keep
// working exactly as it did, which means this write must still be admitted --
// even though it is the very write the parameter exists to refuse.
//
// It therefore also demonstrates that the defect was real: with no strict-V3
// base, base_event_id admits a write built on a revision two writes old.
func TestV3OnlyWriteWithoutAFrontierBaseIsStillAdmitted(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)

	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("create was refused: %v", err)
	}
	f.commit(t, created)
	baseRevision := created.Bundle.CompatibilityRevision

	first, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "design": "A's design",
	})
	if err != nil {
		t.Fatalf("the first V3-only write was refused: %v", err)
	}
	f.commit(t, first)

	// A V2 client cites only base_event_id, and the compatibility revision it
	// holds is still current, because a V3-only write does not move it.
	second, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "design": "B's design",
	})
	if err != nil {
		t.Fatalf("adding the optional strict-V3 base changed behaviour for a caller that "+
			"does not send it; a V2 client is now refused where it previously succeeded: %v", err)
	}
	if second.Bundle == nil {
		t.Fatal("the admitted write prepared no bundle")
	}
	// This is last-writer-wins, and it is what the parameter exists to let a
	// caller opt out of: B's design is now the only one, and A was told nothing.
	if got := second.Bundle.ResultCheckpoint.Task.Design; got != "B's design" {
		t.Fatalf("the second write produced design %q, want B's design to have replaced A's", got)
	}
	if len(second.Bundle.ResultCheckpoint.Conflicts) != 0 {
		t.Fatalf("the overwrite produced conflict records %+v; the premise of nostrig-gsg6 is that it "+
			"produces none, because the second operation causally descends from the first",
			second.Bundle.ResultCheckpoint.Conflicts)
	}
}

// TestFrontierBaseIsCheckedIndependentlyOfTheFieldsWritten pins the rule that
// the strict-V3 base is a plain compare-and-set on a token the caller chose to
// send, not a check the coordinator applies selectively.
//
// Making the check conditional on "does this mutation write a V3-only field"
// would put the decision to protect a write on the coordinator's side of a
// classification the caller is better placed to make, and would silently drop
// protection the caller explicitly asked for whenever that classification
// disagreed. A caller that sends the token gets it checked.
func TestFrontierBaseIsCheckedIndependentlyOfTheFieldsWritten(t *testing.T) {
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)

	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("create was refused: %v", err)
	}
	f.commit(t, created)
	baseRevision := created.Bundle.CompatibilityRevision
	frontier := created.Bundle.ResultCheckpoint.FrontierDigest

	first, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier, "design": "A's design",
	})
	if err != nil {
		t.Fatalf("the first write was refused: %v", err)
	}
	f.commit(t, first)

	// A purely V2-visible write, citing the stale frontier. base_event_id would
	// admit it, because the compatibility revision has not moved.
	_, err = f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier, "notes": "a V2 note",
	})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "stale_frontier" {
		t.Fatalf("a caller that sent a stale strict-V3 base was not refused for it: err=%v", err)
	}
}
