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

type teamPolicyContext struct {
	owner        string
	authority    string
	outsider     string
	principal    string
	resolved     ResolvedPolicy
	organization string
	team         string
}

func newTeamPolicyContext(t *testing.T) teamPolicyContext {
	t.Helper()
	keys := sortedGeneratedPubKeys(4)
	owner, writer, authority, outsider := keys[0], keys[1], keys[2], keys[3]
	repository := "30617:" + owner + ":repo"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	resolved := ResolvedPolicy{
		Repository: repository, RepositoryOwner: owner,
		PolicyCoordinate: "30910:" + owner + ":" + policyD, EventID: strings.Repeat("a", 64),
		Policy: protocol.RepositoryPolicy{
			Schema:  protocol.SchemaRepositoryPolicyV1,
			Writers: []string{writer}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationCoordinated, Authorities: []string{authority},
				DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
			},
		},
	}
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return teamPolicyContext{
		owner: owner, authority: authority, outsider: outsider, principal: writer,
		resolved: resolved, organization: organization, team: team,
	}
}

func (c teamPolicyContext) teamPayload() protocol.OrganizationTeamV1 {
	return protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: c.resolved.Repository, Organization: c.organization, Parent: c.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{c.resolved.Repository},
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
	}
}

func (c teamPolicyContext) securityOperation() protocol.Operation {
	return protocol.Operation{
		Repository: c.resolved.Repository, Policy: c.resolved.PolicyCoordinate,
		PolicyEventID: c.resolved.EventID, Domain: protocol.DomainSecurity,
		Targets: []string{c.team},
	}
}

// TestOrganizationAndTeamRequireTheRepositoryOwner proves the hierarchy every
// grant hangs from can only be defined by the anchor repository's owner.
func TestOrganizationAndTeamRequireTheRepositoryOwner(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})

	for name, signer := range map[string]string{
		"owner":                  c.owner,
		"declared writer":        c.principal,
		"coordination authority": c.authority,
		"outsider":               c.outsider,
	} {
		t.Run(name, func(t *testing.T) {
			want := indexstore.AuthorizationDenied
			if signer == c.owner {
				want = indexstore.AuthorizationAllowed
			}
			event := authorizedEvent(signer, c.resolved.Repository)
			team, err := authorizer.DecideTeam(ctx, event, c.teamPayload())
			if err != nil || team.Resolution != want {
				t.Fatalf("team decision = %#v err=%v want %q", team, err, want)
			}
			organization, err := authorizer.DecideOrganization(ctx, event, c.teamPayload())
			if err != nil || organization.Resolution != want {
				t.Fatalf("organization decision = %#v err=%v want %q", organization, err, want)
			}
		})
	}
}

// TestSecurityCommitsRequireTheEpochAuthority proves grant, revoke, and rotation
// all pass through the one coordination chokepoint, and that a repository owner
// does not bypass it.
func TestSecurityCommitsRequireTheEpochAuthority(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	operation := c.securityOperation()

	payloads := map[string]protocol.SecurityOperationPayload{
		"grant": protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: c.team, Principal: c.principal,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{c.resolved.Repository},
		},
		"revoke": protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: c.team, GrantID: strings.Repeat("1", 64),
		},
		"key rotation": protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: c.team, Epoch: 1,
			Reason: protocol.RotationMembershipChange, RecipientDigest: strings.Repeat("2", 64), RecipientCount: 1,
		},
	}
	for name, payload := range payloads {
		for signer, want := range map[string]indexstore.AuthorizationResolution{
			c.authority: indexstore.AuthorizationAllowed,
			c.owner:     indexstore.AuthorizationDenied,
			c.principal: indexstore.AuthorizationDenied,
			c.outsider:  indexstore.AuthorizationDenied,
		} {
			result, err := authorizer.DecideSecurityOperation(ctx, authorizedEvent(signer, c.resolved.Repository), operation, payload)
			if err != nil || result.Resolution != want {
				t.Fatalf("%s signed by %s = %#v err=%v want %q", name, signer[:8], result, err, want)
			}
		}
	}

	// A grant snapshot is the same commitment in entity form.
	snapshot := protocol.RoleGrantSnapshotV1{
		Schema: protocol.SchemaRoleGrantSnapshotV1, Team: c.team, Principal: c.principal,
		GrantID: strings.Repeat("1", 64), State: protocol.RoleGrantActive,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{c.resolved.Repository},
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		GrantOperationFrontier: []string{strings.Repeat("1", 64)},
	}
	if result, err := authorizer.DecideRoleGrant(ctx, authorizedEvent(c.authority, c.resolved.Repository), snapshot); err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("authority snapshot = %#v err=%v", result, err)
	}
	if result, err := authorizer.DecideRoleGrant(ctx, authorizedEvent(c.owner, c.resolved.Repository), snapshot); err != nil || result.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("owner snapshot = %#v err=%v", result, err)
	}
}

