package coordination

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeProjectPermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeProjectPermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

type fakeProjectState struct {
	current  project.ResolutionDecision
	revision project.ResolutionDecision
	err      error
}

func (f *fakeProjectState) ResolveCurrent(context.Context, project.ResolutionRequest) (project.ResolutionDecision, error) {
	return f.current, f.err
}

func (f *fakeProjectState) ResolveRevision(context.Context, project.ResolutionRequest) (project.ResolutionDecision, error) {
	return f.revision, f.err
}

type projectAuthzContext struct {
	teamPolicyContext
	lead       string
	coordinate string
}

func newProjectAuthzContext(t *testing.T) projectAuthzContext {
	t.Helper()
	c := newTeamPolicyContext(t)
	lead := sortedGeneratedPubKeys(1)[0]
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, c.owner, c.resolved.Repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	return projectAuthzContext{teamPolicyContext: c, lead: lead, coordinate: coordinate}
}

// payload builds a project owned by owner with an optional lead.
func (c projectAuthzContext) payload(owner, lead, previous string) protocol.ProjectV1 {
	payload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: c.coordinate, Repository: c.resolved.Repository,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, PreviousEventID: previous,
		Name: "Roadmap", Owner: owner, Lead: lead,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
		RoadmapRank:  100,
	}
	return payload
}

// allowedFor is a signed grant that allows, resolving to the given principal.
func allowedFor(principal string) teampolicy.PermissionDecision {
	return teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: principal,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
		Completeness:   indexstore.CompletenessComplete,
	}
}

func (c projectAuthzContext) currentProject(owner, lead string) project.ResolutionDecision {
	payload := c.payload(owner, lead, "")
	return project.ResolutionDecision{
		Resolution: indexstore.AuthorizationAllowed, Repository: c.resolved.Repository,
		Coordinate: c.coordinate, Found: true, Project: payload, EventID: strings.Repeat("1", 64),
		Evidence: project.Evidence{
			RecordCompleteness: indexstore.CompletenessComplete,
			HealthCompleteness: indexstore.CompletenessComplete,
		},
	}
}

// The project authorization matrix, proven cell by cell.
//
// Every row is a real capability question: who may do this, and does a signed
// grant alone settle it. The narrowing rows matter most -- a signed grant is
// necessary but never sufficient for an ownership-bearing action, and a lead
// who could quietly reassign a project would have taken it.
func TestProjectAuthorizationMatrix(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	stranger := c.outsider
	revision := strings.Repeat("1", 64)

	for _, cell := range []struct {
		name string
		// signer is the key that signed the entity.
		signer string
		// principal is the root the grant resolves to; empty means no grant
		// resolver is configured at all.
		principal string
		// payload owner/lead and the projected current owner/lead.
		payloadOwner, payloadLead string
		currentOwner, currentLead string
		previous                  string
		archived                  bool
		want                      indexstore.AuthorizationResolution
	}{
		// Creates. The repository owner is the root authority; anyone else
		// needs a grant and must name themselves as owner.
		{name: "create by repository owner", signer: c.owner, payloadOwner: c.owner, want: indexstore.AuthorizationAllowed},
		{name: "create by grant holder naming itself", signer: c.principal, principal: c.principal,
			payloadOwner: c.principal, want: indexstore.AuthorizationAllowed},
		{name: "create naming somebody else as owner", signer: c.principal, principal: c.principal,
			payloadOwner: stranger, want: indexstore.AuthorizationDenied},
		{name: "create with no grant evidence", signer: c.principal, payloadOwner: c.principal,
			want: indexstore.AuthorizationUnresolved},

		// Updates. Owner or lead, against the projected current project.
		{name: "update by current owner", signer: c.principal, principal: c.principal, previous: revision,
			payloadOwner: c.principal, currentOwner: c.principal, want: indexstore.AuthorizationAllowed},
		{name: "update by current lead", signer: c.lead, principal: c.lead, previous: revision,
			payloadOwner: c.principal, payloadLead: c.lead,
			currentOwner: c.principal, currentLead: c.lead, want: indexstore.AuthorizationAllowed},
		{name: "update by a stranger holding a grant", signer: stranger, principal: stranger, previous: revision,
			payloadOwner: c.principal, currentOwner: c.principal, want: indexstore.AuthorizationDenied},

		// Ownership transfer is the owner's decision alone. A lead who could
		// hand the project to somebody else would have taken it.
		{name: "lead transfers ownership", signer: c.lead, principal: c.lead, previous: revision,
			payloadOwner: stranger, payloadLead: c.lead,
			currentOwner: c.principal, currentLead: c.lead, want: indexstore.AuthorizationDenied},
		{name: "owner transfers ownership", signer: c.principal, principal: c.principal, previous: revision,
			payloadOwner: stranger, currentOwner: c.principal, want: indexstore.AuthorizationAllowed},
		{name: "lead changes the lead", signer: c.lead, principal: c.lead, previous: revision,
			payloadOwner: c.principal, payloadLead: stranger,
			currentOwner: c.principal, currentLead: c.lead, want: indexstore.AuthorizationDenied},

		// A revision that replaces a project nobody projected is retryable,
		// never a denial: the predecessor may still arrive.
		{name: "update with no projected predecessor", signer: c.principal, principal: c.principal, previous: revision,
			payloadOwner: c.principal, want: indexstore.AuthorizationUnresolved},
	} {
		t.Run(cell.name, func(t *testing.T) {
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
			state := &fakeProjectState{}
			if cell.currentOwner != "" {
				state.current = c.currentProject(cell.currentOwner, cell.currentLead)
			}
			authorizer = authorizer.WithProjectStateResolver(state)
			if cell.principal != "" {
				authorizer = authorizer.WithProjectPermissionResolver(&fakeProjectPermissions{decision: allowedFor(cell.principal)})
			}
			payload := c.payload(cell.payloadOwner, cell.payloadLead, cell.previous)
			result, err := authorizer.DecideProject(ctx, authorizedEvent(cell.signer, c.resolved.Repository), payload)
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != cell.want {
				t.Fatalf("resolution = %q, want %q (reason %q)", result.Resolution, cell.want, result.Reason)
			}
		})
	}
}

