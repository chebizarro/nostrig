package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

func TestRoutingRulesAuthorizationAllowsOwnerAndAdminGrantOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: c.resolved.Repository,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Rules: []protocol.RoutingRuleV1{{ID: "catch-all", Route: protocol.RoutingRouteV1{Queue: "triage", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerPrincipal, Principal: "0000000000000000000000000000000000000000000000000000000000000001"}}},
	}
	owner := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := owner.DecideRoutingRules(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner=%#v err=%v", result, err)
	}
	admin := c.principal
	permissions := &fakeProjectPermissions{decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, Completeness: indexstore.CompletenessComplete}}
	granted := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectPermissionResolver(permissions)
	result, err = granted.DecideRoutingRules(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("admin=%#v err=%v", result, err)
	}
	if permissions.request.Method != RoutingRulesSetMethod {
		t.Fatalf("method=%s", permissions.request.Method)
	}
	permissions.decision = teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker}, Completeness: indexstore.CompletenessComplete}
	result, err = granted.DecideRoutingRules(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("worker=%#v err=%v", result, err)
	}
}
