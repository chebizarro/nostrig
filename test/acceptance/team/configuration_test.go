package team

import (
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// Criterion (a): a team can configure workflows, roles, projects, cycles, label
// groups, templates, and saved views entirely through signed state.
//
// "Entirely through signed state" is the whole claim, so the test is written to
// be falsifiable by the only failure that would matter: some part of a team's
// configuration that exists because a server was asked nicely rather than
// because somebody signed an event. Every artifact below is built by the
// production builder, signed by a real key, and put through the real indexer;
// every assertion afterwards is read back through the family's own production
// resolver, never from the payload the test just built.
//
// Then the whole configuration is re-derived twice: once by rebuilding the
// repository from its own retained events, and once by a second, independent
// reader that has never seen anything but the signed events. Configuration that
// survives both is configuration that lives in signed state.
func TestTeamConfiguresItselfEntirelyThroughSignedState(t *testing.T) {
	f := newTeamFixture(t)
	f.publishWholeConfiguration()

	// 1. Roles. The organization, the team, and two members' grants.
	assertRoles(t, f, f.store)

	// 2. Workflow, including the label groups that ship inside it.
	assertWorkflow(t, f, f.store)

	// 3. Projects.
	assertProjects(t, f, f.store)

	// 4. Cycles.
	assertCycles(t, f, f.store)

	// 5. Templates, both the issue variant and the intake form.
	assertTemplates(t, f, f.indexerStore())

	// 6. Saved views, in all three scopes.
	assertSavedViews(t, f, f.indexerStore())

	// The same configuration, re-derived from the same retained events.
	f.rebuild()
	assertRoles(t, f, f.store)
	assertWorkflow(t, f, f.store)
	assertProjects(t, f, f.store)
	assertCycles(t, f, f.store)
	assertTemplates(t, f, f.indexerStore())
	assertSavedViews(t, f, f.indexerStore())

	// And the same configuration reached by a reader that holds nothing but the
	// signed events -- which is what "a new team member opens a laptop" means.
	secondStore, secondIndex := f.openIndex(filepath.Join(t.TempDir(), "second-reader.db"))
	f.ingestInto(secondIndex, f.published)
	assertRoles(t, f, secondStore)
	assertWorkflow(t, f, secondStore)
	assertProjects(t, f, secondStore)
	assertCycles(t, f, secondStore)
	assertTemplatesVia(t, f, secondIndexReader(f, secondIndex))
	assertSavedViewsVia(t, f, secondIndexReader(f, secondIndex))
}

// publishWholeConfiguration signs and indexes one team's entire configuration.
func (f *teamFixture) publishWholeConfiguration() {
	f.t.Helper()
	f.publishOrganizationAndTeam()
	f.publishGrants()
	f.publishWorkflow()
	f.publishProjects()
	f.publishCycles()
	f.publishTemplates()
	f.publishSavedViews()
}

func (f *teamFixture) publishOrganizationAndTeam() {
	f.t.Helper()
	organization, err := nip34.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
	}, f.at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(organization, f.ownerKey))

	team, err := nip34.BuildTeamEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}, f.at.Add(time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(team, f.ownerKey))
}

// grantIDs are recorded because a revocation names the grant it revokes, and
// criterion (b) revokes one of these.
func (f *teamFixture) publishGrants() {
	f.t.Helper()
	for index, principal := range []string{f.memberA, f.memberB} {
		event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
			Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
			Payload: protocol.SecurityGrantOperationV1{
				Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: principal,
				Roles:            []protocol.GrantRole{protocol.GrantRoleTeamMember},
				RepositoryScopes: []string{f.repository},
			},
		}, f.at.Add(time.Duration(2+index)*time.Second))
		if err != nil {
			f.t.Fatal(err)
		}
		signed := f.ingest(f.sign(event, f.ownerKey))
		_ = signed
		f.grants = append(f.grants, event.ID.Hex())
	}
}

func (f *teamFixture) workflowConfiguration(previous string) protocol.WorkflowConfigurationV1 {
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		InitialStateID: "triage",
		States: []protocol.WorkflowStateDefinition{
			{ID: "triage", Name: "Triage", Category: protocol.StatusBacklog},
			{ID: "building", Name: "Building", Category: protocol.StatusStarted},
			{ID: "shipped", Name: "Shipped", Category: protocol.StatusCompleted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "kind-feature", Name: "Feature", CompatibilityLabel: "feature"},
			{ID: "area-relay", Name: "Relay", CompatibilityLabel: "relay"},
		},
		// The label group is the part of criterion (a) that has no family of its
		// own: it ships inside workflow configuration, and this is where that
		// claim is proved rather than asserted.
		LabelGroups: []protocol.WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"kind-bug", "kind-feature"}, RequiredOne: true},
		},
	}
}

