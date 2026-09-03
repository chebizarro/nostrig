package coordination

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeNotificationPermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeNotificationPermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

func (c teamPolicyContext) preferencesPayload(owner string) protocol.NotificationPreferencesV1 {
	return protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: c.resolved.Repository, Owner: owner,
		Action: protocol.NotificationPreferenceActionSet,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
	}
}

func (c teamPolicyContext) inboxPayload(t *testing.T, owner string) protocol.InboxStateV1 {
	t.Helper()
	bucket, err := protocol.InboxItemBucket(strings.Repeat("7", 64))
	if err != nil {
		t.Fatal(err)
	}
	at := int64(1_700_000_000)
	return protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: c.resolved.Repository, Owner: owner,
		Bucket: bucket, Action: protocol.InboxActionRead,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, ReadAt: &at,
	}
}

func (c teamPolicyContext) deliveryPayload(t *testing.T, recipient, workerIdentity, team string) protocol.NotificationDeliveryV1 {
	t.Helper()
	pins := protocol.NotificationRulePinsV1{
		EvaluatorRevision: protocol.NotificationEvaluatorRevisionV1,
		Rule:              protocol.NotificationRuleTaskAssigned,
		SubjectType:       protocol.NotificationSubjectTask, Subject: "task-1", Team: team,
		ActorRoot: c.owner, PolicyEventID: c.resolved.EventID,
		PreferenceDigest: strings.Repeat("2", 64),
	}
	revision, err := protocol.NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.Repeat("3", 64)
	key, err := protocol.NotificationIdempotencyKeyV1(recipient, source, revision, protocol.NotificationChannelInbox)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalNotificationDeliveryV1(protocol.NotificationDeliveryV1{
		Schema: protocol.SchemaNotificationDeliveryV1, Repository: c.resolved.Repository, Recipient: recipient,
		WorkerIdentity: workerIdentity, SourceType: protocol.NotificationSourceTask,
		SourceEventID: source, SourceCreatedAt: 1_700_000_000,
		Rule: protocol.NotificationRuleTaskAssigned, RuleRevision: revision,
		Channel: protocol.NotificationChannelInbox, SubjectType: protocol.NotificationSubjectTask,
		Subject: "task-1", Team: team, IdempotencyKey: key,
		DerivationEvidence: protocol.NotificationDerivationEvidenceV1{
			Schema: protocol.SchemaNotificationDerivationV1, Repository: c.resolved.Repository,
			Source: protocol.NotificationSourcePinV1{
				Type: protocol.NotificationSourceTask, EventID: source, CreatedAt: 1_700_000_000,
			},
			Pins: pins, VisibilityRevision: strings.Repeat("1", 64),
			EvaluatedAt: 1_700_000_010, Complete: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func (c teamPolicyContext) deliveryOperation(payload protocol.NotificationDeliveryV1) protocol.Operation {
	return protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainNotification, Op: protocol.OpNotificationDeliver,
		Repository: payload.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
	}
}

// What somebody wants to hear about is a statement only they can make. Their
// own signature needs no grant at all -- requiring one would mean a new
// contributor could not mute a notification until somebody granted them a role.
func TestNotificationOwnerStateIsAuthorizedByAuthorship(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})

	preferences := c.preferencesPayload(c.outsider)
	result, err := authorizer.DecideNotificationPreferences(ctx, authorizedEvent(c.outsider, c.resolved.Repository), preferences)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("preferences result=%#v err=%v", result, err)
	}
	inbox := c.inboxPayload(t, c.outsider)
	result, err = authorizer.DecideInboxState(ctx, authorizedEvent(c.outsider, c.resolved.Repository), inbox)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("inbox result=%#v err=%v", result, err)
	}
}

// Repository authority is not authorship. An operator who could mute somebody
// else's notifications would produce silence indistinguishable from that person
// having asked for it.
func TestNotificationOwnerStateRefusesEveryoneElse(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)

	// With no resolver there is no evidence of delegation, so the answer is
	// unresolved and retryable rather than a guess in either direction.
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideNotificationPreferences(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.preferencesPayload(c.outsider))
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("repository owner result=%#v err=%v", result, err)
	}

	// With a resolver that allows the signer but roots them elsewhere, it is a
	// decided no: a grant proves this key may act, not that it is this person.
	permissions := &fakeNotificationPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.owner,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer = NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithNotificationPermissionResolver(permissions)
	result, err = authorizer.DecideNotificationPreferences(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.preferencesPayload(c.outsider))
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("administrative signer result=%#v err=%v", result, err)
	}

	// A delegated device of the owner passes, because it acts as its root.
	permissions.decision.RootPrincipal = c.outsider
	result, err = authorizer.DecideNotificationPreferences(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.preferencesPayload(c.outsider))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("delegated device result=%#v err=%v", result, err)
	}
}

