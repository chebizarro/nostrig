package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

// backupTimeout bounds a whole archive or restore. It is generous compared to a
// read command because both walk the entire corpus.
const backupTimeout = 30 * time.Minute

func newBackupCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Archive canonical Manifest history",
		Long: "Backups archive retained signed events and their per-relay coverage evidence.\n" +
			"They never contain projections: projections are disposable and are re-derived\n" +
			"by `manifest restore` from the same signed events a relay would have served.",
	}
	cmd.AddCommand(newBackupCreateCmd())
	return cmd
}

func newBackupCreateCmd() *cobra.Command {
	var output string
	var repoAddr string
	var indexPath string
	var relays []string
	var refresh bool
	var chunkBytes int
	var chunkEvents int
	var pageSize int
	var maxEvents int
	var timeout time.Duration
	var jsonOutput bool
	var allowIncomplete bool

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Stream a canonical-history archive from the verified local index",
		Long: "The archive is read from the verified local index, which is the only source that\n" +
			"holds both the retained signed bytes and the record of which relay served each\n" +
			"one. Pass --refresh to scan the named relays first so the archive is taken from\n" +
			"an index that is current; a relay that cannot be reached leaves its\n" +
			"incompleteness in the coverage evidence the archive then declares.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(output) == "" {
				return exitError(exitUsage, fmt.Errorf("--out is required"))
			}
			resolved, err := resolveWorkspaceFlags(cmd, workspaceFlagValues{
				repositoryAddr: repoAddr, relays: relays, indexPath: indexPath,
			}, false)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if strings.TrimSpace(resolved.RepositoryAddr) == "" {
				return exitError(exitUsage, fmt.Errorf("repository address is required; use --repo-addr or initialize a workspace"))
			}
			if strings.TrimSpace(resolved.IndexPath) == "" {
				return exitError(exitIncomplete, fmt.Errorf("index path is required; use --index-db or initialize a workspace"))
			}
			if refresh && len(resolved.Relays) == 0 {
				return exitError(exitUsage, fmt.Errorf("--refresh needs at least one relay; use --relay or initialize a workspace"))
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()

			// A refresh writes to the index, so it takes the maintainer lock the
			// other index-writing commands take. A plain archive is a read and
			// deliberately does not: taking a write lock to copy history would stop
			// a running daemon from doing its job during a backup.
			if refresh {
				lock, lockErr := acquireInstanceLock(indexMaintainerLockPath(resolved))
				if lockErr != nil {
					return lockErr
				}
				defer lock.Close()
			}
			store, err := openBackupStore(ctx, resolved.IndexPath, refresh)
			if err != nil {
				return err
			}
			defer store.Close()

			// The budget is checked before any work: before a refresh, before the
			// corpus is scanned, and before the archive file is created. A refusal
			// therefore leaves nothing half-done -- no partial archive, no partial
			// refresh, nothing to clean up.
			if err := checkAbuseBudget(cmd, ctx, store, resolved.RepositoryAddr, protocol.AbuseOpBackupCreate); err != nil {
				return err
			}
			if refresh {
				if err := refreshBeforeBackup(ctx, cmd, resolved, store, maxEvents); err != nil {
					return err
				}
			}

			report, err := writeArchive(ctx, cmd, store, resolved, output, backup.Options{
				ChunkBytes: chunkBytes, ChunkEvents: chunkEvents, PageSize: pageSize,
				ExpectedRelays:  resolved.Relays,
				ProtocolVersion: localindex.DefaultProtocolVersion, MaterializerVersion: localindex.DefaultMaterializerVersion,
			})
			if err != nil {
				return err
			}
			if err := writeBackupReport(cmd, report, output, jsonOutput); err != nil {
				return err
			}
			if report.Completeness != indexstore.CompletenessComplete && !allowIncomplete {
				// The archive is written either way: an operator who needs the bytes
				// still gets them. The exit code is what stops an automated backup
				// job from recording a bounded_incomplete archive as a clean success.
				return exitError(exitIncomplete, fmt.Errorf("%w: archive completeness=%s reasons=%s",
					indexstore.ErrHistoryIncomplete, report.Completeness, strings.Join(report.CompletenessReasons, ",")))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&output, "out", "", "Archive path to write ('-' is not accepted: an archive is verified by rereading it)")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (30617:<owner>:<repo-id>)")
	cmd.Flags().StringVar(&indexPath, "index-db", "", "Verified SQLite index to archive; falls back to environment and workspace")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) this archive claims to cover (repeatable); a named relay that contributed nothing is declared as a gap")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Scan the named relays into the index before archiving")
	cmd.Flags().IntVar(&chunkBytes, "chunk-bytes", backup.DefaultChunkBytes, "Maximum archive chunk payload size")
	cmd.Flags().IntVar(&chunkEvents, "chunk-events", backup.DefaultChunkEvents, "Maximum events per archive chunk")
	cmd.Flags().IntVar(&pageSize, "page-size", backup.DefaultPageSize, "Events read per index page")
	cmd.Flags().IntVar(&maxEvents, "max-events", localindex.DefaultMaxEvents, "Maximum verified events accepted per relay stream during --refresh")
	cmd.Flags().DurationVar(&timeout, "timeout", backupTimeout, "Bound for the whole archive")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit the archive report as JSON")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Exit zero for an archive that declares coverage gaps")
	return cmd
}

