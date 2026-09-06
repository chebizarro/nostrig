package coordination

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

func appRegistrationPayload(t *testing.T, c teamPolicyContext, action protocol.AppRegistrationAction) protocol.AppRegistrationV1 {
	t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(c.owner, c.resolved.Repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		OriginsEventID: strings.Repeat("c", 64), Action: action, Name: "Helpdesk Bridge",
		HomepageURL:         "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/oauth/callback"},
		ContactPubKey:       strings.Repeat("d", 64),
		ScopeProfiles:       []protocol.AppScopeProfile{protocol.AppScopeTaskRead},
	}
	if !action.Root() {
		payload.PreviousEventID = strings.Repeat("e", 64)
	}
	if action.Terminal() {
		at := int64(1700000000)
		payload.RevokedAt = &at
	}
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

// Owner-only, and narrower than the customer directory on purpose: a
// registration decides which third parties may ever ask a member of this
// repository for authority.
func TestAppRegistrationAuthorizationIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	for _, action := range protocol.AppRegistrationActions() {
		payload := appRegistrationPayload(t, c, action)
		result, err := authorizer.DecideAppRegistration(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
		if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
			t.Fatalf("owner %s = %#v err=%v", action, result, err)
		}
	}

	// An administrator holding every grant the repository can issue still may
	// not register or revoke an app.
	admin := c.principal
	permissions := &fakeProjectPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: admin,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, Completeness: indexstore.CompletenessComplete,
	}}
	granted := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithProjectPermissionResolver(permissions)
	for _, action := range protocol.AppRegistrationActions() {
		payload := appRegistrationPayload(t, c, action)
		result, err := granted.DecideAppRegistration(ctx, authorizedEvent(admin, c.resolved.Repository), payload)
		if err != nil || result.Resolution != indexstore.AuthorizationDenied {
			t.Fatalf("admin %s = %#v err=%v", action, result, err)
		}
	}
}

func TestAppRegistrationActionsMapToDistinctMethods(t *testing.T) {
	seen := map[string]protocol.AppRegistrationAction{}
	for _, action := range protocol.AppRegistrationActions() {
		method, ok := AppRegistrationMethodForAction(action)
		if !ok {
			t.Fatalf("action %q has no authorizing method", action)
		}
		if previous, duplicate := seen[method]; duplicate {
			t.Fatalf("actions %q and %q share method %s", previous, action, method)
		}
		seen[method] = action
	}
	if _, ok := AppRegistrationMethodForAction("install"); ok {
		t.Fatal("an action outside the closed vocabulary resolved to a method")
	}
}
