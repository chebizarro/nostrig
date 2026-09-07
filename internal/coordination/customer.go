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
	CustomerCreateMethod        = "customer/create"
	CustomerUpdateMethod        = "customer/update"
	CustomerArchiveMethod       = "customer/archive"
	CustomerLinkRequestMethod   = "customer/link-request"
	CustomerUnlinkRequestMethod = "customer/unlink-request"
)

var _ indexer.CustomerAuthorizer = (*IndexerAuthorizer)(nil)

// DecideCustomer independently re-authorizes every relay revision from its
// signed action and policy pin. The coordinator method is not trusted during
// replay; the action is part of the signed customer payload.
func (a *IndexerAuthorizer) DecideCustomer(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.CustomerV1) (indexer.AuthorizationResult, error) {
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
		return unresolvedResult("customer permission resolver is not configured"), nil
	}
	method := CustomerUpdateMethod
	switch payload.Action {
	case protocol.CustomerActionCreate:
		method = CustomerCreateMethod
	case protocol.CustomerActionArchive:
		method = CustomerArchiveMethod
	case protocol.CustomerActionLinkRequest:
		method = CustomerLinkRequestMethod
	case protocol.CustomerActionUnlinkRequest:
		method = CustomerUnlinkRequestMethod
	}
	decision, err := a.projects.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: payload.Repository, Signer: event.PubKey, CommandAt: event.CreatedAt,
		Check:  teampolicy.AuthorityCheckIngestHistorical,
		Method: method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !projectAdministrativeGrant(decision) {
			return deniedResult(resolved, "customer signer holds no administrative role"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("customer signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("customer authority is unresolved: %s", decision.Detail)), nil
	}
}
