package graphql

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/chebizarro/nostrig/internal/cliapp"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// BrokerConfig is one explicitly configured delegated signer.
//
// A broker is not a service identity. It is somebody's remote signer that this
// deployment has been told how to reach, and it may act only for the principal
// it is bound to, only through the grant it names, and only when the
// authenticated caller is that same principal. There is deliberately no
// wildcard and no default broker: a signer that could act for whoever asked
// would be the global service key this design exists to avoid.
type BrokerConfig struct {
	// Name is how a caller selects this broker. It is an opaque label, never a
	// key.
	Name string `json:"name" yaml:"name"`
	// RootPrincipal is the only principal this broker may sign for.
	RootPrincipal string `json:"root_principal" yaml:"root_principal"`
	// GrantReference is the exact grant binding the broker's own signing key to
	// that principal. It is mandatory.
	GrantReference string `json:"grant_reference" yaml:"grant_reference"`
	// BunkerURL is the NIP-46 remote signer. A raw private key is deliberately
	// not configurable: a private key in this process would be a service key.
	BunkerURL string `json:"bunker_url" yaml:"bunker_url"`
	// ClientSecretKeyFile is the owner-only file holding the NIP-46 client
	// secret.
	ClientSecretKeyFile string `json:"client_secret_key_file" yaml:"client_secret_key_file"`
	// Repositories optionally narrows the broker further. It can only remove
	// reach.
	Repositories []string `json:"repositories,omitempty" yaml:"repositories,omitempty"`
}

// BrokerSession is one resolved delegated signer and the identity it presents.
type BrokerSession struct {
	Name           string
	PublicKey      string
	GrantReference string
	Signer         nip34.Signer
}

// SignerFactory opens a configured broker's signer. It is a seam so a test can
// exercise the binding rules without a live remote signer; production resolves
// through the shared CLI signer, which already refuses inline bunker secrets
// and permissive secret files.
type SignerFactory func(context.Context, BrokerConfig) (nip34.Signer, error)

// SignerBroker holds the configured delegated signers.
type SignerBroker struct {
	mu      sync.Mutex
	configs map[string]BrokerConfig
	cache   map[string]*BrokerSession
	factory SignerFactory
	closed  bool
}

// NewSignerBroker validates and indexes broker configuration.
func NewSignerBroker(configs []BrokerConfig, factory SignerFactory) (*SignerBroker, error) {
	broker := &SignerBroker{
		configs: make(map[string]BrokerConfig, len(configs)),
		cache:   make(map[string]*BrokerSession, len(configs)),
		factory: factory,
	}
	if broker.factory == nil {
		broker.factory = defaultSignerFactory
	}
	for index, config := range configs {
		config.Name = strings.TrimSpace(config.Name)
		config.RootPrincipal = strings.ToLower(strings.TrimSpace(config.RootPrincipal))
		config.GrantReference = strings.TrimSpace(config.GrantReference)
		config.BunkerURL = strings.TrimSpace(config.BunkerURL)
		switch {
		case config.Name == "":
			return nil, fmt.Errorf("signer broker %d has no name", index)
		case !lowercaseHex(config.RootPrincipal, 64):
			return nil, fmt.Errorf("signer broker %q must name the root principal it signs for", config.Name)
		case config.GrantReference == "":
			return nil, fmt.Errorf("signer broker %q must name the exact grant binding its key to that principal", config.Name)
		case config.BunkerURL == "":
			return nil, fmt.Errorf("signer broker %q must name a NIP-46 bunker URL; this service holds no signing key of its own", config.Name)
		}
		if _, duplicate := broker.configs[config.Name]; duplicate {
			return nil, fmt.Errorf("signer broker %q is configured twice", config.Name)
		}
		broker.configs[config.Name] = config
	}
	return broker, nil
}

// Len reports how many brokers are configured.
func (b *SignerBroker) Len() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.configs)
}

