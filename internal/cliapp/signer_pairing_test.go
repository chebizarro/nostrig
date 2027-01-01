package cliapp

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	"fiatjaf.com/nostr/khatru"
	"fiatjaf.com/nostr/nip46"
)

// startPairingBunker runs a relay and a NIP-46 signer that pairs a client key
// the way Signet does: the first connect must present the connect secret, and
// a paired client may present that same secret again. It returns the bunker
// URL (without a secret) and the public key the bunker signs as.
func startPairingBunker(t *testing.T, connectSecret string) (string, nostr.PubKey) {
	t.Helper()
	server := httptest.NewServer(khatru.NewRelay())
	t.Cleanup(server.Close)
	relayURL := "ws" + strings.TrimPrefix(server.URL, "http")
	bunkerKey, userKey := nostr.Generate(), nostr.Generate()

	var mu sync.Mutex
	paired := map[nostr.PubKey]bool{}
	signer := &nip46.DynamicSigner{
		GetHandlerSecretKey: func(ctx context.Context, _ nostr.PubKey) (context.Context, nostr.SecretKey, error) {
			return ctx, bunkerKey, nil
		},
		GetUserKeyer: func(ctx context.Context, _ nostr.PubKey) (context.Context, nostr.Keyer, error) {
			return ctx, keyer.NewPlainKeySigner(userKey), nil
		},
		OnConnect: func(_ context.Context, from nostr.PubKey, secret string) error {
			mu.Lock()
			defer mu.Unlock()
			if secret != connectSecret {
				return errors.New("auth_failed")
			}
			paired[from] = true
			return nil
		},
		AuthorizeSigning: func(_ context.Context, _ nostr.Event, from nostr.PubKey) error {
			mu.Lock()
			defer mu.Unlock()
			if !paired[from] {
				return errors.New("not_connected")
			}
			return nil
		},
	}
	signer.Init()

	ctx, cancel := context.WithCancel(context.Background())
	relay, err := nostr.RelayConnect(ctx, relayURL, nostr.RelayOptions{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	requests, err := relay.Subscribe(ctx, nostr.Filter{
		Kinds: []nostr.Kind{nostr.KindNostrConnect},
		Tags:  nostr.TagMap{"p": {bunkerKey.Public().Hex()}},
	}, nostr.SubscriptionOptions{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		for request := range requests.Events {
			_, _, response, err := signer.HandleRequest(ctx, request)
			if err != nil {
				t.Errorf("bunker: handle request: %v", err)
				continue
			}
			if err := relay.Publish(ctx, response); err != nil && ctx.Err() == nil {
				t.Errorf("bunker: publish response: %v", err)
			}
		}
	}()
	t.Cleanup(func() { cancel(); relay.Close(); <-served })
	return fmt.Sprintf("bunker://%s?relay=%s", bunkerKey.Public().Hex(), relayURL), userKey.Public()
}

// A service that starts with a bunker address, its own client key and the
// one-time connect secret pairs on its first start and signs; started again
// with the same three it still signs. Without the connect secret the bunker
// refuses the client, which is what happened to a service that had no way to
// present one.
func TestAClientPairsWithItsConnectSecretAndKeepsItsConfigurationAcrossRestarts(t *testing.T) {
	const connectSecret = "one-time/pairing secret&more"
	bunkerURL, user := startPairingBunker(t, connectSecret)
	secretFile := filepath.Join(t.TempDir(), "connect-secret")
	if err := os.WriteFile(secretFile, []byte(connectSecret+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANIFEST_ENV", "production")
	t.Setenv("MANIFEST_SIGNER_BUNKER_URL", bunkerURL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sign := func() error {
		signer, _, err := ResolveSigner(ctx, SignerOptions{OperationTimeout: 10 * time.Second}, true)
		if err != nil {
			return err
		}
		event := nostr.Event{Kind: 1, CreatedAt: nostr.Now(), Content: "signed through the bunker"}
		if err := signer.SignEvent(ctx, &event); err != nil {
			return err
		}
		if event.PubKey != user || !event.VerifySignature() {
			return fmt.Errorf("the event is signed by %s, want the bunker's user %s with a valid signature", event.PubKey.Hex(), user.Hex())
		}
		return nil
	}

	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY", nostr.Generate().Hex())
	if err := sign(); err == nil {
		t.Fatal("a client that never presented the connect secret signed")
	}

	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY", nostr.Generate().Hex())
	t.Setenv("MANIFEST_SIGNER_CONNECT_SECRET_FILE", secretFile)
	if err := sign(); err != nil {
		t.Fatalf("first start with the connect secret: %v", err)
	}
	if err := sign(); err != nil {
		t.Fatalf("second start with the same configuration: %v", err)
	}
}

func TestConnectSecretRules(t *testing.T) {
	bunkerURL := "bunker://" + strings.Repeat("c", 64) + "?relay=wss://relay.example"

	joined, err := pairingBunkerURL(bunkerURL, "a b&c")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(joined)
	if err != nil || parsed.Host != strings.Repeat("c", 64) || parsed.Query().Get("secret") != "a b&c" ||
		parsed.Query().Get("relay") != "wss://relay.example" || len(parsed.Query()) != 2 {
		t.Fatalf("pairingBunkerURL = %q, %v; want the same address with the secret as one escaped parameter", joined, err)
	}
	if same, err := pairingBunkerURL(bunkerURL, ""); err != nil || same != bunkerURL {
		t.Fatalf("without a connect secret the URL changed: %q, %v", same, err)
	}

	quoted := withoutSecret(fmt.Errorf("invalid bunker %q", joined), "a+b%26c")
	if strings.Contains(quoted.Error(), "a+b%26c") {
		t.Fatalf("the error still quotes the connect secret: %v", quoted)
	}

	// A connect secret pairs one client key; an ephemeral key would pair a
	// client nobody can be again.
	t.Setenv("MANIFEST_ENV", "production")
	t.Setenv("MANIFEST_SIGNER_CONNECT_SECRET", "pair-me")
	_, _, err = ResolveSigner(context.Background(), SignerOptions{BunkerURL: bunkerURL}, true)
	if Classify(err) != ErrorUsage || outcomeCode(err) != "signer_client_key_required" {
		t.Fatalf("a connect secret without a client key: kind=%q code=%q err=%v", Classify(err), outcomeCode(err), err)
	}

	// The file has the client key file's rules, and names its own variable.
	open := filepath.Join(t.TempDir(), "connect-secret")
	if err := os.WriteFile(open, []byte("pair-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANIFEST_SIGNER_CONNECT_SECRET", "")
	t.Setenv("MANIFEST_SIGNER_CONNECT_SECRET_FILE", open)
	_, err = ResolveConnectSecret()
	if outcomeCode(err) != "signer_secret_file_permissive" || !strings.Contains(err.Error(), "MANIFEST_SIGNER_CONNECT_SECRET_FILE") {
		t.Fatalf("a world-readable connect secret file: code=%q err=%v", outcomeCode(err), err)
	}
}
