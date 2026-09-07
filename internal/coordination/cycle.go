package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The canonical registry methods a signed grant must scope to act on a cycle.
// Naming methods rather than inventing cycle permissions keeps one authority
// vocabulary: a grant that may call cycle/update is exactly a grant that may
// change a cycle.
const (
	CycleCreateMethod   = "cycle/create"
	CycleUpdateMethod   = "cycle/update"
	CycleCloseMethod    = "cycle/close"
	CycleRolloverMethod = "cycle/rollover"
	// CycleAddTaskMethod and CycleRemoveTaskMethod are the methods task
	// membership is scoped to. Membership travels as an ordinary scalar task
	// operation, so without naming these the only scope a grant could carry
	// would be the task one -- and a signer able to edit a task would silently
	// be able to move it between cycles, and therefore between two teams'
	// velocity records.
	CycleAddTaskMethod    = "cycle/add-task"
	CycleRemoveTaskMethod = "cycle/remove-task"
)

// cycleActionMethods maps each signed revision action onto the exact method a
// grant must admit.
//
// The action is read from the signed payload rather than from the command,
// because the index authorizes an event that arrives from a relay with no
// command attached. A rollover's two revisions are deliberately distinct
// methods from an ordinary create and close: a grant that may run the team's
// cycles is not automatically a grant that may move every unfinished task in
// them.
var cycleActionMethods = map[protocol.CycleRevisionAction]string{
	protocol.CycleActionCreate:            CycleCreateMethod,
	protocol.CycleActionUpdate:            CycleUpdateMethod,
	protocol.CycleActionClose:             CycleCloseMethod,
	protocol.CycleActionRolloverSuccessor: CycleRolloverMethod,
	protocol.CycleActionRolloverClose:     CycleRolloverMethod,
}

// CycleMethodForAction reports the registry method a signed cycle revision acts
// under. It is exported because the publication path and the index must agree
// on the mapping rather than each keeping a copy.
func CycleMethodForAction(action protocol.CycleRevisionAction) (string, bool) {
	method, ok := cycleActionMethods[action]
	return method, ok
}

// ClassifyCycleMembershipOperation reports the cycle-scoped method a task
// operation acts under, and the cycle coordinate it acts on.
//
// The coordinate comes from the operation's exact target rather than from any
// caller assertion: the target is what a relay indexes, and the protocol already
// requires it to equal the value on a set and to name the cycle being left on a
// clear.
func ClassifyCycleMembershipOperation(operation protocol.Operation) (method, coordinate string, ok bool) {
	if operation.Field != protocol.CycleMembershipField || len(operation.Targets) != 1 {
		return "", "", false
	}
	target := operation.Targets[0]
	if _, repository, _, _, err := protocol.ParseCycleCoordinate(target); err != nil || repository != operation.Repository {
		return "", "", false
	}
	switch operation.Op {
	case protocol.OpFieldSet:
		return CycleAddTaskMethod, target, true
	case protocol.OpFieldClear:
		return CycleRemoveTaskMethod, target, true
	default:
		return "", "", false
	}
}

// verifyCycleMembership narrows an already-allowed task operation that moves a
// task between cycles.
//
// Repository write authority is not cycle authority. A membership change alters
// what a cycle's velocity will record, so it is additionally resolved against
// the cycle's own scope -- and evidence that has not arrived leaves the
// operation retryable rather than admitted.
func (a *IndexerAuthorizer) verifyCycleMembership(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, resolved ResolvedPolicy, allowed indexer.AuthorizationResult) (indexer.AuthorizationResult, error) {
	method, coordinate, ok := ClassifyCycleMembershipOperation(operation)
	if !ok {
		if operation.Field == protocol.CycleMembershipField {
			return deniedResult(resolved, "cycle membership requires exactly one cycle-coordinate target"), nil
		}
		return allowed, nil
	}
	scope, _, team, _, err := protocol.ParseCycleCoordinate(coordinate)
	if err != nil {
		return deniedResult(resolved, fmt.Sprintf("cycle membership target: %v", err)), nil
	}
	_ = scope
	if event.PubKey == resolved.RepositoryOwner {
		return allowed, nil
	}
	if a.cycles == nil {
		return unresolvedResult("cycle permission resolver is not configured"), nil
	}
	granted, err := a.cycles.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: operation.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical,
		Team:  team, Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch granted.Resolution {
	case indexstore.AuthorizationAllowed:
		if !cycleAdministrativeGrant(granted) {
			return deniedResult(resolved, fmt.Sprintf("cycle membership signer holds no administrative role for %s", coordinate)), nil
		}
		return allowed, nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("cycle membership signer holds no matching active grant: %s", granted.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("cycle membership authority is unresolved: %s", granted.Detail)), nil
	}
}

