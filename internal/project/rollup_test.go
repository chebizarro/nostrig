package project

import (
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// This is the item's acceptance criterion: one task in two projects, one
// project nested beneath another, deterministic direct and recursive rollups,
// and a removal that affects only the project it names.
// settled builds a task whose projection evidence is complete. Completeness is
// stated rather than defaulted: an unset value means "unknown", and a rollup
// that treated unknown as settled would be the exact silence these gaps exist
// to prevent.
func settled(id string, category protocol.StatusCategory) GraphTask {
	return GraphTask{TaskID: id, StatusCategory: category, Completeness: indexstore.CompletenessComplete}
}

func TestRollupDeduplicatesSharedTasksAcrossNesting(t *testing.T) {
	f := newGraphFixture(t)
	parent := f.coordinate(t, protocol.ProjectVariantProject, "parent")
	child := f.coordinate(t, protocol.ProjectVariantProject, "child")
	sibling := f.coordinate(t, protocol.ProjectVariantProject, "sibling")

	// shared belongs to both the parent and its child; a recursive rollup must
	// count it once or it would report progress over work that does not exist.
	membership := []GraphTaskMembership{
		{Task: settled("shared", protocol.StatusCompleted), Projects: []string{parent, child}},
		{Task: settled("child-only", protocol.StatusStarted), Projects: []string{child}},
		{Task: settled("sibling-only", protocol.StatusStarted), Projects: []string{sibling}},
	}
	specs := []projectSpec{
		{id: "parent", rollup: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive}},
		{id: "child", parent: parent},
		{id: "sibling"},
	}
	snapshot := BuildGraph(f.input(t, specs, membership))
	if !snapshot.Proof.Authoritative {
		t.Fatalf("snapshot is not authoritative: %#v", snapshot.Gaps)
	}

	recursive := ComputeRollup(snapshot, parent)
	if !reflect.DeepEqual(recursive.IncludedTaskIDs, []string{"child-only", "shared"}) {
		t.Fatalf("recursive tasks = %v", recursive.IncludedTaskIDs)
	}
	if recursive.Tasks.TotalCount != 2 || recursive.Tasks.CompletedNumerator != 1 || recursive.Tasks.ActionableDenominator != 2 {
		t.Fatalf("recursive task rollup = %#v", recursive.Tasks)
	}
	if recursive.Tasks.ProgressPPM != 500_000 {
		t.Fatalf("recursive progress = %d ppm", recursive.Tasks.ProgressPPM)
	}
	// Task and subproject progress are reported apart; blending them would
	// count the child's finished work twice.
	if recursive.Subprojects.TotalCount != 1 || recursive.Subprojects.DirectCount != 1 {
		t.Fatalf("recursive subproject rollup = %#v", recursive.Subprojects)
	}
	if !recursive.Proof.Authoritative {
		t.Fatalf("recursive rollup is not authoritative: %#v", recursive.Gaps)
	}

	// A direct-only policy still descends one level, so the numbers agree here;
	// a none policy counts only the root's own tasks.
	noneSpecs := append([]projectSpec(nil), specs...)
	noneSpecs[0].rollup = protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupNone}
	shallow := ComputeRollup(BuildGraph(f.input(t, noneSpecs, membership)), parent)
	if !reflect.DeepEqual(shallow.IncludedTaskIDs, []string{"shared"}) {
		t.Fatalf("none-policy tasks = %v", shallow.IncludedTaskIDs)
	}
	if shallow.Subprojects.TotalCount != 0 {
		t.Fatalf("a none policy counted subprojects: %#v", shallow.Subprojects)
	}

	// Removing the shared task from the child alone leaves the sibling and the
	// parent's own membership untouched.
	withoutChildMembership := []GraphTaskMembership{
		{Task: settled("shared", protocol.StatusCompleted), Projects: []string{parent}},
		{Task: settled("child-only", protocol.StatusStarted), Projects: []string{child}},
		{Task: settled("sibling-only", protocol.StatusStarted), Projects: []string{sibling}},
	}
	after := BuildGraph(f.input(t, specs, withoutChildMembership))
	if got := ComputeRollup(after, sibling); !reflect.DeepEqual(got.IncludedTaskIDs, []string{"sibling-only"}) {
		t.Fatalf("removing a membership changed another project: %v", got.IncludedTaskIDs)
	}
	if got := ComputeRollup(after, child); !reflect.DeepEqual(got.IncludedTaskIDs, []string{"child-only"}) {
		t.Fatalf("child rollup = %v", got.IncludedTaskIDs)
	}
}