// Archiving is the owner's alone, and an archived project is terminal for every
// later action.
func TestProjectArchiveIsOwnerOnlyAndTerminal(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	revision := strings.Repeat("1", 64)
	archivedAt := int64(1_700_000_000)

	archivePayload := c.payload(c.principal, c.lead, revision)
	archivePayload.ArchivedAt = &archivedAt

	// A lead holding a signed grant still cannot archive.
	leadAuthorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{current: c.currentProject(c.principal, c.lead)}).
		WithProjectPermissionResolver(&fakeProjectPermissions{decision: allowedFor(c.lead)})
	result, err := leadAuthorizer.DecideProject(ctx, authorizedEvent(c.lead, c.resolved.Repository), archivePayload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("lead archive = %#v err=%v", result, err)
	}

	ownerAuthorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{current: c.currentProject(c.principal, c.lead)}).
		WithProjectPermissionResolver(&fakeProjectPermissions{decision: allowedFor(c.principal)})
	result, err = ownerAuthorizer.DecideProject(ctx, authorizedEvent(c.principal, c.resolved.Repository), archivePayload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner archive = %#v err=%v", result, err)
	}
}

// A delegated device acts as its root principal. Comparing the device key with
// the owner would refuse every legitimate delegation, and comparing nothing
// would admit any device that ever held a grant.
func TestProjectOwnershipNarrowsOnTheRootPrincipalNotTheDevice(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	device := sortedGeneratedPubKeys(1)[0]
	revision := strings.Repeat("1", 64)

	// The device signs; the grant chain resolves to the owner.
	delegated := allowedFor(c.principal)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{current: c.currentProject(c.principal, "")}).
		WithProjectPermissionResolver(&fakeProjectPermissions{decision: delegated})
	result, err := authorizer.DecideProject(ctx, authorizedEvent(device, c.resolved.Repository),
		c.payload(c.principal, "", revision))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("delegated update = %#v err=%v", result, err)
	}

	// The same device whose chain resolves to somebody else is refused.
	foreign := allowedFor(c.outsider)
	refused := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{current: c.currentProject(c.principal, "")}).
		WithProjectPermissionResolver(&fakeProjectPermissions{decision: foreign})
	result, err = refused.DecideProject(ctx, authorizedEvent(device, c.resolved.Repository),
		c.payload(c.principal, "", revision))
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("foreign delegation = %#v err=%v", result, err)
	}
}

