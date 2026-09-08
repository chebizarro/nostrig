package taskfabric

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// lifecycleCASFixture builds the acceptance fixture with enough authority to
// reach the protected lifecycle transitions (archive/unarchive), which the
// default mutation-only decision refuses before the CAS check is ever reached.
func lifecycleCASFixture(t *testing.T) *workflowAcceptanceFixture {
	t.Helper()
	f := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)
	f.ledger.MigrationAuthorization = materializer.AuthorizationDecision{
		Outcome: materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{
			materializer.CapabilityCoordination, materializer.CapabilityMutation,
			materializer.CapabilityProtectedTransition,
		},
	}
	return f
}

// TestConcurrentRedeferLosesADeadlineWithoutTheStrictBase is the genuine-loss
// case named in nostrig-675u, and it is the sharpest instance of the
// compatibility-revision CAS contract anywhere in the surface.
//
// nostrig-gsg6 protected task/update. Lifecycle methods write V3-only state
// through their own methods, and pin/hook are idempotent flags: a concurrent
// pin and pin settle on the same value, so the loss is silent but harmless.
// defer_until is not a flag. "Defer to Monday" and "defer to Friday" are
// different facts, and last-writer-wins does not reconcile them -- it destroys
// one.
//
// The subtlety that makes this reachable at all: deferring a task that is NOT
// already deferred also moves it to the `deferred` status, which the V2
// projection carries, so base_event_id moves and refuses the second writer
// correctly. It is the RE-defer -- moving the deadline on an already-deferred
// task -- that writes nothing V2 can see. That is the sequence walked below.
func TestConcurrentRedeferLosesADeadlineWithoutTheStrictBase(t *testing.T) {
	const monday = "2099-01-05T00:00:00Z"
	const friday = "2099-01-09T00:00:00Z"

	f := lifecycleCASFixture(t)
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("create was refused: %v", err)
	}
	f.commit(t, created)

	// Put the task into `deferred` first. This write DOES move the
	// compatibility revision, because it moves the projected V2 status, and
	// asserting that is what establishes that the loss below is specific to the
	// re-defer rather than to deferring in general.
	deferred, err := f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": created.Bundle.CompatibilityRevision, "defer_until": "2099-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("the initial defer was refused: %v", err)
	}
	f.commit(t, deferred)
	if deferred.Bundle.CompatibilityRevision == created.Bundle.CompatibilityRevision {
		t.Fatal("deferring an open task left the compatibility revision unmoved; " +
			"the initial defer is supposed to move the projected V2 status")
	}

	// Both operators now read the same task. Same revision, same frontier.
	baseRevision := deferred.Bundle.CompatibilityRevision
	frontier := deferred.Bundle.ResultCheckpoint.FrontierDigest
	if baseRevision == "" || frontier == "" {
		t.Fatalf("the defer published no base tokens: revision=%q frontier=%q", baseRevision, frontier)
	}

	// A moves the deadline to Monday.
	first, err := f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier, "defer_until": monday,
	})
	if err != nil {
		t.Fatalf("A's re-defer was refused on a current frontier: %v", err)
	}
	f.commit(t, first)

	// The precondition, asserted rather than assumed: A moved the causal
	// frontier and left the compatibility revision exactly where it was. If
	// this stops holding, base_event_id would already be refusing B and this
	// test is no longer exercising the sequence it claims to.
	if got := first.Bundle.CompatibilityRevision; got != baseRevision {
		t.Fatalf("a re-defer moved the compatibility revision from %q to %q; "+
			"base_event_id would already refuse the concurrent writer and this test is vacuous",
			baseRevision, got)
	}
	if got := first.Bundle.ResultCheckpoint.FrontierDigest; got == frontier {
		t.Fatalf("a re-defer left the causal frontier at %q, so no token can distinguish it "+
			"from no write at all", got)
	}
	if got := first.Bundle.ResultCheckpoint.Task.DeferUntil; got == nil {
		t.Fatal("A's re-defer recorded no deadline")
	}

	// B still holds the revision it read before A wrote, and asks for Friday.
	// base_event_id cannot refuse it: the compatibility revision is genuinely
	// unchanged. The strict-V3 base is the only thing standing between B and
	// erasing Monday.
	_, err = f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "expected_frontier_digest": frontier, "defer_until": friday,
	})
	if err == nil {
		t.Fatal("REGRESSION (nostrig-675u): B's concurrent re-defer citing a stale frontier was admitted. " +
			"A deferred to Monday, B deferred to Friday, and Monday is now gone with no conflict reported.")
	}
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("the stale re-defer failed with %T (%v), want a *ConflictError the caller can act on", err, err)
	}
	if conflict.Reason != "stale_frontier" {
		t.Fatalf("the stale re-defer was refused %q, want stale_frontier", conflict.Reason)
	}
	if conflict.ExpectedEventID != frontier || conflict.ActualEventID == "" || conflict.ActualEventID == frontier {
		t.Fatalf("the refusal does not identify the two frontiers: %+v", conflict)
	}
}

