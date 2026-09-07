package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// TemplatePublishMethod is the canonical registry method a signed grant must
// scope to author a template. Naming the method rather than inventing a new
// permission keeps one authority vocabulary: a grant that may call
// template/publish is exactly a grant that may define a template.
const TemplatePublishMethod = "template/publish"

// TemplatePermissionResolver answers whether a signer holds an active,
// scope-matching grant for template publication. It is satisfied by the landed
// team-policy resolver and kept optional so a deployment without projected
// grant state fails closed rather than failing to build.
type TemplatePermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithTemplatePermissionResolver attaches the effective-permission resolver
// used to authorize non-owner template publication.
func (a *IndexerAuthorizer) WithTemplatePermissionResolver(resolver TemplatePermissionResolver) *IndexerAuthorizer {
	a.templates = resolver
	return a
}

var _ indexer.TemplateAuthorizer = (*IndexerAuthorizer)(nil)

// templateAdministrativeRoles are the signed roles whose holders may define a
// template. It is deliberately the same narrow set workflow configuration uses,
// and for the same reason: a template decides the default state, priority, and
// labels every task created from it starts in, and an intake-form template
// decides what an outsider is allowed to say. Both are administrative acts, not
// ordinary mutations, so the ability to write work must not imply the ability
// to define what work looks like.
var templateAdministrativeRoles = map[protocol.GrantRole]struct{}{
	protocol.GrantRoleAdmin:             {},
	protocol.GrantRoleOperator:          {},
	protocol.GrantRoleMaintainer:        {},
	protocol.GrantRoleOrganizationAdmin: {},
	protocol.GrantRoleOrganizationOwner: {},
	protocol.GrantRoleTeamLead:          {},
}

// DecideTemplate authorizes a caller-signed template against the exact policy
// revision it pins.
//
// The anchor repository owner is the implicit root authority. Any other signer
// needs a complete, active, unexpired grant for that repository (and, for a
// team-scoped template, that team) whose method scope admits template/publish
// and whose effective roles are administrative. The static ACL is never
// consulted here: a local file may narrow what a signed authority can do, but
// it can never be the reason an entity is admitted on the wire.
//
// Nothing about the template's *content* is judged here. Whether the workflow
// state it names still exists, whether its labels are enabled, and whether its
// projects resolve are all questions with an answer that changes over time, and
// they are answered at instantiation against the revision then in force -- see
// internal/taskfabric/template_instantiation.go. Deciding them here would
// freeze an answer that was only true on the day the template was signed.
func (a *IndexerAuthorizer) DecideTemplate(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.TemplateV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	// The payload is re-validated rather than assumed. The indexer's strict
	// decode already refuses a malformed template before it reaches this seam,
	// but an authorizer that would allow one when called directly is a
	// fail-open waiting for a second caller -- and the rules it would skip
	// include the one that keeps an intake form repository-scoped.
	if err := protocol.ValidateTemplate(payload); err != nil {
		return unresolvedResult(fmt.Sprintf("template payload is not canonical: %v", err)), nil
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
	if a.templates == nil {
		// Without projected grant state there is no evidence that this signer
		// holds template authority, so the entity stays retryable rather than
		// being admitted or rejected on a guess.
		return unresolvedResult("template permission resolver is not configured"), nil
	}
	decision, err := a.templates.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Team:       payload.Team,
		Method:     TemplatePublishMethod,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !templateAdministrativeGrant(decision) {
			return deniedResult(resolved, fmt.Sprintf("template signer holds no administrative role for %s", scope)), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("template signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("template authority is unresolved: %s", decision.Detail)), nil
	}
}

func templateAdministrativeGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if _, ok := templateAdministrativeRoles[role]; ok {
			return true
		}
	}
	return false
}
