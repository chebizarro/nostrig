package project

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// RoadmapQuery bounds one roadmap listing.
type RoadmapQuery struct {
	Repository string `json:"repository"`
	// Team restricts the listing to one team's roadmap scope. Empty lists every
	// scope in the repository, repository-scoped entries included.
	Team            string                  `json:"team,omitempty"`
	Variant         protocol.ProjectVariant `json:"variant,omitempty"`
	IncludeArchived bool                    `json:"include_archived,omitempty"`
	// IncludeRollup computes each entry's task progress. It is opt-in because a
	// rollup walks the whole membership set and a roadmap is often only wanted
	// for its order.
	IncludeRollup bool `json:"include_rollup,omitempty"`
	Limit         int  `json:"limit,omitempty"`
	// Coordinates narrows the listing to an explicit project set, and is only
	// consulted when VisibilityRestricted is set. The two travel together for the
	// same reason they do on ListQuery: an empty coordinate set under a
	// restriction must list NOTHING, and a nil slice alone cannot say that.
	Coordinates          []string `json:"coordinates,omitempty"`
	VisibilityRestricted bool     `json:"visibility_restricted,omitempty"`
}

// RoadmapEntry is one ordered roadmap row.
type RoadmapEntry struct {
	// Scope is the team a project is planned under, or its repository.
	Scope        string                  `json:"scope"`
	Coordinate   string                  `json:"coordinate"`
	Variant      protocol.ProjectVariant `json:"variant"`
	Name         string                  `json:"name"`
	Status       protocol.ProjectStatus  `json:"status"`
	Health       protocol.ProjectHealth  `json:"health"`
	Priority     int32                   `json:"priority"`
	RoadmapRank  int64                   `json:"roadmap_rank"`
	Parent       string                  `json:"parent,omitempty"`
	Archived     bool                    `json:"archived"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// TaskProgressPPM is present only when the query asked for rollups.
	TaskProgressPPM int32 `json:"task_progress_ppm"`
	// Rollup carries the full computation behind TaskProgressPPM.
	Rollup *RollupResult `json:"rollup,omitempty"`
}

// RoadmapResult is one ordered listing and the evidence it rests on.
type RoadmapResult struct {
	Repository string         `json:"repository"`
	Entries    []RoadmapEntry `json:"entries"`
	Proof      GraphProof     `json:"proof"`
	Gaps       []GraphGap     `json:"gaps"`
}

// ListRoadmap orders a repository's projects deterministically.
//
// The order is `(scope, roadmap_rank, coordinate)`. Rank collisions are legal
// and expected -- ranks are chosen by callers, not allocated -- so the
// coordinate is the final tiebreak, which makes two readers of one generation
// agree without any allocator or reservation.
//
// Scope comes first because a roadmap is read per team: mixing two teams'
// ranks into one sequence would order work nobody planned together.
func ListRoadmap(snapshot GraphSnapshot, query RoadmapQuery) RoadmapResult {
	result := RoadmapResult{
		Repository: snapshot.Repository, Entries: []RoadmapEntry{},
		Proof: snapshot.Proof, Gaps: append([]GraphGap(nil), snapshot.Gaps...),
	}
	for _, coordinate := range sortedNodeCoordinates(snapshot.Nodes) {
		node := snapshot.Nodes[coordinate]
		if query.Variant != "" && node.Variant != query.Variant {
			continue
		}
		if node.Project.Archived() && !query.IncludeArchived {
			continue
		}
		scope := roadmapScope(node.Project)
		if query.Team != "" && scope != query.Team {
			continue
		}
		// A caller whose authority is narrowed to named projects sees those and
		// nothing else. Without this the roadmap was the one project listing that
		// ignored project-scope narrowing entirely: a grant scoped to one project
		// could read every project's name, rank, and health from this ordering.
		if query.VisibilityRestricted && !containsCoordinate(query.Coordinates, coordinate) {
			continue
		}
		entry := RoadmapEntry{
			Scope: scope, Coordinate: coordinate, Variant: node.Variant, Name: node.Project.Name,
			Status: node.Project.Status, Health: node.Health, Priority: node.Project.Priority,
			RoadmapRank: node.Project.RoadmapRank, Parent: node.Project.Parent,
			Archived: node.Project.Archived(), Completeness: node.Completeness, Reason: node.Reason,
		}
		if query.IncludeRollup {
			rollup := ComputeRollup(snapshot, coordinate)
			entry.TaskProgressPPM = rollup.Tasks.ProgressPPM
			entry.Rollup = &rollup
		}
		result.Entries = append(result.Entries, entry)
	}
	sort.SliceStable(result.Entries, func(a, b int) bool {
		left, right := result.Entries[a], result.Entries[b]
		if left.Scope != right.Scope {
			return left.Scope < right.Scope
		}
		if left.RoadmapRank != right.RoadmapRank {
			return left.RoadmapRank < right.RoadmapRank
		}
		return left.Coordinate < right.Coordinate
	})
	if query.Limit > 0 && len(result.Entries) > query.Limit {
		result.Entries = result.Entries[:query.Limit]
	}
	return result
}

func containsCoordinate(coordinates []string, want string) bool {
	for _, coordinate := range coordinates {
		if coordinate == want {
			return true
		}
	}
	return false
}

// roadmapScope is the scope a project is planned under: its team when it names
// one, otherwise its repository.
func roadmapScope(payload protocol.ProjectV1) string {
	if payload.Team != "" {
		return payload.Team
	}
	return payload.Repository
}
