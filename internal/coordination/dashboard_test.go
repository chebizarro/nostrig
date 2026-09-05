package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// dashboardPayload builds a valid dashboard in the requested scope, owned by
// owner, with one series widget.
func (c teamPolicyContext) dashboardPayload(t *testing.T, scope protocol.ViewScope, team, owner string) protocol.DashboardV1 {
	t.Helper()
	token, err := protocol.DashboardScopeToken(scope, c.resolved.Repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.DashboardCoordinate(owner, scope, token, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	visibility, _ := scope.Visibility()
	return protocol.DashboardV1{
		Schema: protocol.SchemaDashboardV1, Repository: c.resolved.Repository,
		Scope: scope, ScopeToken: token, ID: "delivery", Team: team, Visibility: visibility,
		DashboardCoordinate: coordinate, Action: protocol.DashboardActionCreate, Owner: owner,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Name: "Delivery",
		Widgets: []protocol.DashboardWidgetV1{{
			ID: "throughput", Title: "Throughput", Chart: protocol.DashboardChartLine,
			Question: protocol.DashboardQuestionV1{Kind: protocol.DashboardQuestionSeries, Measure: "throughput", Dimension: "team"},
		}},
	}
}

// A personal dashboard is authorized by authorship alone, like a personal view.
func TestPersonalDashboardIsAuthorizedByAuthorship(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	payload := c.dashboardPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	result, err := authorizer.DecideDashboard(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// The repository owner is not admitted to another principal's personal
// dashboard: with grant evidence the answer is a decided denial, because
// authority is not ownership.
func TestRepositoryOwnerCannotWriteAnotherPrincipalsPersonalDashboard(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.owner,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)
	payload := c.dashboardPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	result, err := authorizer.DecideDashboard(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// A shared dashboard needs a scoped administrative grant, and an ordinary
// write role is not enough to decide what a team renders.
func TestSharedDashboardRequiresScopedAdministrativeGrant(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	for name, test := range map[string]struct {
		decision teampolicy.PermissionDecision
		want     indexstore.AuthorizationResolution
	}{
		"administrative grant allows": {
			decision: teampolicy.PermissionDecision{
				Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
			},
			want: indexstore.AuthorizationAllowed,
		},
		"ordinary write role is not enough": {
			decision: teampolicy.PermissionDecision{
				Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker},
			},
			want: indexstore.AuthorizationDenied,
		},
		"denied grant denies": {
			decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied, Detail: "no grant"},
			want:     indexstore.AuthorizationDenied,
		},
		"unresolved evidence stays unresolved": {
			decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationUnresolved, Detail: "pending"},
			want:     indexstore.AuthorizationUnresolved,
		},
	} {
		t.Run(name, func(t *testing.T) {
			permissions := &fakeViewPermissions{decision: test.decision}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)
			payload := c.dashboardPayload(t, protocol.ViewScopeTeam, c.team, c.outsider)
			result, err := authorizer.DecideDashboard(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
			if err != nil || result.Resolution != test.want {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			if test.want == indexstore.AuthorizationAllowed {
				if permissions.request.Team != c.team {
					t.Fatalf("team scope resolved as %q", permissions.request.Team)
				}
				if permissions.request.Method != DashboardCreateMethod {
					t.Fatalf("resolved method = %q", permissions.request.Method)
				}
			}
		})
	}
}

// A shared root must name its own author as owner.
func TestSharedDashboardRootMustNameItsOwnAuthor(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)
	payload := c.dashboardPayload(t, protocol.ViewScopeRepository, "", c.owner)
	result, err := authorizer.DecideDashboard(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// Every signed dashboard action maps to exactly one method.
func TestDashboardMethodMappingIsTotalAndDistinct(t *testing.T) {
	seen := map[string]struct{}{}
	for _, action := range protocol.DashboardRevisionActions() {
		method, ok := DashboardMethodForAction(action)
		if !ok || method == "" {
			t.Fatalf("action %q has no method", action)
		}
		if _, duplicate := seen[method]; duplicate {
			t.Fatalf("method %q is claimed by two actions", method)
		}
		seen[method] = struct{}{}
	}
}
