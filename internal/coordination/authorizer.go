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
	_, result, err := a.decideOperationWithPolicy(ctx, event, operation)
	return result, err
}

// decideOperationWithPolicy returns the policy revision the decision rests on
// alongside the decision, so a caller composing a further check reads the exact
// pinned revision rather than resolving it a second time.
func (a *PolicyAuthorizer) decideOperationWithPolicy(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation) (ResolvedPolicy, indexer.AuthorizationResult, error) {
	resolved, result, err := a.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return resolved, result, err
	}
	requiresCoordination := operation.Op == protocol.OpClaimGrant ||
		((operation.Op == protocol.OpFieldSet || operation.Op == protocol.OpFieldClear) && operation.Field == "metadata/"+protocol.DisplayAliasMetadataKey)
	if requiresCoordination {
		// Coordination capability is derived from the single epoch authority, never
		// from membership in an unbounded list. Policy validation already refuses
		// an epoch-unsafe policy; repeating the check here means no seam that
		// reaches the authorizer with an unvalidated policy can widen the epoch.
		// Grant issuance runs every operation through this decision before signing
		// it into a bundle, so two configured coordinators cannot both grant.
		authority, err := resolved.Policy.Coordination.EpochAuthority()
		if err != nil {
			return resolved, deniedResult(resolved, fmt.Sprintf("pinned policy revision does not establish an exclusive coordination epoch: %v", err)), nil
		}
		if authority == event.PubKey {
			return resolved, allowedResult(resolved, materializer.CapabilityCoordination, materializer.CapabilityMutation), nil
		}
		return resolved, deniedResult(resolved, "signer is not the coordination authority for the pinned policy revision"), nil
	}
	if event.PubKey == resolved.RepositoryOwner || contains(resolved.Policy.Writers, event.PubKey) {
		return resolved, allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	return resolved, deniedResult(resolved, "signer is not a repository writer for the pinned policy revision"), nil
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
	policy            *PolicyAuthorizer
	delegation        DelegationResolver
	workflow          WorkflowPermissionResolver
	workflowRevisions WorkflowRevisionResolver
	templates         TemplatePermissionResolver
	projects          ProjectPermissionResolver
	projectState      ProjectStateResolver
	cycles            CyclePermissionResolver
	views             ViewPermissionResolver
	notifications     NotificationPermissionResolver
	intake            IntakePermissionResolver
	identityAuthority IdentityAuthorityResolver
}

func NewIndexerAuthorizer(resolver RepositoryPolicyResolver) *IndexerAuthorizer {
	return &IndexerAuthorizer{policy: NewPolicyAuthorizer(resolver)}
}

func (a *IndexerAuthorizer) WithIdentityAuthorityResolver(resolver IdentityAuthorityResolver) *IndexerAuthorizer {
	a.identityAuthority = resolver
	return a
}

var _ indexer.Authorizer = (*IndexerAuthorizer)(nil)
var _ indexer.CollaborationEntityAuthorizer = (*IndexerAuthorizer)(nil)

func (a *IndexerAuthorizer) DecideOperation(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.decideOperationWithPolicy(ctx, event, operation)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		return result, err
	}
	// Policy authority, workflow evidence, and project membership are separate
	// questions, and all must hold. Verifying them here is what stops replay
	// from accepting an operation the live coordinator would have refused.
	//
	// Membership is checked before the workflow pin because it is the narrower
	// question: an operation refused for naming an archived project should say
	// so rather than report a workflow problem it also has.
	result, err = a.verifyProjectMembership(ctx, event, operation, resolved, result)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		return result, err
	}
	// Cycle membership is the same question one family over: a signer able to
	// edit a task must not thereby be able to move it between two teams'
	// velocity records.
	result, err = a.verifyCycleMembership(ctx, event, operation, resolved, result)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		return result, err
	}
	return a.verifyWorkflowEvidence(ctx, operation, resolved, result)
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
// declared by one exact verified policy revision. It fails closed rather than
// reporting an epoch-unsafe authority set as if it were usable.
func (a *PolicyAuthorizer) CoordinationAuthorities(ctx context.Context, repository, policyEventID string) ([]string, error) {
	authority, err := a.CoordinationEpochAuthority(ctx, repository, policyEventID)
	if err != nil {
		return nil, err
	}
	return []string{authority}, nil
}

// CoordinationEpochAuthority returns the single signer that owns the
// coordination epoch of one exact verified policy revision.
func (a *PolicyAuthorizer) CoordinationEpochAuthority(ctx context.Context, repository, policyEventID string) (string, error) {
	if a == nil || a.resolver == nil {
		return "", fmt.Errorf("%w: policy resolver is not configured", ErrPolicyUnresolved)
	}
	resolved, err := a.resolver.ResolveRevision(ctx, repository, policyEventID)
	if err != nil {
		return "", err
	}
	if resolved.Repository != repository || resolved.EventID != policyEventID {
		return "", fmt.Errorf("%w: policy resolver returned inconsistent evidence", ErrPolicyUnresolved)
	}
	return resolved.Policy.Coordination.EpochAuthority()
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

// AttachedResolvers reports which optional resolvers a composition attached.
//
// It exists so a deployment's wiring can be asserted rather than assumed. Every
// resolver here is optional in the type system and required in practice: when
// one is missing the families that consult it do not fail, they go permanently
// unresolved, which looks like a slow relay rather than a missing wire. Five of
// them were in exactly that state.
func (a *IndexerAuthorizer) AttachedResolvers() map[string]bool {
	if a == nil {
		return map[string]bool{}
	}
	return map[string]bool{
		"delegation resolver":              a.delegation != nil,
		"workflow permission resolver":     a.workflow != nil,
		"workflow revision resolver":       a.workflowRevisions != nil,
		"template permission resolver":     a.templates != nil,
		"project permission resolver":      a.projects != nil,
		"project state resolver":           a.projectState != nil,
		"cycle permission resolver":        a.cycles != nil,
		"view permission resolver":         a.views != nil,
		"notification permission resolver": a.notifications != nil,
		"intake permission resolver":       a.intake != nil,
		"identity authority resolver":      a.identityAuthority != nil,
	}
}