// Deleted, archived, and canceled tasks leave the actionable denominator: none
// of them is work anyone can still do, so counting them would make a project
// look less finished the more work it abandoned.
func TestRollupExcludesAbandonedWorkFromTheDenominator(t *testing.T) {
	f := newGraphFixture(t)
	root := f.coordinate(t, protocol.ProjectVariantProject, "roadmap")
	snapshot := BuildGraph(f.input(t, []projectSpec{{id: "roadmap"}}, []GraphTaskMembership{
		{Task: settled("done", protocol.StatusCompleted), Projects: []string{root}},
		{Task: settled("open", protocol.StatusStarted), Projects: []string{root}},
		{Task: settled("canceled", protocol.StatusCanceled), Projects: []string{root}},
		{Task: GraphTask{TaskID: "deleted", StatusCategory: protocol.StatusStarted, Deleted: true, Completeness: indexstore.CompletenessComplete}, Projects: []string{root}},
		{Task: GraphTask{TaskID: "archived", StatusCategory: protocol.StatusStarted, Archived: true, Completeness: indexstore.CompletenessComplete}, Projects: []string{root}},
	}))
	rollup := ComputeRollup(snapshot, root)
	if rollup.Tasks.TotalCount != 5 {
		t.Fatalf("total = %d", rollup.Tasks.TotalCount)
	}
	if rollup.Tasks.ActionableDenominator != 2 || rollup.Tasks.CompletedNumerator != 1 {
		t.Fatalf("denominator = %#v", rollup.Tasks)
	}
	if rollup.Tasks.DeletedCount != 1 || rollup.Tasks.ArchivedCount != 1 || rollup.Tasks.CanceledCount != 1 {
		t.Fatalf("counters = %#v", rollup.Tasks)
	}
	if rollup.Tasks.ProgressPPM != 500_000 {
		t.Fatalf("progress = %d ppm", rollup.Tasks.ProgressPPM)
	}
}

// Archived subprojects are excluded unless the policy admits them, and a policy
// that admits them changes only the subproject half.
func TestRollupHonoursTheArchivedSubprojectPolicy(t *testing.T) {
	f := newGraphFixture(t)
	parent := f.coordinate(t, protocol.ProjectVariantProject, "parent")
	specs := []projectSpec{
		{id: "parent", rollup: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive}},
		{id: "live", parent: parent},
		{id: "retired", parent: parent, archived: true},
	}
	excluded := ComputeRollup(BuildGraph(f.input(t, specs, nil)), parent)
	if excluded.Subprojects.TotalCount != 1 {
		t.Fatalf("archived subproject was counted: %#v", excluded.Subprojects)
	}

	specs[0].rollup = protocol.ProjectRollupPolicy{
		IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive, IncludeArchivedSubprojects: true,
	}
	included := ComputeRollup(BuildGraph(f.input(t, specs, nil)), parent)
	if included.Subprojects.TotalCount != 2 || included.Subprojects.ArchivedCount != 1 {
		t.Fatalf("archived subproject was excluded: %#v", included.Subprojects)
	}
	// An archived subproject is not outstanding work, so it stays out of the
	// denominator even when it is counted.
	if included.Subprojects.ActionableDenominator != 1 {
		t.Fatalf("archived subproject entered the denominator: %#v", included.Subprojects)
	}
}

// A rollup rooted at a project nobody projected, or computed over a graph with
// a gap, is never authoritative.
func TestRollupIsNonAuthoritativeOverIncompleteEvidence(t *testing.T) {
	f := newGraphFixture(t)
	absent, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "absent")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BuildGraph(f.input(t, []projectSpec{{id: "roadmap"}}, nil))
	missing := ComputeRollup(snapshot, absent)
	if missing.Proof.Authoritative || missing.Proof.Reason != ReasonProjectAbsent {
		t.Fatalf("missing root = %#v", missing.Proof)
	}

	root := f.coordinate(t, protocol.ProjectVariantProject, "roadmap")
	qualified := BuildGraph(f.input(t, []projectSpec{{id: "roadmap"}}, []GraphTaskMembership{
		{Task: GraphTask{TaskID: "pending", Completeness: indexstore.CompletenessPendingParents}, Projects: []string{root}},
	}))
	rollup := ComputeRollup(qualified, root)
	if rollup.Proof.Authoritative {
		t.Fatalf("a counted task with unsettled evidence left the rollup authoritative: %#v", rollup.Gaps)
	}
}
