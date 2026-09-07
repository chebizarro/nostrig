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

// The canonical registry methods a signed grant must scope to act on a saved
// view or on one principal's intent about it. Naming methods rather than
// inventing view permissions keeps one authority vocabulary: a grant that may
// call view/share is exactly a grant that may publish a shared view.
const (
	ViewCreateMethod = "view/create"
	// ViewShareMethod is deliberately distinct from ViewCreateMethod. Creating
	// your own personal view and defining what a whole team looks at are
	// different acts, and a grant that admits the first must not admit the
	// second.
	ViewShareMethod  = "view/share"
	ViewUpdateMethod = "view/update"
	ViewDeleteMethod = "view/delete"
	ViewGetMethod    = "view/get"
	ViewListMethod   = "view/list"
	ViewRunMethod    = "view/run"

	ViewFavoriteMethod    = "view/favorite"
	ViewUnfavoriteMethod  = "view/unfavorite"
	ViewSubscribeMethod   = "view/subscribe"
	ViewUnsubscribeMethod = "view/unsubscribe"
)

// savedViewActionMethods maps each signed revision action onto the exact method
// a grant must admit.
//
// A root revision's method depends on its scope, not only on its action: the
// contract already refuses `create` for a shared scope and `share` for a
// personal one, so the mapping is total without a second rule.
var savedViewActionMethods = map[protocol.SavedViewRevisionAction]string{
	protocol.SavedViewActionCreate: ViewCreateMethod,
	protocol.SavedViewActionShare:  ViewShareMethod,
	protocol.SavedViewActionUpdate: ViewUpdateMethod,
	protocol.SavedViewActionDelete: ViewDeleteMethod,
}

// SavedViewMethodForAction reports the registry method a signed view revision
// acts under. It is exported because the publication path and the index must
// agree on the mapping rather than each keeping a copy.
func SavedViewMethodForAction(action protocol.SavedViewRevisionAction) (string, bool) {
	method, ok := savedViewActionMethods[action]
	return method, ok
}

var viewIntentActionMethods = map[protocol.ViewIntentAction]string{
	protocol.ViewIntentFavorite:    ViewFavoriteMethod,
	protocol.ViewIntentUnfavorite:  ViewUnfavoriteMethod,
	protocol.ViewIntentSubscribe:   ViewSubscribeMethod,
	protocol.ViewIntentUnsubscribe: ViewUnsubscribeMethod,
}

// ViewIntentMethodForAction reports the registry method a signed intent acts
// under.
func ViewIntentMethodForAction(action protocol.ViewIntentAction) (string, bool) {
	method, ok := viewIntentActionMethods[action]
	return method, ok
}

// ViewPermissionResolver answers whether a signer holds an active,
// scope-matching grant for a view action. It is satisfied by the landed
// team-policy resolver and kept optional so a deployment without projected
// grant state fails closed rather than failing to build.
type ViewPermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithViewPermissionResolver attaches the effective-permission resolver used to
// authorize shared-view publication and delegated personal authorship.
func (a *IndexerAuthorizer) WithViewPermissionResolver(resolver ViewPermissionResolver) *IndexerAuthorizer {
	a.views = resolver
	return a
}

var (
	_ indexer.SavedViewAuthorizer      = (*IndexerAuthorizer)(nil)
	_ indexer.ViewUserIntentAuthorizer = (*IndexerAuthorizer)(nil)
)

// savedViewAdministrativeRoles are the signed roles whose holders may define
// what a team or a repository looks at. It matches the cycle, project, and
// workflow sets: choosing the shared question is a planning-administrative act.
var savedViewAdministrativeRoles = map[protocol.GrantRole]struct{}{
	protocol.GrantRoleAdmin:             {},
	protocol.GrantRoleOperator:          {},
	protocol.GrantRoleMaintainer:        {},
	protocol.GrantRoleOrganizationAdmin: {},
	protocol.GrantRoleOrganizationOwner: {},
	protocol.GrantRoleTeamLead:          {},
}

