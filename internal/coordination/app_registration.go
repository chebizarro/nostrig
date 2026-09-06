package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The canonical registry methods a signed grant must scope to act on an app
// registration. There are exactly three, and they are not interchangeable: a
// grant that admits registering an app must not thereby admit revoking one.
const (
	AppRegisterMethod = "app/register"
	AppUpdateMethod   = "app/update"
	AppRevokeMethod   = "app/revoke"
)

// appRegistrationActionMethods maps each signed revision action onto the exact
// method a command must have arrived under.
var appRegistrationActionMethods = map[protocol.AppRegistrationAction]string{
	protocol.AppRegistrationRegister: AppRegisterMethod,
	protocol.AppRegistrationUpdate:   AppUpdateMethod,
	protocol.AppRegistrationRevoke:   AppRevokeMethod,
}

// AppRegistrationMethodForAction reports the registry method a signed app
// revision acts under. Exported because the publication path and the index must
// agree on the mapping rather than each keeping a copy.
func AppRegistrationMethodForAction(action protocol.AppRegistrationAction) (string, bool) {
	method, ok := appRegistrationActionMethods[action]
	return method, ok
}

var _ indexer.AppRegistrationAuthorizer = (*IndexerAuthorizer)(nil)

// DecideAppRegistration authorizes a caller-signed app registration against the
// exact policy revision it pins.
//
// The rule is owner-only, and deliberately narrower than the customer
// directory's owner-or-administrative-grant rule. A registration decides which
// third parties may ever ask a member of this repository for authority, so the
// principal who admits one is the repository's root authority and nobody else:
// an administrative grant that could register an app would be an
// administrative grant that could introduce an integration the owner never
// saw. Whether an installed app then acts at all is a separate, narrower
// question decided by the installing principal's own grant.
func (a *IndexerAuthorizer) DecideAppRegistration(ctx context.Context, event indexer.AuthorizedEvent, payload protocol.AppRegistrationV1) (indexer.AuthorizationResult, error) {
	if a == nil || a.policy == nil {
		return unresolvedResult("policy authorizer is not configured"), fmt.Errorf("%w: policy authorizer is not configured", ErrPolicyUnresolved)
	}
	if _, ok := AppRegistrationMethodForAction(payload.Action); !ok {
		return unresolvedResult(fmt.Sprintf("app registration action %q has no authorizing method", payload.Action)), nil
	}
	resolved, result, err := a.policy.resolve(ctx, event, payload.Repository, payload.Policy, payload.PolicyEventID)
	if err != nil {
		return result, err
	}
	if event.PubKey != resolved.RepositoryOwner {
		return deniedResult(resolved, "app registrations must be signed by repository owner"), nil
	}
	return allowedResult(resolved, materializer.CapabilityMutation), nil
}
