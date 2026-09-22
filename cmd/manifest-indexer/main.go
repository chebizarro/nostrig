// Command manifest-indexer runs the indexer and its read surface as a service,
// separately from the `manifest` CLI.
//
// The CLI embeds an indexer because a single operator's workspace is both the
// thing that indexes and the thing that reads. A hosted deployment separates
// them: one write coordinator follows the relays and folds events into a
// projection, and read replicas serve that projection to many callers. This
// binary is the coordinator half, and it is the reason the index store has a
// PostgreSQL backend at all -- SQLite cannot be shared by processes on
// different hosts.
//
// It holds no signing key. Nothing here decides repository state: state is
// decided by caller-signed Nostr events, and this process only folds the ones
// the relays already carry into a projection that is disposable by
// construction. An operator who deletes the database loses no history.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexer"
	indexpostgres "github.com/chebizarro/nostrig/internal/indexstore/postgres"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localdaemon"
	"github.com/chebizarro/nostrig/internal/localindex"
)

// Backend names the index store implementation.
type Backend string

const (
	// BackendSQLite is the single-host default.
	BackendSQLite Backend = "sqlite"
	// BackendPostgres is the hosted backend: many processes, one database.
	BackendPostgres Backend = "postgres"
)

// Config is the service's whole configuration.
type Config struct {
	// Repository is the naddr-style repository coordinate to follow.
	Repository string `yaml:"repository" json:"repository"`
	// Relays is the relay set to read. The projection's completeness is
	// reported against exactly this set.
	Relays []string `yaml:"relays" json:"relays"`
	// Backend selects the index store.
	Backend Backend `yaml:"backend" json:"backend"`
	// IndexPath is the SQLite database path. Required for the sqlite backend.
	IndexPath string `yaml:"index_path" json:"index_path"`
	// DSN is the PostgreSQL connection string. Required for the postgres
	// backend. It is never logged or echoed: only a redacted form is.
	DSN string `yaml:"dsn" json:"-"`
	// HealthAddr is the address the readiness and status surface listens on.
	HealthAddr string `yaml:"health_addr" json:"health_addr"`

	MaxEvents          int           `yaml:"max_events" json:"max_events"`
	SubscriptionBuffer int           `yaml:"subscription_buffer" json:"subscription_buffer"`
	RetryBase          time.Duration `yaml:"retry_base" json:"retry_base"`
	RetryMax           time.Duration `yaml:"retry_max" json:"retry_max"`
}

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "manifest-indexer: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, errorOutput *os.File) error {
	config, checkOnly, err := loadConfig(args)
	if err != nil {
		return err
	}
	if checkOnly {
		// A configuration check must not open the index or dial a relay: an
		// operator validating a unit file is asking whether the file is
		// coherent, not whether the database happens to be reachable right now.
		encoded, err := json.MarshalIndent(config, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, string(encoded))
		return nil
	}

	logger := slog.New(slog.NewJSONHandler(errorOutput, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, descriptor, err := openStore(ctx, config)
	if err != nil {
		return err
	}

	schema, err := store.SchemaVersion(ctx)
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("read index schema: %w", err)
	}
	features := store.Features()
	logger.Info("index opened",
		"backend", string(config.Backend), "index", descriptor,
		"schema_version", schema, "fts5_enabled", features.FTS5Enabled)

	status := localdaemon.NewStatus(localdaemon.StatusConfig{
		Repository: config.Repository, IndexPath: descriptor, IndexSchemaVersion: schema,
		FTS5Available: features.FTS5Available, FTS5Enabled: features.FTS5Enabled,
	}, store)

	listener, err := net.Listen("tcp", config.HealthAddr)
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("listen on health address: %w", err)
	}
	server := &http.Server{Handler: localdaemon.NewHandler(status), ReadHeaderTimeout: 5 * time.Second}
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.Serve(listener) }()
	logger.Info("status surface listening", "address", listener.Addr().String())

	runContext, cancel := context.WithCancel(ctx)
	defer cancel()
	runErrors := make(chan error, 1)
	go func() {
		runErrors <- localdaemon.Run(runContext, localdaemon.Config{
			Repository: config.Repository, Relays: config.Relays, IndexPath: descriptor,
			MaxEvents: config.MaxEvents, SubscriptionBuffer: config.SubscriptionBuffer,
			RetryBase: config.RetryBase, RetryMax: config.RetryMax,
		}, localdaemon.Dependencies{
			Store:      store,
			Relay:      indexer.NewDefaultNostrSource(),
			Authorizer: localindex.NewIndexedPolicyAuthorizer(config.Relays, store),
			Status:     status,
			CloseStore: true,
		})
	}()

	var result error
	select {
	case result = <-runErrors:
		cancel()
	case serveErr := <-serveErrors:
		result = serveErr
		cancel()
		result = errors.Join(result, <-runErrors)
	case <-ctx.Done():
		cancel()
		result = <-runErrors
	}
	shutdownContext, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	result = errors.Join(result, server.Shutdown(shutdownContext))
	if errors.Is(result, context.Canceled) || errors.Is(result, http.ErrServerClosed) {
		return nil
	}
	return result
}

