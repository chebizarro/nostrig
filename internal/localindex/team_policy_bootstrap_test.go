package localindex

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// bootstrapAuthorizer allows everything. Signer authority is proven in
// internal/coordination; what is under test here is whether the evidence ever
// arrives, which no authorizer can rescue.
type bootstrapAuthorizer struct{}

func (bootstrapAuthorizer) decide() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a bootstrapAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideRoleGrant(context.Context, indexer.AuthorizedEvent, protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideWorkflowConfiguration(context.Context, indexer.AuthorizedEvent, protocol.WorkflowConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// matchingRelay answers each query with exactly the published events that query
// actually selects, using the same filter-matching rule a relay applies. A
// source that returned everything regardless of the filter would pass this test
// with the very filters that caused nostrig-cog, so the matching is the test.
type matchingRelay struct {
	mu        sync.Mutex
	published []gonostr.Event
	delivered map[string]int
}

func (r *matchingRelay) publish(events ...*gonostr.Event) {
	for _, event := range events {
		r.published = append(r.published, *event)
	}
}

func (r *matchingRelay) Backfill(_ context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := indexer.BackfillResult{Session: indexer.RelaySessionResult{
		Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
		FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
		LowerBound: request.LowerBound, UpperBound: request.UpperBound, CompletedAt: time.Unix(300, 0).UTC(),
	}}
	for _, event := range r.published {
		matched := false
		for _, filter := range request.Query.Filters {
			if filter.Matches(event) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		local := event
		result.Events = append(result.Events, indexer.SourceEnvelope{
			Event: &local, Relay: request.Relay, Stream: request.Query.Stream,
			FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
			ReceivedAt: time.Unix(300, 0).UTC(),
		})
	}
	if r.delivered == nil {
		r.delivered = map[string]int{}
	}
	r.delivered[request.Query.Digest] += len(result.Events)
	return result, nil
}

func (r *matchingRelay) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	return nil, nil
}

type bootstrapScenario struct {
	repository   string
	organization string
	team         string
	principal    string
	teamWorkflow string
	events       []*gonostr.Event
}

// newBootstrapScenario publishes the whole team-policy chain: an organization
// anchored at the repository, a team anchored at that organization, and a
// security grant naming the team.
func newBootstrapScenario(t *testing.T) *bootstrapScenario {
	t.Helper()
	var owner, member gonostr.SecretKey
	owner[31], member[31] = 11, 12
	ownerPub := owner.Public().Hex()

	scenario := &bootstrapScenario{repository: "30617:" + ownerPub + ":manifest", principal: member.Public().Hex()}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, scenario.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerPub + ":" + policyD
	policyEvent := "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	if scenario.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, ownerPub, scenario.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if scenario.team, err = protocol.EntityCoordinate(protocol.EntityTeam, ownerPub, scenario.organization, "fleet"); err != nil {
		t.Fatal(err)
	}

	at := time.Unix(1_700_000_000, 0).UTC()
	sign := func(event *gonostr.Event, err error) *gonostr.Event {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(owner); err != nil {
			t.Fatal(err)
		}
		scenario.events = append(scenario.events, event)
		return event
	}

	sign(nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: scenario.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{scenario.repository}, Policy: policy, PolicyEventID: policyEvent,
	}, at))
	sign(nostrig.BuildTeamEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: scenario.repository, Organization: scenario.organization, Parent: scenario.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{scenario.repository},
		Policy: policy, PolicyEventID: policyEvent,
	}, at))
	sign(nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: policy, PolicyEventID: policyEvent, Team: scenario.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: scenario.team, Principal: scenario.principal,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{scenario.repository},
		},
	}, at.Add(time.Second)))

	// A team-scoped workflow configuration is anchored at the team too, so it
	// has exactly the same reachability problem as a grant (nostrig-a93 wired
	// only the repository-scoped half).
	teamWorkflow := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: scenario.repository, Team: scenario.team,
		Policy: policy, PolicyEventID: policyEvent, InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
	}
	if scenario.teamWorkflow, err = teamWorkflow.Scope(); err != nil {
		t.Fatal(err)
	}
	sign(nostrig.BuildWorkflowConfigurationEntityEvent(teamWorkflow, at.Add(2*time.Second)))
	return scenario
}

