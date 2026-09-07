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

// The canonical registry methods a signed grant must scope to act on a
// dashboard. There is deliberately no dashboard/share: one create method
// covers every scope, and the scope's own rule — authorship for a personal
// dashboard, an administrative grant for a shared one — decides who may use
// it, exactly as DecideDashboard forks below.
const (
	DashboardCreateMethod = "dashboard/create"
	DashboardUpdateMethod = "dashboard/update"
	DashboardDeleteMethod = "dashboard/delete"
	DashboardGetMethod    = "dashboard/get"
	DashboardListMethod   = "dashboard/list"
)

// dashboardActionMethods maps each signed revision action onto the exact
// method a grant must admit.
var dashboardActionMethods = map[protocol.DashboardRevisionAction]string{
	protocol.DashboardActionCreate: DashboardCreateMethod,
	protocol.DashboardActionUpdate: DashboardUpdateMethod,
	protocol.DashboardActionDelete: DashboardDeleteMethod,
}

// DashboardMethodForAction reports the registry method a signed dashboard
// revision acts under. Exported because the publication path and the index
// must agree on the mapping rather than each keeping a copy.
func DashboardMethodForAction(action protocol.DashboardRevisionAction) (string, bool) {
	method, ok := dashboardActionMethods[action]
	return method, ok
}

var _ indexer.DashboardAuthorizer = (*IndexerAuthorizer)(nil)

// dashboardAdministrativeRoles are the signed roles whose holders may define
// what a team or a repository renders. It matches the saved-view set: choosing
// the shared question is a planning-administrative act.
var dashboardAdministrativeRoles = savedViewAdministrativeRoles

// DecideDashboard authorizes a caller-signed dashboard entity against the
// exact policy revision it pins, under the saved-view scope rules.
//
// A personal dashboard is authorized by authorship and nothing else: its
// signer must be the owner the coordinate names, or a key that
// resolver-certified delegation proves is acting for that owner. A shared
// dashboard is a statement about what a team or a repository renders, so
// authorship confers nothing and the signer needs a complete, active grant
// whose method scope admits this action's method and whose effective roles
// are administrative — or to be the repository owner, the implicit root
// authority for shared state.
func (a *IndexerAuthorizer) DecideDashboard(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.DashboardV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	method, ok := DashboardMethodForAction(payload.Action)
	if !ok {
		return unresolvedResult(fmt.Sprintf("dashboard action %q has no authorizing method", payload.Action)), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}

	if payload.Scope == protocol.ViewScopePersonal {
		return a.decidePersonalDashboard(ctx, event, payload, method, resolved), nil
	}

	if event.PubKey == resolved.RepositoryOwner {
		if reason := narrowDashboardOwner(payload, resolved.RepositoryOwner); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.views == nil {
		// Without projected grant state there is no evidence this signer holds
		// shared-dashboard authority, so the entity stays retryable rather
		// than being admitted or rejected on a guess.
		return unresolvedResult("dashboard permission resolver is not configured"), nil
	}
	decision, err := a.views.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical,
		Team:  payload.Team, Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !dashboardAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("dashboard signer holds no administrative role for %s", payload.ScopeToken)), nil
		}
		if reason := narrowDashboardOwner(payload, decision.RootPrincipal); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("dashboard signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("dashboard authority is unresolved: %s", decision.Detail)), nil
	}
}

// decidePersonalDashboard resolves the authorship rule, exactly as
// decidePersonalView does: a direct signature by the owner needs no grant at
// all, and only a device key delegated by the owner may act otherwise.
func (a *IndexerAuthorizer) decidePersonalDashboard(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.DashboardV1, method string, resolved ResolvedPolicy) indexer.AuthorizationResult {
	if event.PubKey == payload.Owner {
		return allowedResult(resolved, materializer.CapabilityMutation)
	}
	if a.views == nil {
		return unresolvedResult("dashboard permission resolver is not configured")
	}
	decision, err := a.views.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical, Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error())
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if decision.RootPrincipal != payload.Owner {
			return deniedResult(resolved, "a personal dashboard must be signed by its owner or by a key delegated by that owner")
		}
		return allowedResult(resolved, materializer.CapabilityMutation)
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("dashboard signer holds no matching active grant: %s", decision.Detail))
	default:
		return unresolvedResult(fmt.Sprintf("dashboard authority is unresolved: %s", decision.Detail))
	}
}

// narrowDashboardOwner applies the owner rule for a root revision after a
// signed grant has already allowed it, exactly as narrowSavedViewOwner does.
func narrowDashboardOwner(payload protocol.DashboardV1, rootPrincipal string) string {
	if !payload.Action.Root() {
		return ""
	}
	if rootPrincipal == "" {
		return "dashboard authority resolved no root principal"
	}
	if payload.Owner != rootPrincipal {
		return "a dashboard must name its own author as owner"
	}
	return ""
}

func dashboardAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := dashboardAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
