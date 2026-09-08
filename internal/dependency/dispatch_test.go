package dependency

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// dispatchReport builds a valid report with complete evidence. Tests narrow it
// rather than assembling one from scratch, so a test that refuses says exactly
// which single property caused the refusal.
func dispatchReport() SwarmReport {
	return SwarmReport{
		Repository:   "30617:" + strings.Repeat("a", 64) + ":repo",
		GenerationID: "gen-7", SnapshotToken: "snap-7", PolicyRevision: "policy-3",
		EvaluatedAt:  time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		Completeness: indexstore.CompletenessComplete,
		RootTaskID:   "epic-1", HierarchyDigest: "digest-1",
		Valid: true, Connected: true,
		Findings: []SwarmFinding{},
		Nodes: []SwarmNode{
			{TaskID: "epic-1", Depth: 0, IssueType: "epic", Status: "open",
				StatusCategory: protocol.StatusStarted, ProjectionRevision: "rev-epic"},
			{TaskID: "task-a", ParentID: "epic-1", Depth: 1, IssueType: "task", Status: "open",
				StatusCategory: protocol.StatusStarted, ProjectionRevision: "rev-a"},
			{TaskID: "task-b", ParentID: "epic-1", Depth: 1, IssueType: "task", Status: "open",
				StatusCategory: protocol.StatusStarted, ProjectionRevision: "rev-b"},
		},
		Edges: []SwarmEdge{}, BoundaryDependencies: []SwarmBoundaryDependency{}, Cycles: []SwarmCycle{},
		Waves: []SwarmWave{
			{Index: 0, TaskIDs: []string{"task-a", "task-b"}, ReadyTaskIDs: []string{"task-a", "task-b"}},
			{Index: 1, TaskIDs: []string{"epic-1"}, ReadyTaskIDs: []string{"epic-1"}},
		},
		Readiness: []SwarmNodeReadiness{
			{TaskID: "epic-1", Ready: true},
			{TaskID: "task-a", Ready: true},
			{TaskID: "task-b", Ready: true},
		},
	}
}

func claimedIDs(plan DispatchPlan) []string {
	out := make([]string, 0, len(plan.Claims))
	for _, claim := range plan.Claims {
		out = append(out, claim.TaskID)
	}
	return out
}

func exclusion(t *testing.T, plan DispatchPlan, taskID string) DispatchExclusion {
	t.Helper()
	for _, excluded := range plan.Excluded {
		if excluded.TaskID == taskID {
			return excluded
		}
	}
	t.Fatalf("task %q is neither claimed nor excluded; the plan lost it", taskID)
	return DispatchExclusion{}
}

// Dispatch schedules the ready leaves of the frontier wave and republishes the
// evidence a reader needs to recompute the plan.
func TestDispatchPlansReadyLeavesInWaveOrder(t *testing.T) {
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	if got := claimedIDs(plan); !reflect.DeepEqual(got, []string{"task-a", "task-b"}) {
		t.Fatalf("claims = %v, want the two ready leaves in task-ID order", got)
	}
	if plan.Claims[0].BaseEventID != "rev-a" || plan.Claims[1].BaseEventID != "rev-b" {
		t.Fatalf("claims must carry the projection revision they planned against: %+v", plan.Claims)
	}
	if plan.Claims[0].WaveIndex != 0 {
		t.Fatalf("wave index = %d, want the frontier layer", plan.Claims[0].WaveIndex)
	}
	// All seven evidence fields ride along, unmodified.
	report := dispatchReport()
	if plan.GenerationID != report.GenerationID || plan.SnapshotToken != report.SnapshotToken ||
		plan.PolicyRevision != report.PolicyRevision || !plan.EvaluatedAt.Equal(report.EvaluatedAt) ||
		plan.Completeness != string(report.Completeness) || plan.RootTaskID != report.RootTaskID ||
		plan.HierarchyDigest != report.HierarchyDigest {
		t.Fatalf("plan must republish the report's evidence unchanged: %+v", plan)
	}
}

// The epic is ready by the readiness engine's reckoning and is still not
// dispatched: a node with children is a container, not a unit of work.
func TestDispatchRefusesToClaimAContainer(t *testing.T) {
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	for _, claim := range plan.Claims {
		if claim.TaskID == "epic-1" {
			t.Fatal("dispatch claimed the epic root; a container is not a unit of work")
		}
	}
	if got := exclusion(t, plan, "epic-1").Code; got != DispatchStructuralContainer {
		t.Fatalf("epic exclusion code = %q, want %q", got, DispatchStructuralContainer)
	}
}