// A grant that allows but carries no administrative role is not project
// authority: holding a worker grant on a repository must not let somebody
// redefine what its projects are.
func TestProjectRequiresAnAdministrativeRole(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	worker := allowedFor(c.principal)
	worker.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleWorker}

	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{}).
		WithProjectPermissionResolver(&fakeProjectPermissions{decision: worker})
	result, err := authorizer.DecideProject(ctx, authorizedEvent(c.principal, c.resolved.Repository),
		c.payload(c.principal, "", ""))
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("worker create = %#v err=%v", result, err)
	}
}

// Health is reported by the owner or lead of the project the pinned revision
// describes, and never for an archived project.
func TestProjectHealthAuthorizationMatrix(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	revision := strings.Repeat("1", 64)
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
		Op: protocol.OpProjectHealthAppend, Repository: c.resolved.Repository,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Targets: []string{c.coordinate},
	}
	payload := protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: c.coordinate,
		ProjectEventID: revision, Health: protocol.ProjectHealthAtRisk,
		Narrative: "slipped", RecordedAt: 1_700_000_000,
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	}

	for _, cell := range []struct {
		name      string
		signer    string
		principal string
		owner     string
		lead      string
		archived  bool
		pinned    bool
		want      indexstore.AuthorizationResolution
	}{
		{name: "repository owner", signer: c.owner, owner: c.principal, pinned: true, want: indexstore.AuthorizationAllowed},
		{name: "project owner", signer: c.principal, principal: c.principal, owner: c.principal, pinned: true, want: indexstore.AuthorizationAllowed},
		{name: "project lead", signer: c.lead, principal: c.lead, owner: c.principal, lead: c.lead, pinned: true, want: indexstore.AuthorizationAllowed},
		{name: "stranger holding a grant", signer: c.outsider, principal: c.outsider, owner: c.principal, pinned: true, want: indexstore.AuthorizationDenied},
		{name: "archived project", signer: c.principal, principal: c.principal, owner: c.principal, archived: true, pinned: true, want: indexstore.AuthorizationDenied},
		{name: "pinned revision not retained", signer: c.principal, principal: c.principal, owner: c.principal, want: indexstore.AuthorizationUnresolved},
	} {
		t.Run(cell.name, func(t *testing.T) {
			state := &fakeProjectState{}
			if cell.pinned {
				pinned := c.currentProject(cell.owner, cell.lead)
				if cell.archived {
					archivedAt := int64(1_700_000_000)
					pinned.Project.ArchivedAt = &archivedAt
				}
				state.revision = pinned
			} else {
				state.revision = project.ResolutionDecision{
					Resolution: indexstore.AuthorizationDenied,
					Evidence:   project.Evidence{Reason: project.ReasonProjectRevisionUnknown},
				}
			}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectStateResolver(state)
			if cell.principal != "" {
				authorizer = authorizer.WithProjectPermissionResolver(&fakeProjectPermissions{decision: allowedFor(cell.principal)})
			}
			result, err := authorizer.DecideProjectHealth(ctx, authorizedEvent(cell.signer, c.resolved.Repository), operation, payload)
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != cell.want {
				t.Fatalf("resolution = %q, want %q (reason %q)", result.Resolution, cell.want, result.Reason)
			}
		})
	}
}