func newRestoreCmd() *cobra.Command {
	var archivePath string
	var target string
	var relays []string
	var repoAddr string
	var timeout time.Duration
	var jsonOutput bool
	var allowIncomplete bool

	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Reconstruct a workspace from a canonical-history archive",
		Long: "Restore replays the archive's signed events through the ordinary verification\n" +
			"and authorization path and drives the ordinary materializer, so the projections\n" +
			"it produces are re-derived rather than copied. It refuses a tampered archive and\n" +
			"refuses a target index that already holds history.\n\n" +
			"No relay is required: an archive that captured repository policy authorizes its\n" +
			"own replay. Pass --relay to let policy revisions the archive did not capture\n" +
			"resolve from the team's relays.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(archivePath) == "" {
				return exitError(exitUsage, fmt.Errorf("--archive is required"))
			}
			if strings.TrimSpace(target) == "" {
				return exitError(exitUsage, fmt.Errorf("--to is required and must name a fresh index directory"))
			}
			indexPath, err := prepareRestoreTarget(target)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()

			handle, err := os.Open(archivePath)
			if err != nil {
				return exitError(exitUsage, fmt.Errorf("open archive: %w", err))
			}
			defer handle.Close()

			store, err := indexsqlite.Open(ctx, indexPath, indexsqlite.Options{})
			if err != nil {
				return fmt.Errorf("open restore index: %w", err)
			}
			defer store.Close()

			report, err := backup.Restore(ctx, handle, backup.RestoreDependencies{
				Store:      store,
				Authorizer: restoreAuthorizerFactory(store, relays),
			}, backup.RestoreOptions{
				Repository: repoAddr, MaxEvents: localindex.DefaultMaxEvents,
				ProtocolVersion: localindex.DefaultProtocolVersion, MaterializerVersion: localindex.DefaultMaterializerVersion,
			})
			if err != nil {
				if errors.Is(err, backup.ErrArchiveIntegrity) || errors.Is(err, backup.ErrArchiveTruncated) || errors.Is(err, backup.ErrArchiveSchema) {
					return exitError(exitUsage, err)
				}
				if errors.Is(err, backup.ErrIndexNotEmpty) || errors.Is(err, backup.ErrRepositoryMismatch) {
					return exitError(exitUsage, err)
				}
				return err
			}
			if err := writeRestoreReport(cmd, report, indexPath, jsonOutput); err != nil {
				return err
			}
			if report.Completeness != indexstore.CompletenessComplete && !allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("%w: restore completeness=%s reasons=%s",
					indexstore.ErrHistoryIncomplete, report.Completeness, strings.Join(report.CompletenessReasons, ",")))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&archivePath, "archive", "", "Archive written by `manifest backup create`")
	cmd.Flags().StringVar(&target, "to", "", "Fresh directory to reconstruct into; the index is written to <to>/index.db")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to resolve policy revisions the archive did not capture (repeatable)")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Require the archive to hold this exact repository address")
	cmd.Flags().DurationVar(&timeout, "timeout", backupTimeout, "Bound for the whole restore")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit the restore report as JSON")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Exit zero for a restore that inherited coverage gaps")
	return cmd
}

