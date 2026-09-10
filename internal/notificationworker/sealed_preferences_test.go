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
	facts, skippedSealed, err := withoutSecret.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 0 {
		t.Fatalf("no-decrypter should not skip sealed: %d", skippedSealed)
	}
	if len(facts) != 1 || facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences != nil {
		t.Fatalf("unauthorized facts exposed plaintext: %#v", facts)
	}

	withSecret := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, CoordinatorSecret: &coordinator}
	facts, skippedSealed, err = withSecret.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 0 {
		t.Fatalf("coordinator-secret should not skip sealed: %d", skippedSealed)
	}
	if facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences == nil ||
		len(facts[0].OpenedPreferences.TaskSubscriptions) != 1 || facts[0].OpenedPreferences.TaskSubscriptions[0] != "task-1" {
		t.Fatalf("coordinator facts did not attach opened interests beside ciphertext: %#v", facts[0])
	}

	withDecrypter := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator)}
	facts, skippedSealed, err = withDecrypter.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 0 {
		t.Fatalf("decrypter should not skip sealed: %d", skippedSealed)
	}
	if facts[0].Preferences.Sealed == nil || facts[0].OpenedPreferences == nil ||
		len(facts[0].OpenedPreferences.TaskSubscriptions) != 1 || facts[0].OpenedPreferences.TaskSubscriptions[0] != "task-1" {
		t.Fatalf("decrypter facts did not attach opened interests beside ciphertext: %#v", facts[0])
	}

	ambiguous := IndexFactRepository{
		Authority: sealedPreferenceReadAuthority{}, CoordinatorSecret: &coordinator,
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator),
	}
	if _, _, err := ambiguous.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil); err == nil ||
		!strings.Contains(err.Error(), "multiple decryption capabilities") {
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
		!strings.Contains(err.Error(), "multiple decryption capabilities") {
		t.Fatalf("ambiguous coordinator capabilities error = %v", err)
	}
}

func TestOwnerSecretOpensSealedPreferences(t *testing.T) {
	var owner, coordinator gonostr.SecretKey
	owner[31], coordinator[31] = 91, 92
	repository := "30617:" + owner.Public().Hex() + ":manifest"
	projectCoordinate, err := protocol.EntityCoordinate(protocol.EntityProject, owner.Public().Hex(), repository, "followed-project")
	if err != nil {
		t.Fatal(err)
	}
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
		TaskSubscriptions: []string{"task-1"}, ProjectFollows: []string{projectCoordinate},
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

	withOwner := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, OwnerSecret: &owner}
	facts, skippedSealed, err := withOwner.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 0 {
		t.Fatalf("owner-key should not skip sealed: %d", skippedSealed)
	}
	if len(facts) != 1 || facts[0].OpenedPreferences == nil {
		t.Fatalf("owner-key facts did not open sealed interests: %#v", facts)
	}
	if len(facts[0].OpenedPreferences.TaskSubscriptions) != 1 || facts[0].OpenedPreferences.TaskSubscriptions[0] != "task-1" {
		t.Fatalf("owner-key opened TaskSubscriptions = %#v", facts[0].OpenedPreferences.TaskSubscriptions)
	}
	if len(facts[0].OpenedPreferences.ProjectFollows) != 1 || facts[0].OpenedPreferences.ProjectFollows[0] != projectCoordinate {
		t.Fatalf("owner-key opened ProjectFollows = %#v", facts[0].OpenedPreferences.ProjectFollows)
	}

	// Scratch: wrong key must refuse.
	var wrongKey gonostr.SecretKey
	wrongKey[31] = 93
	withWrong := IndexFactRepository{Authority: sealedPreferenceReadAuthority{}, OwnerSecret: &wrongKey}
	facts, skippedSealed, err = withWrong.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 1 {
		t.Fatalf("wrong-key should skip sealed: skipped=%d", skippedSealed)
	}
	if len(facts) != 1 || facts[0].OpenedPreferences != nil {
		t.Fatalf("wrong-key must not expose plaintext: %#v", facts)
	}
}

func TestBuildEvaluationInputSkipsUnopenableSealedPreferencesAndContinues(t *testing.T) {
	var owner, openableCoordinator, wrongCoordinator gonostr.SecretKey
	owner[31], openableCoordinator[31], wrongCoordinator[31] = 91, 92, 93
	repository := "30617:" + owner.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	taskSubscription := "task-1"

	openablePayload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: repository, Owner: owner.Public().Hex(),
		Action: protocol.NotificationPreferenceActionSet, Policy: "30910:" + owner.Public().Hex() + ":" + policyD,
		PolicyEventID: strings.Repeat("e", 64), Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
		TaskSubscriptions: []string{taskSubscription},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{Owner: openablePayload.Owner, Repository: repository, PolicyEventID: openablePayload.PolicyEventID}
	openableSealed, err := nostrcrypto.SealNotificationInterests(owner, openableCoordinator.Public().Hex(), binding, openablePayload)
	if err != nil {
		t.Fatal(err)
	}

	unopenableOwner := wrongCoordinator.Public().Hex()
	unopenablePayload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: repository, Owner: unopenableOwner,
		Action: protocol.NotificationPreferenceActionSet, Policy: "30910:" + owner.Public().Hex() + ":" + policyD,
		PolicyEventID: strings.Repeat("e", 64), Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
		TaskSubscriptions: []string{taskSubscription},
	})
	if err != nil {
		t.Fatal(err)
	}
	unopenableBinding := nostrcrypto.NotificationPreferencesBinding{Owner: unopenablePayload.Owner, Repository: repository, PolicyEventID: unopenablePayload.PolicyEventID}
	unopenableSealed, err := nostrcrypto.SealNotificationInterests(wrongCoordinator, wrongCoordinator.Public().Hex(), unopenableBinding, unopenablePayload)
	if err != nil {
		t.Fatal(err)
	}

	records := []indexstore.NotificationPreferencesRecord{
		{Key: indexstore.NotificationPreferencesKey{Repository: repository, Owner: owner.Public().Hex()}, Preferences: openableSealed, EventID: strings.Repeat("f", 64)},
		{Key: indexstore.NotificationPreferencesKey{Repository: repository, Owner: unopenableOwner}, Preferences: unopenableSealed, EventID: strings.Repeat("f", 64)},
	}
	repo := IndexFactRepository{
		Authority: sealedPreferenceReadAuthority{},
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(openableCoordinator),
	}
	request := FactRequest{Repository: repository, EvaluatedAt: 1, Generation: "gen-1"}

	facts, skippedSealed, err := repo.recipientFacts(context.Background(), request, records, notification.SourceEvent{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if skippedSealed != 1 {
		t.Fatalf("SkippedSealed = %d, want 1", skippedSealed)
	}
	if len(facts) != 2 {
		t.Fatalf("Recipients = %d, want 2 (both recipients included)", len(facts))
	}
	foundOpenable := false
	for _, r := range facts {
		if r.Principal == owner.Public().Hex() && r.OpenedPreferences != nil {
			foundOpenable = true
		}
	}
	if !foundOpenable {
		t.Fatalf("openable recipient facts were not opened")
	}
}
