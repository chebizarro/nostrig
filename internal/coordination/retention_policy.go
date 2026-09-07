package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// RetentionPolicySetMethod is the registry method that publishes a retention
// window table.
const RetentionPolicySetMethod = "retention-policy/set"

var _ indexer.RetentionPolicyAuthorizer = (*IndexerAuthorizer)(nil)

// DecideRetentionPolicy independently re-authorizes every retention revision.
//
// Owner-only, with no grant path, on the same terms as the abuse budget and for
// a stronger version of the same reason. A retention window is the only
// authority under which retained signed history may be DELETED, and deletion is
// the one operation in this system that no later correction can undo: a
// projection can be rebuilt, an authorization decision can be re-derived, a
// wrong ceiling can be raised again. Deleted history is gone.
//
// A delegated administrator who could publish a retention policy could
// therefore destroy the evidence of their own actions, which is precisely the
// capability an audit trail exists to deny. There is deliberately no
// administrative fallback to add later without a contract change; the absence
// is asserted by TestRetentionPolicyIsOwnerOnly.
func (a *IndexerAuthorizer) DecideRetentionPolicy(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.RetentionPolicyV1) (indexer.AuthorizationResult, error) {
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
	return deniedResult(resolved, "retention policy may only be published by the repository owner"), nil
}
