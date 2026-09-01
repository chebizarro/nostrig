package coordination

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type fakePolicyResolver struct {
	resolved      ResolvedPolicy
	err           error
	repository    string
	policyEventID string
	revisionCalls int
	currentCalls  int
}

func (f *fakePolicyResolver) ResolveCurrent(_ context.Context, repository string) (ResolvedPolicy, error) {
	f.currentCalls++
	f.repository = repository
	return f.resolved, f.err
}

func (f *fakePolicyResolver) ResolveRevision(_ context.Context, repository, policyEventID string) (ResolvedPolicy, error) {
	f.revisionCalls++
	f.repository, f.policyEventID = repository, policyEventID
	return f.resolved, f.err
}

func TestPolicyAuthorizerReturnsMaterializerDecision(t *testing.T) {
	keys := sortedGeneratedPubKeys(3)
	resolved := authorizerResolvedPolicy(keys[0], keys[1], keys[2])
	authorizer := NewPolicyAuthorizer(&fakePolicyResolver{resolved: resolved})
	decision, err := authorizer.DecideOperation(context.Background(), authorizedEvent(keys[2], resolved.Repository), authorizerOperation(resolved, protocol.OpClaimGrant))
	if err != nil {
		t.Fatal(err)
	}
	want := []materializer.AuthorityCapability{materializer.CapabilityCoordination, materializer.CapabilityMutation}
	if decision.Outcome != materializer.AuthorizationAllow || !reflect.DeepEqual(decision.Capabilities, want) {
		t.Fatalf("decision = %#v", decision)
	}
}

func TestPolicyAuthorizerOperationMatrix(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	owner, writer, authority, outsider := keys[0], keys[1], keys[2], keys[3]
	resolved := authorizerResolvedPolicy(owner, writer, authority)
	resolver := &fakePolicyResolver{resolved: resolved}
	authorizer := NewIndexerAuthorizer(resolver)
	operation := authorizerOperation(resolved, protocol.OpFieldSet)

	for name, test := range map[string]struct {
		signer string
		want   indexstore.AuthorizationResolution
	}{
		"owner implicit writer":   {owner, indexstore.AuthorizationAllowed},
		"declared writer":         {writer, indexstore.AuthorizationAllowed},
		"authority is not writer": {authority, indexstore.AuthorizationDenied},
		"outsider":                {outsider, indexstore.AuthorizationDenied},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := authorizer.DecideOperation(context.Background(), authorizedEvent(test.signer, resolved.Repository), operation)
			if err != nil {
				t.Fatal(err)
			}
			if result.Resolution != test.want {
				t.Fatalf("resolution = %q, want %q", result.Resolution, test.want)
			}
			if test.want == indexstore.AuthorizationAllowed && !reflect.DeepEqual(result.Decision.Capabilities, []materializer.AuthorityCapability{materializer.CapabilityMutation}) {
				t.Fatalf("capabilities = %#v", result.Decision.Capabilities)
			}
		})
	}
	if resolver.currentCalls != 0 || resolver.policyEventID != resolved.EventID {
		t.Fatalf("authorizer did not use exact pinned revision: %#v", resolver)
	}
}

func TestPolicyAuthorizerClaimGrantRequiresExactPinnedAuthority(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	owner, writer, authority, outsider := keys[0], keys[1], keys[2], keys[3]
	resolved := authorizerResolvedPolicy(owner, writer, authority)
	resolver := &fakePolicyResolver{resolved: resolved}
	authorizer := NewIndexerAuthorizer(resolver)
	operation := authorizerOperation(resolved, protocol.OpClaimGrant)

	result, err := authorizer.DecideOperation(context.Background(), authorizedEvent(authority, resolved.Repository), operation)
	if err != nil {
		t.Fatal(err)
	}
	wantCapabilities := []materializer.AuthorityCapability{materializer.CapabilityCoordination, materializer.CapabilityMutation}
	if result.Resolution != indexstore.AuthorizationAllowed || !reflect.DeepEqual(result.Decision.Capabilities, wantCapabilities) {
		t.Fatalf("authority result = %#v", result)
	}
	for _, signer := range []string{owner, writer, outsider} {
		result, err = authorizer.DecideOperation(context.Background(), authorizedEvent(signer, resolved.Repository), operation)
		if err != nil {
			t.Fatal(err)
		}
		if result.Resolution != indexstore.AuthorizationDenied || len(result.Decision.Capabilities) != 0 {
			t.Fatalf("non-authority %s received coordination: %#v", signer, result)
		}
	}

	otherRevision := resolved
	otherRevision.EventID = strings.Repeat("b", 64)
	otherRevision.Policy.Coordination.Authorities = []string{outsider}
	resolver.resolved = otherRevision
	result, err = authorizer.DecideOperation(context.Background(), authorizedEvent(outsider, resolved.Repository), operation)
	if err == nil || result.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("mismatched pinned evidence = %#v, %v", result, err)
	}
}