// restoreAuthorizerFactory resolves policy from the archive first and from the
// named relays only for revisions the archive did not capture.
func restoreAuthorizerFactory(store indexstore.Store, relays []string) backup.AuthorizerFactory {
	return func(_ backup.Header, records []backup.AuthorityRecord) (indexer.Authorizer, error) {
		var fallback coordination.PolicyEventFetcher
		loaderRelays := []string{backup.ArchiveRelay}
		if len(relays) != 0 {
			fallback = nip34.NewClient()
			loaderRelays = relays
		}
		fetcher, err := backup.NewArchivePolicyFetcher(records, fallback, relays)
		if err != nil {
			return nil, err
		}
		return localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, loaderRelays, store), nil
	}
}

func openBackupStore(ctx context.Context, path string, writable bool) (*indexsqlite.Store, error) {
	if writable {
		store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
		if err != nil {
			return nil, fmt.Errorf("open index for refresh: %w", err)
		}
		return store, nil
	}
	store, err := indexsqlite.OpenReadOnly(ctx, path, indexsqlite.Options{})
	if err != nil {
		return nil, exitError(exitIncomplete, fmt.Errorf("open index for archive: %w", err))
	}
	return store, nil
}

// refreshBeforeBackup scans the team's relays into the index. It allows an
// incomplete refresh on purpose: a relay outage must leave a declared gap in the
// archive rather than prevent a backup from being taken at all.
func refreshBeforeBackup(ctx context.Context, cmd *cobra.Command, resolved workspace.Resolved, store *indexsqlite.Store, maxEvents int) error {
	features := store.Features()
	report, err := localindex.Refresh(ctx, localindex.Config{
		Repository: resolved.RepositoryAddr, Relays: resolved.Relays, IndexPath: resolved.IndexPath,
		MaxEvents: maxEvents, AllowIncomplete: true,
	}, localindex.Dependencies{
		Store: store, Relay: newGatedRelaySource(newSyncRelaySource()),
		Authorizer:    newSyncAuthorizer(resolved.Relays, store),
		FTS5Available: features.FTS5Available, FTS5Enabled: features.FTS5Enabled,
	})
	if err != nil && !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		return err
	}
	_, printErr := fmt.Fprintf(cmd.ErrOrStderr(),
		"refresh\trepository=%s\tgeneration=%s\tcoverage=%s\tincomplete=%t\tscans=%d\n",
		report.Repository, report.ActiveGeneration, report.Coverage.State, report.Incomplete, len(report.Scans))
	return printErr
}

// writeArchive streams into a temporary file and renames it into place, so an
// interrupted backup never leaves a truncated archive under the name an
// operator will later trust.
func writeArchive(ctx context.Context, cmd *cobra.Command, store indexstore.Store, resolved workspace.Resolved, output string, options backup.Options) (backup.CreateReport, error) {
	var authority coordination.RepositoryPolicyResolver
	if len(resolved.Relays) != 0 {
		authority = coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Relays: resolved.Relays})
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return backup.CreateReport{}, err
	}
	temporary := output + ".partial"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return backup.CreateReport{}, err
	}
	report, createErr := backup.Create(ctx, backup.Source{
		Store: store, Repository: resolved.RepositoryAddr, Authority: authority,
	}, file, options)
	closeErr := file.Close()
	if createErr == nil {
		createErr = closeErr
	}
	if createErr != nil {
		_ = os.Remove(temporary)
		return backup.CreateReport{}, createErr
	}
	if err := os.Rename(temporary, output); err != nil {
		_ = os.Remove(temporary)
		return backup.CreateReport{}, err
	}
	return report, nil
}