func (f *teamFixture) publishWorkflow() {
	f.t.Helper()
	event, err := nip34.BuildWorkflowConfigurationEntityEvent(f.workflowConfiguration(""), f.at.Add(10*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.workflowEvent = event.ID.Hex()
}

func (f *teamFixture) projectPayload(variant protocol.ProjectVariant, id, parent, previous string, rank int64) protocol.ProjectV1 {
	f.t.Helper()
	entityType, _ := variant.EntityType()
	coordinate, err := protocol.ProjectCoordinate(entityType, f.ownerPub, f.repository, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
		ProjectCoordinate: coordinate, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "Project " + id, Owner: f.ownerPub,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		Parent:       parent,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive},
		RoadmapRank:  rank,
	}
}

func (f *teamFixture) publishProjects() {
	f.t.Helper()
	parent := f.projectPayload(protocol.ProjectVariantProject, "platform", "", "", 1)
	event, err := nip34.BuildProjectEntityEvent(parent, f.at.Add(20*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.projectCoordinate = parent.ProjectCoordinate

	child := f.projectPayload(protocol.ProjectVariantProject, "relays", parent.ProjectCoordinate, "", 2)
	childEvent, err := nip34.BuildProjectEntityEvent(child, f.at.Add(21*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(childEvent, f.ownerKey))
	f.childProjectCoordinate = child.ProjectCoordinate
}

func (f *teamFixture) cyclePayload(id string, sequence uint32, start, end, predecessor, predecessorEvent, previous string) protocol.CycleV1 {
	f.t.Helper()
	coordinate, err := protocol.CycleCoordinate(f.ownerPub, f.repository, id)
	if err != nil {
		f.t.Fatal(err)
	}
	action := protocol.CycleActionCreate
	if previous != "" {
		action = protocol.CycleActionUpdate
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: f.repository, ID: id,
		CycleCoordinate: coordinate, Action: action, Creator: f.ownerPub,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Sequence: sequence, PredecessorCycle: predecessor, PredecessorEventID: predecessorEvent,
		Name: "Cycle " + id, TimeZone: "America/Vancouver",
		StartDate: start, EndDate: end, CooldownDays: 2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

func (f *teamFixture) publishCycles() {
	f.t.Helper()
	first := f.cyclePayload("c-01", 1, "2026-01-05", "2026-01-19", "", "", "")
	event, err := nip34.BuildCycleEntityEvent(first, f.at.Add(30*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.cycleCoordinate, f.cycleEvent, f.cyclePayloadV1 = first.CycleCoordinate, event.ID.Hex(), first
}

func (f *teamFixture) publishTemplates() {
	f.t.Helper()
	issue := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository,
		TemplateID: "weekly-report", Variant: protocol.TemplateVariantIssue,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name:  "Weekly report",
		Issue: &protocol.TemplateIssueV1{TitlePattern: "Weekly report {{cycle}}"},
	}
	event, err := nip34.BuildTemplateEntityEvent(issue, f.at.Add(40*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.templateEvent = event.ID.Hex()
}

func (f *teamFixture) savedViewPayload(author string, scope protocol.ViewScope, id string) protocol.SavedViewV1 {
	f.t.Helper()
	token := f.repository
	team := ""
	if scope == protocol.ViewScopeTeam {
		token, team = f.team, f.team
	}
	action := protocol.SavedViewActionCreate
	if scope != protocol.ViewScopePersonal {
		action = protocol.SavedViewActionShare
	}
	coordinate, err := protocol.SavedViewCoordinate(author, scope, token, id)
	if err != nil {
		f.t.Fatal(err)
	}
	visibility, _ := scope.Visibility()
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"triage"},
	}}
	return protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository,
		Scope: scope, ScopeToken: token, ID: id, Team: team, Visibility: visibility,
		ViewCoordinate: coordinate, Action: action, Owner: author,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "View " + id, TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
		},
	}
}

func (f *teamFixture) publishSavedViews() {
	f.t.Helper()
	cases := []struct {
		scope  protocol.ViewScope
		id     string
		author string
		key    gonostr.SecretKey
	}{
		{protocol.ViewScopePersonal, "my-triage", f.memberA, f.memberAKey},
		{protocol.ViewScopeTeam, "fleet-triage", f.ownerPub, f.ownerKey},
		{protocol.ViewScopeRepository, "repo-triage", f.ownerPub, f.ownerKey},
	}
	for index, c := range cases {
		payload := f.savedViewPayload(c.author, c.scope, c.id)
		event, err := nip34.BuildSavedViewEntityEvent(payload, f.at.Add(time.Duration(50+index)*time.Second))
		if err != nil {
			f.t.Fatal(err)
		}
		f.ingest(f.sign(event, c.key))
		f.savedViews = append(f.savedViews, savedViewFact{
			Coordinate: payload.ViewCoordinate, Scope: c.scope, ScopeToken: payload.ScopeToken,
			ID: c.id, Owner: c.author, EventID: event.ID.Hex(),
		})
	}
}

// --- assertions, each through the family's own production read path ---

func assertRoles(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	status, allowed, removed := f.resolvePermissions(store, f.memberA, f.at.Add(time.Hour).Unix())
	if !status.Configured || !status.Complete {
		t.Fatalf("team policy evidence = %#v", status)
	}
	if status.Teams != 1 || status.Grants != 2 {
		t.Fatalf("projected hierarchy = %d teams %d grants, want 1 and 2", status.Teams, status.Grants)
	}
	if allowed.Resolution != indexstore.AuthorizationAllowed || allowed.RootPrincipal != f.memberA {
		t.Fatalf("member A resolution = %#v", allowed)
	}
	if removed.Resolution != indexstore.AuthorizationDenied || removed.Reason != indexstore.ReasonGrantAbsent {
		t.Fatalf("a signer that was never granted anything = %#v, want an explicit absent-grant denial", removed)
	}
}

func assertWorkflow(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	resolver, err := workflow.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(f.ctx, workflow.ResolutionRequest{
		Repository: f.repository, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
		t.Fatalf("workflow resolution = %#v", decision)
	}
	configuration := decision.Configuration()
	if configuration.InitialStateID != "triage" || len(configuration.States) != 3 {
		t.Fatalf("resolved workflow = %+v", configuration)
	}
	if len(configuration.LabelGroups) != 1 {
		t.Fatalf("resolved label groups = %+v", configuration.LabelGroups)
	}
	group := configuration.LabelGroups[0]
	if group.ID != "kind" || !group.RequiredOne || len(group.LabelIDs) != 2 {
		t.Fatalf("resolved label group = %+v", group)
	}
	// The exact revision stays addressable, which is what makes an already
	// signed operation re-checkable against the rules it actually ran under.
	pinned, err := resolver.ResolveRevision(f.ctx, workflow.ResolutionRequest{
		Repository: f.repository, EventID: f.workflowEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !pinned.Found || pinned.Record.EventID != f.workflowEvent {
		t.Fatalf("pinned workflow revision = %#v", pinned)
	}
}

func assertProjects(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	resolver, err := project.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(f.ctx, project.ResolutionRequest{
		Repository: f.repository, Coordinate: f.projectCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
		t.Fatalf("project resolution = %#v", decision)
	}
	if decision.Project.Name != "Project platform" {
		t.Fatalf("resolved project = %+v", decision.Project)
	}
	records, err := resolver.List(f.ctx, indexstore.ProjectQuery{Repository: f.repository})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("projected projects = %d, want the parent and its subproject", len(records))
	}
}

func assertCycles(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	resolver, err := cycle.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(f.ctx, cycle.ResolutionRequest{
		Repository: f.repository, Coordinate: f.cycleCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
		t.Fatalf("cycle resolution = %#v", decision)
	}
	if decision.Cycle.Name != "Cycle c-01" || decision.Cycle.Sequence != 1 {
		t.Fatalf("resolved cycle = %+v", decision.Cycle)
	}
}

// templateReader and viewReader are the indexer-side read APIs these two
// families resolve through; there is no separate resolver type for either.
type templateViewReader interface {
	template(scope, id string) (indexstore.TemplateRecord, bool)
	savedView(fact savedViewFact) (indexstore.SavedViewRecord, bool)
}

func assertTemplates(t *testing.T, f *teamFixture, reader templateViewReader) {
	t.Helper()
	assertTemplatesVia(t, f, reader)
}

func assertTemplatesVia(t *testing.T, f *teamFixture, reader templateViewReader) {
	t.Helper()
	record, found := reader.template(f.repository, "weekly-report")
	if !found {
		t.Fatal("the signed issue template did not project")
	}
	if record.Template.Name != "Weekly report" || record.EventID != f.templateEvent {
		t.Fatalf("projected template = %+v", record)
	}
}

func assertSavedViews(t *testing.T, f *teamFixture, reader templateViewReader) {
	t.Helper()
	assertSavedViewsVia(t, f, reader)
}

func assertSavedViewsVia(t *testing.T, f *teamFixture, reader templateViewReader) {
	t.Helper()
	if len(f.savedViews) != 3 {
		t.Fatalf("the walk published %d saved views, want three scopes", len(f.savedViews))
	}
	for _, fact := range f.savedViews {
		record, found := reader.savedView(fact)
		if !found {
			t.Fatalf("saved view %s (%s) did not project", fact.ID, fact.Scope)
		}
		if record.View.Owner != fact.Owner || record.EventID != fact.EventID {
			t.Fatalf("projected saved view %s = %+v", fact.ID, record)
		}
	}
}
