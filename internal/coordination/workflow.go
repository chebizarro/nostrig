package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// WorkflowPublishMethod is the canonical registry method a signed grant must
// scope to author workflow configuration. Naming the method rather than a new
// permission keeps one authority vocabulary: a grant that may call
// workflow/publish is exactly a grant that may configure a workflow.
const WorkflowPublishMethod = "workflow/publish"

// WorkflowPermissionResolver answers whether a signer holds an active,
// scope-matching grant for workflow configuration. It is satisfied by the
// landed team-policy resolver and kept optional so a deployment without
// projected grant state fails closed rather than failing to build.
type WorkflowPermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithWorkflowPermissionResolver attaches the effective-permission resolver
// used to authorize non-owner workflow configuration.
func (a *IndexerAuthorizer) WithWorkflowPermissionResolver(resolver WorkflowPermissionResolver) *IndexerAuthorizer {
	a.workflow = resolver
	return a
}

// WorkflowRevisionResolver reads the exact retained configuration revision an
// operation pinned. It is satisfied by the workflow resolver over the same
// index the indexer writes.
type WorkflowRevisionResolver interface {
	ResolveRevision(context.Context, workflow.ResolutionRequest) (workflow.ResolutionDecision, error)
}

// WithWorkflowRevisionResolver attaches the resolver used to verify the
// workflow evidence a task operation pins.
func (a *IndexerAuthorizer) WithWorkflowRevisionResolver(resolver WorkflowRevisionResolver) *IndexerAuthorizer {
	a.workflowRevisions = resolver
	return a
}

var _ indexer.WorkflowConfigurationAuthorizer = (*IndexerAuthorizer)(nil)

// verifyWorkflowEvidence checks the workflow half of a task operation's
// authorization, after repository policy has already allowed the signer.
//
// Two rules apply, and they are deliberately different. A pin must resolve to
// the exact retained revision it names, under the exact configuration
// coordinate it names — otherwise the operation was prepared against evidence
// this index cannot reproduce. And once a policy revision declares
// workflow_mode "required", a governed task operation carrying no pin is
// refused outright: it asserts a lifecycle change nothing certified.
func (a *IndexerAuthorizer) verifyWorkflowEvidence(ctx context.Context, operation protocol.Operation, resolved ResolvedPolicy, allowed indexer.AuthorizationResult) (indexer.AuthorizationResult, error) {
	if operation.Workflow == "" {
		if resolved.Policy.ResolvedWorkflowMode() == protocol.WorkflowModeRequired && workflowGovernedOperation(operation) {
			return deniedResult(resolved, fmt.Sprintf("pinned policy revision requires workflow evidence for %s", operation.Op)), nil
		}
		return allowed, nil
	}
	if a.workflowRevisions == nil {
		// The pin names evidence this deployment cannot read, so the operation
		// stays retryable instead of being admitted unverified.
		return unresolvedResult("workflow revision resolver is not configured"), nil
	}
	scope, repository, team, err := protocol.ParseWorkflowConfigurationCoordinate(operation.Workflow)
	if err != nil {
		return deniedResult(resolved, fmt.Sprintf("workflow pin is not a workflow configuration coordinate: %v", err)), nil
	}
	if repository != operation.Repository {
		return deniedResult(resolved, "workflow pin is not anchored in the operation repository"), nil
	}
	decision, err := a.workflowRevisions.ResolveRevision(ctx, workflow.ResolutionRequest{
		Repository: repository, Team: team, EventID: operation.WorkflowEventID, RequireComplete: true,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if decision.Record.Coordinate != operation.Workflow || decision.Record.Key.Scope != scope {
			return deniedResult(resolved, "pinned workflow revision belongs to a different configuration"), nil
		}
		return allowed, nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("pinned workflow revision is refused: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("pinned workflow revision is unresolved: %s", decision.Detail)), nil
	}
}

// workflowGovernedOperation reports whether an operation asserts state a
// workflow configuration governs: its lifecycle, its status or priority, or its
// label membership. Claims, reviews, execution attempts, and evidence are
// untouched by configuration, so requiring a pin for them would refuse work no
// configuration has anything to say about.
//
// Full transition, priority, and label-group enforcement is the mutation
// workstream's; this predicate only decides when evidence is mandatory.
func workflowGovernedOperation(operation protocol.Operation) bool {
	switch operation.Op {
	case protocol.OpLifecycleTransition:
		return true
	case protocol.OpFieldSet, protocol.OpFieldClear:
		switch protocol.TaskMutationField(operation.Field) {
		case protocol.TaskFieldStatus, protocol.TaskFieldStatusCategory:
			return true
		}
		return operation.Field == "priority" || operation.Field == "workflow_state_id"
	case protocol.OpSetAdd, protocol.OpSetRemove:
		return operation.Field == "labels" || operation.Field == "label_ids"
	default:
		return false
	}
}

// workflowAdministrativeRoles are the signed roles whose holders may configure
// a workflow. It is deliberately narrower than the write roles: choosing which
// states exist and who may move between them is an administrative act, not an
// ordinary mutation.
var workflowAdministrativeRoles = map[protocol.GrantRole]struct{}{
	protocol.GrantRoleAdmin:             {},
	protocol.GrantRoleOperator:          {},
	protocol.GrantRoleMaintainer:        {},
	protocol.GrantRoleOrganizationAdmin: {},
	protocol.GrantRoleOrganizationOwner: {},
	protocol.GrantRoleTeamLead:          {},
}

// DecideWorkflowConfiguration authorizes a caller-signed workflow
// configuration against the exact policy revision it pins.
//
// The anchor repository owner is the implicit root authority. Any other signer
// needs a complete, active, unexpired grant for that repository (and, for a
// team-scoped configuration, that team) whose method scope admits
// workflow/publish and whose effective roles are administrative. The static
// ACL is never consulted here: a local file may narrow what a signed authority
// can do, but it can never be the reason an entity is admitted on the wire.
func (a *IndexerAuthorizer) DecideWorkflowConfiguration(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.WorkflowConfigurationV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	scope, err := payload.Scope()
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.workflow == nil {
		// Without projected grant state there is no evidence that this signer
		// holds workflow authority, so the entity stays retryable rather than
		// being admitted or rejected on a guess.
		return unresolvedResult("workflow permission resolver is not configured"), nil
	}
	decision, err := a.workflow.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Team:       payload.Team,
		Method:     WorkflowPublishMethod,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !workflowAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("workflow configuration signer holds no administrative role for %s", scope)), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("workflow configuration signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("workflow configuration authority is unresolved: %s", decision.Detail)), nil
	}
}

func workflowAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := workflowAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
