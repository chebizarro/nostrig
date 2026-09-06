package coordination

import (
	"context"
	"fmt"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// IdentityAuthorityResolver reads only the owner-signed authority configuration.
// No binding read is exposed here, preserving identification/authz separation.
type IdentityAuthorityResolver interface {
	ResolveIdentityAuthorityRevision(context.Context, string, string) (indexstore.IdentityAuthorityRecord, bool, error)
}

var _ indexer.IdentityAuthorizer = (*IndexerAuthorizer)(nil)

func (a *IndexerAuthorizer) DecideIdentityAuthority(ctx context.Context, event indexer.AuthorizedEvent, p protocol.IdentityAuthorityV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, p.Repository, p.Policy, p.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey != resolved.RepositoryOwner {
		return deniedResult(resolved, "identity authority state must be signed by repository owner"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}
func (a *IndexerAuthorizer) DecideIdentityBinding(ctx context.Context, event indexer.AuthorizedEvent, p protocol.IdentityBindingV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, p.Repository, p.Policy, p.PolicyEventID)
	if err != nil {
		return result, err
	}
	if a.identityAuthority == nil {
		return unresolvedResult("identity authority resolver is not configured"), nil
	}
	record, found, err := a.identityAuthority.ResolveIdentityAuthorityRevision(ctx, p.Repository, p.IdentityAuthorityEventID)
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	if !found || record.Completeness != indexstore.CompletenessComplete {
		return unresolvedResult("identity authority revision is unavailable or incomplete"), nil
	}
	coord, _ := protocol.IdentityAuthorityCoordinate(p.Repository)
	if p.IdentityAuthority != coord || record.Repository != p.Repository {
		return deniedResult(resolved, "identity authority pin does not match repository"), nil
	}
	if event.PubKey != record.Authority.AuthorityPubKey {
		return deniedResult(resolved, "binding signer is not the pinned identity authority"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}

type IndexstoreIdentityAuthorityResolver struct{ Store indexstore.Store }

func (r IndexstoreIdentityAuthorityResolver) ResolveIdentityAuthorityRevision(ctx context.Context, repo, event string) (record indexstore.IdentityAuthorityRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("identity authority store is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		gen, ok, e := tx.ActiveGeneration(ctx, repo)
		if e != nil {
			return e
		}
		if !ok {
			return nil
		}
		record, found, e = tx.IdentityAuthorityRevision(ctx, repo, gen, event)
		return e
	})
	return
}
