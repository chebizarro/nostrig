package indexer

import (
	"context"
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type fakeAuthorizer struct {
	result AuthorizationResult
	err    error
}

func (f fakeAuthorizer) DecideOperation(context.Context, AuthorizedEvent, protocol.Operation) (AuthorizationResult, error) {
	return f.result, f.err
}

func (f fakeAuthorizer) DecideCheckpoint(context.Context, AuthorizedEvent, protocol.TaskCheckpointV3) (AuthorizationResult, error) {
	return f.result, f.err
}

var _ Authorizer = fakeAuthorizer{}

func TestFailClosedAuthorization(t *testing.T) {
	allow := AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
	}
	deny := AuthorizationResult{
		Resolution: indexstore.AuthorizationDenied,
		Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny},
	}
	unresolved := AuthorizationResult{
		Resolution: indexstore.AuthorizationUnresolved,
		Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved},
	}

	for name, test := range map[string]struct {
		authorizer fakeAuthorizer
		want       indexstore.AuthorizationResolution
	}{
		"allow":      {fakeAuthorizer{result: allow}, indexstore.AuthorizationAllowed},
		"deny":       {fakeAuthorizer{result: deny}, indexstore.AuthorizationDenied},
		"unresolved": {fakeAuthorizer{result: unresolved}, indexstore.AuthorizationUnresolved},
		"error":      {fakeAuthorizer{err: errors.New("policy unavailable")}, indexstore.AuthorizationUnresolved},
		"zero-value": {fakeAuthorizer{}, indexstore.AuthorizationUnresolved},
		"mismatch": {
			fakeAuthorizer{result: AuthorizationResult{
				Resolution: indexstore.AuthorizationAllowed,
				Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny},
			}},
			indexstore.AuthorizationUnresolved,
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := test.authorizer.DecideOperation(context.Background(), AuthorizedEvent{}, protocol.Operation{})
			got := FailClosedAuthorization(result, err)
			if got.Resolution != test.want {
				t.Fatalf("resolution = %q, want %q", got.Resolution, test.want)
			}
			if got.Resolution == indexstore.AuthorizationAllowed && got.Decision.Outcome != materializer.AuthorizationAllow {
				t.Fatal("allow resolution did not carry an explicit allow decision")
			}
		})
	}
}

func TestFailClosedAuthorizationCopiesCapabilities(t *testing.T) {
	capabilities := []materializer.AuthorityCapability{materializer.CapabilityMutation}
	result := FailClosedAuthorization(AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow, Capabilities: capabilities,
		},
	}, nil)
	capabilities[0] = materializer.CapabilityPurge
	if result.Decision.Capabilities[0] != materializer.CapabilityMutation {
		t.Fatal("authorization result retained caller-owned capabilities")
	}
}
