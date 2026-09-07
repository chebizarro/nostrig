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

// The canonical registry methods a signed grant must scope to act on
// notification state. Naming methods rather than inventing notification
// permissions keeps one authority vocabulary, exactly as the view methods do.
const (
	NotifyPreferencesGetMethod = "notify-prefs/get"
	NotifyPreferencesSetMethod = "notify-prefs/set"

	InboxListMethod    = "inbox/list"
	InboxReadMethod    = "inbox/read"
	InboxSnoozeMethod  = "inbox/snooze"
	InboxDismissMethod = "inbox/dismiss"
	InboxAdvanceMethod = "inbox/advance"

	// NotificationDeliverMethod is the method a notification worker's grant
	// must scope to. It is deliberately not an inbox method: publishing a
	// delivery to somebody and reading your own inbox are opposite acts, and a
	// grant that admitted the second must never admit the first.
	NotificationDeliverMethod = "notification/deliver"
)

var inboxActionMethods = map[protocol.InboxActionV1]string{
	protocol.InboxActionRead:    InboxReadMethod,
	protocol.InboxActionSnooze:  InboxSnoozeMethod,
	protocol.InboxActionDismiss: InboxDismissMethod,
	protocol.InboxActionAdvance: InboxAdvanceMethod,
}

// InboxMethodForAction reports the registry method a signed inbox revision acts
// under. It is exported because the publication path and the index must agree
// on the mapping rather than each keeping a copy.
func InboxMethodForAction(action protocol.InboxActionV1) (string, bool) {
	method, ok := inboxActionMethods[action]
	return method, ok
}

// NotificationPermissionResolver answers whether a signer holds an active,
// scope-matching grant for a notification action. It is satisfied by the landed
// team-policy resolver and kept optional so a deployment without projected
// grant state fails closed rather than failing to build.
type NotificationPermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithNotificationPermissionResolver attaches the effective-permission resolver
// used to authorize delegated owner devices and notification workers.
func (a *IndexerAuthorizer) WithNotificationPermissionResolver(resolver NotificationPermissionResolver) *IndexerAuthorizer {
	a.notifications = resolver
	return a
}

var (
	_ indexer.NotificationPreferencesAuthorizer = (*IndexerAuthorizer)(nil)
	_ indexer.InboxStateAuthorizer              = (*IndexerAuthorizer)(nil)
	_ indexer.NotificationDeliveryAuthorizer    = (*IndexerAuthorizer)(nil)
)

// DecideNotificationPreferences authorizes one principal's own preferences.
//
// It is owner-only in every case. What somebody wants to be told about is a
// statement only they can make, so no repository authority and no
// administrative role substitutes for it -- admitting one would let an operator
// mute a person's notifications on their behalf, which is indistinguishable
// from the person having asked for silence. A delegated device key acts as its
// root principal, exactly as it does everywhere else.
func (a *IndexerAuthorizer) DecideNotificationPreferences(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.NotificationPreferencesV1) (indexer.AuthorizationResult, error) {
	return a.decideOwnerKeyedNotificationState(ctx, event, ownerKeyedNotificationRequest{
		repository:    payload.Repository,
		policy:        payload.Policy,
		policyEventID: payload.PolicyEventID,
		owner:         payload.Owner,
		method:        NotifyPreferencesSetMethod,
		subject:       "notification preferences",
	})
}

// DecideInboxState authorizes one principal's own read, snooze, dismissal, or
// cursor advance. Owner-only for the same reason preferences are: marking
// somebody else's notification read is a claim about what they have seen.
func (a *IndexerAuthorizer) DecideInboxState(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.InboxStateV1) (indexer.AuthorizationResult, error) {
	method, ok := InboxMethodForAction(payload.Action)
	if !ok {
		return unresolvedResult(fmt.Sprintf("inbox action %q has no authorizing method", payload.Action)), nil
	}
	return a.decideOwnerKeyedNotificationState(ctx, event, ownerKeyedNotificationRequest{
		repository:    payload.Repository,
		policy:        payload.Policy,
		policyEventID: payload.PolicyEventID,
		owner:         payload.Owner,
		method:        method,
		subject:       "inbox state",
	})
}

