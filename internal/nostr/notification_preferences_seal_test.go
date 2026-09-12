package nostr

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type nilNotificationInterestDecrypter struct{}

func (*nilNotificationInterestDecrypter) Decrypt(context.Context, string, gonostr.PubKey) (string, error) {
	panic("typed-nil decrypter was called")
}

func (*nilNotificationInterestDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	return gonostr.PubKey{}, errors.New("nil decrypter has no coordinator identity")
}

func notificationSealFixture(t *testing.T) (gonostr.SecretKey, gonostr.SecretKey, NotificationPreferencesBinding, protocol.NotificationPreferencesV1) {
	t.Helper()
	var owner, coordinator gonostr.SecretKey
	owner[31], coordinator[31] = 71, 72
	repository := "30617:" + owner.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policyEventID := strings.Repeat("a", 64)
	binding := NotificationPreferencesBinding{
		Owner: owner.Public().Hex(), Repository: repository, Recipient: coordinator.Public().Hex(),
	}
	payload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: repository, Owner: binding.Owner,
		Action: protocol.NotificationPreferenceActionSet, Policy: "30910:" + binding.Owner + ":" + policyD,
		PolicyEventID: policyEventID, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
		Mutes:             []protocol.NotificationMuteV1{{SubjectType: protocol.NotificationMuteTask, Subject: "task-2"}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return owner, coordinator, binding, payload
}

func TestNotificationInterestsRoundTripForOwnerAndCoordinatorOnly(t *testing.T) {
	owner, coordinator, binding, payload := notificationSealFixture(t)
	sealed, err := SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload)
	if err != nil {
		t.Fatal(err)
	}
	if sealed.Sealed == nil || len(sealed.TaskSubscriptions) != 0 || len(sealed.Mutes) != 0 {
		t.Fatalf("sealed payload exposed interests: %#v", sealed)
	}
	for name, secret := range map[string]gonostr.SecretKey{"owner": owner, "coordinator": coordinator} {
		t.Run(name, func(t *testing.T) {
			opened, err := OpenNotificationInterests(secret, coordinator.Public().Hex(), binding, sealed)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(opened, payload) {
				t.Fatalf("opened payload differs: %#v", opened)
			}
		})
	}
	outsider := gonostr.Generate()
	if _, err := OpenNotificationInterests(outsider, coordinator.Public().Hex(), binding, sealed); err != ErrNotificationInterests {
		t.Fatalf("outsider error = %v", err)
	}
}

func TestOpenNotificationInterestsWithLocalCoordinatorDecrypter(t *testing.T) {
	owner, coordinator, binding, payload := notificationSealFixture(t)
	sealed, err := SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenNotificationInterestsWithDecrypter(context.Background(), NewLocalCoordinatorDecrypter(coordinator), coordinator.Public().Hex(), binding, sealed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(opened, payload) {
		t.Fatalf("opened payload differs: %#v", opened)
	}
	var nilDecrypter *nilNotificationInterestDecrypter
	if _, err := OpenNotificationInterestsWithDecrypter(context.Background(), nilDecrypter, coordinator.Public().Hex(), binding, sealed); err != ErrNotificationInterests {
		t.Fatalf("typed-nil decrypter error = %v", err)
	}
}

func TestNotificationInterestSealingUsesPadmeBucket(t *testing.T) {
	_, coordinator, binding, payload := notificationSealFixture(t)
	var captured string
	_, err := sealNotificationInterests(binding, payload, coordinator.Public(), func(plaintext string) (string, error) {
		captured = plaintext
		return strings.Repeat("A", 132), nil
	})
	if err == nil {
		// The fake ciphertext is intentionally not a NIP-44 frame; capture occurs
		// before structural validation rejects it.
		t.Fatal("fake ciphertext was accepted")
	}
	unpadded := len(strings.TrimRight(captured, " "))
	if len(captured) != int(protocol.PadmeBucket(uint64(unpadded))) {
		t.Fatalf("padded length = %d, want bucket for %d", len(captured), unpadded)
	}
}