func TestPolicyAuthorizerCheckpointPublisherMatrix(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	owner, publisher, authority, outsider := keys[0], keys[1], keys[2], keys[3]
	resolved := authorizerResolvedPolicy(owner, outsider, authority)
	resolved.Policy.CheckpointPublishers = []string{publisher}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: resolved})
	checkpoint := protocol.TaskCheckpointV3{
		Repository: resolved.Repository, Policy: resolved.PolicyCoordinate, PolicyEventID: resolved.EventID,
	}
	for name, test := range map[string]struct {
		signer string
		want   indexstore.AuthorizationResolution
	}{
		"owner":       {owner, indexstore.AuthorizationAllowed},
		"publisher":   {publisher, indexstore.AuthorizationAllowed},
		"coordinator": {authority, indexstore.AuthorizationDenied},
		"outsider":    {outsider, indexstore.AuthorizationDenied},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := authorizer.DecideCheckpoint(context.Background(), authorizedEvent(test.signer, resolved.Repository), checkpoint)
			if err != nil || result.Resolution != test.want {
				t.Fatalf("checkpoint result = %#v, %v", result, err)
			}
		})
	}
}

func TestPolicyAuthorizerDistinguishesUnavailableFromDenied(t *testing.T) {
	keys := sortedGeneratedPubKeys(4)
	owner, writer, authority, outsider := keys[0], keys[1], keys[2], keys[3]
	resolved := authorizerResolvedPolicy(owner, writer, authority)
	resolver := &fakePolicyResolver{resolved: resolved, err: fmtPolicyUnavailable()}
	authorizer := NewIndexerAuthorizer(resolver)
	operation := authorizerOperation(resolved, protocol.OpFieldSet)

	result, err := authorizer.DecideOperation(context.Background(), authorizedEvent(writer, resolved.Repository), operation)
	if !errors.Is(err, ErrPolicyUnresolved) || result.Resolution != indexstore.AuthorizationUnresolved || result.Decision.Outcome != materializer.AuthorizationUnresolved {
		t.Fatalf("unavailable result = %#v, %v", result, err)
	}
	resolver.err = nil
	result, err = authorizer.DecideOperation(context.Background(), authorizedEvent(outsider, resolved.Repository), operation)
	if err != nil || result.Resolution != indexstore.AuthorizationDenied || result.Decision.Outcome != materializer.AuthorizationDeny {
		t.Fatalf("denied result = %#v, %v", result, err)
	}
}

func TestPolicyAuthorizerExposesDefensiveAuthorityPubKeys(t *testing.T) {
	keys := sortedGeneratedPubKeys(3)
	owner, writer, authority := keys[0], keys[1], keys[2]
	resolved := authorizerResolvedPolicy(owner, writer, authority)
	authorizer := NewPolicyAuthorizer(&fakePolicyResolver{resolved: resolved})
	authorities, err := authorizer.CoordinationAuthorities(context.Background(), resolved.Repository, resolved.EventID)
	if err != nil || !reflect.DeepEqual(authorities, []string{authority}) {
		t.Fatalf("authorities = %#v, %v", authorities, err)
	}
	authorities[0] = owner
	again, err := authorizer.CoordinationAuthorities(context.Background(), resolved.Repository, resolved.EventID)
	if err != nil || !reflect.DeepEqual(again, []string{authority}) {
		t.Fatalf("authorities were not defensively copied: %#v, %v", again, err)
	}
}