// TestTwoCoordinatorsCannotAuthorizeSecurityEvents proves an epoch-unsafe policy
// authorizes nothing, rather than letting either listed authority act.
func TestTwoCoordinatorsCannotAuthorizeSecurityEvents(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	unsafe := c.resolved
	second := sortedGeneratedPubKeys(1)[0]
	unsafe.Policy.Coordination.Authorities = []string{c.authority, second}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: unsafe})
	payload := protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: c.team, Epoch: 1,
		Reason: protocol.RotationMembershipChange, RecipientDigest: strings.Repeat("2", 64), RecipientCount: 1,
	}
	for _, signer := range []string{c.authority, second, c.owner} {
		result, err := authorizer.DecideSecurityOperation(ctx, authorizedEvent(signer, unsafe.Repository), c.securityOperation(), payload)
		if err != nil || result.Resolution != indexstore.AuthorizationDenied {
			t.Fatalf("epoch-unsafe policy authorized %s: %#v err=%v", signer[:8], result, err)
		}
	}
}

// TestPublishedKeyDistributionIsDenied proves an inner rumor observed on a relay
// is refused at the authorization boundary, before it can be indexed.
func TestPublishedKeyDistributionIsDenied(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	payload := protocol.TeamKeyDistributionV1{
		Schema: protocol.SchemaTeamKeyDistributionV1, Team: c.team, Epoch: 1,
		RotationEventID: strings.Repeat("3", 64), Recipient: c.principal,
		KeyCiphertext: "ignored", NotAfter: 1,
	}
	for _, signer := range []string{c.authority, c.owner, c.outsider} {
		result, err := authorizer.DecideSecurityOperation(ctx, authorizedEvent(signer, c.resolved.Repository), c.securityOperation(), payload)
		if err != nil || result.Resolution != indexstore.AuthorizationDenied {
			t.Fatalf("published key distribution accepted from %s: %#v err=%v", signer[:8], result, err)
		}
	}
}

type stubDelegationResolver struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (s *stubDelegationResolver) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	s.request = request
	return s.decision, s.err
}

// TestDelegateProposalNeedsAnActiveParentGrant proves a delegation is judged by
// signed grant state, and that missing evidence stays retryable.
func TestDelegateProposalNeedsAnActiveParentGrant(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := protocol.SecurityDelegateOperationV1{
		Schema: protocol.SchemaSecurityDelegateV1, Team: c.team, ParentGrantID: strings.Repeat("1", 64),
		Principal: c.outsider, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{c.resolved.Repository},
	}

	// Without a resolver there is no evidence either way, so the proposal is
	// unresolved rather than accepted or denied on a guess.
	bare := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := bare.DecideSecurityOperation(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.securityOperation(), payload)
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("unconfigured delegation = %#v err=%v", result, err)
	}

	for name, test := range map[string]struct {
		decision teampolicy.PermissionDecision
		want     indexstore.AuthorizationResolution
	}{
		"active parent grant": {teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationAllowed}, indexstore.AuthorizationAllowed},
		"no matching grant":   {teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied}, indexstore.AuthorizationDenied},
		"incomplete evidence": {teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationUnresolved}, indexstore.AuthorizationUnresolved},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubDelegationResolver{decision: test.decision}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithDelegationResolver(stub)
			result, err := authorizer.DecideSecurityOperation(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.securityOperation(), payload)
			if err != nil || result.Resolution != test.want {
				t.Fatalf("decision = %#v err=%v want %q", result, err, test.want)
			}
			if stub.request.Signer != c.principal || stub.request.Team != c.team || stub.request.GrantReference != payload.ParentGrantID {
				t.Fatalf("resolver was asked the wrong question: %#v", stub.request)
			}
		})
	}
}

var _ indexer.SecurityOperationAuthorizer = (*IndexerAuthorizer)(nil)
