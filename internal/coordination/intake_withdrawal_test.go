package coordination

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestRequesterWithdrawalAuthorizationIsExactAndGrantless(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	owner, writer, authority, submitter := keys[0], keys[1], keys[2], keys[3]
	resolved := authorizerResolvedPolicy(owner, writer, authority)
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, resolved.Repository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.IntakeDecisionV1{
		Schema: protocol.SchemaIntakeDecisionV2, Intake: coordinate,
		IntakeEventID: strings.Repeat("e", 64), Reason: protocol.IntakeReasonRequesterWithdrawal,
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	}
	operation := authorizerOperation(resolved, protocol.OpTriageWithdraw)
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: resolved})

	result, err := authorizer.DecideTriageDecision(context.Background(), authorizedEvent(submitter, resolved.Repository), operation, payload)
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed || result.Decision.Outcome != materializer.AuthorizationAllow {
		t.Fatalf("submitter result = %#v, %v", result, err)
	}
	if len(result.Decision.Capabilities) != 1 || result.Decision.Capabilities[0] != materializer.CapabilityMutation {
		t.Fatalf("submitter capabilities = %#v", result.Decision.Capabilities)
	}
	for name, signer := range map[string]string{"owner": owner, "writer": writer, "coordinator": authority} {
		t.Run(name, func(t *testing.T) {
			result, err := authorizer.DecideTriageDecision(context.Background(), authorizedEvent(signer, resolved.Repository), operation, payload)
			if err != nil || result.Resolution != indexstore.AuthorizationDenied {
				t.Fatalf("foreign signer result = %#v, %v", result, err)
			}
		})
	}
	if _, ok := TriageMethodForOperation(protocol.OpTriageWithdraw); ok {
		t.Fatal("requester withdrawal was registered as a role-gated method")
	}
}

func TestRequesterWithdrawalKeepsUnresolvedPolicyRetryable(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	resolved := authorizerResolvedPolicy(keys[0], keys[1], keys[2])
	submitter := keys[3]
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, resolved.Repository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.IntakeDecisionV1{
		Schema: protocol.SchemaIntakeDecisionV2, Intake: coordinate,
		IntakeEventID: strings.Repeat("e", 64), Reason: protocol.IntakeReasonRequesterWithdrawal,
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	}
	resolver := &fakePolicyResolver{resolved: resolved, err: fmtPolicyUnavailable()}
	result, err := NewIndexerAuthorizer(resolver).DecideTriageDecision(
		context.Background(), authorizedEvent(submitter, resolved.Repository),
		authorizerOperation(resolved, protocol.OpTriageWithdraw), payload,
	)
	if !errors.Is(err, ErrPolicyUnresolved) || result.Resolution != indexstore.AuthorizationUnresolved || result.Decision.Outcome != materializer.AuthorizationUnresolved {
		t.Fatalf("unavailable policy result = %#v, %v", result, err)
	}
}
