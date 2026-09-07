package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	// RetentionPolicySetMethod is the registry method that publishes a retention
	// window table.
	RetentionPolicySetMethod = "retention-policy/set"
	// RetentionPolicyGetMethod reads the current window table.
	RetentionPolicyGetMethod = "retention-policy/get"
	// RetentionCompactMethod publishes one signed compaction record.
	RetentionCompactMethod = "retention/compact"
)

var (
	_ indexer.RetentionPolicyAuthorizer  = (*IndexerAuthorizer)(nil)
	_ indexer.CompactionRecordAuthorizer = (*IndexerAuthorizer)(nil)
)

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

// DecideCompactionRecord independently re-authorizes every compaction record.
//
// Owner-only, with no grant path, for the same reason DecideRetentionPolicy is
// and then one more. The policy says which history MAY eventually be deleted;
// the record says which history WAS. Admitting a record from a delegated
// administrator would let them state, in signed form that every reader folds,
// that a set of events is gone -- and a reader honours an accepted record by
// excluding those events from its folds. The events would survive on disk while
// disappearing from every projection, which is the same harm as deletion with
// none of its evidence.
//
// The record's authority is checked against the repository owner rather than
// against the retention policy's signer. They are the same key today, because a
// policy is owner-only; checking the owner directly means a future policy the
// owner delegated could not smuggle in a deletion authority with it.
func (a *IndexerAuthorizer) DecideCompactionRecord(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.CompactionRecordV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	// The payload repository and the envelope repository are already required to
	// agree by CanonicalCompactionRecordPayload; resolving against the envelope
	// keeps the authorization basis the same coordinate every other operation
	// domain resolves against.
	_ = payload
	resolved, result, err := a.policy.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	return deniedResult(resolved, "a compaction record may only be published by the repository owner"), nil
}