// Membership is narrowed the same way, and the project scope it resolves
// against comes from the operation's own target rather than any assertion.
func TestProjectMembershipAuthorizationMatrix(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	value := `"` + c.coordinate + `"`
	membership := func(op protocol.OperationName) protocol.Operation {
		return protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op, TaskID: "task-1",
			Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
			Field: protocol.ProjectMembershipField, ElementID: c.coordinate,
			Targets: []string{c.coordinate}, Value: []byte(value),
		}
	}

	method, coordinate, ok := ClassifyProjectMembershipOperation(membership(protocol.OpSetAdd))
	if !ok || method != ProjectAddTaskMethod || coordinate != c.coordinate {
		t.Fatalf("add classified as %q/%q ok=%t", method, coordinate, ok)
	}
	method, _, ok = ClassifyProjectMembershipOperation(membership(protocol.OpSetRemove))
	if !ok || method != ProjectRemoveTaskMethod {
		t.Fatalf("remove classified as %q ok=%t", method, ok)
	}
	// An ordinary task operation is not a membership change and must not be
	// narrowed as one.
	if _, _, ok := ClassifyProjectMembershipOperation(protocol.Operation{
		Op: protocol.OpFieldSet, Field: "labels", Repository: c.resolved.Repository,
	}); ok {
		t.Fatal("an unrelated task operation was classified as membership")
	}

	for _, cell := range []struct {
		name      string
		signer    string
		principal string
		owner     string
		lead      string
		archived  bool
		projected bool
		want      indexstore.AuthorizationResolution
	}{
		{name: "repository owner", signer: c.owner, owner: c.principal, projected: true, want: indexstore.AuthorizationAllowed},
		{name: "project owner", signer: c.principal, principal: c.principal, owner: c.principal, projected: true, want: indexstore.AuthorizationAllowed},
		// The signer is the repository writer; its grant chain roots at the
		// project's lead. Membership narrows an already-allowed task write, so
		// a lead who cannot write the task at all never reaches this rule.
		{name: "project lead", signer: c.principal, principal: c.lead, owner: c.outsider, lead: c.lead, projected: true, want: indexstore.AuthorizationAllowed},
		{name: "repository writer who is neither", signer: c.principal, principal: c.outsider, owner: c.lead, projected: true, want: indexstore.AuthorizationDenied},
		{name: "archived project", signer: c.principal, principal: c.principal, owner: c.principal, archived: true, projected: true, want: indexstore.AuthorizationDenied},
		{name: "project not projected", signer: c.principal, principal: c.principal, owner: c.principal, want: indexstore.AuthorizationDenied},
	} {
		t.Run(cell.name, func(t *testing.T) {
			state := &fakeProjectState{}
			if cell.projected {
				current := c.currentProject(cell.owner, cell.lead)
				if cell.archived {
					archivedAt := int64(1_700_000_000)
					current.Project.ArchivedAt = &archivedAt
				}
				state.current = current
			} else {
				state.current = project.ResolutionDecision{
					Resolution: indexstore.AuthorizationDenied,
					Evidence:   project.Evidence{Reason: project.ReasonProjectAbsent},
				}
			}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectStateResolver(state)
			if cell.principal != "" {
				authorizer = authorizer.WithProjectPermissionResolver(&fakeProjectPermissions{decision: allowedFor(cell.principal)})
			}
			result, err := authorizer.DecideOperation(ctx, authorizedEvent(cell.signer, c.resolved.Repository), membership(protocol.OpSetAdd))
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != cell.want {
				t.Fatalf("resolution = %q, want %q (reason %q)", result.Resolution, cell.want, result.Reason)
			}
		})
	}
}

// A membership operation whose target does not name exactly one project in this
// repository is refused rather than narrowed as an ordinary task write.
func TestProjectMembershipRefusesAmbiguousTargets(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithProjectStateResolver(&fakeProjectState{current: c.currentProject(c.owner, "")})

	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetAdd, TaskID: "task-1",
		Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Field: protocol.ProjectMembershipField, ElementID: c.coordinate, Targets: nil,
	}
	result, err := authorizer.DecideOperation(ctx, authorizedEvent(c.owner, c.resolved.Repository), operation)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("targetless membership = %#v err=%v", result, err)
	}
}

// Without a project reader a membership change stays retryable. The absence of
// evidence is never an allow, and never a conclusive denial either.
func TestProjectMembershipWithoutEvidenceIsUnresolved(t *testing.T) {
	ctx := context.Background()
	c := newProjectAuthzContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetAdd, TaskID: "task-1",
		Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Field: protocol.ProjectMembershipField, ElementID: c.coordinate,
		Targets: []string{c.coordinate}, Value: []byte(`"` + c.coordinate + `"`),
	}
	result, err := authorizer.DecideOperation(ctx, authorizedEvent(c.owner, c.resolved.Repository), operation)
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result = %#v err=%v", result, err)
	}
	var _ indexer.AuthorizationResult = result
}