// openStore opens the configured backend and returns a descriptor safe to log.
func openStore(ctx context.Context, config Config) (*sqlcore.Store, string, error) {
	switch config.Backend {
	case BackendSQLite:
		store, err := indexsqlite.Open(ctx, config.IndexPath, indexsqlite.Options{})
		if err != nil {
			return nil, "", fmt.Errorf("open sqlite index: %w", err)
		}
		return store, config.IndexPath, nil
	case BackendPostgres:
		store, err := indexpostgres.Open(ctx, indexpostgres.Options{DSN: config.DSN})
		if err != nil {
			return nil, "", fmt.Errorf("open postgres index: %w", err)
		}
		return store, redactDSN(config.DSN), nil
	default:
		return nil, "", fmt.Errorf("unsupported backend %q", config.Backend)
	}
}

// redactDSN renders a connection string without its credentials.
//
// The descriptor reaches logs and the status surface, and a DSN carries a
// password. Returning a fixed placeholder for anything unparseable is
// deliberate: a malformed DSN must not be echoed in the hope that it contained
// no secret.
func redactDSN(dsn string) string {
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Host == "" {
		return "postgres (redacted)"
	}
	return "postgres://" + parsed.Host + parsed.Path
}

// loadConfig reads the file, applies environment overrides, and validates.
func loadConfig(args []string) (Config, bool, error) {
	flags := flag.NewFlagSet("manifest-indexer", flag.ContinueOnError)
	path := flags.String("config", "", "path to a YAML configuration file")
	checkOnly := flags.Bool("check", false, "validate configuration and exit without serving")
	if err := flags.Parse(args); err != nil {
		return Config{}, false, err
	}

	config := Config{
		Backend:            BackendSQLite,
		HealthAddr:         "127.0.0.1:0",
		MaxEvents:          localindex.DefaultMaxEvents,
		SubscriptionBuffer: localdaemon.DefaultSubscriptionBuffer,
	}
	if strings.TrimSpace(*path) != "" {
		body, err := os.ReadFile(*path)
		if err != nil {
			return Config{}, false, fmt.Errorf("read configuration: %w", err)
		}
		if err := yaml.Unmarshal(body, &config); err != nil {
			return Config{}, false, fmt.Errorf("parse configuration: %w", err)
		}
	}
	applyEnvironment(&config)
	if err := config.validate(); err != nil {
		return Config{}, false, err
	}
	return config, *checkOnly, nil
}

// applyEnvironment lets a deployment supply secrets without a file on disk.
func applyEnvironment(config *Config) {
	if value := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")); value != "" && config.Repository == "" {
		config.Repository = value
	}
	if value := strings.TrimSpace(envutil.Get("MANIFEST_INDEXER_DSN")); value != "" {
		config.DSN = value
	}
	if value := strings.TrimSpace(envutil.Get("MANIFEST_INDEXER_BACKEND")); value != "" {
		config.Backend = Backend(value)
	}
	if value := strings.TrimSpace(envutil.Get("MANIFEST_INDEXER_HEALTH_ADDR")); value != "" {
		config.HealthAddr = value
	}
	if value := strings.TrimSpace(os.Getenv("NOSTR_RELAY")); value != "" && len(config.Relays) == 0 {
		for _, relay := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(relay); trimmed != "" {
				config.Relays = append(config.Relays, trimmed)
			}
		}
	}
}

// validate refuses a configuration that would start and serve nothing.
//
// A service that came up healthy while following no repository, or holding an
// index nobody named, is one an operator discovers is misconfigured from a
// caller's error report rather than from startup.
func (c Config) validate() error {
	if strings.TrimSpace(c.Repository) == "" {
		return fmt.Errorf("repository is required")
	}
	if len(c.Relays) == 0 {
		return fmt.Errorf("at least one relay is required")
	}
	switch c.Backend {
	case BackendSQLite:
		if strings.TrimSpace(c.IndexPath) == "" {
			return fmt.Errorf("index_path is required for the sqlite backend")
		}
		if strings.TrimSpace(c.DSN) != "" {
			return fmt.Errorf("dsn is set but the backend is sqlite")
		}
	case BackendPostgres:
		if strings.TrimSpace(c.DSN) == "" {
			return fmt.Errorf("dsn is required for the postgres backend")
		}
		if strings.TrimSpace(c.IndexPath) != "" {
			return fmt.Errorf("index_path is set but the backend is postgres")
		}
	default:
		return fmt.Errorf("unsupported backend %q", c.Backend)
	}
	if strings.TrimSpace(c.HealthAddr) == "" {
		return fmt.Errorf("health_addr is required")
	}
	return nil
}
