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

const (
	ConversationOriginsSetMethod = "conversation/origins-set"
	ConversationLinkMethod       = "conversation/link"
	ConversationUnlinkMethod     = "conversation/unlink"
)

var _ indexer.ConversationAuthorizer = (*IndexerAuthorizer)(nil)

func (a *IndexerAuthorizer) DecideConversationOrigins(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.ConversationOriginsV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey != resolved.RepositoryOwner {
		return deniedResult(resolved, "conversation origins must be signed by repository owner"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}

func (a *IndexerAuthorizer) DecideConversationMutation(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.ConversationMutationV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.projects == nil {
		return unresolvedResult("conversation permission resolver is not configured"), nil
	}
	method := ConversationLinkMethod
	if operation.Op == protocol.OpConversationUnlink {
		method = ConversationUnlinkMethod
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{Repository: operation.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check: teampolicy.AuthorityCheckIngestHistorical, Method: method})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("conversation signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("conversation authority is unresolved: %s", decision.Detail)), nil
	}
}
