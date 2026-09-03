package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeViewPermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeViewPermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

// savedViewPayload builds a valid view in the requested scope, owned by owner.
func (c teamPolicyContext) savedViewPayload(t *testing.T, scope protocol.ViewScope, team, owner string) protocol.SavedViewV1 {
	t.Helper()
	token, err := protocol.SavedViewScopeToken(scope, c.resolved.Repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.SavedViewCoordinate(owner, scope, token, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	action := protocol.SavedViewActionCreate
	if scope != protocol.ViewScopePersonal {
		action = protocol.SavedViewActionShare
	}
	visibility, _ := scope.Visibility()
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	}}
	return protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: c.resolved.Repository,
		Scope: scope, ScopeToken: token, ID: "my-work", Team: team, Visibility: visibility,
		ViewCoordinate: coordinate, Action: action, Owner: owner,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Name: "My work", TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
}

func (c teamPolicyContext) intentPayload(t *testing.T, owner string) protocol.ViewUserIntentV1 {
	t.Helper()
	view := c.savedViewPayload(t, protocol.ViewScopePersonal, "", c.owner)
	intentID, err := protocol.ViewUserIntentID(view.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: c.resolved.Repository, Owner: owner,
		ViewCoordinate: view.ViewCoordinate, IntentID: intentID, Action: protocol.ViewIntentFavorite,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, Favorite: true,
	}
}

// A personal view is authorized by authorship: its own owner may publish it
// with no projected grant state at all. Requiring a grant would mean a new
// contributor could not save a filter until somebody granted them a role.
func TestPersonalSavedViewIsAuthorizedByAuthorship(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	payload := c.savedViewPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// The repository owner is not admitted to another principal's personal view.
//
// This is the rule that makes the word "personal" mean something here.
// Repository authority is the power to decide what the repository does, not the
// power to rewrite what somebody has saved for themselves, and admitting it
// would turn a scope into a label.
func TestRepositoryOwnerCannotWriteAnotherPrincipalsPersonalView(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	payload := c.savedViewPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil {
		t.Fatal(err)
	}
	if result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("without a resolver the answer must be unresolved, got %#v", result)
	}

	// With grant evidence the answer becomes a decided denial: the signer holds
	// authority, but authority is not ownership.
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.owner,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer = authorizer.WithViewPermissionResolver(permissions)
	result, err = authorizer.DecideSavedView(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// A device key certified for its principal acts as that principal, so a
// delegated signer may revise its owner's personal view.
func TestDelegatedSignerMayWriteItsOwnersPersonalView(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker},
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)
	payload := c.savedViewPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.principal, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	if permissions.request.Method != ViewCreateMethod {
		t.Fatalf("resolved method = %q", permissions.request.Method)
	}
}

// A shared view needs a signed grant that intersects the exact repository, team,
// and method, and an ordinary write role is not enough to decide what a team
// looks at.
func TestSharedSavedViewRequiresScopedAdministrativeGrant(t *testing.T) {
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
			payload := c.savedViewPayload(t, protocol.ViewScopeTeam, c.team, c.outsider)
			result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
			if err != nil || result.Resolution != test.want {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			if test.want == indexstore.AuthorizationAllowed {
				if permissions.request.Team != c.team {
					t.Fatalf("team scope resolved as %q", permissions.request.Team)
				}
				if permissions.request.Method != ViewShareMethod {
					t.Fatalf("resolved method = %q", permissions.request.Method)
				}
			}
		})
	}
}

// Personal authorship never bootstraps shared authority: the same signer who may
// keep their own view is refused when they try to define the team's, because the
// two actions resolve to two different methods.
func TestPersonalAuthorshipDoesNotConferSharedAuthority(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationDenied, Detail: "grant does not admit view/share",
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)

	personal := c.savedViewPayload(t, protocol.ViewScopePersonal, "", c.outsider)
	if result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.outsider, c.resolved.Repository), personal); err != nil ||
		result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("personal result=%#v err=%v", result, err)
	}
	shared := c.savedViewPayload(t, protocol.ViewScopeRepository, "", c.outsider)
	if result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.outsider, c.resolved.Repository), shared); err != nil ||
		result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("shared result=%#v err=%v", result, err)
	}
}

// A root revision must name its own author as owner. Opening an identity in
// somebody else's name would make every intent and subscription resolve to a
// view its supposed owner never wrote.
func TestSharedSavedViewRootMustNameItsOwnAuthor(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.outsider,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithViewPermissionResolver(permissions)
	// The payload is owned by the repository owner while the grant resolves to
	// somebody else, so the root's owner claim is not this author's.
	payload := c.savedViewPayload(t, protocol.ViewScopeRepository, "", c.owner)
	result, err := authorizer.DecideSavedView(ctx, authorizedEvent(c.outsider, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// An intent is owner-only, whatever authority the signer holds elsewhere: it is
// a statement about what one principal wants, and nobody else can make it.
func TestViewIntentIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})

	own := c.intentPayload(t, c.outsider)
	if result, err := authorizer.DecideViewUserIntent(ctx, authorizedEvent(c.outsider, c.resolved.Repository), own); err != nil ||
		result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("own intent result=%#v err=%v", result, err)
	}

	permissions := &fakeViewPermissions{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.owner,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}}
	authorizer = authorizer.WithViewPermissionResolver(permissions)
	if result, err := authorizer.DecideViewUserIntent(ctx, authorizedEvent(c.owner, c.resolved.Repository), own); err != nil ||
		result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("an administrator wrote another principal's intent: result=%#v err=%v", result, err)
	}
	if permissions.request.Method != ViewFavoriteMethod {
		t.Fatalf("resolved method = %q", permissions.request.Method)
	}
}

// Every signed action maps to exactly one method, and the two families do not
// share one: a grant that may favorite must not be able to delete.
func TestViewMethodMappingIsTotalAndDistinct(t *testing.T) {
	seen := map[string]struct{}{}
	for _, action := range protocol.SavedViewRevisionActions() {
		method, ok := SavedViewMethodForAction(action)
		if !ok || method == "" {
			t.Fatalf("action %q has no method", action)
		}
		if _, duplicate := seen[method]; duplicate {
			t.Fatalf("method %q is claimed by two actions", method)
		}
		seen[method] = struct{}{}
	}
	for _, action := range protocol.ViewIntentActions() {
		method, ok := ViewIntentMethodForAction(action)
		if !ok || method == "" {
			t.Fatalf("intent action %q has no method", action)
		}
		if _, duplicate := seen[method]; duplicate {
			t.Fatalf("method %q is claimed by two actions", method)
		}
		seen[method] = struct{}{}
	}
}