type ownerKeyedNotificationRequest struct {
	repository    string
	policy        string
	policyEventID string
	owner         string
	method        string
	subject       string
}

// decideOwnerKeyedNotificationState is the shared owner rule.
//
// A direct signature by the owner needs no grant at all: a person stating what
// they want to hear about, or marking something read, is their own business,
// and requiring projected grant evidence for it would mean a new contributor
// could not silence a notification until somebody granted them a role.
func (a *IndexerAuthorizer) decideOwnerKeyedNotificationState(ctx context.Context, event indexer.AuthorizedEvent, request ownerKeyedNotificationRequest) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, request.repository, request.policy, request.policyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == request.owner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.notifications == nil {
		// The signer is not the owner. Only certified delegation could make
		// this legitimate, and that evidence is exactly what is missing.
		return unresolvedResult("notification permission resolver is not configured"), nil
	}
	decision, err := a.notifications.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: request.repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical, Method: request.method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if decision.RootPrincipal != request.owner {
			// A grant proves this signer may act; it does not make them the
			// owner. Only a device key acting for the owner passes here.
			return deniedResult(resolved, fmt.Sprintf("%s must be signed by its owner or by a key delegated by that owner", request.subject)), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("%s signer holds no matching active grant: %s", request.subject, decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("%s authority is unresolved: %s", request.subject, decision.Detail)), nil
	}
}

// DecideNotificationDelivery authorizes one worker-signed delivery.
//
// This is the one notification decision that is not about authorship. A
// delivery is a statement made *to* somebody by a machine acting for the
// repository, so the signer needs a complete, active, unexpired grant that
// carries the notification-worker role, scopes to this repository and to the
// source's own team, admits the notification/deliver method, and binds the
// exact worker identity the payload names.
//
// The identity check is deliberately stricter than the shared resolver's. That
// resolver treats an unconstrained chain as compatible with any asserted
// identity, which is right for a request that merely mentions a worker; here
// the identity is the accountability record printed on every delivery, so a
// chain that binds none of them cannot authorize one. Empty never matches.
func (a *IndexerAuthorizer) DecideNotificationDelivery(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.NotificationDeliveryV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	if payload.WorkerIdentity == "" {
		return deniedResult(resolved, "a notification delivery must name the worker identity accountable for it"), nil
	}
	if a.notifications == nil {
		// Repository ownership is deliberately not a fallback here. Nothing
		// about owning a repository makes a key a notification worker, and a
		// delivery admitted on that basis would carry a worker identity no
		// grant ever bound.
		return unresolvedResult("notification permission resolver is not configured"), nil
	}
	decision, err := a.notifications.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		// A repository-wide delivery carries no team and resolves against
		// repository-wide authority; a team-scoped one resolves against its own
		// team, so a worker for one team cannot notify about another's work.
		Team:           payload.Team,
		Method:         NotificationDeliverMethod,
		WorkerIdentity: payload.WorkerIdentity,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !notificationWorkerGrant(decision) {
			return deniedResult(resolved, "notification delivery signer holds no notification-worker role"), nil
		}
		if decision.WorkerIdentity == "" || decision.WorkerIdentity != payload.WorkerIdentity {
			return deniedResult(resolved, "notification delivery worker identity is not bound by the signer's grant chain"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("notification delivery signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("notification delivery authority is unresolved: %s", decision.Detail)), nil
	}
}

// notificationWorkerGrant requires the reserved role explicitly.
//
// It inherits from nothing. An admin, an operator, and a dispatcher are all
// broader authorities than a notification worker in every other sense, and none
// of them is one: deriving who should be told about what, and sending it to
// them privately, is a capability somebody has to have been given on purpose.
func notificationWorkerGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if role == protocol.GrantRoleNotificationWorker {
			return true
		}
	}
	return false
}
