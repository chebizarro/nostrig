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

const RoutingRulesSetMethod = "routing/rules-set"

var _ indexer.RoutingRulesAuthorizer = (*IndexerAuthorizer)(nil)

// DecideRoutingRules independently re-authorizes every relay routing-rules revision.
// The repository owner may always publish the table; anyone else needs an
// administrative grant, exactly as a customer directory revision does.
func (a *IndexerAuthorizer) DecideRoutingRules(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.RoutingRulesV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.projects == nil {
		return unresolvedResult("routing rules permission resolver is not configured"), nil
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check:  teampolicy.AuthorityCheckIngestHistorical,
		Method: RoutingRulesSetMethod,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectAdministrativeGrant(decision) {
			return deniedResult(resolved, "routing rules signer holds no administrative role"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("routing rules signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("routing rules authority is unresolved: %s", decision.Detail)), nil
	}
}
