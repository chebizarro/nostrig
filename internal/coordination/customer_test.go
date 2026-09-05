package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

func TestCustomerAuthorizationUsesSignedActionGrantAndRefusesUnauthorizedPrincipal(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	coordinate, err := protocol.CustomerCoordinate(c.owner, c.resolved.Repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.CustomerV1{Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: coordinate, Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "standard"}
	owner := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := owner.DecideCustomer(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner=%#v err=%v", result, err)
	}
	admin := c.principal
	permissions := &fakeProjectPermissions{decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, Completeness: indexstore.CompletenessComplete}}
	granted := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectPermissionResolver(permissions)
	result, err = granted.DecideCustomer(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("admin=%#v err=%v", result, err)
	}
	if permissions.request.Method != CustomerCreateMethod {
		t.Fatalf("method=%s", permissions.request.Method)
	}
	permissions.decision = teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker}, Completeness: indexstore.CompletenessComplete}
	result, err = granted.DecideCustomer(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("worker=%#v err=%v", result, err)
	}
}
