package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The canonical registry methods a signed grant must scope to act on a project.
// Naming methods rather than inventing project permissions keeps one authority
// vocabulary: a grant that may call project/update is exactly a grant that may
// edit a project.
const (
	ProjectCreateMethod    = "project/create"
	ProjectUpdateMethod    = "project/update"
	ProjectArchiveMethod   = "project/archive"
	InitiativeCreateMethod = "initiative/create"
	InitiativeUpdateMethod = "initiative/update"
	// ProjectHealthAddMethod is the method a health append is scoped to.
	ProjectHealthAddMethod = "project/health-add"
	// ProjectAddTaskMethod and ProjectRemoveTaskMethod are the methods task
	// membership is scoped to. Membership travels as an ordinary task
	// operation, so without naming these the only scope a grant could carry
	// would be the task one -- and a signer able to edit a task would silently
	// be able to move it between projects.
	ProjectAddTaskMethod    = "project/add-task"
	ProjectRemoveTaskMethod = "project/remove-task"
)

// ClassifyProjectMembershipOperation reports the project-scoped method a task
// operation acts under, and the project coordinate it acts on.
//
// The coordinate comes from the operation's exact target rather than from any
// caller assertion: the target is what a relay indexes, and the protocol
// already requires it to equal the element id and the value.
func ClassifyProjectMembershipOperation(operation protocol.Operation) (method, coordinate string, ok bool) {
	if operation.Field != protocol.ProjectMembershipField || len(operation.Targets) != 1 {
		return "", "", false
	}
	target := operation.Targets[0]
	if _, _, repository, _, err := protocol.ParseProjectCoordinate(target); err != nil || repository != operation.Repository {
		return "", "", false
	}
	switch operation.Op {
	case protocol.OpSetAdd:
		return ProjectAddTaskMethod, target, true
	case protocol.OpSetRemove:
		return ProjectRemoveTaskMethod, target, true
	default:
		return "", "", false
	}
}

// verifyProjectMembership narrows an already-allowed task operation that moves
// a task between projects.
//
// Repository write authority is not project authority. A membership change
// alters what a project rolls up, so it is additionally resolved against the
// project's own scope and refused for an archived project -- and evidence that
// has not arrived leaves the operation retryable rather than admitted.
func (a *IndexerAuthorizer) verifyProjectMembership(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, resolved ResolvedPolicy, allowed indexer.AuthorizationResult) (indexer.AuthorizationResult, error) {
	method, coordinate, ok := ClassifyProjectMembershipOperation(operation)
	if !ok {
		if operation.Field == protocol.ProjectMembershipField {
			return deniedResult(resolved, "project membership requires exactly one project-coordinate target"), nil
		}
		return allowed, nil
	}
	if a.projectState == nil {
		return unresolvedResult("project state resolver is not configured"), nil
	}
	decision, err := a.projectState.ResolveCurrent(ctx, project.ResolutionRequest{
		Repository: operation.Repository, Coordinate: coordinate, RequireComplete: true,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("project membership names a project that is not projected: %s", decision.Evidence.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("project membership evidence is unresolved: %s", decision.Evidence.Detail)), nil
	}
	if decision.Project.Archived() {
		return deniedResult(resolved, "an archived project accepts no membership changes"), nil
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowed, nil
	}
	if a.projects == nil {
		return unresolvedResult("project permission resolver is not configured"), nil
	}
	granted, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: operation.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical,
		Team:  decision.Project.Team, Project: coordinate, Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch granted.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectOwnerOrLead(granted.RootPrincipal, decision.Project) {
			return deniedResult(resolved, "only the project owner or lead may change its membership"), nil
		}
		return allowed, nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("project membership signer holds no matching active grant: %s", granted.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("project membership authority is unresolved: %s", granted.Detail)), nil
	}
}

// ProjectPermissionResolver answers whether a signer holds an active,
// scope-matching grant for a project action. It is satisfied by the landed
// team-policy resolver and kept optional so a deployment without projected
// grant state fails closed rather than failing to build.
type ProjectPermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// ProjectStateResolver reads the project evidence an authorization decision
// needs: the project a successor claims to replace, and the exact revision a
// health update pins.
//
// It is a narrow reader rather than the whole resolver because authorization
// must not be able to reach into unrelated projection state, and because a
// deployment that cannot read projects has to fail closed rather than guess.
type ProjectStateResolver interface {
	ResolveCurrent(context.Context, project.ResolutionRequest) (project.ResolutionDecision, error)
	ResolveRevision(context.Context, project.ResolutionRequest) (project.ResolutionDecision, error)
}

