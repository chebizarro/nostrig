package coordination

import (
	"context"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type fakeWorkflowPermissions struct {
	decision teampolicy.PermissionDecision
	err      error
	request  teampolicy.PermissionRequest
}

func (f *fakeWorkflowPermissions) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	f.request = request
	return f.decision, f.err
}

func (c teamPolicyContext) workflowConfiguration(team string) protocol.WorkflowConfigurationV1 {
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: c.resolved.Repository, Team: team,
		Policy: c.resolved.PolicyCoordinate, PolicyEventID: c.resolved.EventID, InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
	}
}

// TestWorkflowConfigurationOwnerIsRootAuthority proves the anchor repository
// owner may configure a workflow without any projected grant state at all.
func TestWorkflowConfigurationOwnerIsRootAuthority(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideWorkflowConfiguration(ctx, authorizedEvent(c.owner, c.resolved.Repository), c.workflowConfiguration(""))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// TestWorkflowConfigurationWithoutResolverIsUnresolved proves a non-owner is
// never admitted on the absence of evidence.
func TestWorkflowConfigurationWithoutResolverIsUnresolved(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	result, err := authorizer.DecideWorkflowConfiguration(ctx, authorizedEvent(c.outsider, c.resolved.Repository), c.workflowConfiguration(""))
	if err != nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// TestWorkflowConfigurationRequiresScopedAdministrativeGrant proves a signed
// grant is required, that it must scope workflow/publish, and that an ordinary
// write role is not enough to redefine a team's workflow.
func TestWorkflowConfigurationRequiresScopedAdministrativeGrant(t *testing.T) {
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
			permissions := &fakeWorkflowPermissions{decision: test.decision, err: test.err}
			authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).WithWorkflowPermissionResolver(permissions)
			result, err := authorizer.DecideWorkflowConfiguration(ctx, authorizedEvent(c.principal, c.resolved.Repository), c.workflowConfiguration(c.team))
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != test.want {
				t.Fatalf("result=%#v want=%q", result, test.want)
			}
			if permissions.request.Method != WorkflowPublishMethod {
				t.Fatalf("resolver must be asked for %q, got %q", WorkflowPublishMethod, permissions.request.Method)
			}
			if permissions.request.Team != c.team {
				t.Fatalf("team-scoped configuration must resolve against its team, got %q", permissions.request.Team)
			}
		})
	}
}

// TestWorkflowConfigurationRefusesInconsistentPolicyPin proves the pinned
// policy revision is the authority evidence, so an event whose repository
// disagrees with its body is never decided from the current policy instead.
func TestWorkflowConfigurationRefusesInconsistentPolicyPin(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved})
	event := indexer.AuthorizedEvent{PubKey: c.owner, Repository: "30617:" + c.outsider + ":other"}
	result, err := authorizer.DecideWorkflowConfiguration(ctx, event, c.workflowConfiguration(""))
	if err == nil && result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}
