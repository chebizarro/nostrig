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

// The canonical registry methods a signed grant must scope to in order to
// triage. Naming methods rather than inventing intake permissions keeps one
// authority vocabulary, exactly as the view and notification methods do.
const (
	// IntakeSubmitMethod exists for completeness and is deliberately not
	// required of a submitter. Submission is the one act in this system a
	// principal performs with no grant at all; the method names the service
	// operation, not a capability an outsider must hold.
	IntakeSubmitMethod = "intake/submit"
	IntakeListMethod   = "intake/list"

	TriageAcceptMethod       = "triage/accept"
	TriageDeclineMethod      = "triage/decline"
	TriageMergeMethod        = "triage/merge"
	TriageSnoozeMethod       = "triage/snooze"
	TriageRouteMethod        = "triage/route"
	TriageAdmissionSetMethod = "triage/admission-set"
)

var triageDecisionMethods = map[protocol.OperationName]string{
	protocol.OpTriageAccept:       TriageAcceptMethod,
	protocol.OpTriageDecline:      TriageDeclineMethod,
	protocol.OpTriageMerge:        TriageMergeMethod,
	protocol.OpTriageSnooze:       TriageSnoozeMethod,
	protocol.OpTriageRoute:        TriageRouteMethod,
	protocol.OpTriageAdmissionSet: TriageAdmissionSetMethod,
}

// TriageMethodForOperation reports the role-gated registry method one triage
// decision acts under. Requester withdrawal is deliberately absent: it is
// authorized by exact authorship and publishes directly, like submission.
func TriageMethodForOperation(op protocol.OperationName) (string, bool) {
	method, ok := triageDecisionMethods[op]
	return method, ok
}

// IntakePermissionResolver answers whether a signer holds an active,
// scope-matching grant for a triage action.
type IntakePermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

// WithIntakePermissionResolver attaches the effective-permission resolver used
// to authorize triage decisions.
func (a *IndexerAuthorizer) WithIntakePermissionResolver(resolver IntakePermissionResolver) *IndexerAuthorizer {
	a.intake = resolver
	return a
}

var (
	_ indexer.IntakeAuthorizer     = (*IndexerAuthorizer)(nil)
	_ indexer.IntakePolicyResolver = (*IndexerAuthorizer)(nil)
)

