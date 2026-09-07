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

// DelegationResolver answers whether a delegate proposal's signer already holds
// a scope-matching active grant. It is satisfied by the team-policy resolver;
// the authorizer keeps it optional so a deployment without projected team state
// fails closed instead of failing to build.
type DelegationResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithDelegationResolver attaches the effective-permission resolver used to
// authorize security/delegate proposals.
func (a *IndexerAuthorizer) WithDelegationResolver(resolver DelegationResolver) *IndexerAuthorizer {
	a.delegation = resolver
	return a
}

var _ indexer.OrganizationTeamAuthorizer = (*IndexerAuthorizer)(nil)
var _ indexer.RoleGrantAuthorizer = (*IndexerAuthorizer)(nil)
var _ indexer.SecurityOperationAuthorizer = (*IndexerAuthorizer)(nil)

// DecideOrganization authorizes an owner-signed organization entity. Ownership
// is proven against the exact pinned policy revision, not the current one, so a
// later policy change cannot retroactively legitimize an old event.
func (a *IndexerAuthorizer) DecideOrganization(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decideOwnerSignedEntity(ctx, event, payload)
}

// DecideTeam authorizes an owner-signed team entity.
func (a *IndexerAuthorizer) DecideTeam(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decideOwnerSignedEntity(ctx, event, payload)
}

func (a *IndexerAuthorizer) decideOwnerSignedEntity(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.AuthorityRepository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey != resolved.RepositoryOwner {
		// Organization and team snapshots are the root of the hierarchy every
		// grant hangs from. A writer or a delegated key authoring one would let
		// a principal define the structure that scopes its own permission.
		return deniedResult(resolved, "organization and team snapshots must be signed by the anchor repository owner"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}

// DecideRoleGrant authorizes a coordination-authority signed grant snapshot.
func (a *IndexerAuthorizer) DecideRoleGrant(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	anchor, err := protocol.TeamAnchorRepository(payload.Team)
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, anchor, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	return a.requireEpochAuthority(resolved, event, "role grant snapshot"), nil
}

// DecideSecurityOperation authorizes one typed security operation. Grant,
// revoke, and key rotation pass through the single coordination epoch
// chokepoint; a delegate proposal instead needs an active parent grant, which
// is a statement about signed state rather than about repository policy.
func (a *IndexerAuthorizer) DecideSecurityOperation(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	switch typed := payload.(type) {
	case protocol.SecurityGrantOperationV1:
		return a.requireEpochAuthority(resolved, event, "security grant"), nil
	case protocol.SecurityRevokeOperationV1:
		return a.requireEpochAuthority(resolved, event, "security revocation"), nil
	case protocol.TeamKeyRotationV1:
		return a.requireEpochAuthority(resolved, event, "team key rotation"), nil
	case protocol.TeamKeyDistributionV1:
		// A distribution is an inner rumor. Reaching the indexer means it was
		// published to a relay, which discloses delivery metadata the contract
		// keeps private, so it is refused rather than indexed.
		return deniedResult(resolved, "security/key-distribute must not be published"), nil
	case protocol.SecurityDelegateOperationV1:
		return a.decideDelegate(ctx, resolved, event, operation, typed)
	default:
		return deniedResult(resolved, "unsupported security operation payload"), nil
	}
}

func (a *IndexerAuthorizer) requireEpochAuthority(resolved ResolvedPolicy, event indexer.AuthorizedEvent, what string) indexer.AuthorizationResult {
	authority, err := resolved.Policy.Coordination.EpochAuthority()
	if err != nil {
		return deniedResult(resolved, fmt.Sprintf("pinned policy revision does not establish an exclusive coordination epoch: %v", err))
	}
	if authority != event.PubKey {
		return deniedResult(resolved, fmt.Sprintf("%s must be signed by the coordination authority of the pinned policy revision", what))
	}
	return allowedResult(resolved, materializer.CapabilityCoordination, materializer.CapabilityMutation)
}

func (a *IndexerAuthorizer) decideDelegate(ctx context.Context, resolved ResolvedPolicy, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.SecurityDelegateOperationV1) (indexer.AuthorizationResult, error) {
	if a.delegation == nil {
		// Without projected grant state there is no evidence that the signer
		// holds the parent grant, so the proposal stays retryable rather than
		// being accepted or denied on a guess.
		return unresolvedResult("delegation resolver is not configured"), nil
	}
	decision, err := a.delegation.Resolve(ctx, teampolicy.PermissionRequest{
		Repository:     operation.Repository,
		Signer:         event.PubKey,
		CommandAt:      event.CreatedAt,
		Check:          teampolicy.AuthorityCheckIngestHistorical,
		Team:           payload.Team,
		GrantReference: payload.ParentGrantID,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("delegate signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("delegate parent grant is unresolved: %s", decision.Detail)), nil
	}
}
