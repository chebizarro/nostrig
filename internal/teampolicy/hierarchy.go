package teampolicy

import (
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// HierarchyView is the minimum organization/team state a depth or ancestry
// question needs. It is satisfied by a store snapshot and by a test fixture.
type HierarchyView struct {
	Organizations map[string]protocol.OrganizationTeamV1
	Teams         map[string]protocol.OrganizationTeamV1
}

// NewHierarchyView indexes a team-policy snapshot by coordinate.
func NewHierarchyView(snapshot indexstore.TeamPolicySnapshot) HierarchyView {
	view := HierarchyView{
		Organizations: make(map[string]protocol.OrganizationTeamV1, len(snapshot.Organizations)),
		Teams:         make(map[string]protocol.OrganizationTeamV1, len(snapshot.Teams)),
	}
	for _, record := range snapshot.Organizations {
		view.Organizations[record.Key.Coordinate] = record.Organization
	}
	for _, record := range snapshot.Teams {
		view.Teams[record.Key.Coordinate] = record.Team
	}
	return view
}

// HierarchyResult reports one team's resolved place in its organization.
type HierarchyResult struct {
	Depth     int
	Ancestors []string
	Reason    indexstore.ReasonCode
	Detail    string
}

// Resolve walks a team's ancestry to its organization root. A missing ancestor
// is unresolved rather than a denial: the caller must not treat an unobserved
// parent as an absent one.
//
// The walk is bounded twice — by a visited set and by the frozen depth limit —
// so a parent cycle terminates instead of exhausting the stack.
func (v HierarchyView) Resolve(teamCoordinate string) HierarchyResult {
	team, ok := v.Teams[teamCoordinate]
	if !ok {
		return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyUnresolved, Detail: "team is not projected"}
	}
	visited := map[string]bool{teamCoordinate: true}
	ancestors := []string{}
	current := team
	for depth := 1; depth <= protocol.MaxTeamHierarchyDepth; depth++ {
		if current.Parent == current.Organization {
			organization, ok := v.Organizations[current.Organization]
			if !ok {
				return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyUnresolved, Detail: "owning organization is not projected"}
			}
			if organization.AuthorityRepository != current.AuthorityRepository {
				return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyUnresolved, Detail: "team and organization disagree on the anchor repository"}
			}
			return HierarchyResult{Depth: depth, Ancestors: append(ancestors, current.Organization)}
		}
		if visited[current.Parent] {
			return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyCycle, Detail: fmt.Sprintf("team %s is its own ancestor", current.Parent)}
		}
		parent, ok := v.Teams[current.Parent]
		if !ok {
			return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyUnresolved, Detail: "parent team is not projected"}
		}
		if parent.Organization != current.Organization {
			return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyUnresolved, Detail: "parent team belongs to another organization"}
		}
		visited[current.Parent] = true
		ancestors = append(ancestors, current.Parent)
		current = parent
	}
	return HierarchyResult{Reason: indexstore.ReasonTeamHierarchyDepth, Detail: fmt.Sprintf("team ancestry exceeds %d levels", protocol.MaxTeamHierarchyDepth)}
}