// WithProjectPermissionResolver attaches the effective-permission resolver used
// to authorize non-owner project mutations.
func (a *IndexerAuthorizer) WithProjectPermissionResolver(resolver ProjectPermissionResolver) *IndexerAuthorizer {
	a.projects = resolver
	return a
}

// WithProjectStateResolver attaches the reader used to resolve the project a
// revision or health update acts on.
func (a *IndexerAuthorizer) WithProjectStateResolver(resolver ProjectStateResolver) *IndexerAuthorizer {
	a.projectState = resolver
	return a
}

var _ indexer.ProjectAuthorizer = (*IndexerAuthorizer)(nil)
var _ indexer.ProjectHealthAuthorizer = (*IndexerAuthorizer)(nil)

// projectAdministrativeRoles are the signed roles whose holders may act on a
// project. It matches the workflow set: deciding what a project is and when it
// ships is a planning-administrative act, and a team lead is exactly the role
// that performs it.
var projectAdministrativeRoles = map[protocol.GrantRole]struct{}{
	protocol.GrantRoleAdmin:             {},
	protocol.GrantRoleOperator:          {},
	protocol.GrantRoleMaintainer:        {},
	protocol.GrantRoleOrganizationAdmin: {},
	protocol.GrantRoleOrganizationOwner: {},
	protocol.GrantRoleTeamLead:          {},
}

// DecideProject authorizes a caller-signed project-family entity against the
// exact policy revision it pins.
//
// The revision's own shape decides which action is being authorized: a revision
// with no predecessor is a create, one that sets archived_at is an archive, and
// anything else is an update. Trusting a caller-supplied action would let an
// archive be authorized as an ordinary edit.
//
// Beyond the signed grant, ownership narrows. A create must name its own signer
// as owner, because an owner who never signed anything is a claim rather than a
// fact. An update must come from the current owner or lead, and an archive from
// the owner alone. Narrowing runs against the resolved root principal, never the
// device key: a delegated signer acts as its root, and comparing the device key
// would refuse every legitimate delegation.
func (a *IndexerAuthorizer) DecideProject(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}

	method := ProjectUpdateMethod
	switch {
	case payload.PreviousEventID == "":
		method = ProjectCreateMethod
		if payload.Variant == protocol.ProjectVariantInitiative {
			method = InitiativeCreateMethod
		}
	case payload.Archived():
		method = ProjectArchiveMethod
	case payload.Variant == protocol.ProjectVariantInitiative:
		method = InitiativeUpdateMethod
	}

	if event.PubKey == resolved.RepositoryOwner {
		// The repository owner is the implicit root authority; ownership
		// narrowing does not apply to the identity that authorizes the policy
		// every other grant hangs from. Deciding this before the predecessor is
		// read is deliberate: the owner path needs no predecessor, so a
		// deployment with no project reader still projects owner-signed
		// projects instead of quarantining them.
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}

	// A create has no predecessor to read, so its ownership rule is decidable
	// from the payload alone. Every other action needs the project it replaces.
	var current protocol.ProjectV1
	if method != ProjectCreateMethod && method != InitiativeCreateMethod {
		decision, unresolvedErr := a.resolveProjectForAuthorization(ctx, payload.Repository, payload.ProjectCoordinate)
		if unresolvedErr != nil {
			return unresolvedResult(unresolvedErr.Error()), nil
		}
		if decision == nil {
			return unresolvedResult("the project this revision replaces has not been projected"), nil
		}
		current = *decision
	}
	if a.projects == nil {
		// Without projected grant state there is no evidence that this signer
		// holds project authority, so the entity stays retryable rather than
		// being admitted or rejected on a guess.
		return unresolvedResult("project permission resolver is not configured"), nil
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Team:       payload.Team,
		Project:    projectScopeFor(method, payload.ProjectCoordinate),
		Method:     method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("project signer holds no administrative role for %s", payload.ProjectCoordinate)), nil
		}
		if reason := narrowProjectOwnership(method, decision.RootPrincipal, payload, current); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("project signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("project authority is unresolved: %s", decision.Detail)), nil
	}
}

