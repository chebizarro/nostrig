package main

import (
	"testing"
)

// TestSupersedeSendsBothStrictV3Bases is the CLI half of nostrig-jarc.
//
// task/supersede links two tasks and writes V3-only state on BOTH of them:
// `superseded_by` on the primary and a `supersedes` dependency edge on the
// replacement. The replacement's compatibility revision does not move across
// that edge at all, so replacement_base_event_id cannot refuse a concurrent
// writer on the side the operator is linking TO.
//
// bd resolves both tasks to exact revisions already. This asserts it now cites
// both causal frontiers as well, which is what makes the coordinator's check
// reachable rather than merely present.
func TestSupersedeSendsBothStrictV3Bases(t *testing.T) {
	fixture := seedIndex(t, true)
	_, params := dryRunParams(t, fixture.runMutation(t, "supersede", "bd-a3f8", "--with", "task-beta"))

	primary, primaryPresent := params["expected_primary_frontier_digest"].(string)
	replacement, replacementPresent := params["expected_replacement_frontier_digest"].(string)
	if !primaryPresent || primary == "" {
		t.Fatalf("REGRESSION (nostrig-jarc): bd supersede sent no expected_primary_frontier_digest; "+
			"params=%v", params)
	}
	if !replacementPresent || replacement == "" {
		t.Fatalf("REGRESSION (nostrig-jarc): bd supersede sent no expected_replacement_frontier_digest, "+
			"so a concurrent V3-only write to the replacement can still move it underneath this "+
			"link with no conflict reported; params=%v", params)
	}
	// Two tasks, two frontiers. If the same digest were sent for both, one of
	// the two checks would be comparing a task against the other task's
	// frontier -- a check that cannot pass rather than one that protects.
	if primary == replacement {
		t.Fatalf("bd supersede sent the same digest %q for both tasks; two frontiers cannot be "+
			"expressed by one value, which is the entire reason this method takes two tokens",
			primary)
	}
	// Neither token may be the compatibility revision restated under a second
	// name: that would be a check that can never fail for the writes it exists
	// to refuse.
	for name, digest := range map[string]string{
		"base_event_id":             primary,
		"replacement_base_event_id": replacement,
	} {
		if base, _ := params[name].(string); base != "" && base == digest {
			t.Fatalf("bd supersede sent %s as a strict-V3 base; the compatibility revision and the "+
				"causal frontier are different tokens and conflating them makes the check vacuous",
				name)
		}
	}
	// The single-task spelling must not appear. task/supersede does not declare
	// it, so sending it would be refused as an unknown parameter -- and if it
	// were ever declared, it could only bind one of the two tasks.
	if _, present := params["expected_frontier_digest"]; present {
		t.Fatalf("bd supersede sent the single-task expected_frontier_digest; one digest cannot "+
			"express two frontiers and task/supersede does not declare it; params=%v", params)
	}
}

// TestSupersedeCollapsesToNeitherTokenWhenOneSideHasNoCheckpoint pins the one
// case where bd cannot form the pair, so that it cannot drift into
// half-protection silently.
//
// A frontier digest is empty when a task has no V3 checkpoint at all. If exactly
// one side is in that state, neither available answer is free: citing only the
// known side is precisely the half-protection this change exists to make
// unrepresentable, and refusing would fail a supersede that works today for a
// state the operator did not choose.
//
// So the pair collapses to neither, which is the established single-task
// convention -- no checkpoint, no token -- and leaves the command exactly as
// protected as it was before nostrig-jarc rather than less. It is a named
// residual gap, recorded in
// docs/designs/compatibility-revision-cas-contract.md.
//
// This is asserted at the parameter-rendering seam because that is where the
// decision is made; the incomplete projection that produces it is not otherwise
// reachable from a seeded index.
func TestSupersedeCollapsesToNeitherTokenWhenOneSideHasNoCheckpoint(t *testing.T) {
	for _, testCase := range []struct {
		name              string
		primary, replaced string
	}{
		{"replacement has no checkpoint", "primary-frontier", ""},
		{"primary has no checkpoint", "", "replacement-frontier"},
		{"neither has a checkpoint", "", ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			primary, replaced := supersedeFrontierPair(testCase.primary, testCase.replaced)
			if primary != "" || replaced != "" {
				t.Fatalf("REGRESSION (nostrig-jarc): with only one frontier known, bd still cited "+
					"primary=%q replacement=%q. Citing one without the other protects one task and "+
					"leaves the other silently exposed, which is the half-coverage this change "+
					"exists to prevent.", primary, replaced)
			}
		})
	}
	// The not-vacuous half. If the pair collapsed unconditionally, every
	// assertion above would still pass while bd had quietly stopped protecting
	// supersede at all.
	primary, replaced := supersedeFrontierPair("primary-frontier", "replacement-frontier")
	if primary != "primary-frontier" || replaced != "replacement-frontier" {
		t.Fatalf("with both frontiers known bd cited primary=%q replacement=%q; it must cite both "+
			"or the supersede has no concurrency protection at all", primary, replaced)
	}
}
