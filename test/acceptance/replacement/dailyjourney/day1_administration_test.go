package dailyjourney

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// Day 1 -- administration.
//
// The owner opens an empty repository and configures a working week out of it:
// who the team is, what states work moves through, what is being built, when the
// cycle runs, what everyone looks at, what the dashboard asks, what the SLA
// promises, where requests get routed, which conversation origins are allowed,
// which identity provider may attest, how outsiders may submit, and which
// integration app exists and what it may do.
//
// Everything below travels through the family's own PRODUCTION mutation
// preparer -- the same object the CLI calls -- so the CAS token, the lineage
// claim, and the payload validation are all really checked. Nothing is written
// straight to the store.
func (w *week) day1Administration(t *testing.T) {
	w.phase("day 1: the owner configures the repository entirely through signed state")

	// The repository policy is NOT ingested, and that is a decision rather than
	// an omission.
	//
	// It is the index's AUTHORITY, not one of its subjects: the policy loader
	// verifies and resolves it directly from its own signed event, and the
	// indexer has no authorization family that would admit it as a projection.
	// Offering it anyway quarantines it as authorization_unresolved, which is
	// correct in itself and leaves a permanent coverage gap behind -- and a
	// repository whose coverage can never settle refuses reads that require
	// proven completeness, including an import reversal. So it is served to the
	// loader, which is where it belongs, and nowhere else.
	//
	// A second reader gets it the same way, through the same fetcher, which is
	// why replaying this walk's events into a fresh index reaches the same
	// answers without it.

	w.publishOrganizationAndTeam(t)
	w.publishGrants(t)
	w.publishWorkflow(t)
	w.publishProject(t)
	w.publishCycle(t)
	w.publishSavedView(t)
	w.publishDashboard(t)
	w.publishSLAPolicy(t)
	w.publishRoutingRules(t)
	w.publishConversationOrigins(t)
	w.publishIdentityAuthority(t)
	w.publishIntakeConfiguration(t)
	w.publishAppRegistrationAndInstallation(t)

	w.assertDay1ReadsBackThroughProductionResolvers(t)
}

// --- publication, each through its own production preparer ---

