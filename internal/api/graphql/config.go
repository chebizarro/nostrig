package graphql

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// ServiceConfig is the complete, validated configuration of one manifest-api
// process.
//
// Every secret is a path rather than a value. A secret in a flag or an
// environment variable is disclosed by process listings, container inspection,
// and any log that records how a process was started, which is why the shared
// signer already refuses one and why this configuration never accepts one.
type ServiceConfig struct {
	// ListenAddr is where the GraphQL endpoint is served.
	ListenAddr string `json:"listen_addr" yaml:"listen_addr"`
	// OperationalAddr serves /livez and /readyz only. It is separate so an
	// operator can expose readiness without exposing the API.
	OperationalAddr string `json:"operational_addr" yaml:"operational_addr"`
	// PublicBaseURL is the origin callers reach this service at. It is the only
	// source of the URL a NIP-98 signature is checked against.
	PublicBaseURL string `json:"public_base_url" yaml:"public_base_url"`
	// Repositories is the allowlist this service serves. It is required: a
	// service that served every repository it could read would be one whose
	// blast radius is the whole index.
	Repositories []string `json:"repositories" yaml:"repositories"`
	// IndexPath is the read-only projection this service answers from.
	IndexPath string `json:"index_path" yaml:"index_path"`
	// Relays and Recipient describe the coordinator signed commands travel to.
	Relays    []string `json:"relays,omitempty" yaml:"relays,omitempty"`
	Recipient string   `json:"recipient,omitempty" yaml:"recipient,omitempty"`
	// SecretFile holds the process keyring root.
	SecretFile string `json:"secret_file" yaml:"secret_file"`
	// TokenFile holds provisioned derived credentials. It is optional; a
	// deployment may authenticate with NIP-98 alone.
	TokenFile string `json:"token_file,omitempty" yaml:"token_file,omitempty"`
	// OverlayPath is the local authorization narrowing document.
	OverlayPath string `json:"overlay_path,omitempty" yaml:"overlay_path,omitempty"`
	// Brokers are the explicitly configured delegated signers.
	Brokers []BrokerConfig `json:"brokers,omitempty" yaml:"brokers,omitempty"`
	// MaxAuthEventAge and MaxAuthEventSkew may narrow the frozen NIP-98
	// freshness bounds. Neither can widen them.
	MaxAuthEventAge  time.Duration `json:"max_auth_event_age,omitempty" yaml:"max_auth_event_age,omitempty"`
	MaxAuthEventSkew time.Duration `json:"max_auth_event_skew,omitempty" yaml:"max_auth_event_skew,omitempty"`
	// Subscriptions bounds the generation stream.
	Subscriptions SubscriptionConfig `json:"subscriptions,omitempty" yaml:"subscriptions,omitempty"`
	// Limits bounds one request.
	Limits Config `json:"limits,omitempty" yaml:"limits,omitempty"`
	// InstallationRateLimit bounds how fast one installed app may spend
	// requests. It is operational configuration and deliberately not signed
	// state; see internal/api/graphql/ratelimit.go for why.
	InstallationRateLimit RateLimitConfig `json:"installation_rate_limit,omitempty" yaml:"installation_rate_limit,omitempty"`
	// ShutdownTimeout bounds graceful termination.
	ShutdownTimeout time.Duration `json:"shutdown_timeout,omitempty" yaml:"shutdown_timeout,omitempty"`
	// Production refuses every configuration that is only safe in development.
	// It is set from the shared MANIFEST_ENV rule rather than configured
	// separately, so one deployment cannot be production for signing and
	// development for serving.
	Production bool `json:"-" yaml:"-"`
}

// DefaultShutdownTimeout bounds graceful termination.
const DefaultShutdownTimeout = 20 * time.Second

// Validate refuses every configuration this service cannot serve safely.
//
// Refusing at startup names the missing configuration to an operator. The
// alternative is a service that starts, reports itself healthy, and refuses
// every request for a reason no caller can act on.
func (c *ServiceConfig) Validate() error {
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	c.OperationalAddr = strings.TrimSpace(c.OperationalAddr)
	c.PublicBaseURL = strings.TrimSpace(c.PublicBaseURL)
	c.IndexPath = strings.TrimSpace(c.IndexPath)
	c.SecretFile = strings.TrimSpace(c.SecretFile)
	c.TokenFile = strings.TrimSpace(c.TokenFile)
	c.Recipient = strings.ToLower(strings.TrimSpace(c.Recipient))
	c.Repositories = cliapp.CleanStrings(c.Repositories)
	c.Relays = cliapp.CleanStrings(c.Relays)
	sort.Strings(c.Repositories)
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = DefaultShutdownTimeout
	}
	c.Subscriptions = c.Subscriptions.withDefaults()

	switch {
	case c.ListenAddr == "":
		return fmt.Errorf("a listen address is required")
	case c.PublicBaseURL == "":
		return fmt.Errorf("a public base URL is required: without one a signed request URL cannot be checked against anything a proxy cannot forge")
	case c.IndexPath == "":
		return fmt.Errorf("a read-only index path is required")
	case c.SecretFile == "":
		return fmt.Errorf("an API secret file is required")
	case len(c.Repositories) == 0:
		return fmt.Errorf("at least one repository must be configured; a service that served every repository it can read has the whole index as its blast radius")
	}
	base, err := url.Parse(c.PublicBaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return fmt.Errorf("public base URL must be an absolute http or https URL")
	}
	if c.Production && base.Scheme != "https" {
		// A signed request over plaintext is a signed request anybody on the
		// path can read and replay within its freshness window.
		return fmt.Errorf("MANIFEST_ENV=production requires an https public base URL")
	}
	for index, repository := range c.Repositories {
		if !strings.HasPrefix(repository, "30617:") {
			return fmt.Errorf("repository %d (%q) is not a repository coordinate", index, repository)
		}
	}
	mutating := c.Recipient != "" || len(c.Relays) != 0 || len(c.Brokers) != 0
	if mutating {
		switch {
		case c.Recipient == "":
			return fmt.Errorf("a coordinator recipient is required to serve mutations")
		case !lowercaseHex(c.Recipient, 64):
			return fmt.Errorf("the coordinator recipient must be a lowercase 32-byte hex public key")
		case len(c.Relays) == 0:
			return fmt.Errorf("at least one relay is required to serve mutations")
		}
	}
	if err := c.InstallationRateLimit.Validate(); err != nil {
		return err
	}
	if err := c.Limits.withDefaults().validate(); err != nil {
		return err
	}
	return nil
}

