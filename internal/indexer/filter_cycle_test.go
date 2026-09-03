package indexer

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// A cycle is anchored at whichever scope it is planned in, exactly as a workflow
// configuration is. Both anchors must therefore be asked for: a repository cycle
// is reachable by a fresh workspace immediately, and a team cycle only through
// the discovered-team round. Asking at one anchor only would mean a relay
// holding the other family's cycles matches nothing, and every schedule built
// from that workspace would silently omit them.
func TestCycleEntitiesAreFetchedAtBothAnchors(t *testing.T) {
	scopes := EntityScopes{Organizations: []string{ruleOrganization(t)}, Teams: []string{ruleTeam(t)}}
	plan, err := EntityQueryPlan(testRepository, scopes, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	anchors := map[string]bool{}
	for _, set := range plan {
		for _, filter := range set.Filters {
			addresses := filter.Tags[protocol.TagAddress]
			if len(addresses) != 1 {
				t.Fatalf("plan entry names %d scopes, want exactly 1", len(addresses))
			}
			for _, topic := range filter.Tags[protocol.TagTopic] {
				if topic != protocol.EntityCycle.Topic() {
					continue
				}
				if len(filter.Kinds) != 1 || int(filter.Kinds[0]) != protocol.KindCollaborationEntity {
					t.Fatalf("cycle filter kinds = %v, want only %d", filter.Kinds, protocol.KindCollaborationEntity)
				}
				anchors[ruleAnchorFamily(t, addresses[0], scopes)] = true
			}
		}
	}
	for _, anchor := range []string{"repository", "team"} {
		if !anchors[anchor] {
			t.Errorf("cycle entities are never fetched at their %s anchor", anchor)
		}
	}
	if anchors["organization"] {
		t.Error("cycles are asked for at the organization anchor, which matches nothing")
	}
}

// A repository-scoped cycle must be reachable before anything has been
// discovered, so a fresh relay-direct client can read its own schedule.
func TestRepositoryCyclesAreReachableBeforeDiscovery(t *testing.T) {
	plan, err := EntityQueryPlan(testRepository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 {
		t.Fatalf("undiscovered plan has %d queries, want 1", len(plan))
	}
	for _, topic := range plan[0].Filters[0].Tags[protocol.TagTopic] {
		if topic == protocol.EntityCycle.Topic() {
			return
		}
	}
	t.Fatal("the undiscovered plan omits cycles, so a repository schedule is unreadable until a team is discovered")
}