// prepareRestoreTarget refuses anything but an empty or absent directory. A
// reconstruction that landed beside an existing index would be a merge nobody
// asked for.
func prepareRestoreTarget(target string) (string, error) {
	absolute, err := filepath.Abs(strings.TrimSpace(target))
	if err != nil {
		return "", exitError(exitUsage, err)
	}
	entries, err := os.ReadDir(absolute)
	switch {
	case err == nil:
		if len(entries) != 0 {
			return "", exitError(exitUsage, fmt.Errorf("%w: %s is not empty", backup.ErrIndexNotEmpty, absolute))
		}
	case os.IsNotExist(err):
		if err := os.MkdirAll(absolute, 0o755); err != nil {
			return "", err
		}
	default:
		return "", exitError(exitUsage, err)
	}
	return filepath.Join(absolute, "index.db"), nil
}

func writeBackupReport(cmd *cobra.Command, report backup.CreateReport, output string, jsonOutput bool) error {
	if jsonOutput {
		return writeJSON(cmd.OutOrStdout(), report)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(),
		"%s\trepository=%s\tout=%s\tevents=%d\tobservations=%d\tpolicy=%d\tchunks=%d\tbytes=%d\tsha256=%s\tfrontier=%s\tcompleteness=%s\n",
		report.Schema, report.Repository, output, report.EventCount, report.ObservationCount,
		report.AuthorityRecordCount, report.ChunkCount, report.ArchiveBytes, report.ArchiveDigest,
		report.Header.Frontier.CorpusDigest, report.Completeness); err != nil {
		return err
	}
	for _, contribution := range report.Header.Contributions {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"contribution\trelay=%s\tevents=%d\texclusive=%d\tstreams=%s\n",
			contribution.Relay, contribution.EventCount, contribution.ExclusiveEventCount,
			strings.Join(contribution.Streams, ",")); err != nil {
			return err
		}
	}
	// Printed only for a repository that was actually compacted. An operator
	// backing up an ordinary workspace should not have to read a line telling
	// them nothing was deleted, and one backing up a compacted workspace must
	// not have to decode the archive to find out that something was.
	if report.Compaction.Compacted() {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"compaction\trecords=%d\tpruned=%d\tseed_bases=%d\n",
			report.Compaction.RecordCount, report.Compaction.PrunedEventCount,
			report.Compaction.SeedBasisCount); err != nil {
			return err
		}
	}
	return writeDeclaredGaps(cmd, report.DeclaredGaps)
}

func writeRestoreReport(cmd *cobra.Command, report backup.RestoreReport, indexPath string, jsonOutput bool) error {
	if jsonOutput {
		return writeJSON(cmd.OutOrStdout(), report)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(),
		"%s\trepository=%s\tindex=%s\tevents=%d\tgeneration=%s\tfrontier_match=%t\tprojection_match=%t\tcoverage=%s\tcompleteness=%s\n",
		report.Schema, report.Repository, indexPath, report.EventCount, report.ActiveGeneration,
		report.FrontierMatches, report.ProjectionMatches, report.Coverage.State, report.Completeness); err != nil {
		return err
	}
	for relay, count := range report.Contributions {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "contribution\trelay=%s\tobservations=%d\n", relay, count); err != nil {
			return err
		}
	}
	if report.CompactionRecords != 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"compaction\trecords=%d\tpruned=%d\tseed_bases_installed=%d\tseed_bases_rederived=%d\n",
			report.CompactionRecords, report.PrunedEvents,
			report.SeedBasesInstalled, report.SeedBasesRederived); err != nil {
			return err
		}
	}
	if len(report.UnresolvedEvents) != 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "unresolved\tevents=%d\n", len(report.UnresolvedEvents)); err != nil {
			return err
		}
	}
	return writeDeclaredGaps(cmd, report.InheritedGaps)
}

func writeDeclaredGaps(cmd *cobra.Command, gaps []backup.DeclaredGap) error {
	for _, gap := range gaps {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"gap\tkind=%s\trelay=%s\tstream=%s\treason=%s\tdetail=%s\n",
			gap.Kind, gap.Relay, gap.Stream, gap.Reason, gap.Detail); err != nil {
			return err
		}
	}
	return nil
}
