package coordination

import (
	"context"
	"fmt"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var _ indexer.PolicyAuthorizer = (*IndexerAuthorizer)(nil)

// DecidePolicy independently re-authorizes every repository-policy revision.
//
// Owner-only, with no grant path, and not resolvable through another policy:
// the repository owner's coordinate is the anchor the policy itself
// establishes. A policy signed by anyone else would be a second authority
// defining the first, so it is refused outright rather than resolved.
func (a *IndexerAuthorizer) DecidePolicy(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.RepositoryPolicy) (indexer.AuthorizationResult, error) {
	_ = ctx
	_ = payload
	if a == nil {
		err := fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
		return unresolvedResult(err.Error()), err
	}
	if event.Repository == "" {
		err := fmt.Errorf("authorized event repository is empty")
		return unresolvedResult(err.Error()), err
	}
	coordinate, err := nip34.ParseRepositoryAddress(event.Repository)
	if err != nil {
		return unresolvedResult(err.Error()), err
	}
	key, err := gonostr.PubKeyFromHex(event.PubKey)
	if err != nil || key.Hex() != event.PubKey {
		err = fmt.Errorf("authorized event signer is not a canonical pubkey")
		return unresolvedResult(err.Error()), err
	}
	if event.PubKey != coordinate.Owner {
		reason := "repository policy may only be published by the repository owner"
		return indexer.AuthorizationResult{
			Resolution: indexstore.AuthorizationDenied,
			Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny, Reason: reason},
			Reason:     reason,
		}, nil
	}
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
	}, nil
}
