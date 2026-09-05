package taskfabric

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type conversationStateStub struct {
	projection   indexstore.ConversationProjectionRecord
	found        bool
	origins      indexstore.ConversationOriginsRecord
	originsFound bool
	exists       bool
}

func (s *conversationStateStub) LoadConversation(context.Context, indexstore.ConversationTargetKey) (indexstore.ConversationProjectionRecord, bool, error) {
	return s.projection, s.found, nil
}
func (s *conversationStateStub) LoadConversationOrigins(context.Context, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return s.origins, s.originsFound, nil
}
func (s *conversationStateStub) LoadConversationOriginsRevision(_ context.Context, _ string, eventID string) (indexstore.ConversationOriginsRecord, bool, error) {
	if !s.originsFound || s.origins.EventID != eventID {
		return indexstore.ConversationOriginsRecord{}, false, nil
	}
	return s.origins, true, nil
}
func (s *conversationStateStub) LoadConversationCustomer(context.Context, string, string) (indexstore.CustomerRecord, bool, error) {
	return indexstore.CustomerRecord{}, false, nil
}
func (s *conversationStateStub) ConversationTargetExists(context.Context, indexstore.ConversationTargetKey) (bool, error) {
	return s.exists, nil
}

func TestConversationLinkCASOriginGateAndDeduplication(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 83
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	policy := "30910:" + author + ":" + policyD
	policyEventID := strings.Repeat("a", 64)
	intakeD, _ := protocol.EntityDValue(protocol.EntityIntake, repository, strings.Repeat("d", 64))
	intake := "30910:" + author + ":" + intakeD
	originsCoordinate, err := protocol.ConversationOriginsCoordinate(repository)
	if err != nil {
		t.Fatal(err)
	}
	originsEventID := strings.Repeat("b", 64)
	originsPayload := protocol.ConversationOriginsV1{Schema: protocol.SchemaConversationOriginsV1, Repository: repository, Policy: policy, PolicyEventID: policyEventID, Origins: []string{"https://support.slack.com"}}
	reference := protocol.ConversationReferenceV1{Kind: protocol.ConversationKindSlack, Label: "Support thread", URL: "https://support.slack.com/archives/C123/p42"}
	referenceID, err := protocol.ConversationReferenceID(reference)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	sign := func(op protocol.OperationName, parents []string) *gonostr.Event {
		payload := protocol.ConversationMutationV1{Schema: protocol.SchemaConversationMutationV1, TargetKind: protocol.ConversationTargetIntake, Target: intake, ReferenceID: referenceID, PreviousFrontierDigest: protocol.FrontierDigest(parents)}
		if op == protocol.OpConversationLink {
			payload.Reference = &reference
			payload.Origins = originsCoordinate
			payload.OriginsEventID = originsEventID
		}
		operation, err := protocol.BuildConversationOperation(op, repository, policy, policyEventID, parents, payload)
		if err != nil {
			t.Fatal(err)
		}
		event, err := manifestnostr.BuildManifestOperationEvent(operation, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	state := &conversationStateStub{exists: true, originsFound: true, origins: indexstore.ConversationOriginsRecord{Repository: repository, Origins: originsPayload, EventID: originsEventID, Completeness: indexstore.CompletenessComplete}}
	preparer := &ConversationMutationPreparer{State: state}
	request := func(event *gonostr.Event, expected string) ConversationMutationRequest {
		return ConversationMutationRequest{Repository: repository, ExpectedFrontierDigest: expected, SignedOperation: *event, CommandID: "command-1", CommandSigner: author}
	}
	link := sign(protocol.OpConversationLink, nil)
	bundle, err := preparer.PrepareConversationLink(ctx, request(link, protocol.FrontierDigest(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindConversation || len(bundle.Operations) != 1 || bundle.Operations[0].Event.ID != link.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	if _, err := preparer.PrepareConversationLink(ctx, request(link, strings.Repeat("f", 64))); conflictReason(t, err) != "stale_conversation_frontier" {
		t.Fatalf("stale frontier err=%v", err)
	}
	state.exists = false
	if _, err := preparer.PrepareConversationLink(ctx, request(link, protocol.FrontierDigest(nil))); conflictReason(t, err) != "conversation_target_absent" {
		t.Fatalf("absent target err=%v", err)
	}
	state.exists = true
	denied := state.origins
	denied.Origins.Origins = []string{"https://mail.example.com"}
	state.origins = denied
	if _, err := preparer.PrepareConversationLink(ctx, request(link, protocol.FrontierDigest(nil))); conflictReason(t, err) != "conversation_origin_denied" {
		t.Fatalf("denied origin err=%v", err)
	}
	state.origins.Origins.Origins = []string{"https://support.slack.com"}
	linked := []string{link.ID.Hex()}
	state.found = true
	state.projection = indexstore.ConversationProjectionRecord{Key: indexstore.ConversationTargetKey{Repository: repository, Kind: protocol.ConversationTargetIntake, Target: intake}, References: []indexstore.ConversationReferenceState{{ReferenceID: referenceID, Reference: reference}}, FrontierDigest: protocol.FrontierDigest(linked), Completeness: indexstore.CompletenessComplete}
	duplicate := sign(protocol.OpConversationLink, linked)
	if _, err := preparer.PrepareConversationLink(ctx, request(duplicate, protocol.FrontierDigest(linked))); conflictReason(t, err) != "conversation_reference_exists" {
		t.Fatalf("duplicate err=%v", err)
	}
	full := state.projection
	full.References = nil
	for index := 0; index < protocol.MaxConversationReferences; index++ {
		full.References = append(full.References, indexstore.ConversationReferenceState{ReferenceID: fmt.Sprintf("%064d", index)})
	}
	state.projection = full
	if _, err := preparer.PrepareConversationLink(ctx, request(duplicate, protocol.FrontierDigest(linked))); conflictReason(t, err) != "conversation_limit" {
		t.Fatalf("bounded count err=%v", err)
	}
	state.found = false
	unlink := sign(protocol.OpConversationUnlink, nil)
	if _, err := preparer.PrepareConversationUnlink(ctx, request(unlink, protocol.FrontierDigest(nil))); conflictReason(t, err) != "conversation_reference_absent" {
		t.Fatalf("unlink absent err=%v", err)
	}
}

func TestConversationOriginsSetCASAndIdempotentRepublish(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 84
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.ConversationOriginsV1{Schema: protocol.SchemaConversationOriginsV1, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Origins: []string{"https://support.slack.com"}}
	event, err := manifestnostr.BuildConversationOriginsEntityEvent(payload, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	state := &conversationStateStub{}
	preparer := &ConversationMutationPreparer{State: state}
	request := func(expected string) ConversationOriginsPublishRequest {
		return ConversationOriginsPublishRequest{Repository: repository, ExpectedEventID: expected, SignedEntity: *event, CommandID: "command-1", CommandSigner: author}
	}
	bundle, err := preparer.PrepareConversationOriginsSet(ctx, request(""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindConversationOrigins || bundle.EntityEvent == nil || bundle.EntityEvent.ID != event.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	state.originsFound = true
	state.origins = indexstore.ConversationOriginsRecord{Repository: repository, Origins: payload, EventID: strings.Repeat("c", 64), CreatedAt: 1_700_000_500, Completeness: indexstore.CompletenessComplete}
	state.found = true
	if _, err := preparer.PrepareConversationOriginsSet(ctx, request("")); conflictReason(t, err) != "stale_projection" {
		t.Fatalf("stale err=%v", err)
	}
	state.origins.EventID = event.ID.Hex()
	republished, err := preparer.PrepareConversationOriginsSet(ctx, request(""))
	if err != nil || !republished.Unchanged {
		t.Fatalf("republish bundle=%#v err=%v", republished, err)
	}
}

func TestConversationRegistryParametersAreExact(t *testing.T) {
	expectations := map[string][]string{
		"conversation/origins-set": {"repo_addr", "origins_event", "expected_event_id"},
		"conversation/link":        {"repo_addr", "conversation_event", "expected_frontier_digest"},
		"conversation/unlink":      {"repo_addr", "conversation_event", "expected_frontier_digest"},
		"conversation/list":        {"repo_addr", "target_kind", "target"},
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
		if descriptor.OfflineQueue != OfflineQueueNever {
			t.Fatalf("%s must never queue offline", name)
		}
		switch name {
		case "conversation/origins-set":
			if descriptor.Handler != handleConversationOriginsPublish || descriptor.Mutation != MutationConversationOrigins || descriptor.Resource != ResourceConversationOrigins {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		case "conversation/list":
			if descriptor.Handler != handleConversationQuery || descriptor.Mutation != "" || descriptor.Resource != ResourceConversation {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		default:
			if descriptor.Handler != handleConversationMutation || descriptor.Mutation != MutationConversation || descriptor.Resource != ResourceConversation {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		}
	}
}