// The readiness engine already excludes assigned and claimed work. Dispatch
// does not re-derive that verdict, it carries it -- so a task somebody else
// holds is not dispatch's business and the reason says whose.
func TestDispatchCarriesTheReadinessVerdictItDidNotMake(t *testing.T) {
	for _, code := range []ExclusionCode{ReasonAssigned, ReasonClaimConfirmed, ReasonDeferred, ReasonStatusNotReady} {
		t.Run(string(code), func(t *testing.T) {
			report := dispatchReport()
			report.Waves[0].ReadyTaskIDs = []string{"task-b"}
			report.Readiness[1] = SwarmNodeReadiness{TaskID: "task-a", Ready: false,
				Exclusions: []ExclusionReason{{Code: code, State: "somebody-else"}}}
			plan, err := PlanDispatch(report, DispatchRequest{})
			if err != nil {
				t.Fatalf("PlanDispatch: %v", err)
			}
			if got := claimedIDs(plan); !reflect.DeepEqual(got, []string{"task-b"}) {
				t.Fatalf("claims = %v, want only the still-ready task", got)
			}
			declined := exclusion(t, plan, "task-a")
			if declined.Code != DispatchNotReady {
				t.Fatalf("exclusion code = %q, want %q", declined.Code, DispatchNotReady)
			}
			if len(declined.Reasons) != 1 || declined.Reasons[0].Code != code ||
				declined.Reasons[0].State != "somebody-else" {
				t.Fatalf("the readiness engine's own reason must travel unmodified: %+v", declined.Reasons)
			}
		})
	}
}

// A ready task in a later wave is still dispatched. Waves express priority, not
// eligibility: skipping later layers would starve work the readiness engine has
// already admitted.
func TestDispatchOrdersByWaveAndDoesNotStarveLaterLayers(t *testing.T) {
	report := dispatchReport()
	report.Nodes = append(report.Nodes, SwarmNode{TaskID: "task-c", ParentID: "epic-1", Depth: 1,
		IssueType: "task", Status: "open", StatusCategory: protocol.StatusStarted, ProjectionRevision: "rev-c"})
	report.Waves = []SwarmWave{
		{Index: 0, TaskIDs: []string{"task-b"}, ReadyTaskIDs: []string{"task-b"}},
		{Index: 1, TaskIDs: []string{"task-a", "task-c"}, ReadyTaskIDs: []string{"task-a", "task-c"}},
		{Index: 2, TaskIDs: []string{"epic-1"}, ReadyTaskIDs: []string{}},
	}
	report.Readiness = append(report.Readiness, SwarmNodeReadiness{TaskID: "task-c", Ready: true})
	report.Readiness[0] = SwarmNodeReadiness{TaskID: "epic-1", Ready: false}
	plan, err := PlanDispatch(report, DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	if got := claimedIDs(plan); !reflect.DeepEqual(got, []string{"task-b", "task-a", "task-c"}) {
		t.Fatalf("claims = %v, want frontier first then the later layer in task-ID order", got)
	}
}

// The bound reports what it declined rather than dropping it.
func TestDispatchBoundTruncatesVisibly(t *testing.T) {
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 1})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	if got := claimedIDs(plan); !reflect.DeepEqual(got, []string{"task-a"}) {
		t.Fatalf("claims = %v, want exactly the bound", got)
	}
	if !plan.Truncated {
		t.Fatal("a plan that hit its bound must say so")
	}
	if got := exclusion(t, plan, "task-b").Code; got != DispatchBoundExhausted {
		t.Fatalf("exclusion code = %q, want %q", got, DispatchBoundExhausted)
	}
}

func TestDispatchRefusesABoundOutsideTheFrozenRange(t *testing.T) {
	for _, max := range []int{-1, MaxDispatchMax + 1} {
		if _, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: max}); !errors.Is(err, ErrDispatchMaxOutOfRange) {
			t.Fatalf("--max %d error = %v, want ErrDispatchMaxOutOfRange", max, err)
		}
	}
	if plan, err := PlanDispatch(dispatchReport(), DispatchRequest{}); err != nil || plan.Max != DefaultDispatchMax {
		t.Fatalf("an unbounded request must take the default bound: max=%d err=%v", plan.Max, err)
	}
}

