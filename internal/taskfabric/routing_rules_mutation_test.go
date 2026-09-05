package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type routingRulesStateStub struct {
	record indexstore.RoutingRulesRecord
	found  bool
}

func (s *routingRulesStateStub) LoadRoutingRules(context.Context, string) (indexstore.RoutingRulesRecord, bool, error) {
	return s.record, s.found, nil
}

func TestRoutingRulesSetCASAndIdempotentRepublish(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 86
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: repository,
		Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64),
		Rules: []protocol.RoutingRuleV1{{ID: "catch-all", Route: protocol.RoutingRouteV1{Queue: "triage", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerPrincipal, Principal: strings.Repeat("d", 64)}}},
	}
	event, err := manifestnostr.BuildRoutingRulesEntityEvent(payload, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	state := &routingRulesStateStub{}
	preparer := &RoutingRulesMutationPreparer{State: state}
	request := func(expected string) RoutingRulesPublishRequest {
		return RoutingRulesPublishRequest{Repository: repository, ExpectedEventID: expected, SignedEntity: *event, CommandID: "command-1", CommandSigner: author}
	}
	bundle, err := preparer.PrepareRoutingRulesSet(ctx, request(""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindRoutingRules || bundle.EntityEvent == nil || bundle.EntityEvent.ID != event.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	state.found = true
	state.record = indexstore.RoutingRulesRecord{Repository: repository, RoutingRules: payload, EventID: strings.Repeat("b", 64), CreatedAt: 1_700_000_500, Completeness: indexstore.CompletenessComplete}
	if _, err := preparer.PrepareRoutingRulesSet(ctx, request("")); conflictReason(t, err) != "stale_projection" {
		t.Fatalf("stale err=%v", err)
	}
	state.record.EventID = event.ID.Hex()
	republished, err := preparer.PrepareRoutingRulesSet(ctx, request(""))
	if err != nil || !republished.Unchanged {
		t.Fatalf("republish bundle=%#v err=%v", republished, err)
	}
}

func TestRoutingRegistryParametersAreExact(t *testing.T) {
	expectations := map[string][]string{
		"routing/rules-set": {"repo_addr", "routing_rules_event", "expected_event_id"},
		"routing/rules-get": {"repo_addr"},
	}
	for name, want := range expectations {
		descriptor, ok := methodDescriptor(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		declared := append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...)
		if strings.Join(declared, ",") != strings.Join(want, ",") {
			t.Fatalf("%s parameters=%v want %v", name, declared, want)
		}
		if descriptor.OfflineQueue != OfflineQueueNever || descriptor.Resource != ResourceRoutingRules {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
		if name == "routing/rules-set" && (descriptor.Handler != handleRoutingRulesPublish || descriptor.Mutation != MutationRoutingRules) {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
		if name == "routing/rules-get" && (descriptor.Handler != handleRoutingRulesQuery || descriptor.Mutation != "") {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
	}
}
