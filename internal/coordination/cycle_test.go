package coordination

import (
	"context"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeCyclePermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeCyclePermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

// cyclePayload builds a valid cycle for the context's repository, optionally
// scoped to its team and signed for a given creator.
func (c teamPolicyContext) cyclePayload(t *testing.T, team, creator string) protocol.CycleV1 {
	t.Helper()
	scope, err := protocol.CycleScope(c.resolved.Repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(creator, scope, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: c.resolved.Repository, Team: team,
		ID: "c-2026-01", CycleCoordinate: coordinate, Action: protocol.CycleActionCreate,
		Creator: creator, Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Sequence: 1, Name: "Cycle 1", TimeZone: "America/Vancouver",
		StartDate: "2026-01-05", EndDate: "2026-01-19", CooldownDays: 2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

// The anchor repository owner may open a cycle without any projected grant
// state at all: it is the identity that authorizes the policy every other grant
// hangs from.
func TestCycleOwnerIsRootAuthority(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideCycle(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.cyclePayload(t, "", c.owner))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// A non-owner is never admitted on the absence of evidence.
func TestCycleWithoutResolverIsUnresolved(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideCycle(ctx, authorizedEvent(c.outsider, c.resolved.Repository), c.cyclePayload(t, "", c.outsider))
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// A signed grant is required, it must intersect the exact repository, team, and
// method, and an ordinary write role is not enough to run a team's cycles.
func TestCycleRequiresScopedAdministrativeGrant(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)

	for name, test := range map[string]struct {
		decision teampolicy.PermissionDecision
		err      error
		want     indexstore.AuthorizationResolution
	}{
		"team lead": {
			decision: teampolicy.PermissionDecision{
				Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
			},
			want: indexstore.AuthorizationAllowed,
		},
		"worker with the method scope": {
			decision: teampolicy.PermissionDecision{
				Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker},
			},
			want: indexstore.AuthorizationDenied,
		},
		"no matching grant": {
			decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied, Detail: "no grant"},
			want:     indexstore.AuthorizationDenied,
		},
		"incomplete evidence": {
			decision: teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationUnresolved, Detail: "incomplete"},
			want:     indexstore.AuthorizationUnresolved,
		},
		"resolver failure": {
			err:  fmt.Errorf("index unavailable"),
			want: indexstore.AuthorizationUnresolved,
		},
	} {
		t.Run(name, func(t *testing.T) {
			permissions := &fakeCyclePermissions{decision: test.decision, err: test.err}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithCyclePermissionResolver(permissions)
			result, err := authorizer.DecideCycle(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.cyclePayload(t, c.team, c.principal))
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != test.want {
				t.Fatalf("result=%#v want=%q", result, test.want)
			}
			if permissions.request.Method != CycleCreateMethod {
				t.Fatalf("resolver must be asked for %q, got %q", CycleCreateMethod, permissions.request.Method)
			}
			if permissions.request.Team != c.team {
				t.Fatalf("a team cycle must resolve against its team, got %q", permissions.request.Team)
			}
			if permissions.request.Repository != c.resolved.Repository {
				t.Fatalf("a cycle must resolve against its repository, got %q", permissions.request.Repository)
			}
		})
	}
}

// The signed action selects the method a grant is checked against, so a
// rollover cannot be authorized by a grant that only admits ordinary updates.
func TestCycleActionSelectsTheAuthorizingMethod(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	for action, want := range map[protocol.CycleRevisionAction]string{
		protocol.CycleActionCreate:            CycleCreateMethod,
		protocol.CycleActionUpdate:            CycleUpdateMethod,
		protocol.CycleActionClose:             CycleCloseMethod,
		protocol.CycleActionRolloverSuccessor: CycleRolloverMethod,
		protocol.CycleActionRolloverClose:     CycleRolloverMethod,
	} {
		if got, ok := CycleMethodForAction(action); !ok || got != want {
			t.Fatalf("action %q maps to %q, want %q", action, got, want)
		}
		permissions := &fakeCyclePermissions{decision: teampolicy.PermissionDecision{
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
		}}
		authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithCyclePermissionResolver(permissions)
		payload := c.cyclePayload(t, c.team, c.principal)
		payload.Action = action
		if _, err := authorizer.DecideCycle(ctx, authorizedEvent(c.principal, c.resolved.Repository), payload); err != nil {
			t.Fatal(err)
		}
		if permissions.request.Method != want {
			t.Fatalf("action %q was authorized against %q, want %q", action, permissions.request.Method, want)
		}
	}
	if _, ok := CycleMethodForAction("reopen"); ok {
		t.Fatal("an unknown action mapped to a method")
	}
}

// A root revision must name its own creator, and the rule is applied to the
// resolved root principal so a delegated device acts as its principal instead of
// being refused for delegating.
func TestCycleCreatorNarrowingAppliesToRootsOnly(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	allowed := teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
	}

	// A root naming somebody else as creator is a claim rather than a fact.
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithCyclePermissionResolver(&fakeCyclePermissions{decision: allowed})
	foreign := c.cyclePayload(t, c.team, c.principal)
	foreign.Creator = c.outsider
	result, err := authorizer.DecideCycle(ctx, authorizedEvent(c.principal, c.resolved.Repository), foreign)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("result=%#v err=%v", result, err)
	}

	// A delegated device signs for its principal; the payload's creator is the
	// principal, and the device key is never compared against it.
	delegated := c.cyclePayload(t, c.team, c.principal)
	result, err = authorizer.DecideCycle(ctx, authorizedEvent(c.outsider, c.resolved.Repository), delegated)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("delegated result=%#v err=%v", result, err)
	}

	// A later revision may legitimately be signed by another authorized key, so
	// the creator it carries is history rather than a claim about the signer.
	successor := c.cyclePayload(t, c.team, c.principal)
	successor.Action = protocol.CycleActionUpdate
	successor.PreviousEventID = "aa11bb22cc33dd44ee55ff6600112233445566778899aabbccddeeff00112233"
	successor.Creator = c.owner
	result, err = authorizer.DecideCycle(ctx, authorizedEvent(c.principal, c.resolved.Repository), successor)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("successor result=%#v err=%v", result, err)
	}

	// A grant chain that resolves no root principal cannot satisfy a narrowing
	// rule, so it is refused rather than passed.
	rootless := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithCyclePermissionResolver(&fakeCyclePermissions{decision: teampolicy.PermissionDecision{
			Resolution:     indexstore.AuthorizationAllowed,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
		}})
	result, err = rootless.DecideCycle(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.cyclePayload(t, c.team, c.principal))
	if err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("rootless result=%#v err=%v", result, err)
	}
}

// A malformed scope has no authority question to ask, so it is unresolved
// rather than admitted.
func TestCycleWithUnresolvableScopeIsUnresolved(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithCyclePermissionResolver(&fakeCyclePermissions{})
	payload := c.cyclePayload(t, "", c.owner)
	payload.Team = "30617:" + c.owner + ":elsewhere"
	result, err := authorizer.DecideCycle(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}
