package developmentautomation_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type routingJourneyAuthorizer struct {
	applied protocol.AppliedRepositoryPolicyV1
}

func journeyAllow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a routingJourneyAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideCustomer(context.Context, indexer.AuthorizedEvent, protocol.CustomerV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideRoutingRules(context.Context, indexer.AuthorizedEvent, protocol.RoutingRulesV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return journeyAllow()
}
func (a routingJourneyAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}

// The item's acceptance journey, hermetic and relay-free: an outsider submits
// an intake request, it is admitted, an owner links it to a strategic customer
// and publishes the ordered routing table, and the established automation
// principal routes it to the configured team's queue exactly once via a
// signed, grant-attributed triage/route operation. A restart republishes the
// exact stored bytes; a manual route wins the race and suppresses the
// planner; a rule revision change re-evaluates without duplicating.
func TestRoutingJourneyRoutesOnceSurvivesRestartAndSuppressesRaces(t *testing.T) {
	ctx := context.Background()
	var ownerKey, outsiderKey gonostr.SecretKey
	ownerKey[31], outsiderKey[31] = 51, 52
	owner, outsider := ownerKey.Public().Hex(), outsiderKey.Public().Hex()
	repository := "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + owner + ":" + policyD
	policyEvent := strings.Repeat("c", 64)
	at := time.Unix(1_700_000_000, 0).UTC()

	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	index, err := indexer.New(store, routingJourneyAuthorizer{applied: applied}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "acceptance"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent := func(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
		t.Helper()
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil || result.Status != indexer.IngestApplied {
			t.Fatalf("ingest %s: status=%v err=%v", event.ID.Hex(), result.Status, err)
		}
		return event
	}

	// An outsider submits; open admission admits it.
	request, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: outsider},
		Title:     "Acme sync is slow",
	})
	if err != nil {
		t.Fatal(err)
	}
	intakeEvent, err := nostrig.BuildIntakeRequestEntityEvent(request, outsider, at)
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(intakeEvent, outsiderKey)
	coordinate, err := protocol.IntakeRequestCoordinate(outsider, repository, request.IntakeID)
	if err != nil {
		t.Fatal(err)
	}

	// The owner links a strategic customer and publishes the table + team.
	customerCoordinate, err := protocol.CustomerCoordinate(owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	customer := protocol.CustomerV1{
		Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: customerCoordinate,
		Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "strategic",
	}
	createEvent, err := nostrig.BuildCustomerEntityEvent(customer, at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(createEvent, ownerKey)
	linked := customer
	linked.Action = protocol.CustomerActionLinkRequest
	linked.PreviousEventID = createEvent.ID.Hex()
	linked.RequestLinks = []protocol.CustomerRequestLinkV1{{Kind: protocol.CustomerRequestIntake, Ref: coordinate}}
	linkEvent, err := nostrig.BuildCustomerEntityEvent(linked, at.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(linkEvent, ownerKey)

	organization := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{repository}, Policy: policy, PolicyEventID: policyEvent,
	}
	organizationEvent, err := nostrig.BuildOrganizationEntityEvent(organization, at.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(organizationEvent, ownerKey)
	organizationCoordinate, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	teamPayload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "platform", DisplayName: "Platform",
		AuthorityRepository: repository, Organization: organizationCoordinate, Parent: organizationCoordinate,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{repository},
		Policy: policy, PolicyEventID: policyEvent,
	}
	teamEvent, err := nostrig.BuildTeamEntityEvent(teamPayload, at.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(teamEvent, ownerKey)
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organizationCoordinate, "platform")
	if err != nil {
		t.Fatal(err)
	}

	rules := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Rules: []protocol.RoutingRuleV1{{
			ID: "strategic-platform", Match: protocol.RoutingMatchV1{Tier: "strategic"},
			Route: protocol.RoutingRouteV1{Queue: "platform", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerTeam, Team: team},
		}},
	}
	rulesEvent, err := nostrig.BuildRoutingRulesEntityEvent(rules, at.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(rulesEvent, ownerKey)

	// The routing source observes exactly this request with a composite digest.
	source := &da.RoutingIntakeSource{Store: store, Repository: repository}
	batch, err := source.Poll(ctx, "")
	if err != nil || len(batch.Observations) != 1 {
		t.Fatalf("routing source = %+v err=%v", batch, err)
	}
	firstDigest := batch.Observations[0].Reference.Digest

	evidence := da.RepositoryEvidence{
		Complete: true, Repository: repository, Coordinator: owner,
		PolicyEventID: policyEvent, GrantReference: "grant", GrantState: "ACTIVE",
		GrantPrincipal: owner, GrantMethods: []string{"triage/route"},
		GrantRepositories: []string{repository}, GrantRoles: []string{"operator"}, Generation: "generation",
	}
	loadSnapshot := func() da.RoutingPlanningSnapshot {
		t.Helper()
		snapshot, err := da.LoadRoutingSnapshot(ctx, store, repository, coordinate, evidence)
		if err != nil {
			t.Fatal(err)
		}
		snapshot.ConfiguredCoordinator = owner
		snapshot.ConfiguredPrincipal = owner
		snapshot.ConfiguredGrantReference = "grant"
		return snapshot
	}
	decision, err := da.PlanIntakeRouting(ctx, loadSnapshot())
	if err != nil || decision.Action == nil || decision.Action.Routing == nil {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	action := *decision.Action
	if action.Method != "triage/route" || action.Routing.Queue != "platform" ||
		action.Routing.RuleID != "strategic-platform" || action.GrantReference != "grant" ||
		action.Routing.RulesEventID != rulesEvent.ID.Hex() || action.Routing.CustomerEventID != linkEvent.ID.Hex() {
		t.Fatalf("planned route=%#v", action.Routing)
	}

	// Execute through the established runtime: ambiguous publish, restart on
	// the same journal, byte-exact republish, then exact-result materialization.
	journal, err := da.OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	routeOperationID := strings.Repeat("d", 64)
	projection := &acceptanceSnapshot{evidence: evidence}
	signer := &relayOnlyAutomationSubmitter{principal: owner, resultID: routeOperationID, failOnce: true}
	config := da.AutomationConfig{
		ManifestRepository: repository, Relays: []string{"wss://fake-relay.invalid"}, Coordinator: owner,
		LocalIndexPath: "index.sqlite", OperationalDBPath: "automation.sqlite",
		AutomationPrincipal: owner, GrantReference: "grant",
		SourceBindings: []da.SourceBinding{{Name: "gitea-and-nip34", Source: "gitea", Reference: "primary"}},
		RepositoryBindings: []da.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://fake-gitea.invalid", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repository, CloneURLs: []string{"https://fake-gitea.invalid/owner/repo.git"}, DefaultBranch: "main", PollingInterval: "1m"}},
		Routing: da.RoutingConfig{Enabled: true},
	}
	runtime := da.Runtime{Config: config, Store: journal, Snapshots: projection, Submitter: signer}
	record, err := runtime.Execute(ctx, action)
	if err == nil || record.State != da.ActionPublished {
		t.Fatalf("ambiguous publish record=%+v err=%v", record, err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := da.OpenSQLite(ctx, journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	runtime.Store = reopened
	if record, err = runtime.Retry(ctx, action.ActionKey); err != nil || record.State != da.ActionPublished {
		t.Fatalf("restart retry record=%+v err=%v", record, err)
	}
	projection.matching = true
	record, err = runtime.Retry(ctx, action.ActionKey)
	if err != nil || record.State != da.ActionMaterialized || record.MaterializedEventID != routeOperationID {
		t.Fatalf("materialization record=%+v err=%v", record, err)
	}
	if len(signer.prepared) != 1 || len(signer.published) != 2 || string(signer.published[0]) != string(signer.published[1]) {
		t.Fatalf("exactly-once violated: prepares=%d publishes=%d", len(signer.prepared), len(signer.published))
	}

	// A manual route lands by ordinary signed-operation rules. The observation
	// digest moves, and the planner observes the decision and stands down.
	manual := protocol.IntakeDecisionV1{
		Intake: coordinate, IntakeEventID: intakeEvent.ID.Hex(), Reason: protocol.IntakeReasonOwnedElsewhere,
		RouteTarget: &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "manual-desk"},
	}
	manualEvent, err := nostrig.BuildIntakeDecisionEvent(protocol.OpTriageRoute, manual, policy, policyEvent, "", nil, at.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(manualEvent, ownerKey)
	batch, err = source.Poll(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Observations) != 0 {
		t.Fatalf("a decided request is still a routing question: %+v", batch.Observations)
	}
	if firstDigest == "" {
		t.Fatal("first observation carried no digest")
	}
	// If the decision lands between observation and planning, the planner
	// re-reads the projection and stands down rather than racing it.
	suppressed, err := da.PlanIntakeRouting(ctx, loadSnapshot())
	if err != nil || suppressed.Action != nil || suppressed.Suppression != da.SuppressionRoutingAlreadyDecided {
		t.Fatalf("race suppression=%#v err=%v", suppressed, err)
	}

	// A rule revision change mid-flight re-evaluates under a new digest and
	// still produces no duplicate: the landed decision keeps winning.
	revised := rules
	revised.Rules = append([]protocol.RoutingRuleV1{{
		ID: "acme-priority", Match: protocol.RoutingMatchV1{Customer: "acme"},
		Route: protocol.RoutingRouteV1{Queue: "acme-desk", Reason: protocol.IntakeReasonCapacity, OwnerType: protocol.RoutingOwnerTeam, Team: team},
	}}, revised.Rules...)
	revisedEvent, err := nostrig.BuildRoutingRulesEntityEvent(revised, at.Add(7*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(revisedEvent, ownerKey)
	replanned, err := da.PlanIntakeRouting(ctx, loadSnapshot())
	if err != nil || replanned.Action != nil || replanned.Suppression != da.SuppressionRoutingAlreadyDecided {
		t.Fatalf("rule change duplicated a route: %#v err=%v", replanned, err)
	}
}
