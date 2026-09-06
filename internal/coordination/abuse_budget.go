package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// AbuseBudgetSetMethod is the registry method that publishes a ceiling table.
const AbuseBudgetSetMethod = "abuse-budget/set"

var _ indexer.AbuseBudgetAuthorizer = (*IndexerAuthorizer)(nil)

// DecideAbuseBudget independently re-authorizes every abuse-budget revision.
//
// Owner-only, with no grant path at all. This is narrower than the sla-policy
// decision it otherwise mirrors, and the narrowness is the point: the budget
// bounds how often the repository's most expensive operations may run --
// including the rebuild and verification an administrator would reach for while
// investigating an incident -- so a delegated administrator who could rewrite it
// could lift the ceiling that constrains them. A limit that its subjects can
// raise is not a limit.
//
// There is deliberately no "administrative grant" fallback to add later without
// a contract change: the absence is asserted by TestAbuseBudgetIsOwnerOnly.
func (a *IndexerAuthorizer) DecideAbuseBudget(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.AbuseBudgetV1) (indexer.AuthorizationResult, error) {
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
	return deniedResult(resolved, "abuse budget may only be published by the repository owner"), nil
}
