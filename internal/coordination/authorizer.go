package coordination

import (
	"context"
	"fmt"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// PolicyAuthorizer is the minimal Phase-0 authorizer. It recognizes writers,
// checkpoint publishers, and coordination authorities only; all richer policy
// semantics remain deliberately out of scope.
type PolicyAuthorizer struct {
	resolver RepositoryPolicyResolver
}

func NewPolicyAuthorizer(resolver RepositoryPolicyResolver) *PolicyAuthorizer {
	return &PolicyAuthorizer{resolver: resolver}
}

// DecideOperation returns the immutable materializer decision for one already
// verified outer event and its structurally validated operation body.
func (a *PolicyAuthorizer) DecideOperation(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation) (materializer.AuthorizationDecision, error) {
	result, err := a.decideOperationResult(ctx, event, operation)
	return result.Decision, err
}

// DecideCheckpoint returns the immutable materializer decision for one already
// verified outer event and its structurally validated checkpoint body.
func (a *PolicyAuthorizer) DecideCheckpoint(ctx context.Context, event indexer.AuthorizedEvent, checkpoint protocol.TaskCheckpointV3) (materializer.AuthorizationDecision, error) {
	result, err := a.decideCheckpointResult(ctx, event, checkpoint)
	return result.Decision, err
}

func (a *PolicyAuthorizer) decideOperationResult(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation) (indexer.AuthorizationResult, error) {
	resolved, result, err := a.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	requiresCoordination := operation.Op == protocol.OpClaimGrant ||
		((operation.Op == protocol.OpFieldSet || operation.Op == protocol.OpFieldClear) && operation.Field == "metadata/"+protocol.DisplayAliasMetadataKey)
	if requiresCoordination {
		if contains(resolved.Policy.Coordination.Authorities, event.PubKey) {
			return allowedResult(resolved, materializer.CapabilityCoordination, materializer.CapabilityMutation), nil
		}
		return deniedResult(resolved, "signer is not a coordination authority for the pinned policy revision"), nil
	}
	if event.PubKey == resolved.RepositoryOwner || contains(resolved.Policy.Writers, event.PubKey) {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	return deniedResult(resolved, "signer is not a repository writer for the pinned policy revision"), nil
}

func (a *PolicyAuthorizer) decideCheckpointResult(ctx context.Context, event indexer.AuthorizedEvent, checkpoint protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	resolved, result, err := a.resolve(ctx, event, checkpoint.Repository, checkpoint.Policy, checkpoint.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey == resolved.RepositoryOwner || contains(resolved.Policy.CheckpointPublishers, event.PubKey) {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	return deniedResult(resolved, "signer is not a checkpoint publisher for the pinned policy revision"), nil
}

// IndexerAuthorizer adapts the minimal policy decisions to the frozen indexer
// evidence seam without changing policy semantics.
type IndexerAuthorizer struct {
	policy *PolicyAuthorizer
}

func NewIndexerAuthorizer(resolver RepositoryPolicyResolver) *IndexerAuthorizer {
	return &IndexerAuthorizer{policy: NewPolicyAuthorizer(resolver)}
}

var _ indexer.Authorizer = (*IndexerAuthorizer)(nil)
var _ indexer.CollaborationEntityAuthorizer = (*IndexerAuthorizer)(nil)

func (a *IndexerAuthorizer) DecideOperation(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	return a.policy.decideOperationResult(ctx, event, operation)
}

func (a *IndexerAuthorizer) DecideCheckpoint(ctx context.Context, event indexer.AuthorizedEvent, checkpoint protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	return a.policy.decideCheckpointResult(ctx, event, checkpoint)
}

func (a *IndexerAuthorizer) DecideFormula(ctx context.Context, event indexer.AuthorizedEvent, formula protocol.FormulaV1) (indexer.AuthorizationResult, error) {
	return a.decideCurrentEntity(ctx, event)
}

func (a *IndexerAuthorizer) DecideMoleculeRun(ctx context.Context, event indexer.AuthorizedEvent, run protocol.MoleculeRunV1) (indexer.AuthorizationResult, error) {
	return a.decideCurrentEntity(ctx, event)
}

func (a *IndexerAuthorizer) decideCurrentEntity(ctx context.Context, event indexer.AuthorizedEvent) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil || a.policy.resolver == nil {
		err := fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
		return unresolvedResult(err.Error()), err
	}
	resolved, err := a.policy.resolver.ResolveCurrent(ctx, event.Repository)
	if err != nil {
		return unresolvedResult(err.Error()), err
	}
	if resolved.Repository != event.Repository {
		err := fmt.Errorf("%w: policy resolver returned inconsistent repository", ErrPolicyUnresolved)
		return unresolvedResult(err.Error()), err
	}
	if event.PubKey == resolved.RepositoryOwner || contains(resolved.Policy.Writers, event.PubKey) {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	return deniedResult(resolved, "signer is not a repository writer for the current policy revision"), nil
}

// CoordinationAuthorities exposes a defensive copy of the authority pubkeys
// declared by one exact verified policy revision.
func (a *PolicyAuthorizer) CoordinationAuthorities(ctx context.Context, repository, policyEventID string) ([]string, error) {
	if a == nil || a.resolver == nil {
		return nil, fmt.Errorf("%w: policy resolver is not configured", ErrPolicyUnresolved)
	}
	resolved, err := a.resolver.ResolveRevision(ctx, repository, policyEventID)
	if err != nil {
		return nil, err
	}
	if resolved.Repository != repository || resolved.EventID != policyEventID {
		return nil, fmt.Errorf("%w: policy resolver returned inconsistent evidence", ErrPolicyUnresolved)
	}
	return append([]string(nil), resolved.Policy.Coordination.Authorities...), nil
}

func (a *PolicyAuthorizer) resolve(ctx context.Context, event indexer.AuthorizedEvent, repository, policyCoordinate, policyEventID string) (ResolvedPolicy, indexer.AuthorizationResult, error) {
	unresolved := unresolvedResult
	if a == nil || a.resolver == nil {
		err := fmt.Errorf("%w: policy resolver is not configured", ErrPolicyUnresolved)
		return ResolvedPolicy{}, unresolved(err.Error()), err
	}
	key, err := gonostr.PubKeyFromHex(event.PubKey)
	if err != nil || key.Hex() != event.PubKey {
		err = fmt.Errorf("authorized event signer is not a canonical pubkey")
		return ResolvedPolicy{}, unresolved(err.Error()), err
	}
	if event.Repository != repository {
		err = fmt.Errorf("authorized event repository does not match protocol body")
		return ResolvedPolicy{}, unresolved(err.Error()), err
	}
	resolved, err := a.resolver.ResolveRevision(ctx, repository, policyEventID)
	if err != nil {
		return ResolvedPolicy{}, unresolved(err.Error()), err
	}
	if resolved.Repository != repository || resolved.EventID != policyEventID || resolved.PolicyCoordinate != policyCoordinate {
		err = fmt.Errorf("%w: policy resolver returned evidence inconsistent with the pinned reference", ErrPolicyUnresolved)
		return ResolvedPolicy{}, unresolved(err.Error()), err
	}
	return resolved, indexer.AuthorizationResult{}, nil
}

func unresolvedResult(reason string) indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationUnresolved,
		Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved, Reason: reason},
		Reason:     reason,
	}
}

func allowedResult(resolved ResolvedPolicy, capabilities ...materializer.AuthorityCapability) indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution:          indexstore.AuthorizationAllowed,
		Decision:            materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: append([]materializer.AuthorityCapability(nil), capabilities...)},
		CapabilityReference: resolved.PolicyCoordinate,
		PolicyRevision:      resolved.EventID,
	}
}

func deniedResult(resolved ResolvedPolicy, reason string) indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution:          indexstore.AuthorizationDenied,
		Decision:            materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny, Reason: reason},
		CapabilityReference: resolved.PolicyCoordinate,
		PolicyRevision:      resolved.EventID,
		Reason:              reason,
	}
}

func contains(sorted []string, value string) bool {
	for _, candidate := range sorted {
		if candidate == value {
			return true
		}
		if candidate > value {
			return false
		}
	}
	return false
}
