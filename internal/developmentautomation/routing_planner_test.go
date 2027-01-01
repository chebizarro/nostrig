package developmentautomation

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func routingSnapshotFixture(t *testing.T) RoutingPlanningSnapshot {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "platform")
	if err != nil {
		t.Fatal(err)
	}
	intakeD, _ := protocol.EntityDValue(protocol.EntityIntake, repository, strings.Repeat("1", 64))
	coordinate := "30910:" + owner + ":" + intakeD
	customerCoordinate, err := protocol.CustomerCoordinate(owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	rules := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		Rules: []protocol.RoutingRuleV1{{
			ID: "strategic", Match: protocol.RoutingMatchV1{Tier: "strategic"},
			Route: protocol.RoutingRouteV1{Queue: "platform", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerTeam, Team: team},
		}},
	}
	canonicalRules, err := protocol.CanonicalRoutingRulesV1(rules)
	if err != nil {
		t.Fatal(err)
	}
	return RoutingPlanningSnapshot{
		Complete: true, Generation: "generation", Repository: repository,
		RulesFound:   true,
		Rules:        indexstore.RoutingRulesRecord{Repository: repository, RoutingRules: canonicalRules, EventID: strings.Repeat("c", 64), Completeness: indexstore.CompletenessComplete},
		RequestFound: true,
		Request: indexstore.IntakeTriageRecord{
			Coordinate: coordinate, HasRequest: true, CurrentEventID: strings.Repeat("d", 64),
			SubmittedAt: 100, Disposition: protocol.IntakeDispositionAdmitted,
			DispositionEventID: strings.Repeat("e", 64), State: protocol.IntakeStateNew,
			ObservedFrontier: []string{strings.Repeat("f", 64)},
		},
		RequestSource: protocol.IntakeSourceSelfService,
		Customers: []indexstore.CustomerRecord{{
			Coordinate: customerCoordinate, EventID: strings.Repeat("9", 64),
			Customer: protocol.CustomerV1{ID: "acme", Tier: "strategic"},
		}},
		Teams:            map[string]bool{team: true},
		ActivePrincipals: map[string]bool{},
		Evidence: RepositoryEvidence{Complete: true, Repository: repository, GrantState: "ACTIVE",
			GrantMethods: []string{"triage/route"}, PolicyEventID: strings.Repeat("b", 64)},
		ConfiguredGrantReference: "grant",
	}
}

func TestRoutingPlannerRoutesFirstMatchWithExactPins(t *testing.T) {
	ctx := context.Background()
	snapshot := routingSnapshotFixture(t)
	decision, err := PlanIntakeRouting(ctx, snapshot)
	if err != nil || decision.Action == nil {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	action := decision.Action
	if action.Method != "triage/route" || action.CLIOperation != "triage-route" || action.Routing == nil {
		t.Fatalf("action=%#v", action)
	}
	routing := action.Routing
	if routing.RuleID != "strategic" || routing.Queue != "platform" || routing.Reason != "owned-elsewhere" ||
		routing.RulesEventID != snapshot.Rules.EventID || routing.IntakeEventID != snapshot.Request.CurrentEventID ||
		routing.CustomerEventID != snapshot.Customers[0].EventID ||
		routing.FrontierDigest != protocol.FrontierDigest(snapshot.Request.ObservedFrontier) {
		t.Fatalf("routing=%#v", routing)
	}
	if err := validateRoutingAction(*action); err != nil {
		t.Fatalf("journal validation refused the planned route: %v", err)
	}

	// The action key is the frozen idempotency tuple: rule revision, request,
	// admission revision, customer revision. Each component changing changes it.
	baseline := action.ActionKey
	for name, mutate := range map[string]func(s *RoutingPlanningSnapshot){
		"rules revision":     func(s *RoutingPlanningSnapshot) { s.Rules.EventID = strings.Repeat("7", 64) },
		"request revision":   func(s *RoutingPlanningSnapshot) { s.Request.CurrentEventID = strings.Repeat("6", 64) },
		"admission revision": func(s *RoutingPlanningSnapshot) { s.Request.DispositionEventID = strings.Repeat("5", 64) },
		"customer revision":  func(s *RoutingPlanningSnapshot) { s.Customers[0].EventID = strings.Repeat("4", 64) },
	} {
		variant := routingSnapshotFixture(t)
		mutate(&variant)
		varied, err := PlanIntakeRouting(ctx, variant)
		if err != nil || varied.Action == nil {
			t.Fatalf("%s: decision=%#v err=%v", name, varied, err)
		}
		if varied.Action.ActionKey == baseline {
			t.Fatalf("%s change did not change the action key", name)
		}
	}
}

func TestRoutingPlannerSuppressions(t *testing.T) {
	ctx := context.Background()
	cases := map[SuppressionCode]func(s *RoutingPlanningSnapshot){
		SuppressionRoutingAlreadyDecided: func(s *RoutingPlanningSnapshot) {
			s.Request.State = protocol.IntakeStateRouted
			s.Request.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "manual"}
		},
		SuppressionRoutingIneligible: func(s *RoutingPlanningSnapshot) {
			s.Request.Disposition = protocol.IntakeDispositionQuarantined
		},
		SuppressionRoutingCustomerUnlinked: func(s *RoutingPlanningSnapshot) { s.Customers = nil },
		SuppressionRoutingNoRule: func(s *RoutingPlanningSnapshot) {
			s.Customers[0].Customer.Tier = "standard"
		},
		SuppressionRoutingTargetInvalid: func(s *RoutingPlanningSnapshot) { s.Teams = map[string]bool{} },
		SuppressionGrantIneligible: func(s *RoutingPlanningSnapshot) {
			s.Evidence.GrantMethods = []string{"task/close"}
		},
		SuppressionRoutingIncomplete: func(s *RoutingPlanningSnapshot) { s.RequestFound = false },
	}
	for want, mutate := range cases {
		snapshot := routingSnapshotFixture(t)
		mutate(&snapshot)
		decision, err := PlanIntakeRouting(ctx, snapshot)
		if err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		if decision.Action != nil || decision.Suppression != want {
			t.Fatalf("want %s got %#v", want, decision)
		}
	}
	// An archived customer does not route; a second unarchived link does.
	archivedOnly := routingSnapshotFixture(t)
	archivedAt := int64(200)
	archivedOnly.Customers[0].Customer.ArchivedAt = &archivedAt
	decision, err := PlanIntakeRouting(ctx, archivedOnly)
	if err != nil || decision.Suppression != SuppressionRoutingCustomerUnlinked {
		t.Fatalf("archived customer routed: %#v err=%v", decision, err)
	}
}
