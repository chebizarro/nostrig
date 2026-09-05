package protocol

import (
	"strings"
	"testing"
)

func routingFixture(t *testing.T) (string, RoutingRulesV1) {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, _ := EntityDValue(EntityPolicy, repository, "current")
	organization, err := EntityCoordinate(EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := EntityCoordinate(EntityTeam, owner, organization, "platform")
	if err != nil {
		t.Fatal(err)
	}
	payload := RoutingRulesV1{
		Schema: SchemaRoutingRuleV1, Repository: repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		Rules: []RoutingRuleV1{
			{ID: "strategic-first", Match: RoutingMatchV1{Tier: "strategic"},
				Route: RoutingRouteV1{Queue: "platform", Reason: IntakeReasonOwnedElsewhere, OwnerType: RoutingOwnerTeam, Team: team}},
			{ID: "acme-direct", Disabled: true, Match: RoutingMatchV1{Customer: "acme"},
				Route: RoutingRouteV1{Queue: "acme-desk", Reason: IntakeReasonCapacity, OwnerType: RoutingOwnerPrincipal, Principal: strings.Repeat("c", 64)}},
			{ID: "catch-all", Match: RoutingMatchV1{},
				Route: RoutingRouteV1{Queue: "triage", Reason: IntakeReasonOwnedElsewhere, OwnerType: RoutingOwnerPrincipal, Principal: strings.Repeat("d", 64)}},
		},
	}
	return repository, payload
}

func TestRoutingRulesAcceptedRefusedAndOrderPreserved(t *testing.T) {
	_, payload := routingFixture(t)
	entity, err := BuildRoutingRulesEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeRoutingRules(entity)
	if err != nil || len(decoded.Rules) != 3 {
		t.Fatalf("decode = %+v err=%v", decoded, err)
	}
	// Order is meaning: the authored order survives canonicalization exactly.
	if decoded.Rules[0].ID != "strategic-first" || decoded.Rules[1].ID != "acme-direct" || decoded.Rules[2].ID != "catch-all" {
		t.Fatalf("rule order changed: %+v", decoded.Rules)
	}
	refused := []func(p RoutingRulesV1) RoutingRulesV1{
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[0].ID = p.Rules[2].ID; return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[0].Route.Queue = "Not Canonical"; return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[0].Route.Reason = IntakeReasonSpam; return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[0].Route.Principal = strings.Repeat("c", 64); return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[2].Route.Principal = ""; return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Rules[0].Match.Source = "carrier-pigeon"; return p },
		func(p RoutingRulesV1) RoutingRulesV1 { p.Schema = "manifest.routing-rule.v2"; return p },
	}
	for index, mutate := range refused {
		_, fresh := routingFixture(t)
		if _, err := CanonicalRoutingRulesV1(mutate(fresh)); err == nil {
			t.Fatalf("vector %d was accepted", index)
		}
	}
}

func TestRoutingRulesFirstEnabledMatchWins(t *testing.T) {
	_, payload := routingFixture(t)
	canonical, err := CanonicalRoutingRulesV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	// A strategic acme request matches the first rule even though the disabled
	// acme rule and the catch-all also would.
	rule, ok := MatchRoutingRule(canonical, RoutingRequestFacts{Customer: "acme", Tier: "strategic", Source: IntakeSourceSelfService})
	if !ok || rule.ID != "strategic-first" {
		t.Fatalf("match = %+v ok=%v", rule, ok)
	}
	// A standard acme request skips the DISABLED acme rule entirely — a
	// disabled rule never consumes a match — and falls to the catch-all.
	rule, ok = MatchRoutingRule(canonical, RoutingRequestFacts{Customer: "acme", Tier: "standard", Source: IntakeSourceSelfService})
	if !ok || rule.ID != "catch-all" {
		t.Fatalf("disabled skip = %+v ok=%v", rule, ok)
	}
	empty := canonical
	empty.Rules = nil
	if _, ok := MatchRoutingRule(empty, RoutingRequestFacts{Customer: "acme"}); ok {
		t.Fatal("an empty table matched")
	}
}
