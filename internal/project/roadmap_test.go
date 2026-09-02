package project

import (
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func coordinates(entries []RoadmapEntry) []string {
	out := make([]string, len(entries))
	for index, entry := range entries {
		out[index] = entry.Coordinate
	}
	return out
}

// Roadmap order is (scope, rank, coordinate). Rank collisions are legal --
// ranks are chosen by callers, not allocated -- so the coordinate is the final
// tiebreak, which is what lets two readers agree with no allocator.
func TestListRoadmapOrdersByScopeRankThenCoordinate(t *testing.T) {
	f := newGraphFixture(t)
	snapshot := BuildGraph(f.input(t, []projectSpec{
		{id: "bravo", rank: 100},
		{id: "alpha", rank: 100},
		{id: "first", rank: 10},
		{id: "teamed", rank: 5, team: f.team},
	}, nil))

	result := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository})
	// The repository scope sorts before the team coordinate string, and within
	// each scope rank leads; equal ranks fall back to the coordinate.
	want := []string{
		f.coordinate(t, protocol.ProjectVariantProject, "first"),
		f.coordinate(t, protocol.ProjectVariantProject, "alpha"),
		f.coordinate(t, protocol.ProjectVariantProject, "bravo"),
		f.coordinate(t, protocol.ProjectVariantProject, "teamed"),
	}
	if got := coordinates(result.Entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v\nwant %v", got, want)
	}
	if result.Entries[0].Scope != f.repository || result.Entries[3].Scope != f.team {
		t.Fatalf("scopes = %q %q", result.Entries[0].Scope, result.Entries[3].Scope)
	}

	// Re-ordering the input must not re-order the output: a roadmap read twice
	// is the same roadmap.
	reversed := BuildGraph(f.input(t, []projectSpec{
		{id: "teamed", rank: 5, team: f.team},
		{id: "first", rank: 10},
		{id: "alpha", rank: 100},
		{id: "bravo", rank: 100},
	}, nil))
	if got := coordinates(ListRoadmap(reversed, RoadmapQuery{Repository: f.repository}).Entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("input order changed the roadmap: %v", got)
	}
}

// A team roadmap lists only that team's scope: mixing two teams' ranks into one
// sequence would order work nobody planned together.
func TestListRoadmapFiltersScopeVariantAndArchive(t *testing.T) {
	f := newGraphFixture(t)
	snapshot := BuildGraph(f.input(t, []projectSpec{
		{id: "repo-scoped", rank: 10},
		{id: "teamed", rank: 20, team: f.team},
		{id: "north-star", variant: protocol.ProjectVariantInitiative, rank: 30},
		{id: "retired", rank: 40, archived: true},
	}, nil))

	teamOnly := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository, Team: f.team})
	if got := coordinates(teamOnly.Entries); !reflect.DeepEqual(got, []string{f.coordinate(t, protocol.ProjectVariantProject, "teamed")}) {
		t.Fatalf("team roadmap = %v", got)
	}

	initiatives := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository, Variant: protocol.ProjectVariantInitiative})
	if got := coordinates(initiatives.Entries); !reflect.DeepEqual(got, []string{f.coordinate(t, protocol.ProjectVariantInitiative, "north-star")}) {
		t.Fatalf("initiative roadmap = %v", got)
	}

	live := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository})
	if len(live.Entries) != 3 {
		t.Fatalf("archived project was listed by default: %v", coordinates(live.Entries))
	}
	all := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository, IncludeArchived: true})
	if len(all.Entries) != 4 {
		t.Fatalf("archived project stayed excluded: %v", coordinates(all.Entries))
	}
	if limited := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository, Limit: 2}); len(limited.Entries) != 2 {
		t.Fatalf("limit = %v", coordinates(limited.Entries))
	}
}

// Progress is opt-in because a rollup walks the whole membership set, and it is
// the same number ComputeRollup produces so the two surfaces cannot disagree.
func TestListRoadmapCarriesOptionalRollups(t *testing.T) {
	f := newGraphFixture(t)
	root := f.coordinate(t, protocol.ProjectVariantProject, "roadmap")
	snapshot := BuildGraph(f.input(t, []projectSpec{{id: "roadmap", rank: 1}}, []GraphTaskMembership{
		{Task: settled("done", protocol.StatusCompleted), Projects: []string{root}},
		{Task: settled("open", protocol.StatusStarted), Projects: []string{root}},
	}))

	plain := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository})
	if plain.Entries[0].Rollup != nil || plain.Entries[0].TaskProgressPPM != 0 {
		t.Fatalf("a roadmap without rollups computed one: %#v", plain.Entries[0])
	}

	withRollup := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository, IncludeRollup: true})
	entry := withRollup.Entries[0]
	if entry.Rollup == nil || entry.TaskProgressPPM != 500_000 {
		t.Fatalf("entry = %#v", entry)
	}
	if entry.TaskProgressPPM != ComputeRollup(snapshot, root).Tasks.ProgressPPM {
		t.Fatal("the roadmap and the rollup surface disagree about progress")
	}
}

// A roadmap over a graph with a gap propagates the qualification: an order
// computed from projects that may be missing is not an authoritative order.
func TestListRoadmapPropagatesGraphEvidence(t *testing.T) {
	f := newGraphFixture(t)
	absent, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "absent")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := BuildGraph(f.input(t, []projectSpec{{id: "roadmap", parent: absent}}, nil))
	result := ListRoadmap(snapshot, RoadmapQuery{Repository: f.repository})
	if result.Proof.Authoritative || len(result.Gaps) == 0 {
		t.Fatalf("proof = %#v gaps = %#v", result.Proof, result.Gaps)
	}
	if result.Entries[0].Completeness == "" {
		t.Fatal("an entry carried no completeness")
	}
}