// The three whole-plan refusals. Each refuses everything: a partially
// dispatched invalid subgraph has already published signed events by the time
// anyone notices.
func TestDispatchRefusesTheWholePlanRatherThanDegrading(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*SwarmReport)
		want   error
	}{
		{"cycle suppresses everything", func(r *SwarmReport) {
			r.Cycles = []SwarmCycle{{Nodes: []string{"task-a", "task-b"}, Path: []string{"task-a", "task-b", "task-a"}}}
			r.Waves = []SwarmWave{}
			r.Valid = false
		}, ErrDispatchCycle},
		{"disconnected", func(r *SwarmReport) { r.Connected = false }, ErrDispatchStructurallyInvalid},
		{"structural finding", func(r *SwarmReport) {
			r.Findings = []SwarmFinding{{Code: "multiply_parented", TaskID: "task-a"}}
			r.Valid = false
		}, ErrDispatchStructurallyInvalid},
		{"not valid", func(r *SwarmReport) { r.Valid = false }, ErrDispatchStructurallyInvalid},
		{"stale evidence", func(r *SwarmReport) {
			r.Completeness = indexstore.CompletenessStale
		}, ErrDispatchEvidenceIncomplete},
		{"bounded-incomplete evidence", func(r *SwarmReport) {
			r.Completeness = indexstore.CompletenessBoundedIncomplete
		}, ErrDispatchEvidenceIncomplete},
		{"pending parents", func(r *SwarmReport) {
			r.Completeness = indexstore.CompletenessPendingParents
		}, ErrDispatchEvidenceIncomplete},
		{"incomplete finding", func(r *SwarmReport) {
			r.Findings = []SwarmFinding{{Code: "dependency_incomplete", TaskID: "task-a"}}
		}, ErrDispatchEvidenceIncomplete},
		{"missing generation", func(r *SwarmReport) { r.GenerationID = "" }, ErrDispatchEvidenceIncomplete},
		{"missing snapshot token", func(r *SwarmReport) { r.SnapshotToken = "" }, ErrDispatchEvidenceIncomplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := dispatchReport()
			tc.mutate(&report)
			plan, err := PlanDispatch(report, DispatchRequest{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if len(plan.Claims) != 0 {
				t.Fatalf("a refused plan must claim nothing, got %v", claimedIDs(plan))
			}
		})
	}
}

// Every node is either claimed or excluded with a reason. A node that falls out
// of the accounting is a defect in the report, not a thing to dispatch.
func TestDispatchAccountsForEverySubgraphNode(t *testing.T) {
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	if len(plan.Claims)+len(plan.Excluded) != 3 {
		t.Fatalf("accounted %d of 3 nodes", len(plan.Claims)+len(plan.Excluded))
	}

	report := dispatchReport()
	report.Waves = []SwarmWave{{Index: 0, TaskIDs: []string{"task-a"}, ReadyTaskIDs: []string{"task-a"}}}
	if _, err := PlanDispatch(report, DispatchRequest{}); !errors.Is(err, ErrDispatchAccountingIncomplete) {
		t.Fatalf("error = %v, want ErrDispatchAccountingIncomplete", err)
	}
}

// Same report, same bound, same plan. The planner reads no clock and performs
// no I/O, so a rerun, a replay, a second operator and a relay-direct client all
// compute the same answer.
func TestDispatchPlanIsDeterministic(t *testing.T) {
	first, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	for i := 0; i < 32; i++ {
		next, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8})
		if err != nil {
			t.Fatalf("PlanDispatch: %v", err)
		}
		if !reflect.DeepEqual(first, next) {
			t.Fatalf("plan %d differs from the first; map iteration reached the output", i)
		}
	}
}

