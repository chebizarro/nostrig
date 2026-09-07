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

const SLAPolicySetMethod = "sla/policy-set"

var _ indexer.SLAPolicyAuthorizer = (*IndexerAuthorizer)(nil)

// DecideSLAPolicy independently re-authorizes every relay sla-policy revision.
// The repository owner may always publish the table; anyone else needs an
// administrative grant, exactly as a customer directory revision does.
func (a *IndexerAuthorizer) DecideSLAPolicy(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.SLAPolicyV1) (indexer.AuthorizationResult, error) {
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
		return unresolvedResult("sla policy permission resolver is not configured"), nil
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check:  teampolicy.AuthorityCheckIngestHistorical,
		Method: SLAPolicySetMethod,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectAdministrativeGrant(decision) {
			return deniedResult(resolved, "sla policy signer holds no administrative role"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("sla policy signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("sla policy authority is unresolved: %s", decision.Detail)), nil
	}
}
