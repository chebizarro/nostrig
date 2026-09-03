package coordination

import (
	"context"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeTemplatePermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeTemplatePermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

func (c teamPolicyContext) template(team string) protocol.TemplateV1 {
	return protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: c.resolved.Repository, Team: team,
		TemplateID: "weekly-report", Variant: protocol.TemplateVariantIssue,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID,
		Name:  "Weekly report",
		Issue: &protocol.TemplateIssueV1{TitlePattern: "Weekly report"},
	}
}

// The anchor repository owner may define a template with no projected grant
// state at all: ownership is structural in the kind-30617 coordinate.
func TestTemplateOwnerIsRootAuthority(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideTemplate(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.template(""))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// A non-owner is never admitted on the absence of evidence. Without projected
// grant state the entity stays retryable rather than being decided on a guess.
func TestTemplateWithoutResolverIsUnresolved(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideTemplate(ctx, authorizedEvent(c.outsider, c.resolved.Repository), c.template(""))
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// Defining a template is an administrative act, not an ordinary write: a
// template decides the state, priority, and labels every task created from it
// starts in, and an intake-form template decides what an outsider may say. The
// ability to write work must not imply the ability to define what work is.
func TestTemplateRequiresScopedAdministrativeGrant(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)

	for name, test := range map[string]struct {
		decision teampolicy.PermissionDecision
		err      error
		want     indexstore.AuthorizationResolution
	}{
		"team lead": {
			decision: teampolicy.PermissionDecision{
				Resolution:     indexstore.AuthorizationAllowed,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead},
			},
			want: indexstore.AuthorizationAllowed,
		},
		"maintainer": {
			decision: teampolicy.PermissionDecision{
				Resolution:     indexstore.AuthorizationAllowed,
				EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleMaintainer},
			},
			want: indexstore.AuthorizationAllowed,
		},
		"worker with the method scope": {
			decision: teampolicy.PermissionDecision{
				Resolution:     indexstore.AuthorizationAllowed,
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
			permissions := &fakeTemplatePermissions{decision: test.decision, err: test.err}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithTemplatePermissionResolver(permissions)
			result, err := authorizer.DecideTemplate(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.template(c.team))
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != test.want {
				t.Fatalf("resolution=%q want %q (%s)", result.Resolution, test.want, result.Reason)
			}
			if test.err == nil {
				// The grant is asked for at the exact scope and method the
				// entity claims, so a repository-wide grant cannot silently
				// authorize a team-scoped template.
				if permissions.request.Method != TemplatePublishMethod {
					t.Fatalf("method scope = %q", permissions.request.Method)
				}
				if permissions.request.Team != c.team || permissions.request.Repository != c.resolved.Repository {
					t.Fatalf("scope = %#v", permissions.request)
				}
				if permissions.request.Signer != c.principal {
					t.Fatalf("signer = %q", permissions.request.Signer)
				}
			}
		})
	}
}

// An intake-form template is repository-scoped by contract, so a team-scoped
// one never reaches authorization at all: it cannot be canonicalized.
func TestTeamScopedIntakeFormTemplateIsRefusedBeforeAuthorization(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	payload := c.template(c.team)
	payload.Variant = protocol.TemplateVariantIntakeForm
	payload.Issue = nil
	payload.IntakeForm = &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
		{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString},
	}}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideTemplate(ctx, authorizedEvent(c.owner, c.resolved.Repository), payload)
	if err != nil {
		t.Fatal(err)
	}
	if result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v", result)
	}
}
