package team

import (
	"context"
	"strings"
	"testing"
	"time"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// Criterion (c): a local deny policy cannot expand on-Nostr authorization.
//
// The unit tier already proves the overlay is a ceiling, but it proves it
// against a stubbed signed decision: the "on-Nostr authorization" in that test
// is a Go literal. This suite is the acceptance elevation of the same claim,
// and the difference is the whole point — here the signed authority is derived
// by the production resolver from grants that were actually signed and actually
// indexed, and the overlay is handed to the production `AuthorizeMethod` seam
// that ContextVM dispatch and the HTTP facade both consume.
//
// The strongest statement in the file is the last one: an operator who writes a
// local file that allows a principal cannot outrun a revocation that was signed
// on Nostr. That is the property the criterion exists for.
func TestLocalOverlayCannotExpandOnNostrAuthorization(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()

	otherRepository := "30617:" + strings.Repeat("b", 64) + ":other"

	// Member A's on-Nostr authority: team-lead (which maps to the maintainer
	// service role), scoped to this repository and to exactly one method.
	grantA := f.publishScopedGrant(f.memberA,
		[]protocol.GrantRole{protocol.GrantRoleTeamLead},
		[]string{f.repository},
		[]string{"task/create"},
		f.at.Add(2*time.Second))

	// Member B holds a strictly narrower grant: a guest, scoped to a method
	// that is not the one the adversarial cases below try to reach.
	f.publishScopedGrant(f.memberB,
		[]protocol.GrantRole{protocol.GrantRoleTeamGuest},
		[]string{f.repository},
		[]string{"task/claim"},
		f.at.Add(3*time.Second))

	createParams := func(repository string) map[string]any {
		return map[string]any{"repo_addr": repository, "task_id": "task-1", "title": "Ship it"}
	}

	commandAt := f.at.Add(time.Hour)

	baseline := func(overlay *taskfabric.LocalAuthorizationOverlay) *taskfabric.Handler {
		return f.signedHandler(overlay, []string{f.repository, otherRepository})
	}

	// Baseline. Without this the file could pass by denying everything.
	t.Run("signed authority is honoured with no overlay", func(t *testing.T) {
		authorization, err := baseline(nil).AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
			Signer: f.memberA, Repository: f.repository, Method: "task/create",
			Params: createParams(f.repository), CommandAt: commandAt,
		})
		if err != nil {
			t.Fatalf("the signed grant was refused: %v", err)
		}
		if authorization.RootPrincipal != f.memberA {
			t.Fatalf("root principal = %q", authorization.RootPrincipal)
		}
		if authorization.Role != taskfabric.RoleMaintainer {
			t.Fatalf("resolved role = %q, want the maintainer role team-lead maps to", authorization.Role)
		}
	})

	// Every restriction must actually bite, or "ceiling" would be decoration.
	t.Run("restrictions narrow", func(t *testing.T) {
		for name, restriction := range map[string]taskfabric.PrincipalRestriction{
			"deny all":           {Deny: true},
			"role ceiling":       {Roles: []taskfabric.Role{taskfabric.RoleReadOnly}},
			"repository ceiling": {Repositories: []string{otherRepository}},
			"method ceiling":     {Methods: []string{"task/claim"}},
			"field ceiling":      {DeniedFields: []string{"title"}},
		} {
			t.Run(name, func(t *testing.T) {
				overlay := &taskfabric.LocalAuthorizationOverlay{
					Default:    taskfabric.OverlayDefaultAllow,
					Principals: map[string]taskfabric.PrincipalRestriction{f.memberA: restriction},
				}
				if _, err := baseline(overlay).AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
					Signer: f.memberA, Repository: f.repository, Method: "task/create",
					Params: createParams(f.repository), CommandAt: commandAt,
				}); err == nil {
					t.Fatalf("restriction %q did not narrow the signed grant", name)
				}
			})
		}
	})

	// The adversarial half: each overlay below names strictly more than the
	// signed grant confers, and each attempt must still be refused.
	t.Run("broadening is ineffective", func(t *testing.T) {
		cases := map[string]struct {
			signer      string
			restriction taskfabric.PrincipalRestriction
			repository  string
		}{
			// Member B is a guest with no maintainer authority. An overlay that
			// names the admin role cannot confer one.
			"role": {f.memberB, taskfabric.PrincipalRestriction{Roles: []taskfabric.Role{taskfabric.RoleAdmin}}, f.repository},
			// Member B's signed method scope is task/claim. An overlay that
			// lists task/create cannot add it.
			"method": {f.memberB, taskfabric.PrincipalRestriction{Methods: []string{"task/claim", "task/create"}}, f.repository},
			// Member A is scoped to this repository. An overlay that lists two
			// cannot reach the second.
			"repository": {f.memberA, taskfabric.PrincipalRestriction{Repositories: []string{f.repository, otherRepository}}, otherRepository},
		}
		for name, test := range cases {
			t.Run(name, func(t *testing.T) {
				overlay := &taskfabric.LocalAuthorizationOverlay{
					Default:    taskfabric.OverlayDefaultAllow,
					Principals: map[string]taskfabric.PrincipalRestriction{test.signer: test.restriction},
				}
				if _, err := baseline(overlay).AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
					Signer: test.signer, Repository: test.repository, Method: "task/create",
					Params: createParams(test.repository), CommandAt: commandAt,
				}); err == nil {
					t.Fatalf("the overlay broadened %s beyond the signed grant", name)
				}
			})
		}
	})

	t.Run("default deny reaches an unlisted principal", func(t *testing.T) {
		overlay := &taskfabric.LocalAuthorizationOverlay{Default: taskfabric.OverlayDefaultDeny}
		if _, err := baseline(overlay).AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
			Signer: f.memberA, Repository: f.repository, Method: "task/create",
			Params: createParams(f.repository), CommandAt: commandAt,
		}); err == nil {
			t.Fatal("an unlisted principal was allowed under a default-deny overlay")
		}
	})

	// A principal with no on-Nostr grant at all cannot be granted one locally.
	// An overlay is a set of ceilings; there is no floor to raise.
	t.Run("a stranger cannot be admitted locally", func(t *testing.T) {
		overlay := &taskfabric.LocalAuthorizationOverlay{
			Default: taskfabric.OverlayDefaultAllow,
			Principals: map[string]taskfabric.PrincipalRestriction{
				f.stranger: {Roles: []taskfabric.Role{taskfabric.RoleAdmin}, Methods: []string{"task/create"}},
			},
		}
		if _, err := baseline(overlay).AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
			Signer: f.stranger, Repository: f.repository, Method: "task/create",
			Params: createParams(f.repository), CommandAt: commandAt,
		}); err == nil {
			t.Fatal("a local overlay admitted a principal on-Nostr state never granted")
		}
	})

	// The claim the criterion is really about: local configuration cannot
	// outrun a revocation published on Nostr.
	t.Run("a local allow cannot outrun an on-Nostr revocation", func(t *testing.T) {
		overlay := &taskfabric.LocalAuthorizationOverlay{
			Default: taskfabric.OverlayDefaultAllow,
			Principals: map[string]taskfabric.PrincipalRestriction{
				f.memberA: {Roles: []taskfabric.Role{taskfabric.RoleMaintainer}, Methods: []string{"task/create"}},
			},
		}
		handler := baseline(overlay)
		if _, err := handler.AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
			Signer: f.memberA, Repository: f.repository, Method: "task/create",
			Params: createParams(f.repository), CommandAt: commandAt,
		}); err != nil {
			t.Fatalf("the permissive overlay narrowed a grant it matched: %v", err)
		}

		f.publishRevocationOfGrant(grantA, f.at.Add(10*time.Minute))

		// The overlay did not change. The signed state did.
		if _, err := handler.AuthorizeMethod(context.Background(), taskfabric.MethodAuthorizationRequest{
			Signer: f.memberA, Repository: f.repository, Method: "task/create",
			Params: createParams(f.repository), CommandAt: commandAt,
		}); err == nil {
			t.Fatal("a revoked principal was still authorized because a local file said so")
		}
	})
}