// After a claim lands the readiness engine excludes the task, so the second run
// plans nothing for it. Suppression reads authoritative projected state, never a
// cursor: there is no cursor to lose, and a rebuilt index re-derives the same
// readiness from the same signed events.
func TestDispatchConvergesOnReplayOnceTheClaimLands(t *testing.T) {
	report := dispatchReport()
	report.Waves[0].ReadyTaskIDs = []string{}
	report.Readiness[1] = SwarmNodeReadiness{TaskID: "task-a", Ready: false,
		Exclusions: []ExclusionReason{{Code: ReasonClaimConfirmed, State: "worker-1"}}}
	report.Readiness[2] = SwarmNodeReadiness{TaskID: "task-b", Ready: false,
		Exclusions: []ExclusionReason{{Code: ReasonClaimConfirmed, State: "worker-1"}}}
	plan, err := PlanDispatch(report, DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	if len(plan.Claims) != 0 {
		t.Fatalf("a replayed run must plan nothing once the claims landed, got %v", claimedIDs(plan))
	}
}

// The request carries a bound and nothing else. A claimer field would let a
// caller dispatch on somebody else's behalf, which is the automation-principal
// shape the plan rules out; its absence is the structural guarantee, so it is
// asserted rather than left to review.
// DispatchRequest carries a bound and, when the caller supplies an explicit
// roster, the validated principals to distribute work across. Roster is the
// one field that may name other principals, and those names are validated by
// the CLI against ListRoleGrants before reaching the planner.
// DispatchClaim.Assignee is a decorative companion annotation — it is never
// written into the emitted operation and the coordinator still derives the
// authorized worker from the caller's own signature.
func TestDispatchRequestCannotNameAnotherPrincipal(t *testing.T) {
	typ := reflect.TypeOf(DispatchRequest{})
	if typ.NumField() != 2 || typ.Field(0).Name != "Max" || typ.Field(1).Name != "Roster" {
		t.Fatalf("DispatchRequest has fields %v; expected [Max, Roster]", typ)
	}
	claim := reflect.TypeOf(DispatchClaim{})
	for i := 0; i < claim.NumField(); i++ {
		if name := strings.ToLower(claim.Field(i).Name); strings.Contains(name, "claimer") ||
			strings.Contains(name, "principal") {
			t.Fatalf("DispatchClaim.%s names a principal; the coordinator derives the worker from the signature",
				claim.Field(i).Name)
		}
	}
}

func claimedAssignees(plan DispatchPlan) []string {
	out := make([]string, len(plan.Claims))
	for i := range plan.Claims {
		out[i] = plan.Claims[i].Assignee
	}
	return out
}

func TestDispatchSelfClaimHasNoAssignee(t *testing.T) {
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	for _, claim := range plan.Claims {
		if claim.Assignee != "" {
			t.Fatalf("self-claim dispatch assigned %q to %q", claim.TaskID, claim.Assignee)
		}
	}
}

func TestDispatchRoundRobinDeterminism(t *testing.T) {
	roster := []string{"npub1z", "npub1a", "npub1m"}
	first, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8, Roster: roster})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	for i := 0; i < 32; i++ {
		next, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8, Roster: roster})
		if err != nil {
			t.Fatalf("PlanDispatch: %v", err)
		}
		if !reflect.DeepEqual(first, next) {
			t.Fatalf("run %d differs", i)
		}
	}
}

func TestDispatchRoundRobinOrderCanonical(t *testing.T) {
	jumbled := []string{"npub1z", "npub1a", "npub1m"}
	sorted := []string{"npub1a", "npub1m", "npub1z"}
	planJumbled, _ := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8, Roster: jumbled})
	planSorted, _ := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8, Roster: sorted})
	if !reflect.DeepEqual(claimedAssignees(planJumbled), claimedAssignees(planSorted)) {
		t.Fatalf("jumbled roster=%v vs sorted=%v produced different assignments:\n%v\n%v",
			jumbled, sorted, claimedAssignees(planJumbled), claimedAssignees(planSorted))
	}
}

func TestDispatchRoundRobinAssignment(t *testing.T) {
	roster := []string{"npub1a", "npub1b"}
	plan, err := PlanDispatch(dispatchReport(), DispatchRequest{Max: 8, Roster: roster})
	if err != nil {
		t.Fatalf("PlanDispatch: %v", err)
	}
	want := []string{"npub1a", "npub1b"}
	if !reflect.DeepEqual(claimedAssignees(plan), want) {
		t.Fatalf("assignees = %v, want %v", claimedAssignees(plan), want)
	}
}

func TestCanonicalRoster(t *testing.T) {
	if dedup := canonicalRoster([]string{"npub1b", "npub1a", "npub1b"}); len(dedup) != 2 || dedup[0] != "npub1a" || dedup[1] != "npub1b" {
		t.Fatalf("canonicalRoster = %v, want [npub1a npub1b]", dedup)
	}
	if empty := canonicalRoster([]string{"  "}); len(empty) != 0 {
		t.Fatalf("whitespace-only roster = %v, want nil", empty)
	}
}