// Select resolves the named broker for one authenticated principal.
//
// The name selects; it never authorizes. The broker must be bound to exactly
// the authenticated principal, and its own public key is returned so the caller
// can prove -- through the same grant resolution every other request uses --
// that the key is genuinely one that principal delegated to.
func (b *SignerBroker) Select(ctx context.Context, name, rootPrincipal, repository string) (BrokerSession, error) {
	if b == nil || b.Len() == 0 {
		return BrokerSession{}, apiError(CodeUnavailable, "this deployment configures no delegated signer")
	}
	name = strings.TrimSpace(name)
	rootPrincipal = strings.ToLower(strings.TrimSpace(rootPrincipal))
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return BrokerSession{}, apiError(CodeUnavailable, "this service is shutting down")
	}
	config, known := b.configs[name]
	cached := b.cache[name]
	b.mu.Unlock()
	if !known {
		return BrokerSession{}, apiError(CodeNotFound, fmt.Sprintf("no delegated signer named %q is configured", name))
	}
	if config.RootPrincipal != rootPrincipal {
		// A broker bound to one principal signing for another is impersonation
		// with extra steps, so the refusal is unconditional and happens before
		// the signer is even opened.
		return BrokerSession{}, apiError(CodeForbidden,
			"the selected delegated signer is not bound to the authenticated principal")
	}
	if len(config.Repositories) != 0 {
		allowed := false
		for _, candidate := range config.Repositories {
			allowed = allowed || strings.TrimSpace(candidate) == strings.TrimSpace(repository)
		}
		if !allowed {
			return BrokerSession{}, apiError(CodeForbidden,
				"the selected delegated signer is not configured for the requested repository")
		}
	}
	if cached != nil {
		return *cached, nil
	}
	signer, err := b.factory(ctx, config)
	if err != nil {
		return BrokerSession{}, classify(err)
	}
	public, err := cliapp.PublicKeyFromSigner(ctx, signer)
	if err != nil {
		// A signer that cannot name its own key cannot be checked against a
		// grant, and an unverifiable signer is refused rather than used.
		closeSigner(signer)
		return BrokerSession{}, apiError(CodeUnavailable,
			"the delegated signer did not report its public key")
	}
	session := &BrokerSession{
		Name: config.Name, PublicKey: strings.ToLower(strings.TrimSpace(public)),
		GrantReference: config.GrantReference, Signer: signer,
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		closeSigner(signer)
		return BrokerSession{}, apiError(CodeUnavailable, "this service is shutting down")
	}
	if existing := b.cache[name]; existing != nil {
		b.mu.Unlock()
		closeSigner(signer)
		return *existing, nil
	}
	b.cache[name] = session
	b.mu.Unlock()
	return *session, nil
}

// Close releases every open signer session. It is idempotent so a shutdown path
// that races a request cannot double-close.
func (b *SignerBroker) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	sessions := make([]*BrokerSession, 0, len(b.cache))
	for name, session := range b.cache {
		sessions = append(sessions, session)
		delete(b.cache, name)
	}
	b.mu.Unlock()
	for _, session := range sessions {
		closeSigner(session.Signer)
	}
	return nil
}

func closeSigner(signer nip34.Signer) {
	if closer, ok := signer.(interface{ Close() error }); ok {
		_ = closer.Close()
	}
}

// defaultSignerFactory resolves a broker through the shared CLI signer, which
// already refuses an inline bunker secret and a permissively readable client
// secret file. Only the NIP-46 fields are populated, so this path can never
// produce a raw-private-key signer however the process environment is set.
func defaultSignerFactory(ctx context.Context, config BrokerConfig) (nip34.Signer, error) {
	signer, _, err := cliapp.ResolveSigner(ctx, cliapp.SignerOptions{
		BunkerURL:       config.BunkerURL,
		ClientSecretKey: readBrokerClientSecret(config.ClientSecretKeyFile),
	}, true)
	if err != nil {
		return nil, err
	}
	return signer, nil
}

func readBrokerClientSecret(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	raw, err := readOwnerOnlyFile(path, "signer broker client secret")
	if err != nil {
		// An unreadable or permissive secret file yields no secret, and the
		// shared resolver then refuses for a reason an operator can act on
		// rather than connecting with a silently empty client key.
		return ""
	}
	return strings.TrimSpace(string(raw))
}