// Each inbox action resolves under its own method, so a grant may admit reading
// without admitting dismissal.
func TestInboxActionsResolveUnderTheirOwnMethods(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeNotificationPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithNotificationPermissionResolver(permissions)

	for action, method := range map[protocol.InboxActionV1]string{
		protocol.InboxActionRead:    InboxReadMethod,
		protocol.InboxActionSnooze:  InboxSnoozeMethod,
		protocol.InboxActionDismiss: InboxDismissMethod,
		protocol.InboxActionAdvance: InboxAdvanceMethod,
	} {
		payload := c.inboxPayload(t, c.outsider)
		payload.Action = action
		if _, err := authorizer.DecideInboxState(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload); err != nil {
			t.Fatal(err)
		}
		if permissions.request.Method != method {
			t.Fatalf("action %q resolved under method %q, want %q", action, permissions.request.Method, method)
		}
	}
	// Every action in the frozen vocabulary maps to a method; an unmapped one
	// would authorize under whatever method happened to be last.
	for _, action := range protocol.InboxActions() {
		if _, ok := InboxMethodForAction(action); !ok {
			t.Fatalf("inbox action %q has no authorizing method", action)
		}
	}
}

// A delivery is the one notification decision that is not about authorship, and
// it needs the reserved role, the exact method, the source's team, and the
// worker identity the payload names.
func TestNotificationDeliveryRequiresTheWorkerGrantExactly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := c.deliveryPayload(t, c.outsider, "fleet-notify-1", c.team)
	operation := c.deliveryOperation(payload)

	permissions := &fakeNotificationPermissions{decision: teampolicy.PermissionDecision{
		Resolution:     indexstore.AuthorizationAllowed,
		RootPrincipal:  c.principal,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker},
		WorkerIdentity: "fleet-notify-1",
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithNotificationPermissionResolver(permissions)
	result, err := authorizer.DecideNotificationDelivery(ctx, authorizedEvent(c.principal, c.resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("worker result=%#v err=%v", result, err)
	}
	if permissions.request.Method != NotificationDeliverMethod {
		t.Fatalf("delivery resolved under method %q", permissions.request.Method)
	}
	if permissions.request.Team != c.team || permissions.request.WorkerIdentity != "fleet-notify-1" {
		t.Fatalf("delivery request = %+v", permissions.request)
	}
}

// Nothing inherits the notification-worker role. Every one of these signers is a
// broader authority in some other sense, and none of them is a worker: deriving
// who should be told what, and sending it privately, is a capability somebody
// has to have been given on purpose.
func TestNotificationDeliveryRefusesBroaderRolesAndUnboundIdentities(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := c.deliveryPayload(t, c.outsider, "fleet-notify-1", c.team)
	operation := c.deliveryOperation(payload)

	cases := map[string]teampolicy.PermissionDecision{
		"admin without the worker role": {
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin, protocol.GrantRoleOperator},
			WorkerIdentity: "fleet-notify-1",
		},
		"ordinary worker role": {
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker},
			WorkerIdentity: "fleet-notify-1",
		},
		"chain binds no worker identity": {
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker},
		},
		"chain binds another worker identity": {
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker},
			WorkerIdentity: "fleet-notify-2",
		},
	}
	for name, decision := range cases {
		t.Run(name, func(t *testing.T) {
			permissions := &fakeNotificationPermissions{decision: decision}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithNotificationPermissionResolver(permissions)
			result, err := authorizer.DecideNotificationDelivery(ctx, authorizedEvent(c.principal, c.resolved.Repository), operation, payload)
			if err != nil || result.Resolution != indexstore.AuthorizationDenied {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}

	// The repository owner is deliberately not a fallback. Owning a repository
	// does not make a key a notification worker, and a delivery admitted that
	// way would carry a worker identity no grant ever bound.
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideNotificationDelivery(ctx, authorizedEvent(c.owner, c.resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("repository owner result=%#v err=%v", result, err)
	}
}

// The indexer's optional authorizer seams are satisfied, so a deployment wired
// with this authorizer fails closed on evidence rather than on compilation.
func TestIndexerNotificationAuthorizerSeamsAreSatisfied(t *testing.T) {
	var authorizer any = NewIndexerAuthorizer(nil)
	if _, ok := authorizer.(indexer.NotificationPreferencesAuthorizer); !ok {
		t.Fatal("the indexer authorizer does not satisfy NotificationPreferencesAuthorizer")
	}
	if _, ok := authorizer.(indexer.InboxStateAuthorizer); !ok {
		t.Fatal("the indexer authorizer does not satisfy InboxStateAuthorizer")
	}
	if _, ok := authorizer.(indexer.NotificationDeliveryAuthorizer); !ok {
		t.Fatal("the indexer authorizer does not satisfy NotificationDeliveryAuthorizer")
	}
}
