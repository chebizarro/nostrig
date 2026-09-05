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

type customerStateStub struct {
	revision CustomerRevision
	found    bool
	targets  map[protocol.CustomerRequestLinkV1]bool
}

func (s *customerStateStub) LoadCustomer(context.Context, string, string) (CustomerRevision, bool, error) {
	return s.revision, s.found, nil
}
func (s *customerStateStub) CustomerRequestExists(_ context.Context, _ string, link protocol.CustomerRequestLinkV1) (bool, error) {
	return s.targets[link], nil
}

func TestCustomerMutationCASAndRequestLinks(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 81
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	coordinate, _ := protocol.CustomerCoordinate(author, repository, "acme")
	at := time.Unix(1700000000, 0).UTC()
	payload := protocol.CustomerV1{Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: coordinate, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "standard"}
	sign := func(value protocol.CustomerV1, when time.Time) *gonostr.Event {
		event, err := manifestnostr.BuildCustomerEntityEvent(value, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	state := &customerStateStub{targets: map[protocol.CustomerRequestLinkV1]bool{}}
	preparer := &CustomerMutationPreparer{State: state}
	root := sign(payload, at)
	request := func(event *gonostr.Event, expected string) CustomerEntityPublishRequest {
		return CustomerEntityPublishRequest{Repository: repository, ExpectedEventID: expected, SignedEntity: *event, CommandID: "command", CommandSigner: author}
	}
	bundle, err := preparer.PrepareCustomerCreate(ctx, request(root, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindCustomer || bundle.EntityEvent.ID != root.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	state.revision = CustomerRevision{Coordinate: coordinate, EventID: root.ID.Hex(), CreatedAt: at.Unix(), Customer: payload, Completeness: indexstore.CompletenessComplete}
	state.found = true
	link := protocol.CustomerRequestLinkV1{Kind: protocol.CustomerRequestTask, Ref: "task-1"}
	state.targets[link] = true
	linked := payload
	linked.Action = protocol.CustomerActionLinkRequest
	linked.PreviousEventID = root.ID.Hex()
	linked.RequestLinks = []protocol.CustomerRequestLinkV1{link}
	linkedEvent := sign(linked, at.Add(time.Minute))
	if _, err := preparer.PrepareCustomerLinkRequest(ctx, request(linkedEvent, root.ID.Hex())); err != nil {
		t.Fatalf("link: %v", err)
	}
	if _, err := preparer.PrepareCustomerLinkRequest(ctx, request(linkedEvent, strings.Repeat("f", 64))); conflictReason(t, err) != CustomerConflictStaleProjection {
		t.Fatalf("stale link err=%v", err)
	}
	missing := linked
	missing.RequestLinks = []protocol.CustomerRequestLinkV1{{Kind: protocol.CustomerRequestTask, Ref: "missing"}}
	missingEvent := sign(missing, at.Add(2*time.Minute))
	if _, err := preparer.PrepareCustomerLinkRequest(ctx, request(missingEvent, root.ID.Hex())); conflictReason(t, err) != "request_absent" {
		t.Fatalf("missing target err=%v", err)
	}
}

func TestCustomerRegistryParametersAreExact(t *testing.T) {
	for _, name := range []string{"customer/create", "customer/update", "customer/archive", "customer/link-request", "customer/unlink-request"} {
		descriptor, ok := methodDescriptor(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		declared := append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...)
		want := []string{"repo_addr", "customer_event"}
		if name != "customer/create" {
			want = append(want, "expected_event_id")
		}
		if strings.Join(declared, ",") != strings.Join(want, ",") {
			t.Fatalf("%s parameters=%v want %v", name, declared, want)
		}
		if descriptor.Handler != handleCustomerPublish || descriptor.Mutation != MutationCustomer || descriptor.Resource != ResourceCustomer {
			t.Fatalf("%s descriptor=%#v", name, descriptor)
		}
	}
}
