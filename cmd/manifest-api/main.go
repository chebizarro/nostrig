// Command manifest-api serves the Manifest Collaboration API.
//
// The API is for third-party integrations only. The Manifest web client is a
// Nostr peer: it reads relays and signs events, and nothing in it depends on
// this process. Every capability served here is also reachable by a
// relay-direct client reading the same signed events, because everything served
// here is a projection of them.
//
// The process holds no signing key. It reads a disposable projection, resolves
// authority from current on-Nostr grants on every request, returns unsigned
// commands for clients to sign, forwards their signed bytes unchanged, and --
// only when an operator has explicitly configured a remote signer bound to a
// principal by an exact grant -- brokers a signature through NIP-46.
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
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	graphqlapi "github.com/chebizarro/nostrig/internal/api/graphql"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "manifest-api: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, errorOutput *os.File) error {
	// Contract export is a subcommand rather than a flag because it does not
	// serve: it reads nothing but this binary and exits, so it must not be
	// reachable through the same path that validates a listening deployment.
	if len(args) > 0 && args[0] == "export-schema" {
		return runExportSchema(args[1:], os.Stdout)
	}
	config, printOnly, err := loadConfig(args)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(errorOutput, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if printOnly {
		// A configuration check that assembled the service would open the
		// index and connect a signer, which is not what an operator validating
		// a unit file is asking for.
		encoded, err := json.MarshalIndent(config, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, string(encoded))
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	service, err := config.Build(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = service.Close() }()

	api := &http.Server{
		Addr:    config.ListenAddr,
		Handler: apiRoutes(service),
		// A subscription is a long-lived response, so a write timeout would
		// terminate healthy streams. Streams carry their own per-write deadline
		// instead, which is what actually bounds a stalled client.
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	var operational *http.Server
	if config.OperationalAddr != "" {
		operational = &http.Server{
			Addr: config.OperationalAddr, Handler: service.OperationalHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
	}

	failures := make(chan error, 2)
	go func() { failures <- serveHTTP(api) }()
	if operational != nil {
		go func() { failures <- serveHTTP(operational) }()
	}
	logger.Info("manifest-api started",
		"listen", config.ListenAddr, "operational", config.OperationalAddr,
		"public_base_url", config.PublicBaseURL, "repositories", len(config.Repositories),
		"mutations_enabled", config.Recipient != "", "production", config.Production)

	select {
	case err := <-failures:
		shutdown(logger, config.ShutdownTimeout, api, operational)
		return err
	case <-ctx.Done():
		logger.Info("manifest-api shutting down")
		shutdown(logger, config.ShutdownTimeout, api, operational)
		return nil
	}
}

// apiRoutes serves the endpoint and, on the same listener, liveness only.
// Readiness is deliberately absent here: it names the repositories a deployment
// serves, which is not a fact an unauthenticated caller on the public listener
// should be able to read.
func apiRoutes(service *graphqlapi.Service) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/graphql", service.Server.Handler())
	mux.Handle("GET /install-target", service.InstallTargetHandler())
	mux.HandleFunc("GET /livez", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = writer.Write([]byte(`{"schema":"` + graphqlapi.LivenessSchema + `","ok":true}` + "\n"))
	})
	return mux
}

func serveHTTP(server *http.Server) error {
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve %s: %w", server.Addr, err)
	}
	return nil
}

// shutdown stops accepting, drains in flight work within the deadline, and
// returns. Streams end through the process context rather than being severed,
// so a client sees a closed stream instead of a truncated record.
func shutdown(logger *slog.Logger, timeout time.Duration, servers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for _, server := range servers {
		if server == nil {
			continue
		}
		if err := server.Shutdown(ctx); err != nil {
			logger.Warn("shutdown did not complete within the deadline", "addr", server.Addr, "error", err.Error())
		}
	}
}

