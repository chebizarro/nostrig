package graphql

import (
	"context"
	"fmt"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func brokerFactory(key any) SignerFactory {
	return func(context.Context, BrokerConfig) (nip34.Signer, error) {
		return brokerSigner{key: fixtureSecretKey(42)}, nil
	}
}

func validBrokerConfig() BrokerConfig {
	return BrokerConfig{
		Name: "ci", RootPrincipal: fixtureReader,
		GrantReference: "30918:" + strings.Repeat("a", 64) + ":ci",
		BunkerURL:      "bunker://example",
	}
}

// A broker is somebody's remote signer, not a service identity. Every binding
// that makes that true is validated at startup, and a private key is not
// configurable at all: one in this process would be a service key.
func TestSignerBrokerRefusesUnboundConfiguration(t *testing.T) {
	base := validBrokerConfig()
	mutations := map[string]func(BrokerConfig) BrokerConfig{
		"no name":       func(c BrokerConfig) BrokerConfig { c.Name = ""; return c },
		"no principal":  func(c BrokerConfig) BrokerConfig { c.RootPrincipal = ""; return c },
		"bad principal": func(c BrokerConfig) BrokerConfig { c.RootPrincipal = "nope"; return c },
		"no grant":      func(c BrokerConfig) BrokerConfig { c.GrantReference = ""; return c },
		"no bunker":     func(c BrokerConfig) BrokerConfig { c.BunkerURL = ""; return c },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			if _, err := NewSignerBroker([]BrokerConfig{mutate(base)}, brokerFactory(nil)); err == nil {
				t.Fatal("an unbound signer broker was configured")
			}
		})
	}
	if _, err := NewSignerBroker([]BrokerConfig{base, base}, brokerFactory(nil)); err == nil {
		t.Fatal("a duplicate broker name was configured")
	}
}

// The name selects; it never authorizes. A broker bound to one principal
// signing for another is impersonation with extra steps, and the refusal
// happens before the signer is even opened.
func TestSignerBrokerSelectsOnlyForItsOwnPrincipal(t *testing.T) {
	opened := 0
	broker, err := NewSignerBroker([]BrokerConfig{validBrokerConfig()},
		func(context.Context, BrokerConfig) (nip34.Signer, error) {
			opened++
			return brokerSigner{key: fixtureSecretKey(42)}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := broker.Select(ctx, "ci", fixtureStranger, "30617:a:one"); err == nil {
		t.Fatal("a broker signed for a principal it is not bound to")
	}
	if opened != 0 {
		t.Fatal("a refused selection opened a signer")
	}
	if _, err := broker.Select(ctx, "unknown", fixtureReader, "30617:a:one"); err == nil {
		t.Fatal("an unconfigured broker name was selected")
	}
	session, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:one")
	if err != nil {
		t.Fatal(err)
	}
	if session.PublicKey != strings.ToLower(fixtureSecretKey(42).Public().Hex()) {
		t.Fatalf("session public key = %q", session.PublicKey)
	}
	if session.GrantReference != validBrokerConfig().GrantReference {
		t.Fatal("the session did not carry the grant its binding rests on")
	}
	// The session is reused rather than reopened, so a burst of requests does
	// not become a burst of remote signer connections.
	if _, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:one"); err != nil {
		t.Fatal(err)
	}
	if opened != 1 {
		t.Fatalf("the signer was opened %d times", opened)
	}
}

// Repository narrowing may only remove reach.
func TestSignerBrokerRepositoryNarrowing(t *testing.T) {
	config := validBrokerConfig()
	config.Repositories = []string{"30617:a:one"}
	broker, err := NewSignerBroker([]BrokerConfig{config}, brokerFactory(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:two"); err == nil {
		t.Fatal("a narrowed broker reached beyond its repositories")
	}
	if _, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:one"); err != nil {
		t.Fatal(err)
	}
}

// A signer that cannot name its own key cannot be checked against a grant, so
// it is refused rather than used.
func TestSignerBrokerRefusesASignerThatCannotNameItself(t *testing.T) {
	broker, err := NewSignerBroker([]BrokerConfig{validBrokerConfig()},
		func(context.Context, BrokerConfig) (nip34.Signer, error) { return anonymousSigner{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Select(context.Background(), "ci", fixtureReader, "30617:a:one"); err == nil {
		t.Fatal("a signer that cannot report its public key was used")
	}
}

type anonymousSigner struct{}

func (anonymousSigner) SignEvent(context.Context, *gonostr.Event) error { return nil }

// Shutdown releases every open session and is idempotent, so a shutdown racing
// a request cannot double-close.
func TestSignerBrokerCloseIsIdempotentAndFinal(t *testing.T) {
	closer := &closingSigner{}
	broker, err := NewSignerBroker([]BrokerConfig{validBrokerConfig()},
		func(context.Context, BrokerConfig) (nip34.Signer, error) { return closer, nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:one"); err != nil {
		t.Fatal(err)
	}
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}
	if closer.closed != 1 {
		t.Fatalf("the signer was closed %d times", closer.closed)
	}
	if _, err := broker.Select(ctx, "ci", fixtureReader, "30617:a:one"); err == nil {
		t.Fatal("a closed broker still selected a signer")
	}
}

type closingSigner struct {
	brokerSigner
	closed int
}

func (s *closingSigner) Close() error {
	s.closed++
	return nil
}

func (s *closingSigner) PublicKey(context.Context) (string, error) {
	return strings.ToLower(fixtureSecretKey(42).Public().Hex()), nil
}

// An unconfigured broker answers nothing.
func TestEmptySignerBrokerSelectsNothing(t *testing.T) {
	broker, err := NewSignerBroker(nil, brokerFactory(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Select(context.Background(), "ci", fixtureReader, "r"); err == nil {
		t.Fatal("an unconfigured broker selected a signer")
	}
	if got := fmt.Sprint(broker.Len()); got != "0" {
		t.Fatalf("broker length = %s", got)
	}
}
