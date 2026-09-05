package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

func TestSLAPolicyAuthorizationAllowsOwnerAndAdminGrantOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := protocol.SLAPolicyV1{
		Schema: protocol.SchemaSLAPolicyV1, Repository: c.resolved.Repository,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Tiers: []protocol.SLATierTargetV1{{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400}},
	}
	owner := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := owner.DecideSLAPolicy(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner=%#v err=%v", result, err)
	}
	admin := c.principal
	permissions := &fakeProjectPermissions{decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, Completeness: indexstore.CompletenessComplete}}
	granted := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectPermissionResolver(permissions)
	result, err = granted.DecideSLAPolicy(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("admin=%#v err=%v", result, err)
	}
	if permissions.request.Method != SLAPolicySetMethod {
		t.Fatalf("method=%s", permissions.request.Method)
	}
	permissions.decision = teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker}, Completeness: indexstore.CompletenessComplete}
	result, err = granted.DecideSLAPolicy(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("worker=%#v err=%v", result, err)
	}
}
