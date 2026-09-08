package cliapp

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/sdk/go/manifest"
)

// TestV3OnlyTaskUpdateParamsMatchesProtocolDelta guards the failure mode that
// makes v3OnlyTaskUpdateParams dangerous: it fails open.
//
// WritesV3OnlyFields decides whether the CLI sends the strict-V3 base at all.
// A name in this table that does not match a real task/update parameter --
// a typo, or a parameter that was renamed on the coordinator -- silently
// classifies its field as V2-only, so the CLI stops sending the token and the
// write goes back to being a last-writer-wins overwrite with no signal. That is
// exactly the defect this table exists to prevent (nostrig-gsg6), reintroduced
// quietly, and no other test would notice.
//
// Checking the names against the published manifest is what makes the table
// self-invalidating: rename a parameter on the coordinator and this fails.
func TestV3OnlyTaskUpdateParamsMatchesProtocolDelta(t *testing.T) {
	info, ok := manifest.Method("task/update")
	if !ok {
		t.Fatal("the published manifest no longer declares task/update")
	}
	declared := make(map[string]struct{}, len(info.OptionalParams)+len(info.RequiredParams))
	for _, name := range info.OptionalParams {
		declared[name] = struct{}{}
	}
	for _, name := range info.RequiredParams {
		declared[name] = struct{}{}
	}
	if len(v3OnlyTaskUpdateParams) == 0 {
		t.Fatal("the V3-only parameter table is empty, so no write would ever cite the strict-V3 base")
	}
	for name := range v3OnlyTaskUpdateParams {
		if _, found := declared[name]; !found {
			t.Errorf("v3OnlyTaskUpdateParams names %q, which task/update does not declare; "+
				"WritesV3OnlyFields would never match it and the field would silently lose "+
				"its concurrency protection", name)
		}
	}
	// The coordinator must also still accept the token itself, or the CLI would
	// be sending an undeclared parameter and every V3-only write would be
	// refused outright rather than protected.
	if _, found := declared["expected_frontier_digest"]; !found {
		t.Error("task/update no longer declares expected_frontier_digest, so the strict-V3 base " +
			"the CLI sends would be refused as an unknown parameter")
	}
}

// TestV3OnlyLifecycleOperationsAreDeclaredAndReachable is the lifecycle
// counterpart of the test above (nostrig-675u), and it guards the same
// fail-open shape from two directions at once.
//
// A lifecycle operation label that does not resolve to a real method silently
// classifies as V2-only, so bd stops sending the token and the write reverts to
// last-writer-wins with no signal -- the exact defect the table exists to
// prevent. And a method that does not DECLARE expected_frontier_digest would
// refuse the token as an unknown parameter, turning a protected write into a
// hard failure. Both are invisible to every other test.
func TestV3OnlyLifecycleOperationsAreDeclaredAndReachable(t *testing.T) {
	if len(v3OnlyLifecycleOperations) == 0 {
		t.Fatal("the V3-only lifecycle table is empty, so no lifecycle write would ever cite the strict-V3 base")
	}
	for operation := range v3OnlyLifecycleOperations {
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok {
			t.Errorf("v3OnlyLifecycleOperations names %q, which resolves to no method; "+
				"WritesV3OnlyFields would never match it and the lifecycle write would "+
				"silently lose its concurrency protection", operation)
			continue
		}
		info, found := manifest.Method(method)
		if !found {
			t.Errorf("the published manifest no longer declares %s", method)
			continue
		}
		declared := false
		for _, name := range info.OptionalParams {
			if name == "expected_frontier_digest" {
				declared = true
				break
			}
		}
		if !declared {
			t.Errorf("%s does not declare expected_frontier_digest, so the strict-V3 base the CLI "+
				"sends for %q would be refused as an unknown parameter rather than checked",
				method, operation)
		}
	}
}