// DecideSavedView authorizes a caller-signed saved-view entity against the exact
// policy revision it pins.
//
// The two scopes are governed by different rules on purpose.
//
// A personal view is authorized by authorship and by nothing else. Its signer
// must be the owner the coordinate names, or a key that resolver-certified
// delegation proves is acting for that owner. The repository owner is
// deliberately not admitted here: repository authority is the power to decide
// what the repository does, not the power to rewrite what another person has
// saved for themselves, and admitting it would make "personal" a label rather
// than a rule.
//
// A shared view is the opposite: it is a statement about what a team or a
// repository looks at, so authorship confers nothing and the signer needs a
// complete, active, unexpired grant for this repository -- and, for a team
// view, that exact team -- whose method scope admits this action's method and
// whose effective roles are administrative. A root revision additionally has to
// name its own author as owner: opening an identity in somebody else's name is
// a claim rather than a fact.
//
// The static ACL is never consulted here: a local file may narrow what a signed
// authority can do, but it can never be the reason an entity is admitted on the
// wire.
func (a *IndexerAuthorizer) DecideSavedView(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	method, ok := SavedViewMethodForAction(payload.Action)
	if !ok {
		return unresolvedResult(fmt.Sprintf("saved view action %q has no authorizing method", payload.Action)), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}

	if payload.Scope == protocol.ViewScopePersonal {
		return a.decidePersonalView(ctx, event, payload, method, resolved), nil
	}

	if event.PubKey == resolved.RepositoryOwner {
		// The repository owner is the implicit root authority for shared state.
		if reason := narrowSavedViewOwner(payload, resolved.RepositoryOwner); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.views == nil {
		// Without projected grant state there is no evidence this signer holds
		// shared-view authority, so the entity stays retryable rather than being
		// admitted or rejected on a guess.
		return unresolvedResult("view permission resolver is not configured"), nil
	}
	decision, err := a.views.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical,
		// A repository view carries no team, so it resolves against
		// repository-wide authority; a team view resolves against its own team.
		Team:   payload.Team,
		Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !savedViewAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("saved view signer holds no administrative role for %s", payload.ScopeToken)), nil
		}
		if reason := narrowSavedViewOwner(payload, decision.RootPrincipal); reason != "" {
			return deniedResult(resolved, reason), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("saved view signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("saved view authority is unresolved: %s", decision.Detail)), nil
	}
}

// decidePersonalView resolves the authorship rule.
//
// A direct signature by the owner needs no grant at all: a personal view is one
// principal's own statement about their own work, and requiring projected grant
// evidence to make it would mean a new contributor could not save a filter
// until somebody granted them a role.
func (a *IndexerAuthorizer) decidePersonalView(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.SavedViewV1, method string, resolved ResolvedPolicy) indexer.AuthorizationResult {
	if event.PubKey == payload.Owner {
		return allowedResult(resolved, materializer.CapabilityMutation)
	}
	if a.views == nil {
		// The signer is not the owner. Only certified delegation could make this
		// legitimate, and that evidence is exactly what is missing.
		return unresolvedResult("view permission resolver is not configured")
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
			// A grant proves this signer may act; it does not make them the
			// owner. Personal authorship is not delegable to a third party --
			// only a device key acting for the owner passes here.
			return deniedResult(resolved, "a personal saved view must be signed by its owner or by a key delegated by that owner")
		}
		return allowedResult(resolved, materializer.CapabilityMutation)
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("saved view signer holds no matching active grant: %s", decision.Detail))
	default:
		return unresolvedResult(fmt.Sprintf("saved view authority is unresolved: %s", decision.Detail))
	}
}

// DecideViewUserIntent authorizes one principal's own favorite or subscription.
//
// It is owner-only in every case, including for a Slack-channel target: an
// intent is a statement about what one principal wants, and nobody else's
// authority can make that statement for them. A delegated device key acts as
// its root principal, exactly as it does everywhere else.
//
// Whether a target may actually be delivered to is not decided here. Nothing
// delivers yet, and an authority rule for a channel this contract does not
// deliver to would be a rule with no observable meaning; it belongs with the
// delivery workstream that gives it one.
func (a *IndexerAuthorizer) DecideViewUserIntent(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.ViewUserIntentV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	method, ok := ViewIntentMethodForAction(payload.Action)
	if !ok {
		return unresolvedResult(fmt.Sprintf("view intent action %q has no authorizing method", payload.Action)), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == payload.Owner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.views == nil {
		return unresolvedResult("view permission resolver is not configured"), nil
	}
	decision, err := a.views.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical, Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if decision.RootPrincipal != payload.Owner {
			return deniedResult(resolved, "a view intent must be signed by its owner or by a key delegated by that owner"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("view intent signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("view intent authority is unresolved: %s", decision.Detail)), nil
	}
}

// narrowSavedViewOwner applies the owner rule for a root revision after a signed
// grant has already allowed it. It can only narrow, and it applies only to
// roots: a later revision may legitimately be signed by a different authorized
// key, and the owner it carries is the immutable record of who opened the view
// rather than a claim about who is writing now.
func narrowSavedViewOwner(payload protocol.SavedViewV1, rootPrincipal string) string {
	if !payload.Action.Root() {
		return ""
	}
	if rootPrincipal == "" {
		return "saved view authority resolved no root principal"
	}
	if payload.Owner != rootPrincipal {
		return "a saved view must name its own author as owner"
	}
	return ""
}

func savedViewAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := savedViewAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
