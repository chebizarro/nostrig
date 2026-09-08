package main

import (
	"testing"
)

// TestLifecycleCommandsSendTheStrictV3Base is the CLI half of nostrig-675u.
//
// The coordinator has checked expected_frontier_digest on every task method
// since nostrig-gsg6 -- the check sits in prepareTaskMutationLocked, which every
// task mutation shares. What was missing for the lifecycle methods was both
// ends of the wire: the registry did not declare the parameter, so a client
// validating against the manifest could not send it, and bd did not send it.
//
// The protection was therefore unreachable in practice for exactly the methods
// the bead names. This asserts bd now sends it where a write lands only in
// V3-only state, which is what makes the coordinator's check reachable.
func TestLifecycleCommandsSendTheStrictV3Base(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		// The genuine-loss case: a deadline that loses is destroyed, not
		// restated, and re-deferring an already-deferred task writes nothing
		// the compatibility revision can see.
		{name: "defer", args: []string{"defer", "bd-a3f8", "--until", "2027-01-01T00:00:00Z"}},
		{name: "pin", args: []string{"pin", "bd-a3f8"}},
		{name: "unpin", args: []string{"pin", "bd-a3f8", "--off"}},
		{name: "hook", args: []string{"hook", "bd-a3f8"}},
		{name: "unhook", args: []string{"hook", "bd-a3f8", "--off"}},
		{name: "delete", args: []string{"delete", "bd-a3f8"}},
		{name: "restore", args: []string{"restore", "bd-a3f8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := seedIndex(t, true)
			_, params := dryRunParams(t, fixture.runMutation(t, tc.args...))
			digest, present := params["expected_frontier_digest"].(string)
			if !present || digest == "" {
				t.Fatalf("REGRESSION (nostrig-675u): bd %v sent no expected_frontier_digest, so a "+
					"concurrent V3-only write can still discard this one with no conflict reported; params=%v",
					tc.args, params)
			}
			// The token has to be the frontier, not the compatibility revision
			// restated under a second name -- that would be a check that can
			// never fail for the writes it exists to refuse.
			if base, _ := params["base_event_id"].(string); base != "" && base == digest {
				t.Fatalf("bd %v sent the compatibility revision as the strict-V3 base; the two are "+
					"different tokens and conflating them makes the check vacuous", tc.args)
			}
		})
	}
}

// TestLifecycleCommandsThatMoveTheStatusDoNotSendTheStrictV3Base is the
// not-vacuous half.
//
// If bd sent the token on every lifecycle command, the previous test would pass
// for a change that simply made every lifecycle write stricter -- refusing
// whenever any concurrent operation moved the frontier, including operations
// base_event_id already refuses correctly.
//
// undefer, reopen and purge all move the projected V2 status, so the
// compatibility revision moves with them and base_event_id already refuses
// their concurrent writer. They are left exactly as they were.
func TestLifecycleCommandsThatMoveTheStatusDoNotSendTheStrictV3Base(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "undefer", args: []string{"undefer", "bd-a3f8"}},
		{name: "reopen", args: []string{"reopen", "bd-a3f8"}},
		{name: "purge", args: []string{"purge", "bd-a3f8", "--reason", "spam"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := seedIndex(t, true)
			_, params := dryRunParams(t, fixture.runMutation(t, tc.args...))
			if digest, present := params["expected_frontier_digest"]; present {
				t.Fatalf("bd %v sent expected_frontier_digest=%v, but it moves the projected V2 "+
					"status, so base_event_id already refuses its concurrent writer. Sending it "+
					"here only makes the command refuse writes it used to admit correctly.",
					tc.args, digest)
			}
		})
	}
}