// TestConcurrentRedeferWithoutTheStrictBaseStillLosesTheDeadline is the half
// that proves the defect was real rather than hypothetical, and simultaneously
// pins backward compatibility.
//
// It is the identical sequence minus the new parameter. A caller that has never
// heard of expected_frontier_digest must still be admitted -- and when it is,
// Monday is destroyed and nobody is told. That is the behaviour the parameter
// exists to let a caller opt out of, not a behaviour this change removes.
func TestConcurrentRedeferWithoutTheStrictBaseStillLosesTheDeadline(t *testing.T) {
	f := lifecycleCASFixture(t)
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1", "title": "created",
	})
	if err != nil {
		t.Fatalf("create was refused: %v", err)
	}
	f.commit(t, created)

	deferred, err := f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": created.Bundle.CompatibilityRevision, "defer_until": "2099-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("the initial defer was refused: %v", err)
	}
	f.commit(t, deferred)
	baseRevision := deferred.Bundle.CompatibilityRevision

	first, err := f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "defer_until": "2099-01-05T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("A's re-defer was refused: %v", err)
	}
	f.commit(t, first)
	monday := first.Bundle.ResultCheckpoint.Task.DeferUntil
	if monday == nil {
		t.Fatal("A's re-defer recorded no deadline")
	}

	second, err := f.prepare(t, "task/defer", map[string]any{
		"repo_addr": f.repository, "task_id": "task-1",
		"base_event_id": baseRevision, "defer_until": "2099-01-09T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("adding the optional strict-V3 base changed behaviour for a caller that does not "+
			"send it; a V2 client is now refused where it previously succeeded: %v", err)
	}
	friday := second.Bundle.ResultCheckpoint.Task.DeferUntil
	if friday == nil {
		t.Fatal("B's re-defer recorded no deadline")
	}
	if *friday == *monday {
		t.Fatal("B's deadline did not replace A's, so this sequence does not demonstrate the loss")
	}
	// The loss, stated plainly: A's deadline is gone, and A was told nothing.
	if len(second.Bundle.ResultCheckpoint.Conflicts) != 0 {
		t.Fatalf("the overwrite produced conflict records %+v; the premise of nostrig-675u is that it "+
			"produces none, because the second operation causally descends from the first",
			second.Bundle.ResultCheckpoint.Conflicts)
	}
}