// Service is one assembled manifest-api process.
type Service struct {
	Config  ServiceConfig
	Server  *Server
	Handler *taskfabric.Handler
	Broker  *SignerBroker
	Store   indexstore.Store

	closers []func() error
}

// Build opens the index, composes the landed read services, and assembles the
// server.
//
// The read composition is the coordinator's own: this binary attaches the same
// services through the same helper rather than wiring its own, so a read cannot
// behave differently depending on which process served it.
func (c ServiceConfig) Build(ctx context.Context) (*Service, error) {
	config := c
	if err := config.Validate(); err != nil {
		return nil, err
	}
	service := &Service{Config: config}

	store, err := indexsqlite.OpenReadOnly(ctx, config.IndexPath, indexsqlite.Options{})
	if err != nil {
		return nil, fmt.Errorf("open read-only index %s: %w", config.IndexPath, err)
	}
	service.Store = store
	service.closers = append(service.closers, store.Close)

	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{})
	if err != nil {
		service.close()
		return nil, fmt.Errorf("signed-grant authorization: %w", err)
	}
	overlay, err := loadOverlay(config.OverlayPath)
	if err != nil {
		service.close()
		return nil, err
	}
	handler := &taskfabric.Handler{
		RepoAddrs: config.Repositories, Recipient: config.Recipient,
		AuthorizationMode: taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions: resolver, SignedRepositories: config.Repositories,
		Overlay: overlay, Audit: taskfabric.NewJSONAuditSink(nil),
	}
	taskfabric.AttachIndexedReadServices(handler, store)
	service.Handler = handler

	secrets, err := LoadSecretKeyringFile(config.SecretFile)
	if err != nil {
		service.close()
		return nil, err
	}
	var tokens *TokenRegistry
	if config.TokenFile != "" {
		if tokens, err = LoadTokenFile(config.TokenFile); err != nil {
			service.close()
			return nil, err
		}
	}
	verifier, err := NewNIP98Verifier(NIP98Config{
		PublicBaseURL: config.PublicBaseURL,
		MaxAge:        config.MaxAuthEventAge, MaxSkew: config.MaxAuthEventSkew,
	}, NewReplayCache(MaxReplayCacheEntries), nil)
	if err != nil {
		service.close()
		return nil, err
	}
	broker, err := NewSignerBroker(config.Brokers, nil)
	if err != nil {
		service.close()
		return nil, err
	}
	service.Broker = broker
	service.closers = append(service.closers, broker.Close)

	dependencies := Dependencies{
		Store:            store,
		Reads:            taskfabric.ProjectedReadService{Handler: handler},
		MethodAuthorizer: handler,
		Authenticator:    &Authenticator{NIP98: verifier, Tokens: tokens},
		Secrets:          secrets,
		Subscriptions:    config.Subscriptions,
	}
	if config.Recipient != "" {
		publisher := nip34.NewPublisher()
		dependencies.Mutations = MutationDependencies{
			Recipient: config.Recipient, Relays: config.Relays,
			Publisher: publisher, Delegated: cliapp.NewRuntime(cliapp.Dependencies{}),
			Broker: broker, Secrets: secrets,
		}
	}
	limiter, err := NewRateLimiter(config.InstallationRateLimit, nil)
	if err != nil {
		service.close()
		return nil, err
	}
	dependencies.InstallationLimits = limiter
	server, err := NewServer(dependencies, config.Limits)
	if err != nil {
		service.close()
		return nil, err
	}
	service.Server = server
	return service, nil
}

// Close releases everything this service owns, in reverse order of acquisition.
func (s *Service) Close() error { return s.close() }

func (s *Service) close() error {
	var first error
	for index := len(s.closers) - 1; index >= 0; index-- {
		if err := s.closers[index](); err != nil && first == nil {
			first = err
		}
	}
	s.closers = nil
	return first
}

// loadOverlay reads the local narrowing document through the coordinator's own
// loader, so an overlay means exactly the same thing to both processes.
//
// Only the overlay is taken from it. The caller allowlist and the mode are
// deliberately ignored: this service authorizes from signed grants alone, and
// reading a static ACL here would be reading the one source of authority an
// on-Nostr revocation cannot reach.
func loadOverlay(path string) (*taskfabric.LocalAuthorizationOverlay, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	config, err := taskfabric.LoadAuthorizationConfig(path)
	if err != nil {
		return nil, fmt.Errorf("load authorization overlay %s: %w", path, err)
	}
	return config.Overlay, nil
}