// TestPolicyAuthorizerDeniesCoordinationForEpochUnsafePolicy is the
// defense-in-depth half of coordinator epoch safety. Policy validation already
// refuses a two-coordinator policy, so this constructs one directly to prove
// that a seam reaching the authorizer with unvalidated evidence still cannot
// widen the epoch: neither named coordinator is granted coordination
// capability, and the display-alias operations that also require coordination
// are refused on the same basis.
func TestPolicyAuthorizerDeniesCoordinationForEpochUnsafePolicy(t *testing.T) {
	keys := sortedGeneratedPubKeys(3)
	owner, first, second := keys[0], keys[1], keys[2]

	for name, mutate := range map[string]func(*protocol.RepositoryCoordinationPolicy){
		"two authorities": func(c *protocol.RepositoryCoordinationPolicy) {
			c.Authorities = []string{first, second}
		},
		"two authorities claiming single": func(c *protocol.RepositoryCoordinationPolicy) {
			c.Authorities = []string{first, second}
			c.EpochPolicy = protocol.EpochPolicySingle
		},
		"reserved threshold": func(c *protocol.RepositoryCoordinationPolicy) {
			c.Authorities = []string{first, second}
			c.EpochPolicy = protocol.EpochPolicyThreshold
		},
		"reserved election": func(c *protocol.RepositoryCoordinationPolicy) {
			c.Authorities = []string{first}
			c.EpochPolicy = protocol.EpochPolicyElection
		},
	} {
		t.Run(name, func(t *testing.T) {
			resolved := authorizerResolvedPolicy(owner, first, first)
			mutate(&resolved.Policy.Coordination)
			authorizer := NewPolicyAuthorizer(&fakePolicyResolver{resolved: resolved})

			for _, signer := range []string{first, second, owner} {
				for _, operation := range []protocol.OperationName{protocol.OpClaimGrant} {
					decision, err := authorizer.DecideOperation(context.Background(),
						authorizedEvent(signer, resolved.Repository),
						authorizerOperation(resolved, operation))
					if err != nil {
						t.Fatal(err)
					}
					if decision.Outcome != materializer.AuthorizationDeny {
						t.Fatalf("signer %s got %s for %s under an epoch-unsafe policy", signer, decision.Outcome, operation)
					}
					if !strings.Contains(decision.Reason, "does not establish an exclusive coordination epoch") {
						t.Fatalf("unexpected denial reason: %s", decision.Reason)
					}
				}
			}

			// The accessors fail closed rather than reporting a usable authority.
			if _, err := authorizer.CoordinationEpochAuthority(context.Background(), resolved.Repository, resolved.EventID); !errors.Is(err, protocol.ErrCoordinationEpochUnsafe) {
				t.Fatalf("epoch authority accessor error=%v want ErrCoordinationEpochUnsafe", err)
			}
			if _, err := authorizer.CoordinationAuthorities(context.Background(), resolved.Repository, resolved.EventID); err == nil {
				t.Fatal("authority accessor reported an epoch-unsafe authority set as usable")
			}
		})
	}
}

func authorizerResolvedPolicy(owner, writer, authority string) ResolvedPolicy {
	repository := "30617:" + owner + ":repo"
	eventID := strings.Repeat("a", 64)
	coordinate := "30910:" + owner + ":policy"
	return ResolvedPolicy{
		Repository: repository, RepositoryOwner: owner, PolicyCoordinate: coordinate, EventID: eventID,
		Policy: protocol.RepositoryPolicy{
			Schema:  protocol.SchemaRepositoryPolicyV1,
			Writers: []string{writer}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationCoordinated, Authorities: []string{authority},
				DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
			},
		},
	}
}

func authorizerOperation(resolved ResolvedPolicy, operation protocol.OperationName) protocol.Operation {
	return protocol.Operation{
		Repository: resolved.Repository, Policy: resolved.PolicyCoordinate,
		PolicyEventID: resolved.EventID, Op: operation,
	}
}

func authorizedEvent(signer, repository string) indexer.AuthorizedEvent {
	return indexer.AuthorizedEvent{PubKey: signer, Repository: repository}
}

func sortedGeneratedPubKeys(count int) []string {
	values := make([]string, count)
	for index := range values {
		values[index] = gonostr.Generate().Public().Hex()
	}
	sort.Strings(values)
	return values
}

func fmtPolicyUnavailable() error {
	return errors.Join(ErrPolicyUnresolved, errors.New("relay offline"))
}