func (w *week) publishOrganizationAndTeam(t *testing.T) {
	t.Helper()
	preparer := &taskfabric.TeamPolicyMutationPreparer{
		State: taskfabric.IndexstoreTeamPolicyStateRepository{Store: w.store},
	}
	organization, err := manifestnostr.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: w.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{w.repository}, Policy: w.policy, PolicyEventID: w.policyEventID,
	}, dayAt(1, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(organization, w.owner)
	if _, err := preparer.PrepareOrganizationPublish(w.ctx, taskfabric.EntityPublishRequest{
		Repository: w.repository, SignedEntity: *organization,
		CommandID: organization.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed organization: %v", err)
	}
	w.ingest(organization)

	team, err := manifestnostr.BuildTeamEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: w.repository, Organization: w.organization, Parent: w.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{w.repository},
		Policy: w.policy, PolicyEventID: w.policyEventID,
	}, dayAt(1, 2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(team, w.owner)
	if _, err := preparer.PrepareTeamPublish(w.ctx, taskfabric.EntityPublishRequest{
		Repository: w.repository, SignedEntity: *team,
		CommandID: team.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed team: %v", err)
	}
	w.ingest(team)
}

// publishGrants issues the week's four roles. They are separate grants because
// they are separate authorities: a triager is not a member with extra buttons,
// and a notification worker inherits from nothing.
func (w *week) publishGrants(t *testing.T) {
	t.Helper()
	grants := []struct {
		principal *principal
		roles     []protocol.GrantRole
		methods   []string
	}{
		{w.triager, []protocol.GrantRole{protocol.GrantRoleTriager, protocol.GrantRoleTeamMember}, nil},
		// A Linear-style member files work as well as doing it, and in the signed
		// vocabulary that is two roles rather than one: team-member narrows onto
		// the worker service role, which executes, and dispatcher is what files.
		// The example ACL grants exactly dispatcher to the caller that creates.
		{w.member, []protocol.GrantRole{protocol.GrantRoleTeamMember, protocol.GrantRoleDispatcher}, nil},
		// The teammate holds team-member alone, so the walk can state what that
		// does and does not carry instead of assuming it.
		{w.teammate, []protocol.GrantRole{protocol.GrantRoleTeamMember}, nil},
		// The development-automation principal applies the routing rules and the
		// merge/CI transitions. Routing is a triage decision, so it holds the
		// triager role; the transitions are ordinary task writes, so it holds
		// dispatcher. Its grant is METHOD-SCOPED to exactly the four things it
		// does, which is what makes it an automation identity rather than a
		// second administrator.
		{w.automation,
			[]protocol.GrantRole{protocol.GrantRoleDispatcher, protocol.GrantRoleTriager},
			[]string{"triage/route", "task/update", "task/close", "task/comment-add"}},
		{w.worker, []protocol.GrantRole{protocol.GrantRoleNotificationWorker}, nil},
	}
	for index, entry := range grants {
		event, err := manifestnostr.BuildSecurityOperationEvent(manifestnostr.SecurityOperationRequest{
			Policy: w.policy, PolicyEventID: w.policyEventID, Team: w.team,
			Payload: protocol.SecurityGrantOperationV1{
				Schema: protocol.SchemaSecurityGrantV1, Team: w.team, Principal: entry.principal.pub,
				Roles: entry.roles, RepositoryScopes: []string{w.repository},
				MethodScopes: entry.methods,
			},
		}, dayAt(1, time.Duration(10+index)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		w.sign(event, w.owner)
		w.ingest(event)
		if entry.principal == w.worker {
			w.facts.workerGrantID = event.ID.Hex()
		}
	}
}

func (w *week) publishWorkflow(t *testing.T) {
	t.Helper()
	configuration := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		InitialStateID: "triage",
		States: []protocol.WorkflowStateDefinition{
			{ID: "triage", Name: "Triage", Category: protocol.StatusBacklog},
			{ID: "building", Name: "Building", Category: protocol.StatusStarted},
			{ID: "review", Name: "In review", Category: protocol.StatusStarted},
			{ID: "shipped", Name: "Shipped", Category: protocol.StatusCompleted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "kind-feature", Name: "Feature", CompatibilityLabel: "feature"},
		},
		LabelGroups: []protocol.WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"kind-bug", "kind-feature"}},
		},
		// The transitions are what make the states a workflow rather than a list.
		// Day 4 moves work along them and is refused when it tries to skip one.
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "triage", ToStateID: "building",
				Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			{FromStateID: "building", ToStateID: "review",
				Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			{FromStateID: "building", ToStateID: "shipped",
				Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			{FromStateID: "review", ToStateID: "shipped",
				Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
		},
	}
	event, err := manifestnostr.BuildWorkflowConfigurationEntityEvent(configuration, dayAt(1, 20*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.WorkflowConfigurationMutationPreparer{
		State: taskfabric.IndexstoreWorkflowConfigurationStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareWorkflowPublish(w.ctx, taskfabric.WorkflowEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed workflow configuration: %v", err)
	}
	w.ingest(event)
	w.facts.workflowEventID = event.ID.Hex()
	coordinate, err := protocol.WorkflowConfigurationCoordinate(w.owner.pub, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	w.facts.workflowCoord = coordinate
}

func (w *week) publishProject(t *testing.T) {
	t.Helper()
	entityType, _ := protocol.ProjectVariantProject.EntityType()
	coordinate, err := protocol.ProjectCoordinate(entityType, w.owner.pub, w.repository, "relay-mesh")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "relay-mesh",
		ProjectCoordinate: coordinate, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Name: "Relay mesh", Owner: w.owner.pub,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 1,
		RollupPolicy: protocol.ProjectRollupPolicy{
			IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive,
		},
		RoadmapRank: 1,
	}
	event, err := manifestnostr.BuildProjectEntityEvent(payload, dayAt(1, 30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.ProjectMutationPreparer{
		State: taskfabric.IndexstoreProjectStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareProjectCreate(w.ctx, taskfabric.ProjectEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed project: %v", err)
	}
	w.ingest(event)
	w.facts.projectCoord = coordinate
}

func (w *week) publishCycle(t *testing.T) {
	t.Helper()
	coordinate, err := protocol.CycleCoordinate(w.owner.pub, w.repository, "w-10")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: w.repository, ID: "w-10",
		CycleCoordinate: coordinate, Action: protocol.CycleActionCreate, Creator: w.owner.pub,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Sequence: 1, Name: "Week 10", TimeZone: "America/Vancouver",
		StartDate: "2026-03-02", EndDate: "2026-03-16", CooldownDays: 2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
	event, err := manifestnostr.BuildCycleEntityEvent(payload, dayAt(1, 40*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.CycleMutationPreparer{
		State: taskfabric.IndexstoreCycleStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareCycleCreate(w.ctx, taskfabric.CycleEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed cycle: %v", err)
	}
	w.ingest(event)
	w.facts.cycleCoord, w.facts.cycleEventID = coordinate, event.ID.Hex()
}

func (w *week) publishSavedView(t *testing.T) {
	t.Helper()
	coordinate, err := protocol.SavedViewCoordinate(w.owner.pub, protocol.ViewScopeTeam, w.team, "in-flight")
	if err != nil {
		t.Fatal(err)
	}
	visibility, _ := protocol.ViewScopeTeam.Visibility()
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"building", "review"},
	}}
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: w.repository,
		Scope: protocol.ViewScopeTeam, ScopeToken: w.team, ID: "in-flight", Team: w.team,
		Visibility: visibility, ViewCoordinate: coordinate, Action: protocol.SavedViewActionShare,
		Owner: w.owner.pub, Policy: w.policy, PolicyEventID: w.policyEventID,
		Name: "In flight", TimeZone: "America/Vancouver", Filter: &filter,
		Group: &protocol.ViewGroupV1{
			Field: protocol.ViewGroupStatus, Direction: protocol.ViewSortAscending,
		},
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutBoard, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
		},
	}
	event, err := manifestnostr.BuildSavedViewEntityEvent(payload, dayAt(1, 50*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.SavedViewMutationPreparer{
		State: taskfabric.IndexstoreSavedViewStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareSavedViewShare(w.ctx, taskfabric.SavedViewEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed shared view: %v", err)
	}
	w.ingest(event)
	w.facts.savedViewCoord = coordinate
}

func (w *week) publishDashboard(t *testing.T) {
	t.Helper()
	coordinate, err := protocol.DashboardCoordinate(w.owner.pub, protocol.ViewScopeTeam, w.team, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	visibility, _ := protocol.ViewScopeTeam.Visibility()
	payload := protocol.DashboardV1{
		Schema: protocol.SchemaDashboardV1, Repository: w.repository,
		Scope: protocol.ViewScopeTeam, ScopeToken: w.team, ID: "delivery", Team: w.team,
		Visibility: visibility, DashboardCoordinate: coordinate,
		Action: protocol.DashboardActionCreate, Owner: w.owner.pub,
		Policy: w.policy, PolicyEventID: w.policyEventID, Name: "Delivery",
		Widgets: []protocol.DashboardWidgetV1{{
			ID: "throughput", Title: "Throughput", Chart: protocol.DashboardChartLine,
			Question: protocol.DashboardQuestionV1{
				Kind: protocol.DashboardQuestionSeries, Measure: "throughput", Dimension: "team",
			},
		}},
	}
	event, err := manifestnostr.BuildDashboardEntityEvent(payload, dayAt(1, 55*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.DashboardMutationPreparer{
		State: taskfabric.IndexstoreDashboardStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareDashboardCreate(w.ctx, taskfabric.DashboardEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed dashboard: %v", err)
	}
	w.ingest(event)
	w.facts.dashboardCoord = coordinate
}

func (w *week) publishSLAPolicy(t *testing.T) {
	t.Helper()
	payload := protocol.SLAPolicyV1{
		Schema: protocol.SchemaSLAPolicyV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Tiers: []protocol.SLATierTargetV1{
			{Tier: "standard", ResponseSeconds: 86_400, ResolutionSeconds: 604_800},
			{Tier: "strategic", ResponseSeconds: 3_600, ResolutionSeconds: 86_400},
		},
	}
	event, err := manifestnostr.BuildSLAPolicyEntityEvent(payload, dayAt(1, 60*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.SLAPolicyMutationPreparer{
		State: taskfabric.IndexstoreSLAPolicyStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareSLAPolicySet(w.ctx, taskfabric.SLAPolicyPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed SLA policy: %v", err)
	}
	w.ingest(event)
	w.facts.slaEventID = event.ID.Hex()
}

func (w *week) publishRoutingRules(t *testing.T) {
	t.Helper()
	payload := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Rules: []protocol.RoutingRuleV1{{
			ID: "strategic", Match: protocol.RoutingMatchV1{Tier: "strategic"},
			Route: protocol.RoutingRouteV1{
				Queue: "fleet", Reason: protocol.IntakeReasonOwnedElsewhere,
				OwnerType: protocol.RoutingOwnerTeam, Team: w.team,
			},
		}},
	}
	event, err := manifestnostr.BuildRoutingRulesEntityEvent(payload, dayAt(1, 65*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.RoutingRulesMutationPreparer{
		State: taskfabric.IndexstoreRoutingRulesStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareRoutingRulesSet(w.ctx, taskfabric.RoutingRulesPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused well-formed routing rules: %v", err)
	}
	w.ingest(event)
	w.facts.routingEventID = event.ID.Hex()
}

func (w *week) publishConversationOrigins(t *testing.T) {
	t.Helper()
	event, err := manifestnostr.BuildConversationOriginsEntityEvent(protocol.ConversationOriginsV1{
		Schema: protocol.SchemaConversationOriginsV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Origins: []string{"https://support.example.com", "https://apps.example.com"},
	}, dayAt(1, 70*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.ConversationMutationPreparer{
		State: taskfabric.IndexstoreConversationStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareConversationOriginsSet(w.ctx, taskfabric.ConversationOriginsPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed origin allowlist: %v", err)
	}
	w.ingest(event)
	w.facts.originsEventID = event.ID.Hex()
}

func (w *week) publishIdentityAuthority(t *testing.T) {
	t.Helper()
	payload := protocol.IdentityAuthorityV1{
		Schema: protocol.SchemaIdentityAuthorityV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		AuthorityPubKey: w.owner.pub, Salt: strings.Repeat("2b", 32),
		OIDCIssuers: []string{"https://id.example.com"},
	}
	event, err := manifestnostr.BuildIdentityAuthorityEntityEvent(payload, dayAt(1, 75*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.IdentityMutationPreparer{
		State: taskfabric.IndexstoreIdentityStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareIdentityAuthoritySet(w.ctx, taskfabric.IdentityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed identity authority: %v", err)
	}
	w.ingest(event)
	w.facts.identityEventID = event.ID.Hex()
}

// publishIntakeConfiguration declares the SLA policy an outside submission may
// pin. There is no preparer for this family: it is owner-signed configuration
// the indexer projects, and inventing a preparation seam for it here would be
// asserting a code path that does not exist.
func (w *week) publishIntakeConfiguration(t *testing.T) {
	t.Helper()
	event, err := manifestnostr.BuildIntakeConfigurationEntityEvent(protocol.IntakeConfigurationV1{
		Schema: protocol.SchemaIntakeConfigurationV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		SLAPolicies: []protocol.IntakeSLAPolicyV1{
			{ID: "standard", RespondWithinSeconds: 86_400, ResolveWithinSeconds: 604_800},
		},
		DefaultSLAPolicy: "standard",
	}, dayAt(1, 80*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	w.ingest(event)
	w.facts.intakeConfigID = event.ID.Hex()
}

// publishAppRegistrationAndInstallation registers the helpdesk integration and
// installs it for the service key with exactly two scope profiles. Both
// coordinator gates run: the consent challenge is verified, and the installing
// principal is required to hold everything the profiles admit.
func (w *week) publishAppRegistrationAndInstallation(t *testing.T) {
	t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(w.owner.pub, w.repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalAppRegistrationV1(protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: w.repository, Policy: w.policy, PolicyEventID: w.policyEventID,
		OriginsEventID: w.facts.originsEventID, Action: protocol.AppRegistrationRegister,
		Name: "Helpdesk Bridge", HomepageURL: "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/oauth/callback"},
		ContactPubKey:       w.service.pub,
		// The registration DECLARES three profiles. The installation below
		// consents to two of them, which is the distinction the API-ecosystem
		// criterion turns on: declaring a profile is not consent to it.
		ScopeProfiles: []protocol.AppScopeProfile{
			protocol.AppScopeTaskRead, protocol.AppScopeTaskWrite, protocol.AppScopeCommentWrite,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildAppRegistrationEntityEvent(payload, dayAt(1, 85*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	registrationPreparer := &taskfabric.AppRegistrationMutationPreparer{
		State: taskfabric.IndexstoreAppRegistrationStateRepository{Store: w.store},
	}
	if _, err := registrationPreparer.PrepareAppRegister(w.ctx, taskfabric.AppRegistrationPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed app registration: %v", err)
	}
	w.ingest(event)
	w.facts.appCoordinate, w.facts.appEventID = coordinate, event.ID.Hex()

	at := dayAt(1, 90*time.Minute)
	profiles := []protocol.AppScopeProfile{protocol.AppScopeTaskWrite, protocol.AppScopeCommentWrite}
	challenge, err := manifestnostr.BuildAppInstallChallengeEvent(protocol.AppInstallChallengeV1{
		Schema: protocol.SchemaAppInstallChallengeV1, Repository: w.repository, Team: w.team,
		AppCoordinate: coordinate, AppEventID: w.facts.appEventID,
		ScopeProfiles: profiles, InstallerPubKey: w.owner.pub, TargetPubKey: w.service.pub,
		Nonce: strings.Repeat("7", 64), IssuedAt: at.Unix(), ExpiresAt: at.Unix() + 300,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	w.sign(challenge, w.owner)

	grant, err := manifestnostr.BuildSecurityOperationEvent(manifestnostr.SecurityOperationRequest{
		Policy: w.policy, PolicyEventID: w.policyEventID, Team: w.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV3, Team: w.team, Principal: w.service.pub,
			Roles:            []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
			RepositoryScopes: []string{w.repository},
			App: &protocol.GrantAppInstallationV1{
				AppCoordinate: coordinate, AppEventID: w.facts.appEventID,
				ScopeProfiles:    append([]protocol.AppScopeProfile(nil), profiles...),
				ChallengeEventID: challenge.ID.Hex(), InstallerPubKey: w.owner.pub,
			},
		},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	w.sign(grant, w.owner)

	request := taskfabric.GrantMutationRequest{
		Repository: w.repository, Team: w.team, CommandID: grant.ID.Hex(),
		CommandSigner: w.owner.pub, SecurityEvent: *grant, ChallengeEvent: challenge,
	}
	verified, _, err := taskfabric.VerifyAppInstallConsent(request, at)
	if err != nil {
		t.Fatalf("the coordinator refused a well-formed consent challenge: %v", err)
	}
	if _, err := taskfabric.AdmitScopeProfiles(verified.ScopeProfiles, taskfabric.GrantingAuthority{
		Principal: w.owner.pub, Repository: w.repository, RepositoryOwner: true,
	}); err != nil {
		t.Fatalf("the owner could not install the profiles it holds: %v", err)
	}
	installPreparer := &taskfabric.TeamPolicyMutationPreparer{
		State: taskfabric.IndexstoreTeamPolicyStateRepository{Store: w.store},
	}
	if _, err := installPreparer.PrepareAppInstall(w.ctx, request); err != nil {
		t.Fatalf("the coordinator refused a well-formed installation: %v", err)
	}
	w.ingest(grant)
	w.facts.installGrantID = grant.ID.Hex()
}

// --- assertions, every one through the family's own production read path ---

func (w *week) assertDay1ReadsBackThroughProductionResolvers(t *testing.T) {
	t.Helper()

	// Roles. The evidence status is checked as well as the decision, because a
	// resolver that answered confidently from incomplete evidence would be worse
	// than one that refused.
	status, err := w.resolver.EvidenceStatus(w.ctx, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Configured || !status.Complete {
		t.Fatalf("team policy evidence = %#v", status)
	}
	if status.Teams != 1 || status.Grants != 6 {
		t.Fatalf("projected hierarchy = %d teams %d grants, want 1 team and 6 grants", status.Teams, status.Grants)
	}
	for _, who := range []*principal{w.triager, w.member, w.teammate, w.automation, w.worker, w.service} {
		decision, err := w.resolver.Resolve(w.ctx, teampolicy.PermissionRequest{
			Repository: w.repository, Signer: who.pub, CommandAt: w.now.Unix(), Check: teampolicy.AuthorityCheckDispatchLive,
		})
		if err != nil {
			t.Fatal(err)
		}
		if decision.Resolution != indexstore.AuthorizationAllowed || decision.RootPrincipal != who.pub {
			t.Fatalf("%s (%s) resolution = %#v", who.name, who.surface, decision)
		}
	}
	denied, err := w.resolver.Resolve(w.ctx, teampolicy.PermissionRequest{
		Repository: w.repository, Signer: w.stranger.pub, CommandAt: w.now.Unix(), Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if denied.Resolution != indexstore.AuthorizationDenied || denied.Reason != indexstore.ReasonGrantAbsent {
		t.Fatalf("a signer nobody granted anything = %#v, want an explicit absent-grant denial", denied)
	}

	// Workflow, including the label group that has no family of its own.
	workflowResolver, err := workflow.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	workflowDecision, err := workflowResolver.ResolveCurrent(w.ctx, workflow.ResolutionRequest{
		Repository: w.repository, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !workflowDecision.Found || workflowDecision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("workflow resolution = %#v", workflowDecision)
	}
	configuration := workflowDecision.Configuration()
	if configuration.InitialStateID != "triage" || len(configuration.States) != 4 || len(configuration.LabelGroups) != 1 {
		t.Fatalf("resolved workflow = %+v", configuration)
	}

	// Project.
	projectResolver, err := project.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	projectDecision, err := projectResolver.ResolveCurrent(w.ctx, project.ResolutionRequest{
		Repository: w.repository, Coordinate: w.facts.projectCoord, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !projectDecision.Found || projectDecision.Project.Name != "Relay mesh" {
		t.Fatalf("resolved project = %#v", projectDecision)
	}

	// Cycle.
	cycleResolver, err := cycle.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	cycleDecision, err := cycleResolver.ResolveCurrent(w.ctx, cycle.ResolutionRequest{
		Repository: w.repository, Coordinate: w.facts.cycleCoord, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cycleDecision.Found || cycleDecision.Cycle.Sequence != 1 {
		t.Fatalf("resolved cycle = %#v", cycleDecision)
	}

	// Saved view and dashboard, read through the indexer's own read APIs.
	viewKey, err := indexstore.SavedViewKeyForCoordinate(w.facts.savedViewCoord)
	if err != nil {
		t.Fatal(err)
	}
	viewRecord, found, err := w.index.SavedView(w.ctx, viewKey)
	if err != nil || !found {
		t.Fatalf("saved view found=%v err=%v", found, err)
	}
	if viewRecord.View.Name != "In flight" {
		t.Fatalf("projected saved view = %+v", viewRecord.View)
	}
	dashboardRecord, found, err := taskfabric.IndexstoreDashboardStateRepository{Store: w.store}.
		LoadDashboard(w.ctx, w.repository, w.facts.dashboardCoord)
	if err != nil || !found {
		t.Fatalf("dashboard found=%v err=%v", found, err)
	}
	if len(dashboardRecord.Dashboard.Widgets) != 1 {
		t.Fatalf("projected dashboard = %+v", dashboardRecord.Dashboard)
	}

	// SLA policy, routing rules, conversation origins, identity authority.
	slaRecord, found, err := taskfabric.IndexstoreSLAPolicyStateRepository{Store: w.store}.
		LoadSLAPolicy(w.ctx, w.repository)
	if err != nil || !found || len(slaRecord.SLAPolicy.Tiers) != 2 {
		t.Fatalf("sla policy found=%v err=%v record=%+v", found, err, slaRecord)
	}
	routingRecord, found, err := taskfabric.IndexstoreRoutingRulesStateRepository{Store: w.store}.
		LoadRoutingRules(w.ctx, w.repository)
	if err != nil || !found || len(routingRecord.RoutingRules.Rules) != 1 {
		t.Fatalf("routing rules found=%v err=%v record=%+v", found, err, routingRecord)
	}
	originsRecord, found, err := taskfabric.IndexstoreConversationStateRepository{Store: w.store}.
		LoadConversationOrigins(w.ctx, w.repository)
	if err != nil || !found || len(originsRecord.Origins.Origins) != 2 {
		t.Fatalf("conversation origins found=%v err=%v record=%+v", found, err, originsRecord)
	}
	identityRecord, found, err := taskfabric.IndexstoreIdentityStateRepository{Store: w.store}.
		LoadIdentityAuthority(w.ctx, w.repository)
	if err != nil || !found || identityRecord.Authority.AuthorityPubKey != w.owner.pub {
		t.Fatalf("identity authority found=%v err=%v record=%+v", found, err, identityRecord)
	}

	// The installed app: the projection the runtime re-reads on every request.
	appRecord, found, err := taskfabric.IndexstoreAppRegistrationStateRepository{Store: w.store}.
		LoadAppRegistration(w.ctx, w.repository, w.facts.appCoordinate)
	if err != nil || !found {
		t.Fatalf("app registration found=%v err=%v", found, err)
	}
	if appRecord.App.Action != protocol.AppRegistrationRegister {
		t.Fatalf("projected app = %+v", appRecord.App)
	}
}

// assertConfigurationSurvivesRederivation proves the day is configuration and
// not cache: the same answers come back after the index re-derives its own
// history, and again from a reader that has only ever seen the signed events --
// in an order no relay promised.
func (w *week) assertConfigurationSurvivesRederivation(t *testing.T) {
	t.Helper()
	before := w.fingerprint()
	w.rebuild()
	after := w.fingerprint()
	if before.Digest != after.Digest {
		t.Fatalf("rebuilding changed the projection: %s -> %s", before.Digest, after.Digest)
	}
	w.assertDay1ReadsBackThroughProductionResolvers(t)

	store, _ := w.independentReader("day1-reader", permutedEntityOrder(w.published))
	independent, err := backup.Fingerprint(w.ctx, store, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	if independent.Digest != after.Digest {
		t.Fatalf("a reader holding only the signed events derived a different projection: %s != %s",
			independent.Digest, after.Digest)
	}
}

// sortedPubKeys is used by the assertions that report who a decision was about.
func sortedPubKeys(principals ...*principal) []string {
	out := make([]string, 0, len(principals))
	for _, p := range principals {
		out = append(out, p.pub)
	}
	sort.Strings(out)
	return out
}
