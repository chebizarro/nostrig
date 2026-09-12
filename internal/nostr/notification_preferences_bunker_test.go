package nostr

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type fakeBunkerClient struct {
	pubkey      gonostr.PubKey
	pubErr      error
	plaintext   string
	decryptErr  error
	signErr     error
	decryptHits int
}

func (c *fakeBunkerClient) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	if c.pubErr != nil {
		return gonostr.PubKey{}, c.pubErr
	}
	return c.pubkey, nil
}

func (c *fakeBunkerClient) Decrypt(context.Context, string, gonostr.PubKey) (string, error) {
	c.decryptHits++
	if c.decryptErr != nil {
		return "", c.decryptErr
	}
	return c.plaintext, nil
}

func (c *fakeBunkerClient) SignEvent(context.Context, *gonostr.Event) error { return c.signErr }

// localBunkerClient performs real NIP-44 decryption with a held coordinator
// secret, standing in for a live bunker.
type localBunkerClient struct {
	secret gonostr.SecretKey
	calls  int
}

func (c *localBunkerClient) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return c.secret.Public(), nil
}

func (c *localBunkerClient) SignEvent(context.Context, *gonostr.Event) error {
	return errors.New("method not allowed")
}

func (c *localBunkerClient) Decrypt(_ context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	c.calls++
	conversation, err := nip44.GenerateConversationKey(sender, c.secret)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(ciphertext, conversation)
}

func TestBunkerCoordinatorDecrypterRefusesPublicKeyPinMismatch(t *testing.T) {
	pinned, other := gonostr.Generate(), gonostr.Generate()
	client := &fakeBunkerClient{pubkey: other.Public()}
	_, err := NewBunkerCoordinatorDecrypter(context.Background(), client, pinned.Public().Hex(), BunkerCoordinatorOptions{})
	if err == nil || !strings.Contains(err.Error(), pinned.Public().Hex()) ||
		!strings.Contains(err.Error(), other.Public().Hex()) {
		t.Fatalf("wrong-pin error = %v", err)
	}
}

func TestBunkerCoordinatorDecrypterRefusesUnreachableBunker(t *testing.T) {
	coordinator := gonostr.Generate()
	client := &fakeBunkerClient{pubErr: errors.New("relay timeout")}
	if _, err := NewBunkerCoordinatorDecrypter(context.Background(), client, coordinator.Public().Hex(), BunkerCoordinatorOptions{}); err == nil ||
		!strings.Contains(err.Error(), "get_public_key") {
		t.Fatalf("unreachable bunker error = %v", err)
	}
}

func TestBunkerCoordinatorCanaryProbeIsOptIn(t *testing.T) {
	coordinator := gonostr.Generate()
	signing := &fakeBunkerClient{pubkey: coordinator.Public()}
	if _, err := NewBunkerCoordinatorDecrypter(context.Background(), signing, coordinator.Public().Hex(), BunkerCoordinatorOptions{}); err != nil {
		t.Fatalf("default (canary off) rejected a signing bunker: %v", err)
	}
	if _, err := NewBunkerCoordinatorDecrypter(context.Background(), signing, coordinator.Public().Hex(), BunkerCoordinatorOptions{CanarySignEventProbe: true}); err == nil ||
		!strings.Contains(err.Error(), "canary") {
		t.Fatalf("canary probe accepted a bunker that signs: %v", err)
	}
}

func TestBunkerCoordinatorDecrypterOpensAndMemoizes(t *testing.T) {
	owner, coordinator, binding, payload := notificationSealFixture(t)
	sealed, err := SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload)
	if err != nil {
		t.Fatal(err)
	}
	client := &localBunkerClient{secret: coordinator}
	decrypter, err := NewBunkerCoordinatorDecrypter(context.Background(), client, coordinator.Public().Hex(), BunkerCoordinatorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		opened, err := OpenNotificationInterestsWithDecrypter(context.Background(), decrypter, coordinator.Public().Hex(), binding, sealed)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(opened, payload) {
			t.Fatalf("opened payload differs: %#v", opened)
		}
	}
	if client.calls != 1 {
		t.Fatalf("bunker decrypt calls = %d, want 1 (memoized)", client.calls)
	}
}

func TestBunkerCoordinatorDecrypterReturnsDecryptFailure(t *testing.T) {
	coordinator := gonostr.Generate()
	client := &fakeBunkerClient{pubkey: coordinator.Public(), decryptErr: errors.New("bunker refused")}
	decrypter, err := NewBunkerCoordinatorDecrypter(context.Background(), client, coordinator.Public().Hex(), BunkerCoordinatorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decrypter.Decrypt(context.Background(), "ciphertext", coordinator.Public()); err == nil {
		t.Fatal("refusing bunker returned no error")
	}
}

func TestSealNotificationInterestsRefusesPayloadAboveTransportCeiling(t *testing.T) {
	owner, coordinator, binding, payload := notificationSealFixture(t)
	subscriptions := make([]string, protocol.MaxNotificationTaskSubscriptions)
	for i := range subscriptions {
		subscriptions[i] = fmt.Sprintf("%03d-%s", i, strings.Repeat("a", 200))
	}
	payload.TaskSubscriptions = subscriptions
	payload.Mutes = nil
	if _, err := SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload); err == nil ||
		!strings.Contains(err.Error(), "transport ceiling") {
		t.Fatalf("oversized seal error = %v", err)
	}
}

// TestMaxCoordinatorSealedInterestsBytesTripwire pins the transport ceiling
// below the next Padme bucket (49,152), whose NIP-46 request would exceed the
// standard NIP-44 65,535-byte cap and be rejected by Signet. If this goes red,
// re-read docs/designs/notification-architecture-correction.md S7.
func TestMaxCoordinatorSealedInterestsBytesTripwire(t *testing.T) {
	const nextPadmeBucket = 49_152
	if MaxCoordinatorSealedInterestsBytes >= nextPadmeBucket {
		t.Fatalf("MaxCoordinatorSealedInterestsBytes = %d >= %d; see S7 (nostrig-bsyh)", MaxCoordinatorSealedInterestsBytes, nextPadmeBucket)
	}
}
