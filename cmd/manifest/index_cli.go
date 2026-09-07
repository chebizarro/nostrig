package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// indexVerifyTimeout bounds a deep verification. It walks the whole corpus, so
// it is generous like the backup timeout rather than like a read.
const indexVerifyTimeout = 30 * time.Minute

func newIndexCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "index",
		Short: "Inspect and verify the local projection index",
		Long: "Projections are disposable: they are re-derived from retained signed events.\n" +
			"These commands report whether what the index serves is what the corpus produces.",
	}
	cmd.AddCommand(newIndexVerifyCmd())
	return cmd
}

func newIndexVerifyCmd() *cobra.Command {
	opts := indexedReadOptions{timeout: indexVerifyTimeout}
	var deep bool
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Report drift between the served projections and the retained corpus",
		Long: "Without --deep this reports the index's own qualification of its coverage.\n\n" +
			"With --deep it independently re-folds every retained event into a throwaway\n" +
			"generation and compares, naming each projection that disagrees with expected and\n" +
			"actual values. Drift exits non-zero. A deep verification is as expensive as a\n" +
			"rebuild, so it spends the repository's signed abuse budget for index-verify-deep.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !deep {
				return runIndexShallowVerify(cmd, &opts, jsonOutput)
			}
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				// The budget is spent before the corpus is walked, so a refusal
				// costs nothing and leaves nothing behind.
				if err := checkAbuseBudget(cmd, ctx, store, opts.repoAddr, protocol.AbuseOpIndexVerifyDeep); err != nil {
					return err
				}
				engine, err := indexer.New(store, localindex.NewIndexedPolicyAuthorizer(opts.relays, store), nil, indexer.Options{
					Materializer: materializer.Config{
						ProtocolVersion:     localindex.DefaultProtocolVersion,
						MaterializerVersion: localindex.DefaultMaterializerVersion,
					},
				})
				if err != nil {
					return err
				}
				report, err := engine.VerifyRepository(ctx, opts.repoAddr)
				if err != nil {
					return err
				}
				if err := writeIndexVerifyReport(cmd, report, jsonOutput); err != nil {
					return err
				}
				if !report.Clean() {
					// Drift is a defect, not a warning: the index is serving rows the
					// corpus does not produce.
					return exitError(exitHygiene, fmt.Errorf(
						"index drift: %d projection(s) disagree with the retained corpus", len(report.Drift)))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&deep, "deep", false, "Independently re-fold the corpus and compare against the served index")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit the verification report as JSON")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "SQLite index to verify; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().StringSliceVar(&opts.relays, "relay", nil, "Relay websocket URL(s) used to resolve policy during re-authorization")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the verification")
	opts.resolveRelays = true
	return cmd
}

// runIndexShallowVerify reports the index's own coverage qualification without
// re-folding anything. It is the cheap question: does the index believe it has
// complete evidence?
func runIndexShallowVerify(cmd *cobra.Command, opts *indexedReadOptions, jsonOutput bool) error {
	return withIndexedStore(cmd, opts, func(ctx context.Context, store indexstore.Store) error {
		var coverage []indexstore.Coverage
		var gaps []indexstore.CoverageGap
		var generation string
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			var found bool
			var err error
			generation, found, err = tx.ActiveGeneration(ctx, opts.repoAddr)
			if err != nil {
				return err
			}
			if !found {
				generation = ""
			}
			coverage, err = tx.Coverage(ctx, opts.repoAddr)
			if err != nil {
				return err
			}
			gaps, err = tx.OpenGaps(ctx, opts.repoAddr)
			return err
		}); err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(coverage, gaps)
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), map[string]any{
				"schema": "manifest.index-verify.v1", "repository": opts.repoAddr,
				"active_generation": generation, "coverage": state, "reason": reason,
				"open_gaps": len(gaps), "relays": len(coverage), "deep": false,
			})
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"index\trepository=%s\tgeneration=%s\tcoverage=%s\treason=%s\topen_gaps=%d\trelays=%d\n",
			opts.repoAddr, generation, state, reason, len(gaps), len(coverage)); err != nil {
			return err
		}
		if state != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("%w: coverage=%s reason=%s",
				indexstore.ErrHistoryIncomplete, state, reason))
		}
		return nil
	})
}

func writeIndexVerifyReport(cmd *cobra.Command, report indexer.DeepVerificationReport, jsonOutput bool) error {
	if jsonOutput {
		return writeJSON(cmd.OutOrStdout(), report)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(),
		"%s\trepository=%s\tgeneration=%s\tevents=%d\ttasks=%d\tdrift=%d\tclean=%t\n",
		report.Schema, report.Repository, report.ActiveGeneration,
		report.EventCount, report.TaskCount, len(report.Drift), report.Clean()); err != nil {
		return err
	}
	for _, drift := range report.Drift {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"drift\tfamily=%s\tkey=%s\texpected=%s\tactual=%s\tdetail=%s\n",
			drift.Family, drift.Key, drift.Expected, drift.Actual, drift.Detail); err != nil {
			return err
		}
	}
	// A clean report states its own scope: the families it compared, and the
	// ones it re-derived without comparing record by record.
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "compared\tfamilies=%s\n",
		strings.Join(report.FamiliesCompared, ",")); err != nil {
		return err
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "not-compared\tfamilies=%s\n",
		strings.Join(indexer.DeepVerifyUncoveredFamilies(), ","))
	return err
}