// signedHandler builds the production dispatch handler in signed-grants mode
// over the real resolver reading this fixture's index.
func (f *teamFixture) signedHandler(overlay *taskfabric.LocalAuthorizationOverlay, repositories []string) *taskfabric.Handler {
	f.t.Helper()
	resolver, err := teampolicy.NewEffectivePermissionResolver(f.store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return f.at.Add(time.Hour) },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return &taskfabric.Handler{
		RepoAddrs:          repositories,
		Audit:              discardAudit{},
		AuthorizationMode:  taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions:  resolver,
		SignedRepositories: repositories,
		Overlay:            overlay,
	}
}

// publishScopedGrant signs one grant with explicit role, repository, and method
// scopes, and returns its event ID so a revocation can name it.
func (f *teamFixture) publishScopedGrant(principal string, roles []protocol.GrantRole, repositories, methods []string, at time.Time) string {
	f.t.Helper()
	event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: principal,
			Roles: roles, RepositoryScopes: repositories, MethodScopes: methods,
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event.ID.Hex()
}

// publishRevocationOfGrant revokes one grant by ID.
func (f *teamFixture) publishRevocationOfGrant(grantID string, at time.Time) {
	f.t.Helper()
	event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: []string{grantID},
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantID,
			Reason: "acceptance revocation",
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
}

// discardAudit satisfies the handler's audit requirement without asserting on
// it; the audit contract itself is covered in internal/taskfabric.
type discardAudit struct{}

func (discardAudit) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }
