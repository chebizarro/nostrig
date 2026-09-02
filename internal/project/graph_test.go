package project

import (
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type graphFixture struct {
	owner       string
	repository  string
	other       string
	policy      string
	policyEvent string
	team        string
}

func newGraphFixture(t *testing.T) graphFixture {
	t.Helper()
	f := graphFixture{owner: strings.Repeat("a", 64), policyEvent: strings.Repeat("c", 64)}
	f.repository = "30617:" + f.owner + ":manifest"
	f.other = "30617:" + f.owner + ":other"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f graphFixture) coordinate(t *testing.T, variant protocol.ProjectVariant, id string) string {
	t.Helper()
	entityType, _ := variant.EntityType()
	coordinate, err := protocol.ProjectCoordinate(entityType, f.owner, f.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

type projectSpec struct {
	id        string
	variant   protocol.ProjectVariant
	parent    string
	dependsOn []string
	status    protocol.ProjectStatus
	team      string
	rank      int64
	archived  bool
	rollup    protocol.ProjectRollupPolicy
}

func (f graphFixture) record(t *testing.T, spec projectSpec) indexstore.ProjectRecord {
	t.Helper()
	variant := spec.variant
	if variant == "" {
		variant = protocol.ProjectVariantProject
	}
	status := spec.status
	if status == "" {
		status = protocol.ProjectStatusInProgress
	}
	rollup := spec.rollup
	if rollup.Subprojects == "" {
		rollup = protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive}
	}
	payload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: spec.id,
		ProjectCoordinate: f.coordinate(t, variant, spec.id), Repository: f.repository, Team: spec.team,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "Project " + spec.id, Owner: f.owner,
		Status: status, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		Parent: spec.parent, DependsOn: append([]string(nil), spec.dependsOn...),
		RollupPolicy: rollup, RoadmapRank: spec.rank,
	}
	if status == protocol.ProjectStatusCompleted {
		completed := int64(1_700_000_400)
		payload.CompletedAt = &completed
	}
	if spec.archived {
		archived := int64(1_700_000_500)
		payload.ArchivedAt = &archived
	}
	key, err := indexstore.ProjectKeyForCoordinate(payload.ProjectCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
		Key: key, ProjectionGeneration: "live-v1", Project: payload,
		EventID: strings.Repeat("1", 64), Author: f.owner, CreatedAt: 1_700_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f graphFixture) input(t *testing.T, specs []projectSpec, tasks []GraphTaskMembership) GraphInput {
	t.Helper()
	input := GraphInput{Repository: f.repository, Generation: "live-v1", Tasks: tasks}
	for _, spec := range specs {
		input.Projects = append(input.Projects, f.record(t, spec))
	}
	return input
}

func gapReasons(snapshot GraphSnapshot) map[indexstore.ReasonCode]int {
	out := map[indexstore.ReasonCode]int{}
	for _, gap := range snapshot.Gaps {
		out[gap.Reason]++
	}
	return out
}

// The two variant rules the coordinate namespace could not decide are enforced
// here, where the parent's projected variant is known. A milestone is published
// under the project namespace, so no coordinate could ever have ruled one out.
func TestBuildGraphEnforcesTheVariantParentRules(t *testing.T) {
	f := newGraphFixture(t)
	milestone := f.coordinate(t, protocol.ProjectVariantMilestone, "beta")
	root := f.coordinate(t, protocol.ProjectVariantProject, "roadmap")
	initiative := f.coordinate(t, protocol.ProjectVariantInitiative, "north-star")

	snapshot := BuildGraph(f.input(t, []projectSpec{
		{id: "roadmap"},
		{id: "beta", variant: protocol.ProjectVariantMilestone, parent: root},
		// A project parented by a milestone: refused only here.
		{id: "under-milestone", parent: milestone},
		{id: "north-star", variant: protocol.ProjectVariantInitiative},
		// An initiative parented by a project: the contract refuses this from
		// the coordinate, so it never reaches the graph. A project parented by
		// an initiative is legal.
		{id: "sponsored", parent: initiative},
	}, nil))

	if children := snapshot.Children[root]; len(children) != 1 || children[0] != f.coordinate(t, protocol.ProjectVariantMilestone, "beta") {
		t.Fatalf("root children = %v", children)
	}
	if children := snapshot.Children[milestone]; len(children) != 0 {
		t.Fatalf("a milestone gained children: %v", children)
	}
	if children := snapshot.Children[initiative]; len(children) != 1 {
		t.Fatalf("an initiative could not parent a project: %v", children)
	}
	if gapReasons(snapshot)[ReasonProjectHierarchyInvalidParent] != 1 {
		t.Fatalf("gaps = %#v", snapshot.Gaps)
	}
	if snapshot.Proof.Authoritative {
		t.Fatal("a refused parent edge left the graph authoritative")
	}
}

// Missing nodes qualify rather than disappear: an edge silently dropped would
// make a project look like a root, and no reader could tell that from a project
// that genuinely has no parent.
func TestBuildGraphQualifiesMissingNodesAndForeignReferences(t *testing.T) {
	f := newGraphFixture(t)
	absent, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "absent")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BuildGraph(f.input(t, []projectSpec{
		{id: "roadmap", parent: absent},
		{id: "waiting", dependsOn: []string{absent}},
	}, nil))

	reasons := gapReasons(snapshot)
	if reasons[ReasonProjectHierarchyUnresolved] != 1 || reasons[ReasonProjectDependencyUnresolved] != 1 {
		t.Fatalf("gaps = %#v", snapshot.Gaps)
	}
	if snapshot.Proof.Authoritative {
		t.Fatal("a missing node left the graph authoritative")
	}
	if len(snapshot.Children[absent]) != 0 {
		t.Fatal("a missing parent gained a child")
	}
}

// The parent and dependency graphs are checked separately, so a cycle in one is
// never reported as a cycle in the other.
func TestBuildGraphDetectsEachCycleSeparately(t *testing.T) {
	f := newGraphFixture(t)
	alpha := f.coordinate(t, protocol.ProjectVariantProject, "alpha")
	bravo := f.coordinate(t, protocol.ProjectVariantProject, "bravo")

	parentCycle := BuildGraph(f.input(t, []projectSpec{
		{id: "alpha", parent: bravo},
		{id: "bravo", parent: alpha},
	}, nil))
	reasons := gapReasons(parentCycle)
	if reasons[ReasonProjectHierarchyCycle] != 1 || reasons[ReasonProjectDependencyCycle] != 0 {
		t.Fatalf("parent cycle gaps = %#v", parentCycle.Gaps)
	}

	dependencyCycle := BuildGraph(f.input(t, []projectSpec{
		{id: "alpha", dependsOn: []string{bravo}},
		{id: "bravo", dependsOn: []string{alpha}},
	}, nil))
	reasons = gapReasons(dependencyCycle)
	if reasons[ReasonProjectDependencyCycle] != 1 || reasons[ReasonProjectHierarchyCycle] != 0 {
		t.Fatalf("dependency cycle gaps = %#v", dependencyCycle.Gaps)
	}
}

// Blocking is derived from depends_on rather than stored, so the forward and
// reverse views cannot fall out of step.
func TestReverseDependenciesAreDerived(t *testing.T) {
	f := newGraphFixture(t)
	platform := f.coordinate(t, protocol.ProjectVariantProject, "platform")
	snapshot := BuildGraph(f.input(t, []projectSpec{
		{id: "platform"},
		{id: "alpha", dependsOn: []string{platform}},
		{id: "bravo", dependsOn: []string{platform}},
	}, nil))

	blocked := snapshot.ReverseDependencies(platform)
	want := []string{
		f.coordinate(t, protocol.ProjectVariantProject, "alpha"),
		f.coordinate(t, protocol.ProjectVariantProject, "bravo"),
	}
	if !reflect.DeepEqual(blocked, want) {
		t.Fatalf("blocking = %v, want %v", blocked, want)
	}
	if len(snapshot.ReverseDependencies(want[0])) != 0 {
		t.Fatal("a project that blocks nothing reported blockers")
	}
}

// A parent chain deeper than the bound is a terminal qualified result, not a
// truncated one: a partially walked ancestry is not an ancestry.
func TestBuildGraphRefusesAnOverDeepParentChain(t *testing.T) {
	f := newGraphFixture(t)
	specs := []projectSpec{{id: "p0"}}
	for index := 1; index <= MaxGraphDepth+2; index++ {
		specs = append(specs, projectSpec{
			id:     idFor(index),
			parent: f.coordinate(t, protocol.ProjectVariantProject, idFor(index-1)),
		})
	}
	snapshot := BuildGraph(f.input(t, specs, nil))
	if gapReasons(snapshot)[ReasonProjectHierarchyDepth] == 0 {
		t.Fatalf("gaps = %#v", snapshot.Gaps)
	}
	if snapshot.Proof.Authoritative {
		t.Fatal("an over-deep chain left the graph authoritative")
	}
}

func idFor(index int) string {
	return "p" + string(rune('0'+index/10)) + string(rune('0'+index%10))
}

// A repository with more projects than one graph supports has no authoritative
// partial answer, so the whole result is terminal.
func TestBuildGraphRefusesTooManyNodes(t *testing.T) {
	input := GraphInput{Repository: "30617:" + strings.Repeat("a", 64) + ":manifest"}
	input.Projects = make([]indexstore.ProjectRecord, MaxGraphNodes+1)
	snapshot := BuildGraph(input)
	if snapshot.Proof.Reason != ReasonProjectGraphNodeLimit || snapshot.Proof.Authoritative {
		t.Fatalf("proof = %#v", snapshot.Proof)
	}
	if len(snapshot.Nodes) != 0 {
		t.Fatal("an overflowing graph still produced nodes")
	}
}

// Coverage that has not settled qualifies the whole snapshot: membership read
// from an incompletely fetched repository is a rollup over work nobody proved
// they had all of.
func TestBuildGraphPropagatesCoverageAndTaskLimits(t *testing.T) {
	f := newGraphFixture(t)
	input := f.input(t, []projectSpec{{id: "roadmap"}}, nil)
	input.CoverageIncomplete = true
	input.CoverageReason = indexstore.ReasonSubscriptionLost
	snapshot := BuildGraph(input)
	if snapshot.Proof.Authoritative || gapReasons(snapshot)[indexstore.ReasonSubscriptionLost] != 1 {
		t.Fatalf("gaps = %#v proof = %#v", snapshot.Gaps, snapshot.Proof)
	}

	truncated := f.input(t, []projectSpec{{id: "roadmap"}}, nil)
	truncated.Truncated, truncated.TruncatedDetail = true, "bound hit"
	if BuildGraph(truncated).Proof.Authoritative {
		t.Fatal("a truncated membership read left the graph authoritative")
	}
}

// A task naming a project this workspace has not observed is a gap, not a
// silent omission from the rollup.
func TestBuildGraphRecordsMembershipAndUnknownProjects(t *testing.T) {
	f := newGraphFixture(t)
	roadmap := f.coordinate(t, protocol.ProjectVariantProject, "roadmap")
	absent, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "absent")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BuildGraph(f.input(t, []projectSpec{{id: "roadmap"}}, []GraphTaskMembership{
		{Task: GraphTask{TaskID: "task-2", StatusCategory: protocol.StatusStarted, Completeness: indexstore.CompletenessComplete}, Projects: []string{roadmap}},
		{Task: GraphTask{TaskID: "task-1", StatusCategory: protocol.StatusCompleted, Completeness: indexstore.CompletenessComplete}, Projects: []string{roadmap}},
		{Task: GraphTask{TaskID: "task-3", Completeness: indexstore.CompletenessComplete}, Projects: []string{absent}},
	}))
	members := snapshot.Members[roadmap]
	if len(members) != 2 || members[0].TaskID != "task-1" || members[1].TaskID != "task-2" {
		t.Fatalf("members = %#v", members)
	}
	if gapReasons(snapshot)[ReasonProjectAbsent] != 1 {
		t.Fatalf("gaps = %#v", snapshot.Gaps)
	}
}
