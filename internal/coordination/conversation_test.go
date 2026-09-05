package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

func TestConversationOriginsAuthorizationIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := protocol.ConversationOriginsV1{Schema: protocol.SchemaConversationOriginsV1, Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, Origins: []string{"https://support.slack.com"}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideConversationOrigins(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner=%#v err=%v", result, err)
	}
	result, err = authorizer.DecideConversationOrigins(ctx, authorizedEvent(c.principal, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("non-owner=%#v err=%v", result, err)
	}
}

func TestConversationMutationAuthorizationUsesSignedGrantAndRefusesUnauthorizedPrincipal(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	operation := protocol.Operation{Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, Op: protocol.OpConversationLink}
	payload := protocol.ConversationMutationV1{Schema: protocol.SchemaConversationMutationV1}
	owner := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := owner.DecideConversationMutation(ctx, authorizedEvent(c.owner, c.resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner=%#v err=%v", result, err)
	}
	principal := c.principal
	permissions := &fakeProjectPermissions{decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: principal, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, Completeness: indexstore.CompletenessComplete}}
	granted := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectPermissionResolver(permissions)
	result, err = granted.DecideConversationMutation(ctx, authorizedEvent(principal, c.resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("granted=%#v err=%v", result, err)
	}
	if permissions.request.Method != ConversationLinkMethod {
		t.Fatalf("method=%s", permissions.request.Method)
	}
	unlink := operation
	unlink.Op = protocol.OpConversationUnlink
	if _, err := granted.DecideConversationMutation(ctx, authorizedEvent(principal, c.resolved.Repository), unlink, payload); err != nil {
		t.Fatal(err)
	}
	if permissions.request.Method != ConversationUnlinkMethod {
		t.Fatalf("unlink method=%s", permissions.request.Method)
	}
	permissions.decision = teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied, Detail: "no grant", Completeness: indexstore.CompletenessComplete}
	result, err = granted.DecideConversationMutation(ctx, authorizedEvent(principal, c.resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("denied=%#v err=%v", result, err)
	}
}
