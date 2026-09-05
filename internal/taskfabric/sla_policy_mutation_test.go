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

type slaPolicyStateStub struct {
	record indexstore.SLAPolicyRecord
	found  bool
}

func (s *slaPolicyStateStub) LoadSLAPolicy(context.Context, string) (indexstore.SLAPolicyRecord, bool, error) {
	return s.record, s.found, nil
}

func TestSLAPolicySetCASAndIdempotentRepublish(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 85
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.SLAPolicyV1{
		Schema: protocol.SchemaSLAPolicyV1, Repository: repository,
		Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64),
		Tiers: []protocol.SLATierTargetV1{{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400}},
	}
	event, err := manifestnostr.BuildSLAPolicyEntityEvent(payload, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	state := &slaPolicyStateStub{}
	preparer := &SLAPolicyMutationPreparer{State: state}
	request := func(expected string) SLAPolicyPublishRequest {
		return SLAPolicyPublishRequest{Repository: repository, ExpectedEventID: expected, SignedEntity: *event, CommandID: "command-1", CommandSigner: author}
	}
	bundle, err := preparer.PrepareSLAPolicySet(ctx, request(""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindSLAPolicy || bundle.EntityEvent == nil || bundle.EntityEvent.ID != event.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	state.found = true
	state.record = indexstore.SLAPolicyRecord{Repository: repository, SLAPolicy: payload, EventID: strings.Repeat("b", 64), CreatedAt: 1_700_000_500, Completeness: indexstore.CompletenessComplete}
	if _, err := preparer.PrepareSLAPolicySet(ctx, request("")); conflictReason(t, err) != "stale_projection" {
		t.Fatalf("stale err=%v", err)
	}
	state.record.EventID = event.ID.Hex()
	republished, err := preparer.PrepareSLAPolicySet(ctx, request(""))
	if err != nil || !republished.Unchanged {
		t.Fatalf("republish bundle=%#v err=%v", republished, err)
	}
}

func TestSLARegistryParametersAreExact(t *testing.T) {
	expectations := map[string][]string{
		"sla/policy-set": {"repo_addr", "sla_policy_event", "expected_event_id"},
		"sla/policy-get": {"repo_addr"},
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
		if descriptor.OfflineQueue != OfflineQueueNever || descriptor.Resource != ResourceSLAPolicy {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
		if name == "sla/policy-set" && (descriptor.Handler != handleSLAPolicyPublish || descriptor.Mutation != MutationSLAPolicy) {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
		if name == "sla/policy-get" && (descriptor.Handler != handleSLAPolicyQuery || descriptor.Mutation != "") {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
	}
}