// TestLifecycleOperationsThatMoveTheStatusAreNotClassifiedV3Only is the
// not-vacuous half of the lifecycle table.
//
// Every one of these writes V3-only state too -- undefer clears defer_until,
// purge redacts -- but each also moves the projected V2 status, so the
// compatibility revision moves with it and base_event_id already refuses the
// concurrent writer. Classifying them V3-only would not add protection; it
// would only make them refuse writes they used to admit correctly, which is the
// false-conflict outcome the compatibility revision exists to avoid.
func TestLifecycleOperationsThatMoveTheStatusAreNotClassifiedV3Only(t *testing.T) {
	for _, operation := range []string{OpTaskUndefer, OpTaskReopen, OpTaskPurge, OpTaskClose, OpTaskClaim} {
		if WritesV3OnlyFields(TaskMutationRequest{Operation: operation, TaskID: "task-1"}) {
			t.Errorf("%q moves the projected V2 status, so base_event_id already refuses its "+
				"concurrent writer; citing the strict-V3 base only adds false conflicts", operation)
		}
	}
	for _, operation := range []string{OpTaskDefer, OpTaskPin, OpTaskUnpin, OpTaskHook, OpTaskUnhook,
		OpTaskDelete, OpTaskRestore, OpTaskArchive, OpTaskUnarchive, OpTaskDuplicate} {
		if !WritesV3OnlyFields(TaskMutationRequest{Operation: operation, TaskID: "task-1"}) {
			t.Errorf("%q lands entirely in V3-only state, so it must cite the strict-V3 base or it "+
				"has no concurrency protection at all", operation)
		}
	}
}

// TestWritesV3OnlyFieldsIgnoresV2VisibleWrites is the not-vacuous half.
//
// If WritesV3OnlyFields returned true for everything, every mutation would cite
// the strict-V3 base and every concurrent edit of any kind would start
// refusing -- turning an opt-in protection into a repository-wide behaviour
// change, and producing exactly the false conflicts the compatibility revision
// was designed to avoid.
func TestWritesV3OnlyFieldsIgnoresV2VisibleWrites(t *testing.T) {
	for _, name := range []string{"title", "description", "status", "priority", "assignee", "notes", "acceptance_criteria"} {
		request := TaskMutationRequest{TaskID: "task-1", Fields: map[string]any{name: "value"}}
		if WritesV3OnlyFields(request) {
			t.Errorf("%q is V2-visible: the compatibility revision already protects it, so citing "+
				"the strict-V3 base for it would refuse concurrent edits that are not in conflict", name)
		}
	}
	for _, name := range []string{"design", "estimate_points", "due_at", "set_skills", "clear_fields"} {
		request := TaskMutationRequest{TaskID: "task-1", Fields: map[string]any{name: "value"}}
		if !WritesV3OnlyFields(request) {
			t.Errorf("%q writes V3-only state the compatibility revision cannot see, so it must "+
				"cite the strict-V3 base or it has no concurrency protection at all", name)
		}
	}
	// Dependency edges carry no field name; they are V3-only by shape.
	if !WritesV3OnlyFields(TaskMutationRequest{TaskID: "task-1", AddEdges: []map[string]any{{"target": "task-2"}}}) {
		t.Error("adding a dependency edge must cite the strict-V3 base")
	}
	if !WritesV3OnlyFields(TaskMutationRequest{TaskID: "task-1", RemoveEdges: []string{"edge-1"}}) {
		t.Error("removing a dependency edge must cite the strict-V3 base")
	}
	if WritesV3OnlyFields(TaskMutationRequest{TaskID: "task-1"}) {
		t.Error("a mutation that writes nothing must not cite the strict-V3 base")
	}
}

