package notificationworker

import (
	"context"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type sealedPreferenceReadAuthority struct{}

func (sealedPreferenceReadAuthority) ResolveRecipientRead(context.Context, ReadAuthorityRequest) (ReadAuthorityDecision, error) {
	visible := notification.Visibility{Readable: true, Complete: true}
	return ReadAuthorityDecision{AtSource: visible, Current: visible, Revision: strings.Repeat("d", 64)}, nil
}

func TestRecipientFactsOpenSealedInterestsOnlyWithCoordinatorCapability(t *testing.T) {
	var owner, coordinator gonostr.SecretKey
	owner[31], coordinator[31] = 91, 92
	repository := "30617:" + owner.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: repository, Owner: owner.Public().Hex(),
		Action: protocol.NotificationPreferenceActionSet, Policy: "30910:" + owner.Public().Hex() + ":" + policyD,
		PolicyEventID: strings.Repeat("e", 64), Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{Owner: payload.Owner, Repository: repository, PolicyEventID: payload.PolicyEventID}
	sealed, err := nostrcrypto.SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload)
	if err != nil {
		t.Fatal(err)
	}
	records := []indexstore.NotificationPreferencesRecord{{
		Key:         indexstore.NotificationPreferencesKey{Repository: repository, Owner: payload.Owner},
		Preferences: sealed, EventID: strings.Repeat("f", 64),
	}}
	request := FactRequest{Repository: repository, EvaluatedAt: 1}

	withoutSecret := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}}
	facts, err := withoutSecret.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences != nil {
		t.Fatalf("unauthorized facts exposed plaintext: %#v", facts)
	}

	withSecret := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, CoordinatorSecret: &coordinator}
	facts, err = withSecret.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences == nil ||
		len(facts[0].OpenedPreferences.TaskSubscriptions) != 1 || facts[0].OpenedPreferences.TaskSubscriptions[0] != "task-1" {
		t.Fatalf("coordinator facts did not attach opened interests beside ciphertext: %#v", facts[0])
	}

	withDecrypter := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator)}
	facts, err = withDecrypter.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences == nil ||
		len(facts[0].OpenedPreferences.TaskSubscriptions) != 1 || facts[0].OpenedPreferences.TaskSubscriptions[0] != "task-1" {
		t.Fatalf("decrypter facts did not attach opened interests beside ciphertext: %#v", facts[0])
	}

	ambiguous := IndexFactRepository{
		Authority: sealedPreferenceReadAuthority{}, CoordinatorSecret: &coordinator,
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator),
	}
	if _, err := ambiguous.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil); err == nil ||
		!strings.Contains(err.Error(), "both coordinator secret and decrypter") {
		t.Fatalf("ambiguous coordinator capabilities error = %v", err)
	}
}

func TestIndexFactRepositoryRefusesAmbiguousCoordinatorCapabilities(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 92
	repository := IndexFactRepository{
		CoordinatorSecret: &coordinator,
		Decrypter:         nostrcrypto.NewLocalCoordinatorDecrypter(coordinator),
	}
	if _, err := repository.BuildEvaluationInput(context.Background(), FactRequest{}); err == nil ||
		!strings.Contains(err.Error(), "both coordinator secret and decrypter") {
		t.Fatalf("ambiguous coordinator capabilities error = %v", err)
	}
}