// TestLifecycleV3OnlyWritesRefuseAStaleFrontier walks every lifecycle method
// this change protects through the same losing sequence: two callers read the
// same task, the first writes, the second is refused for citing the frontier it
// read before the first write landed.
//
// Each case also asserts the precondition that makes it a real defect -- that
// the first write left the compatibility revision unmoved -- so a method that
// silently starts moving it cannot leave a passing but vacuous test behind.
func TestLifecycleV3OnlyWritesRefuseAStaleFrontier(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup runs before the two concurrent writers, to reach the state in
		// which the method under test writes only V3-only fields.
		setup       string
		setupParams map[string]any
		method      string
		params      map[string]any
	}{
		{name: "pin", method: "task/pin"},
		{name: "unpin", setup: "task/pin", method: "task/unpin"},
		{name: "hook", method: "task/hook"},
		{name: "unhook", setup: "task/hook", method: "task/unhook"},
		{name: "archive", method: "task/archive"},
		{name: "unarchive", setup: "task/archive", method: "task/unarchive"},
		{name: "delete", method: "task/delete"},
		{name: "restore", setup: "task/delete", method: "task/restore"},
		{
			name: "redefer", method: "task/defer", params: map[string]any{"defer_until": "2099-01-09T00:00:00Z"},
			setup: "task/defer", setupParams: map[string]any{"defer_until": "2099-01-01T00:00:00Z"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := lifecycleCASFixture(t)
			created, err := f.prepare(t, "task/create", map[string]any{
				"repo_addr": f.repository, "task_id": "task-1", "title": "created",
			})
			if err != nil {
				t.Fatalf("create was refused: %v", err)
			}
			f.commit(t, created)
			latest := created

			call := func(method string, extra map[string]any, digest string) (*PreparedIntent, error) {
				params := map[string]any{
					"repo_addr": f.repository, "task_id": "task-1",
					"base_event_id": latest.Bundle.CompatibilityRevision,
				}
				if digest != "" {
					params["expected_frontier_digest"] = digest
				}
				for key, value := range extra {
					params[key] = value
				}
				return f.prepare(t, method, params)
			}

			if tc.setup != "" {
				prepared, err := call(tc.setup, tc.setupParams, "")
				if err != nil {
					t.Fatalf("setup %s was refused: %v", tc.setup, err)
				}
				f.commit(t, prepared)
				latest = prepared
			}

			// The two tokens both callers hold, read once at the same revision.
			baseRevision := latest.Bundle.CompatibilityRevision
			frontier := latest.Bundle.ResultCheckpoint.FrontierDigest
			if baseRevision == "" || frontier == "" {
				t.Fatalf("no base tokens to read: revision=%q frontier=%q", baseRevision, frontier)
			}

			first, err := call(tc.method, tc.params, frontier)
			if err != nil {
				t.Fatalf("the first %s was refused on a current frontier: %v", tc.method, err)
			}
			f.commit(t, first)

			if got := first.Bundle.CompatibilityRevision; got != baseRevision {
				t.Fatalf("%s moved the compatibility revision from %q to %q; base_event_id would "+
					"already refuse the concurrent writer and this case is vacuous",
					tc.method, baseRevision, got)
			}
			if got := first.Bundle.ResultCheckpoint.FrontierDigest; got == frontier {
				t.Fatalf("%s left the causal frontier at %q, so the frontier digest cannot "+
					"distinguish it from no write at all", tc.method, got)
			}

			// The second caller still cites the frontier it read before the
			// first write. It must be refused, and it must be refused with a
			// reason naming both sides.
			params := map[string]any{
				"repo_addr": f.repository, "task_id": "task-1",
				"base_event_id": baseRevision, "expected_frontier_digest": frontier,
			}
			for key, value := range tc.params {
				params[key] = value
			}
			_, err = f.prepare(t, tc.method, params)
			if err == nil {
				t.Fatalf("REGRESSION (nostrig-675u): a second %s citing a stale frontier digest was "+
					"admitted, and overwrote the first with no conflict reported", tc.method)
			}
			var conflict *ConflictError
			if !errors.As(err, &conflict) {
				t.Fatalf("the stale %s failed with %T (%v), want a *ConflictError", tc.method, err, err)
			}
			if conflict.Reason != "stale_frontier" {
				t.Fatalf("the stale %s was refused %q, want stale_frontier", tc.method, conflict.Reason)
			}
			if conflict.ExpectedEventID != frontier || conflict.ActualEventID == frontier {
				t.Fatalf("the refusal does not identify the two frontiers: %+v", conflict)
			}
		})
	}
}

// TestLifecycleV3OnlyWritesWithoutAStrictBaseAreStillAdmitted is the
// backward-compatibility half for the whole lifecycle set.
//
// expected_frontier_digest is optional in the strong sense: a V2 client, an
// older bd, or any caller that has never heard of it must keep working exactly
// as it did. Every write refused above must still be admitted when the token is
// simply absent.
func TestLifecycleV3OnlyWritesWithoutAStrictBaseAreStillAdmitted(t *testing.T) {
	for _, method := range []string{"task/pin", "task/hook", "task/archive", "task/delete"} {
		t.Run(method, func(t *testing.T) {
			f := lifecycleCASFixture(t)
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
				"base_event_id": baseRevision, "design": "a concurrent V3-only write",
			})
			if err != nil {
				t.Fatalf("the concurrent V3-only write was refused: %v", err)
			}
			f.commit(t, first)

			// The frontier has moved. A caller that does not send the token
			// must still be admitted on the unmoved compatibility revision.
			if _, err := f.prepare(t, method, map[string]any{
				"repo_addr": f.repository, "task_id": "task-1", "base_event_id": baseRevision,
			}); err != nil {
				t.Fatalf("adding the optional strict-V3 base changed behaviour for a caller that "+
					"does not send it; %s is now refused where it previously succeeded: %v", method, err)
			}
		})
	}
}
