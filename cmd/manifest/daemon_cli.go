package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localdaemon"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/spf13/cobra"
)

var (
	newDaemonRelaySource = func() indexer.RelaySource { return indexer.NewDefaultNostrSource() }
	newDaemonAuthorizer  = func(relays []string, store indexstore.Store) indexer.Authorizer {
		return localindex.NewIndexedPolicyAuthorizer(relays, store)
	}
	runDaemonSupervisor = localdaemon.Run
	listenDaemonHealth  = net.Listen
)

func newDaemonCmd() *cobra.Command {
	var values workspaceFlagValues
	var healthAddr string
	var instanceLock string
	var maxEvents int
	var subscriptionBuffer int
	var retryBase, retryMax time.Duration

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run the foreground read-side local index maintainer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolved, err := resolveWorkspaceFlags(cmd, values, false)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if strings.TrimSpace(resolved.RepositoryAddr) == "" {
				return exitError(exitUsage, fmt.Errorf("repository address is required; use --repo-addr or initialize a workspace"))
			}
			if len(resolved.Relays) == 0 {
				return exitError(exitUsage, fmt.Errorf("at least one relay is required; use --relay or initialize a workspace"))
			}
			if strings.TrimSpace(resolved.IndexPath) == "" {
				return exitError(exitUsage, fmt.Errorf("index path is required; use --index-db or initialize a workspace"))
			}
			if strings.TrimSpace(healthAddr) == "" {
				return exitError(exitUsage, fmt.Errorf("--health-addr must not be empty"))
			}
			if maxEvents <= 0 {
				return exitError(exitUsage, fmt.Errorf("--max-events must be positive"))
			}
			if subscriptionBuffer < 1 || subscriptionBuffer > localdaemon.MaxSubscriptionBuffer {
				return exitError(exitUsage, fmt.Errorf("--subscription-buffer must be between 1 and %d", localdaemon.MaxSubscriptionBuffer))
			}
			if retryBase <= 0 || retryMax < retryBase {
				return exitError(exitUsage, fmt.Errorf("retry durations must be positive and --retry-max must not be below --retry-base"))
			}

			lockPath := indexMaintainerLockPath(resolved)
			if commandFlagChanged(cmd, "instance-lock") {
				if strings.TrimSpace(instanceLock) == "" {
					return exitError(exitUsage, fmt.Errorf("--instance-lock must not be empty"))
				}
				lockPath, err = filepath.Abs(strings.TrimSpace(instanceLock))
				if err != nil {
					return exitError(exitUsage, fmt.Errorf("resolve instance lock: %w", err))
				}
			}
			lock, err := acquireInstanceLock(lockPath)
			if err != nil {
				return err
			}
			defer lock.Close()

			store, err := indexsqlite.Open(cmd.Context(), resolved.IndexPath, indexsqlite.Options{})
			if err != nil {
				return fmt.Errorf("open daemon index: %w", err)
			}
			schema, err := store.SchemaVersion(cmd.Context())
			if err != nil {
				_ = store.Close()
				return fmt.Errorf("read daemon index schema: %w", err)
			}
			features := store.Features()
			workspacePath := ""
			if resolved.Workspace != nil {
				workspacePath = resolved.Workspace.Root
			}
			status := localdaemon.NewStatus(localdaemon.StatusConfig{
				Repository: resolved.RepositoryAddr, WorkspacePath: workspacePath, IndexPath: resolved.IndexPath,
				IndexSchemaVersion: schema, FTS5Available: features.FTS5Available, FTS5Enabled: features.FTS5Enabled,
				SignerReferenceConfigured: strings.TrimSpace(resolved.SignerRef) != "",
			}, store)

			listener, err := listenDaemonHealth("tcp", healthAddr)
			if err != nil {
				_ = store.Close()
				return fmt.Errorf("listen on daemon health address: %w", err)
			}
			server := &http.Server{Handler: localdaemon.NewHandler(status), ReadHeaderTimeout: 5 * time.Second}
			serveErrors := make(chan error, 1)
			go func() { serveErrors <- server.Serve(listener) }()

			runContext, cancel := context.WithCancel(cmd.Context())
			runErrors := make(chan error, 1)
			source := newDaemonRelaySource()
			go func() {
				runErrors <- runDaemonSupervisor(runContext, localdaemon.Config{
					Repository: resolved.RepositoryAddr, Relays: resolved.Relays, IndexPath: resolved.IndexPath,
					MaxEvents: maxEvents, SubscriptionBuffer: subscriptionBuffer, RetryBase: retryBase, RetryMax: retryMax,
				}, localdaemon.Dependencies{
					Store: store, Relay: source, Authorizer: newDaemonAuthorizer(resolved.Relays, store), Status: status, CloseStore: true,
				})
			}()

			var result error
			select {
			case result = <-runErrors:
				cancel()
			case serveErr := <-serveErrors:
				if !errors.Is(serveErr, http.ErrServerClosed) {
					result = fmt.Errorf("serve daemon health endpoint: %w", serveErr)
				}
				cancel()
				result = errors.Join(result, <-runErrors)
			}
			shutdownContext, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
			shutdownErr := server.Shutdown(shutdownContext)
			shutdownCancel()
			if shutdownErr != nil {
				result = errors.Join(result, fmt.Errorf("shutdown daemon health endpoint: %w", shutdownErr))
			}
			if cmd.Context().Err() != nil && onlyContextCancellation(result) && shutdownErr == nil {
				return nil
			}
			return result
		},
	}
	cmd.Flags().StringVar(&values.repositoryAddr, "repo-addr", "", "Canonical repository address; falls back to environment and workspace")
	cmd.Flags().StringSliceVar(&values.relays, "relay", nil, "Relay WebSocket URL (repeatable); falls back to environment and workspace")
	cmd.Flags().StringVar(&values.indexPath, "index-db", "", "Writable SQLite index; falls back to environment and workspace")
	cmd.Flags().StringVar(&healthAddr, "health-addr", "127.0.0.1:8081", "Loopback HTTP address for daemon health and status")
	cmd.Flags().IntVar(&maxEvents, "max-events", localindex.DefaultMaxEvents, "Maximum verified events accepted per relay stream")
	cmd.Flags().IntVar(&subscriptionBuffer, "subscription-buffer", localdaemon.DefaultSubscriptionBuffer, "Per-session live event buffer (maximum 4096)")
	cmd.Flags().DurationVar(&retryBase, "retry-base", localdaemon.DefaultRetryBase, "Initial reconnect delay")
	cmd.Flags().DurationVar(&retryMax, "retry-max", localdaemon.DefaultRetryMax, "Maximum reconnect delay")
	cmd.Flags().StringVar(&instanceLock, "instance-lock", "", "Override the shared index-maintainer lock path (testing only)")
	return cmd
}

func onlyContextCancellation(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !onlyContextCancellation(child) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return onlyContextCancellation(wrapped.Unwrap())
	}
	return err == context.Canceled
}