// loadConfig assembles configuration from a file, the environment, and flags,
// in that order of increasing precedence.
func loadConfig(args []string) (graphqlapi.ServiceConfig, bool, error) {
	flags := flag.NewFlagSet("manifest-api", flag.ContinueOnError)
	var (
		configPath   = flags.String("config", envutil.Get("MANIFEST_API_CONFIG"), "path to a YAML configuration file")
		listen       = flags.String("listen", "", "address the GraphQL endpoint listens on")
		operational  = flags.String("operational-listen", "", "address serving /livez and /readyz only")
		baseURL      = flags.String("public-base-url", "", "public origin callers reach this service at")
		indexPath    = flags.String("index", "", "path to the read-only projection index")
		secretFile   = flags.String("secret-file", "", "owner-only file holding the API secret")
		tokenFile    = flags.String("token-file", "", "owner-only file holding provisioned API credentials")
		overlayPath  = flags.String("overlay", "", "local authorization narrowing document")
		recipient    = flags.String("recipient", "", "coordinator public key signed commands are addressed to")
		repositories = flags.String("repositories", "", "comma-separated repository coordinates this service serves")
		relays       = flags.String("relays", "", "comma-separated relays signed commands are published to")
		brokerFile   = flags.String("broker-file", "", "owner-only file describing configured NIP-46 delegated signers")
		check        = flags.Bool("check", false, "validate and print the effective configuration, then exit")
	)
	if err := flags.Parse(args); err != nil {
		return graphqlapi.ServiceConfig{}, false, err
	}

	config := graphqlapi.ServiceConfig{
		ListenAddr:      "127.0.0.1:8090",
		OperationalAddr: "127.0.0.1:8091",
	}
	if path := strings.TrimSpace(*configPath); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return graphqlapi.ServiceConfig{}, false, fmt.Errorf("read configuration %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &config); err != nil {
			return graphqlapi.ServiceConfig{}, false, fmt.Errorf("parse configuration %s: %w", path, err)
		}
	}
	applyEnv(&config)
	applyFlag(&config.ListenAddr, *listen)
	applyFlag(&config.OperationalAddr, *operational)
	applyFlag(&config.PublicBaseURL, *baseURL)
	applyFlag(&config.IndexPath, *indexPath)
	applyFlag(&config.SecretFile, *secretFile)
	applyFlag(&config.TokenFile, *tokenFile)
	applyFlag(&config.OverlayPath, *overlayPath)
	applyFlag(&config.Recipient, *recipient)
	if list := splitList(*repositories); len(list) != 0 {
		config.Repositories = list
	}
	if list := splitList(*relays); len(list) != 0 {
		config.Relays = list
	}
	if path := strings.TrimSpace(*brokerFile); path != "" {
		brokers, err := loadBrokers(path)
		if err != nil {
			return graphqlapi.ServiceConfig{}, false, err
		}
		config.Brokers = brokers
	}
	config.Production = cliapp.IsProductionEnv()
	if err := config.Validate(); err != nil {
		return graphqlapi.ServiceConfig{}, false, err
	}
	return config, *check, nil
}

// applyEnv reads the environment. Secrets are paths here as everywhere: a
// secret in an environment variable is disclosed by process listings and
// container inspection.
func applyEnv(config *graphqlapi.ServiceConfig) {
	applyFlag(&config.ListenAddr, envutil.Get("MANIFEST_API_LISTEN"))
	applyFlag(&config.OperationalAddr, envutil.Get("MANIFEST_API_OPERATIONAL_LISTEN"))
	applyFlag(&config.PublicBaseURL, envutil.Get("MANIFEST_API_PUBLIC_BASE_URL"))
	applyFlag(&config.IndexPath, envutil.Get("MANIFEST_API_INDEX"))
	applyFlag(&config.SecretFile, envutil.Get("MANIFEST_API_SECRET_FILE"))
	applyFlag(&config.TokenFile, envutil.Get("MANIFEST_API_TOKEN_FILE"))
	applyFlag(&config.OverlayPath, envutil.Get("MANIFEST_API_OVERLAY"))
	applyFlag(&config.Recipient, envutil.Get("MANIFEST_RECIPIENT"))
	if list := splitList(envutil.Get("MANIFEST_API_REPOSITORIES")); len(list) != 0 && len(config.Repositories) == 0 {
		config.Repositories = list
	}
	if list := splitList(envutil.Get("NOSTR_RELAYS")); len(list) != 0 && len(config.Relays) == 0 {
		config.Relays = list
	}
}

func loadBrokers(path string) ([]graphqlapi.BrokerConfig, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read broker file: %w", err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, fmt.Errorf("broker file %s is mode %04o and readable beyond its owner; set it to 0400", path, mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read broker file: %w", err)
	}
	var brokers []graphqlapi.BrokerConfig
	if err := yaml.Unmarshal(raw, &brokers); err != nil {
		return nil, fmt.Errorf("parse broker file %s: %w", path, err)
	}
	return brokers, nil
}

func applyFlag(target *string, value string) {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		*target = trimmed
	}
}

func splitList(value string) []string {
	return cliapp.CleanStrings(strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	}))
}