// DecideProjectHealth authorizes one caller-signed health update.
//
// A health update is a statement about a project, so it needs the project: the
// pinned revision must resolve, must belong to that project, and the project
// must not be archived. Owner or lead may report health, because health is the
// planning judgement those two roles exist to make.
func (a *IndexerAuthorizer) DecideProjectHealth(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	if a.projectState == nil {
		return unresolvedResult("project state resolver is not configured"), nil
	}
	// The pinned revision is what the author described, so it is what the
	// decision is made against; resolving the current revision instead would
	// judge a replayed update by state it never saw.
	pinned, err := a.projectState.ResolveRevision(ctx, project.ResolutionRequest{
		Repository: operation.Repository, Coordinate: payload.Project,
		EventID: payload.ProjectEventID, RequireComplete: true,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch pinned.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		return unresolvedResult(fmt.Sprintf("pinned project revision is not retained: %s", pinned.Evidence.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("pinned project revision is unresolved: %s", pinned.Evidence.Detail)), nil
	}
	if pinned.Project.ProjectCoordinate != payload.Project {
		return deniedResult(resolved, "pinned revision belongs to a different project"), nil
	}
	if pinned.Project.Archived() {
		return deniedResult(resolved, "an archived project accepts no health updates"), nil
	}

	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.projects == nil {
		return unresolvedResult("project permission resolver is not configured"), nil
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: operation.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Team:       pinned.Project.Team,
		Project:    payload.Project,
		Method:     ProjectHealthAddMethod,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("project health signer holds no administrative role for %s", payload.Project)), nil
		}
		if !projectOwnerOrLead(decision.RootPrincipal, pinned.Project) {
			return deniedResult(resolved, "project health may be reported only by the project owner or lead"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("project health signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("project health authority is unresolved: %s", decision.Detail)), nil
	}
}

// resolveProjectForAuthorization reads the current project a revision replaces.
// A miss returns nil rather than an error so the caller can report it as
// unresolved: a project that has not arrived is not a project that says no.
func (a *IndexerAuthorizer) resolveProjectForAuthorization(ctx context.Context, repository, coordinate string) (*protocol.ProjectV1, error) {
	if a.projectState == nil {
		return nil, fmt.Errorf("project state resolver is not configured")
	}
	decision, err := a.projectState.ResolveCurrent(ctx, project.ResolutionRequest{
		Repository: repository, Coordinate: coordinate, RequireComplete: true,
	})
	if err != nil {
		return nil, err
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
		return nil, nil
	}
	payload := decision.Project
	return &payload, nil
}

// projectScopeFor decides which project scope a request carries.
//
// A create carries none: the project does not exist yet, so a grant scoped to
// it would be a scope the signer minted for itself. Creating requires
// repository-wide project authority instead.
func projectScopeFor(method, coordinate string) string {
	if method == ProjectCreateMethod || method == InitiativeCreateMethod {
		return ""
	}
	return coordinate
}

// narrowProjectOwnership applies the ownership rule for one action after a
// signed grant has already allowed it. It can only narrow.
func narrowProjectOwnership(method, rootPrincipal string, payload, current protocol.ProjectV1) string {
	if rootPrincipal == "" {
		return "project authority resolved no root principal"
	}
	switch method {
	case ProjectCreateMethod, InitiativeCreateMethod:
		if payload.Owner != rootPrincipal {
			return "a project must name its own creator as owner"
		}
		return ""
	case ProjectArchiveMethod:
		if current.Owner != rootPrincipal {
			return "only the project owner may archive it"
		}
		return ""
	default:
		if !projectOwnerOrLead(rootPrincipal, current) {
			return "only the project owner or lead may revise it"
		}
		if payload.Owner != current.Owner && current.Owner != rootPrincipal {
			// Handing a project to a new owner is the owner's decision alone.
			// The new owner's name grants nothing by itself, so a lead cannot
			// use it to move the project out of the owner's reach.
			return "only the project owner may change its owner"
		}
		if payload.Lead != current.Lead && current.Owner != rootPrincipal {
			return "only the project owner may change its lead"
		}
		return ""
	}
}

func projectOwnerOrLead(principal string, current protocol.ProjectV1) bool {
	if principal == "" {
		return false
	}
	return principal == current.Owner || (current.Lead != "" && principal == current.Lead)
}

func projectAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := projectAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