// DecideIntakeRequest authorizes one submission.
//
// It does not decide admission, and that separation is the whole design. A
// submission that fails the owner's intake rule is still allowed through here,
// because the contract says such a submission is quarantined rather than
// dropped -- and denying it would remove it from projection entirely, which is
// dropping it under a politer name. Whether it is admitted is derived in the
// projection from the policy in force, where it can be recomputed when that
// policy changes.
//
// What this seam answers is narrower and genuinely authorization-shaped: is
// there a resolvable policy revision at all, and does the request agree with
// the event that carried it? A repository whose policy cannot be resolved
// leaves the submission unresolved and retryable, never admitted.
func (a *IndexerAuthorizer) DecideIntakeRequest(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	// The signer rule is enforced structurally at event validation; repeating
	// the check here would be a second, weaker copy of it. What is checked is
	// the thing only this seam sees: that the event and the payload agree about
	// which repository is being asked.
	if event.Repository != payload.Repository {
		return deniedResult(resolved, "intake request repository disagrees with the event that carried it"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}

// DecideIntakeConfiguration authorizes one owner-signed intake configuration.
//
// Ownership is structural: a kind-30617 coordinate names its owner, so this is
// a comparison rather than a lookup, and a delegated key can never author one.
// No administrative role substitutes -- a triager who could set the windows
// they are measured against would be marking their own homework.
func (a *IndexerAuthorizer) DecideIntakeConfiguration(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if err := protocol.ValidateIntakeConfigurationSigner(payload, event.PubKey); err != nil {
		return deniedResult(resolved, err.Error()), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}

// DecideTriageDecision authorizes one triage operation.
//
// Withdrawal is the narrow exception to the triager boundary: the request's
// own submitter may withdraw exactly their own coordinate with no grant. Every
// other operation decides somebody's request and therefore requires triager
// authority. An unresolved policy pin remains unresolved and retryable before
// either rule is considered; it is never converted into a permanent denial.
//
// Repository ownership is honoured because an owner is an implicit writer
// everywhere else in this protocol and refusing them here would leave a
// single-maintainer repository unable to triage its own inbox. Beyond that the
// triager role is required explicitly and inherits from nothing: being an
// admin, an operator, or a dispatcher makes somebody none of the things a
// triager is.
func (a *IndexerAuthorizer) DecideTriageDecision(ctx context.Context, event indexer.AuthorizedEvent, operation protocol.Operation, payload protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	resolved, result, err := a.policy.resolve(ctx, event, operation.Repository, operation.Policy, operation.PolicyEventID)
	if err != nil {
		return result, err
	}
	submitter, repository, _, err := protocol.ParseIntakeRequestCoordinate(payload.Intake)
	if err != nil {
		return deniedResult(resolved, "triage decision names an unparseable intake"), nil
	}
	if repository != operation.Repository {
		return deniedResult(resolved, "triage decision subject is not anchored in the operation repository"), nil
	}
	if operation.Op == protocol.OpTriageWithdraw {
		if event.PubKey != submitter {
			return deniedResult(resolved, "triage/withdraw signer is not the intake submitter"), nil
		}
		if err := protocol.ValidateIntakeWithdrawalSigner(payload, event.PubKey); err != nil {
			return deniedResult(resolved, err.Error()), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	method, ok := TriageMethodForOperation(operation.Op)
	if !ok {
		return deniedResult(resolved, fmt.Sprintf("operation %q is not a triage decision", operation.Op)), nil
	}
	if event.PubKey == resolved.RepositoryOwner {
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	}
	if a.intake == nil {
		// Writer membership is deliberately not a fallback. Being able to write
		// tasks is not the same authority as deciding whose requests become
		// tasks, and admitting one on the strength of the other would make the
		// triager role decorative.
		return unresolvedResult("intake permission resolver is not configured"), nil
	}
	decision, err := a.intake.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: repository,
		Signer:     event.PubKey,
		CommandAt:  event.CreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Method:     method,
	})
	if err != nil {
		return unresolvedResult(err.Error()), nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		if !triagerGrant(decision) {
			return deniedResult(resolved, "triage decision signer holds no triager role"), nil
		}
		return allowedResult(resolved, materializer.CapabilityMutation), nil
	case indexstore.AuthorizationDenied:
		return deniedResult(resolved, fmt.Sprintf("triage decision signer holds no matching active grant: %s", decision.Detail)), nil
	default:
		return unresolvedResult(fmt.Sprintf("triage authority is unresolved: %s", decision.Detail)), nil
	}
}

// ResolveIntakePolicy supplies the policy revision in force for one repository,
// once per projection pass.
//
// It resolves the *current* policy rather than a pinned one, because admission
// is a conclusion about what the repository allows now: an owner closing intake
// re-quarantines existing requests, and reopening it re-admits them. The
// indexer records the result as an immutable snapshot so the answer cannot
// change halfway through a pass.
func (a *IndexerAuthorizer) ResolveIntakePolicy(ctx context.Context, repository string) (protocol.AppliedRepositoryPolicyV1, error) {
	if a == nil || a.policy == nil || a.policy.resolver == nil {
		return protocol.AppliedRepositoryPolicyV1{}, fmt.Errorf("%w: policy resolver is not configured", ErrPolicyUnresolved)
	}
	resolved, err := a.policy.resolver.ResolveCurrent(ctx, repository)
	if err != nil {
		return protocol.AppliedRepositoryPolicyV1{}, err
	}
	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: resolved.Repository, Policy: resolved.PolicyCoordinate,
		PolicyEventID: resolved.EventID, Settings: resolved.Policy,
	}
	if err := applied.Validate(); err != nil {
		return protocol.AppliedRepositoryPolicyV1{}, err
	}
	return applied, nil
}

// triagerGrant requires the reserved role explicitly.
func triagerGrant(decision teampolicy.PermissionDecision) bool {
	for _, role := range decision.EffectiveRoles {
		if role == protocol.GrantRoleTriager {
			return true
		}
	}
	return false
}