// CyclePermissionResolver answers whether a signer holds an active,
// scope-matching grant for a cycle action. It is satisfied by the landed
// team-policy resolver and kept optional so a deployment without projected
// grant state fails closed rather than failing to build.
type CyclePermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithCyclePermissionResolver attaches the effective-permission resolver used
// to authorize non-owner cycle publication.
func (a *IndexerAuthorizer) WithCyclePermissionResolver(resolver CyclePermissionResolver) *IndexerAuthorizer {
	a.cycles = resolver
	return a
}

var _ indexer.CycleAuthorizer = (*IndexerAuthorizer)(nil)

// cycleAdministrativeRoles are the signed roles whose holders may act on a
// cycle. It matches the workflow and project sets: deciding when a team's
// timebox runs and what it commits to is a planning-administrative act, and a
// team lead is exactly the role that performs it.
var cycleAdministrativeRoles = map[protocol.GrantRole]struct{}{
	protocol.GrantRoleAdmin:             {},
	protocol.GrantRoleOperator:          {},
	protocol.GrantRoleMaintainer:        {},
	protocol.GrantRoleOrganizationAdmin: {},
	protocol.GrantRoleOrganizationOwner: {},
	protocol.GrantRoleTeamLead:          {},
}

// DecideCycle authorizes a caller-signed cycle entity against the exact policy
// revision it pins.
//
// The anchor repository owner is the implicit root authority. Any other signer
// needs a complete, active, unexpired grant for that repository (and, for a
// team cycle, that team) whose method scope admits the method this action maps
// to and whose effective roles are administrative. Beyond the grant, a root
// revision must name its own signer as creator: a creator who never signed
// anything is a claim rather than a fact. Narrowing runs against the resolved
// root principal, never the device key, so a delegated signer acts as its root
// instead of being refused for delegating.
//
// The static ACL is never consulted here: a local file may narrow what a signed
// authority can do, but it can never be the reason an entity is admitted on the
// wire. Nothing in the payload -- the team it names, the creator it names, the
// sequence it claims -- confers authority.
func (a *IndexerAuthorizer) DecideCycle(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.CycleV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	scope, err := payload.Scope()
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	method, ok := CycleMethodForAction(payload.Action)
	if !ok {
		return unresolvedResult(fmt.Sprintf("cycle action %q has no authorizing method", payload.Action)), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner {
		// The repository owner is the implicit root authority; creator narrowing
		// does not apply to the identity that authorizes the policy every other
		// grant hangs from.
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.cycles == nil {
		// Without projected grant state there is no evidence that this signer
		// holds cycle authority, so the entity stays retryable rather than being
		// admitted or rejected on a guess.
		return unresolvedResult("cycle permission resolver is not configured"), nil
	}
	decision, err := a.cycles.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Team:       payload.Team,
		Method:     method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !cycleAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("cycle signer holds no administrative role for %s", scope)), nil
		}
		if reason := narrowCycleCreator(payload, decision.RootPrincipal); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("cycle signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("cycle authority is unresolved: %s", decision.Detail)), nil
	}
}

// narrowCycleCreator applies the creator rule for a root revision after a
// signed grant has already allowed it. It can only narrow, and it applies only
// to roots: a later revision may legitimately be signed by a different
// authorized key, and the creator it carries is the immutable record of who
// opened the cycle rather than a claim about who is writing now.
func narrowCycleCreator(payload protocol.CycleV1, rootPrincipal string) string {
	if !payload.Action.Root() {
		return ""
	}
	if rootPrincipal == "" {
		return "cycle authority resolved no root principal"
	}
	if payload.Creator != rootPrincipal {
		return "a cycle must name its own creator"
	}
	return ""
}

func cycleAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := cycleAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
