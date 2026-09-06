package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

var (
	newSyncRelaySource = func() indexer.RelaySource { return indexer.NewDefaultNostrSource() }
	// newGatedRelaySource wraps the transport in the workspace's shared per-relay
	// breaker. It is a var so tests can install a plain source, and it fails open
	// rather than closed: a health document that cannot be opened must degrade
	// this process to the un-gated behaviour it had before, never stop it from
	// reading relays at all.
	newGatedRelaySource = func(source indexer.RelaySource) indexer.RelaySource {
		health, err := workspaceRelayHealth()
		if err != nil || health == nil {
			return source
		}
		return indexer.HealthGatedSource{Source: source, Health: health}
	}
	newSyncAuthorizer = func(relays []string, store indexstore.Store) indexer.Authorizer {
		return localindex.NewIndexedPolicyAuthorizer(relays, store)
	}
	runCompatibilitySync = func(ctx context.Context, options taskfabric.SyncOptions) (localindex.CompatibilityReport, error) {
		result, err := taskfabric.Sync(ctx, nip34.NewClient(), options)
		if err != nil {
			return localindex.CompatibilityReport{}, err
		}
		return localindex.CompatibilityReport{
			TaskCount:      len(result.Export.Issues),
			EventCount:     result.EventCount,
			CachePath:      result.CachePath,
			ConflictCount:  result.ConflictCount,
			PublishedCount: result.PublishedCount,
		}, nil
	}
)

func newSyncCmd() *cobra.Command {
	var repoID string
	var owner string
	var repoAddr string
	var relays []string
	var authors []string
	var taskIDs []string
	var outDir string
	var cachePath string
	var indexPath string
	var limit int
	var maxEvents int
	var failOnConflict bool
	var push bool
	var syncNIP34Status bool
	var allowIncomplete bool
	var jsonOutput bool
	var signing signingOptions

	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Refresh the verified local index and compatibility projections",
		RunE: func(cmd *cobra.Command, args []string) error {
			if push || syncNIP34Status {
				return fmt.Errorf("sync write-back is deprecated: local .beads files are projections; mutate tasks through ContextVM")
			}

			ownerHex, err := resolveOwner(owner)
			if err != nil {
				return exitError(exitUsage, fmt.Errorf("invalid owner: %w", err))
			}
			overrides := workspaceOverridesFromFlags(cmd, workspaceFlagValues{
				repositoryAddr: repoAddr,
				relays:         relays,
				indexPath:      indexPath,
			})
			if overrides.RepositoryAddr == nil && strings.TrimSpace(repoID) != "" && ownerHex != "" {
				derived := nip34.RepoAddress(ownerHex, repoID)
				overrides.RepositoryAddr = &derived
			}
			resolved, err := workspace.Resolve(workspace.ResolveOptions{Overrides: overrides})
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
			if resolved.Workspace != nil && !commandFlagChanged(cmd, "out") {
				outDir = resolved.Workspace.Root
			}

			signer, _, err := signerFromOptions(cmd.Context(), signing, false)
			if err != nil {
				return err
			}
			lockPath := indexMaintainerLockPath(resolved)
			lock, err := acquireInstanceLock(lockPath)
			if err != nil {
				return err
			}
			defer lock.Close()

			store, err := indexsqlite.Open(cmd.Context(), resolved.IndexPath, indexsqlite.Options{})
			if err != nil {
				return fmt.Errorf("open sync index: %w", err)
			}
			defer store.Close()
			features := store.Features()
			compatibility := func(ctx context.Context) (localindex.CompatibilityReport, error) {
				return runCompatibilitySync(ctx, taskfabric.SyncOptions{
					Relays: resolved.Relays, RepoAddr: resolved.RepositoryAddr, TaskIDs: taskIDs, Authors: authors,
					OutDir: outDir, CachePath: cachePath, Limit: limit, FailOnConflict: failOnConflict,
					Push: false, SyncNIP34Status: false, Signer: signer,
				})
			}
			report, refreshErr := localindex.Refresh(cmd.Context(), localindex.Config{
				Repository: resolved.RepositoryAddr, Relays: resolved.Relays, IndexPath: resolved.IndexPath,
				MaxEvents: maxEvents, AllowIncomplete: allowIncomplete,
			}, localindex.Dependencies{
				Store: store, Relay: newGatedRelaySource(newSyncRelaySource()), Authorizer: newSyncAuthorizer(resolved.Relays, store),
				FTS5Available: features.FTS5Available, FTS5Enabled: features.FTS5Enabled,
				Compatibility: compatibility,
			})
			if outputErr := writeSyncReport(cmd, report, jsonOutput); outputErr != nil {
				return outputErr
			}
			if refreshErr != nil {
				if errors.Is(refreshErr, indexstore.ErrHistoryIncomplete) {
					return exitError(exitIncomplete, refreshErr)
				}
				return refreshErr
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&repoID, "repo-id", "", "Repository id (d tag); used with --owner to derive --repo-addr")
	cmd.Flags().StringVar(&owner, "owner", "", "Repository owner pubkey (hex or npub); used with --repo-id to derive --repo-addr")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repo address tag to sync (30617:<owner>:<repo-id>)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to use (repeatable); falls back to environment and workspace")
	cmd.Flags().StringSliceVar(&authors, "author", nil, "Optional canonical task-state event author pubkey filter (repeatable)")
	cmd.Flags().StringSliceVar(&taskIDs, "task-id", nil, "Task id(s) to sync by exact d tag (repeatable)")
	cmd.Flags().StringVar(&outDir, "out", ".", "Output directory (writes <out>/.beads/issues.jsonl)")
	cmd.Flags().StringVar(&cachePath, "cache", "", "Durable Manifest task cache path (default: <out>/.manifest/task-cache.jsonl; existing .nostrig cache is reused)")
	cmd.Flags().StringVar(&indexPath, "index-db", "", "Verified SQLite index path; falls back to environment and workspace")
	cmd.Flags().BoolVar(&failOnConflict, "fail-on-conflict", false, "Exit non-zero when local and relay changes conflict")
	cmd.Flags().BoolVar(&push, "push", false, "Deprecated: local .beads is projection-only; use ContextVM task commands")
	cmd.Flags().BoolVar(&syncNIP34Status, "sync-nip34-status", false, "Deprecated with sync write-back; NIP-34 is import/linkage only")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Return a qualified partial report without updating compatibility projections")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit the sync report as JSON")
	cmd.Flags().IntVar(&limit, "limit", 500, "Maximum task-state events to request")
	cmd.Flags().IntVar(&maxEvents, "max-events", localindex.DefaultMaxEvents, "Maximum verified events accepted per relay stream")
	addSigningFlags(cmd, &signing)
	return cmd
}

func writeSyncReport(cmd *cobra.Command, report localindex.SyncReport, jsonOutput bool) error {
	if jsonOutput {
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	// The discovered scope counts are reported because they are the difference
	// between "this repository has no team policy" and "this refresh never
	// looked for one": the scan count alone cannot tell an operator which.
	_, err := fmt.Fprintf(cmd.OutOrStdout(),
		"sync repository=%s index=%s generation=%s coverage=%s incomplete=%t scans=%d organizations=%d teams=%d compatibility=%s tasks=%d events=%d\n",
		report.Repository, report.IndexPath, report.ActiveGeneration, report.Coverage.State, report.Incomplete,
		len(report.Scans), len(report.EntityScopes.Organizations), len(report.EntityScopes.Teams),
		report.Compatibility.State, report.Compatibility.TaskCount, report.Compatibility.EventCount)
	return err
}