// TestSupersedeParamsCarriesBothStrictV3BasesAsAPair pins the two-task wire
// contract (nostrig-jarc).
//
// It guards the same fail-open shape as the tables above, from a third
// direction. task/supersede is the one task method that binds TWO tasks, so it
// is the one place where a single digest cannot express the precondition. A
// spelling that drifted from the manifest would be refused as an unknown
// parameter; a pair rule that stopped holding would let a caller protect one
// task while believing it had protected the link.
func TestSupersedeParamsCarriesBothStrictV3BasesAsAPair(t *testing.T) {
	info, ok := manifest.Method("task/supersede")
	if !ok {
		t.Fatal("the published manifest no longer declares task/supersede")
	}
	declared := make(map[string]struct{}, len(info.OptionalParams)+len(info.RequiredParams))
	for _, name := range info.OptionalParams {
		declared[name] = struct{}{}
	}
	for _, name := range info.RequiredParams {
		declared[name] = struct{}{}
	}
	for _, name := range []string{"expected_primary_frontier_digest", "expected_replacement_frontier_digest"} {
		if _, found := declared[name]; !found {
			t.Errorf("task/supersede no longer declares %q, so the strict-V3 base this client sends "+
				"for that task would be refused as an unknown parameter rather than checked", name)
		}
	}
	// The single-task spelling must stay undeclared. If it were ever accepted
	// here, a client could send one digest for a two-task method and receive
	// exactly the half-coverage nostrig-675u declined to ship.
	if _, found := declared["expected_frontier_digest"]; found {
		t.Error("task/supersede now declares the single-task expected_frontier_digest; one digest " +
			"cannot express two frontiers, and accepting it would protect one task while leaving " +
			"the other silently exposed")
	}

	request := SupersedeMutationRequest{
		TaskID: "task-1", BaseEventID: "primary-revision",
		ReplacementTaskID: "task-2", ReplacementBaseEventID: "replacement-revision",
		ExpectedPrimaryFrontierDigest:     "primary-frontier",
		ExpectedReplacementFrontierDigest: "replacement-frontier",
	}
	params, err := SupersedeParams(request)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"expected_primary_frontier_digest":     "primary-frontier",
		"expected_replacement_frontier_digest": "replacement-frontier",
	} {
		if params[name] != want {
			t.Fatalf("supersede params carry %v for %s, want %q", params[name], name, want)
		}
	}

	// Absent is absent: an empty token must not be sent as an empty string.
	bare := request
	bare.ExpectedPrimaryFrontierDigest, bare.ExpectedReplacementFrontierDigest = "", ""
	params, err = SupersedeParams(bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"expected_primary_frontier_digest", "expected_replacement_frontier_digest"} {
		if _, present := params[name]; present {
			t.Fatalf("a supersede with no strict-V3 bases still put %s on the wire", name)
		}
	}

	// Half a pair is refused in BOTH directions. Refusing only the direction
	// somebody happened to think of first would leave the other silently
	// half-honoured, which is the defect rather than the fix.
	for _, half := range []SupersedeMutationRequest{
		func() SupersedeMutationRequest { r := request; r.ExpectedReplacementFrontierDigest = ""; return r }(),
		func() SupersedeMutationRequest { r := request; r.ExpectedPrimaryFrontierDigest = ""; return r }(),
	} {
		if _, err := SupersedeParams(half); err == nil {
			t.Fatalf("SupersedeParams rendered a request citing one frontier digest without the "+
				"other (primary=%q replacement=%q). That protects one task and leaves the other "+
				"exactly as exposed as before, while reading as coverage.",
				half.ExpectedPrimaryFrontierDigest, half.ExpectedReplacementFrontierDigest)
		}
	}
}

// TestTaskParamsCarriesTheStrictV3Base pins the wire spelling, which is the one
// thing a coordinator matches on.
func TestTaskParamsCarriesTheStrictV3Base(t *testing.T) {
	params, err := TaskParams(TaskMutationRequest{
		TaskID: "task-1", BaseEventID: "revision", ExpectedFrontierDigest: "digest",
		Fields: map[string]any{"design": "body"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if params["expected_frontier_digest"] != "digest" {
		t.Fatalf("task params carry %v for the strict-V3 base, want the digest", params["expected_frontier_digest"])
	}
	// Absent is absent: an empty token must not be sent as an empty string, or
	// a coordinator distinguishing "not sent" from "sent empty" would see the
	// wrong one.
	params, err = TaskParams(TaskMutationRequest{
		TaskID: "task-1", BaseEventID: "revision", Fields: map[string]any{"title": "t"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, present := params["expected_frontier_digest"]; present {
		t.Fatal("a mutation with no strict-V3 base still put the parameter on the wire")
	}
}