// A grant published on a relay must reach a fresh workspace's resolver.
//
// This is the whole of nostrig-cog: the organization is anchored at the
// repository, the team at the organization, and the grant at the team, so a
// repository-only entity query returns the organization and stops. The
// workspace then holds a grant with no team entity behind it, and every
// resolution comes back unresolved -- an authorization system that is silent
// rather than wrong, which is worse.
func TestFreshWorkspaceBootstrapsTeamPolicyEvidenceFromTheRelay(t *testing.T) {
	ctx := context.Background()
	scenario := newBootstrapScenario(t)
	relay := &matchingRelay{}
	relay.publish(scenario.events...)

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	config := Config{
		Repository: scenario.repository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
		UpperBound: 1_700_000_100, MaxEvents: 100,
	}
	report, err := Refresh(ctx, config, Dependencies{
		Store: store, Relay: relay, Authorizer: bootstrapAuthorizer{},
		Now: func() time.Time { return time.Unix(1_700_000_200, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("refresh: %v (incomplete=%t coverage=%#v)", err, report.Incomplete, report.Coverage)
	}

	if !containsScope(report.EntityScopes.Organizations, scenario.organization) {
		t.Fatalf("the bootstrap never discovered the organization: %#v", report.EntityScopes)
	}
	if !containsScope(report.EntityScopes.Teams, scenario.team) {
		t.Fatalf("the bootstrap never discovered the team, so grant evidence is unreachable: %#v", report.EntityScopes)
	}

	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return time.Unix(1_700_000_010, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	status, err := resolver.EvidenceStatus(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Configured || !status.Complete || status.Organizations != 1 || status.Teams != 1 || status.Grants != 1 {
		t.Fatalf("evidence status = %#v", status)
	}
	decision, err := resolver.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: scenario.repository, Signer: scenario.principal, CommandAt: 1_700_000_010, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.RootPrincipal != scenario.principal {
		t.Fatalf("a grant published on the relay did not reach the resolver: %#v", decision)
	}

	// The team-anchored query carries the team's workflow configuration too, so
	// the same bootstrap closes the workflow half of the gap.
	var configuration indexstore.WorkflowConfigurationRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, viewErr := tx.ActiveGeneration(ctx, scenario.repository)
		if viewErr != nil || !ok {
			return viewErr
		}
		configuration, found, viewErr = tx.WorkflowConfiguration(ctx, indexstore.WorkflowConfigurationKey{
			Repository: scenario.repository, Scope: scenario.teamWorkflow,
		}, generation)
		return viewErr
	}); err != nil {
		t.Fatal(err)
	}
	if !found || configuration.Configuration.Team != scenario.team {
		t.Fatalf("the team-scoped workflow configuration never reached the workspace: found=%t record=%#v", found, configuration)
	}
}

// The staged plan is what makes the previous test pass, so its absence must be
// visible: with only the queries a fresh workspace can name before discovering
// anything, the team entity matches no filter and the resolver stays unresolved.
func TestRepositoryAnchoredQueriesAloneLeaveTheResolverWithoutTeamEvidence(t *testing.T) {
	scenario := newBootstrapScenario(t)
	plan, err := indexer.EntityQueryPlan(scenario.repository, indexer.EntityScopes{}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	teamEvent := scenario.events[1]
	for _, set := range plan {
		for _, filter := range set.Filters {
			if filter.Matches(*teamEvent) {
				t.Fatal("a repository-anchored filter matched a team entity, so this test proves nothing")
			}
		}
	}

	discovered, err := indexer.EntityQueryPlan(scenario.repository, indexer.EntityScopes{
		Organizations: []string{scenario.organization},
	}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, set := range discovered {
		for _, filter := range set.Filters {
			if filter.Matches(*teamEvent) {
				matched = true
			}
		}
	}
	if !matched {
		t.Fatal("naming the organization scope still did not reach the team entity")
	}
}

func containsScope(values []string, want string) bool {
	index := sort.SearchStrings(values, want)
	return index < len(values) && values[index] == want
}

func (a bootstrapAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// A project published on a relay must reach a fresh workspace, and so must the
// health updates that describe it.
//
// Projects are repository-anchored, so they ride the round a fresh workspace
// can run knowing nothing but its repository -- unlike teams and grants, which
// needed discovery. Health updates are operations and ride the repository
// operation stream. Both claims are checked against the same filter matching a
// relay applies, so a scoping mistake fails here rather than going silent.
func TestFreshWorkspaceBootstrapsProjectsAndHealthFromTheRelay(t *testing.T) {
	ctx := context.Background()
	var owner gonostr.SecretKey
	owner[31] = 33
	ownerPub := owner.Public().Hex()
	repository := "30617:" + ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerPub + ":" + policyD
	policyEvent := "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, ownerPub, repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	initiative, err := protocol.ProjectCoordinate(protocol.EntityInitiative, ownerPub, repository, "north-star")
	if err != nil {
		t.Fatal(err)
	}

	at := time.Unix(1_700_000_000, 0).UTC()
	relay := &matchingRelay{}
	sign := func(event *gonostr.Event, err error) *gonostr.Event {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(owner); err != nil {
			t.Fatal(err)
		}
		relay.publish(event)
		return event
	}
	project := func(id string, variant protocol.ProjectVariant, target string) protocol.ProjectV1 {
		return protocol.ProjectV1{
			Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
			ProjectCoordinate: target, Repository: repository,
			Policy: policy, PolicyEventID: policyEvent,
			Name: "Project " + id, Owner: ownerPub,
			Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
			RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
			RoadmapRank:  100,
		}
	}
	root := sign(nostrig.BuildProjectEntityEvent(project("roadmap", protocol.ProjectVariantProject, coordinate), at))
	sign(nostrig.BuildProjectEntityEvent(project("north-star", protocol.ProjectVariantInitiative, initiative), at))

	healthAt := at.Add(time.Minute)
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: coordinate,
		ProjectEventID: root.ID.Hex(), Health: protocol.ProjectHealthAtRisk,
		Narrative: "integration slipped", RecordedAt: healthAt.Unix(),
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	health := sign(nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
		Op: protocol.OpProjectHealthAppend, Repository: repository,
		Policy: policy, PolicyEventID: policyEvent,
		Targets: []string{coordinate}, Value: value,
	}, healthAt))

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	report, err := Refresh(ctx, Config{
		Repository: repository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
		UpperBound: 1_700_000_200, MaxEvents: 100,
	}, Dependencies{
		Store: store, Relay: relay, Authorizer: bootstrapAuthorizer{},
		Now: func() time.Time { return time.Unix(1_700_000_300, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("refresh: %v (incomplete=%t coverage=%#v)", err, report.Incomplete, report.Coverage)
	}

	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, viewErr := tx.ActiveGeneration(ctx, repository)
		if viewErr != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, viewErr)
		}
		projects, viewErr := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: repository, IncludeArchived: true})
		if viewErr != nil {
			return viewErr
		}
		if len(projects) != 2 {
			t.Fatalf("a fresh workspace projected %d projects, want the project and the initiative", len(projects))
		}
		fold, found, viewErr := tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		if viewErr != nil {
			return viewErr
		}
		if !found || fold.CurrentEventID != health.ID.Hex() || fold.Health != protocol.ProjectHealthAtRisk {
			t.Fatalf("health fold = %#v found=%t", fold, found)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Projects ride the repository round, so a workspace that has discovered no
// team coordinate still reaches them. Health updates ride the repository
// operation stream for the same reason.
func TestUndiscoveredPlanAlreadyReachesProjectsAndHealth(t *testing.T) {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest"
	plan, err := indexer.EntityQueryPlan(repository, indexer.EntityScopes{}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	topics := map[string]bool{}
	for _, set := range plan {
		for _, filter := range set.Filters {
			for _, topic := range filter.Tags[protocol.TagTopic] {
				topics[topic] = true
			}
		}
	}
	for _, entity := range []protocol.EntityType{protocol.EntityProject, protocol.EntityInitiative} {
		if !topics[entity.Topic()] {
			t.Fatalf("a fresh workspace never asks for %q", entity.Topic())
		}
	}
	operations, err := indexer.OperationFilters(repository, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for _, filter := range operations.Filters {
		for _, topic := range filter.Tags[protocol.TagTopic] {
			if topic == protocol.DomainProjectHealth.Topic() {
				return
			}
		}
	}
	t.Fatal("a fresh workspace never asks for project-health operations")
}
