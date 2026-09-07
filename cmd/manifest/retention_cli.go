package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	retentionPolicyResultSchema = "manifest.retention-policy-command-result.v1"
	compactionResultSchema      = "manifest.compaction-command-result.v1"
)

func newRetentionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "retention",
		Short: "Publish retention windows and compact the index under a signed record",
		Long: "Retention is signed state the repository owner controls, because a retention\n" +
			"window is the only authority under which retained signed history may be DELETED,\n" +
			"and deletion is the one operation no later correction undoes.\n\n" +
			"A family absent from the window table is kept FOREVER, and a repository with no\n" +
			"policy keeps everything: nothing inherits a default, because inventing a window\n" +
			"for a repository that never asked for one would start deleting history on\n" +
			"nobody's signature.\n\n" +
			"Compaction runs in three deliberate steps -- plan, sign, apply -- and they are\n" +
			"separate commands rather than one flag because they are different acts by\n" +
			"different authorities. `compact --plan` proves a deletion changes no projection.\n" +
			"`compact --sign` publishes the owner-signed record that authorizes it. `compact\n" +
			"--apply` re-proves the record against THIS index and only then removes bytes.",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newRetentionPolicySetCmd(), newRetentionPolicyShowCmd(), newRetentionCompactCmd())
	return cmd
}

func newRetentionPolicySetCmd() *cobra.Command {
	mutation := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{
		Use:   "policy-set <file|->",
		Short: "Publish an owner-signed retention window table",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := readCommandDocument(cmd, args[0])
			if err != nil {
				return err
			}
			var payload protocol.RetentionPolicyV1
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&payload); err != nil {
				return exitError(exitUsage, fmt.Errorf("decode retention policy: %w", err))
			}
			var extra any
			if err := decoder.Decode(&extra); err != io.EOF {
				return exitError(exitUsage, fmt.Errorf("retention policy document must contain one JSON value"))
			}
			payload, err = protocol.CanonicalRetentionPolicyV1(payload)
			if err != nil {
				return exitError(exitUsage, err)
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			event, err := nip34.BuildRetentionPolicyEntityEvent(payload, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
				return err
			}
			params := map[string]any{"repo_addr": payload.Repository, "retention_policy_event": event}
			if strings.TrimSpace(expected) != "" {
				params["expected_event_id"] = strings.TrimSpace(expected)
			}
			command, err := buildAgentCommand("retention-policy-set", mutation, params)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("retention-policy\t%s\t%s\t%d", payload.Repository, event.ID.Hex(), len(payload.Windows))
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: retentionPolicyResultSchema, operation: "retention-policy-set", command: command,
				public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event),
			}, mutation, signer, map[string]any{
				"repository": payload.Repository, "retention_policy_event_id": event.ID.Hex(), "windows": payload.Windows,
			})
		},
	}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current indexed retention policy event ID; omit only for the first revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newRetentionPolicyShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{
		Use:   "policy-show",
		Short: "Display the signed retention windows",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, repo, generation, err := openCustomerIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			var record indexstore.RetentionPolicyRecord
			var found bool
			err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
				var e error
				record, found, e = tx.RetentionPolicy(cmd.Context(), repo, generation)
				return e
			})
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"schema": "manifest.retention-policy-show.v1", "repository": repo, "found": found,
					"retention_policy_event_id": record.EventID, "windows": record.RetentionPolicy.Windows,
					"completeness": record.Completeness,
				})
			}
			if !found {
				// Absence is reported as "kept forever", not as an empty table. An
				// operator who read "no windows" as "nothing is retained" would have
				// it exactly backwards.
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "no signed retention policy: all history is kept forever for %s\n", repo); err != nil {
					return err
				}
				return nil
			}
			if record.Completeness != indexstore.CompletenessComplete {
				return exitError(exitIncomplete, fmt.Errorf("retention policy projection is incomplete"))
			}
			for _, window := range record.RetentionPolicy.Windows {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\tretain=%dd\n", window.Family, window.RetainDays); err != nil {
					return err
				}
			}
			return nil
		},
	}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newRetentionCompactCmd() *cobra.Command {
	opts := indexedReadOptions{timeout: indexVerifyTimeout}
	mutation := defaultMutationOptions()
	var plan, sign, apply bool
	var expectedFrontier string

	cmd := &cobra.Command{
		Use:   "compact",
		Short: "Plan, authorize, and carry out an index compaction",
		Long: "Exactly one of --plan, --sign, or --apply.\n\n" +
			"--plan folds the corpus WITHOUT its candidate events into a throwaway generation\n" +
			"and compares the repository projection byte for byte against the one being\n" +
			"served. It deletes nothing, ever. If the projection would change, it refuses --\n" +
			"while the history it is protecting still exists.\n\n" +
			"--sign publishes an owner-signed compaction record naming exactly what a\n" +
			"successful --plan proved safe. Publishing the record still deletes nothing.\n\n" +
			"--apply re-runs that proof against THIS index and only then removes bytes. The\n" +
			"record says a deletion was authorized; it can never say the deletion is safe\n" +
			"here, because only this corpus can answer that.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			selected := 0
			for _, on := range []bool{plan, sign, apply} {
				if on {
					selected++
				}
			}
			if selected != 1 {
				return exitError(exitUsage, fmt.Errorf("exactly one of --plan, --sign, or --apply is required"))
			}
			// One --relay flag serves both purposes: resolving the policy that
			// re-authorizes the corpus during the fold, and publishing the record.
			// addMutationFlags already owns the name, so the read options borrow the
			// same list rather than registering a second flag that would differ from
			// it silently.
			opts.relays = append([]string(nil), mutation.relays...)
			switch {
			case plan:
				return runCompactionPlan(cmd, &opts, false)
			case sign:
				return runCompactionSign(cmd, &opts, mutation, expectedFrontier)
			default:
				return runCompactionApply(cmd, &opts)
			}
		},
	}
	cmd.Flags().BoolVar(&plan, "plan", false, "Plan and prove a compaction; delete nothing")
	cmd.Flags().BoolVar(&sign, "sign", false, "Publish the owner-signed record authorizing the proved compaction")
	cmd.Flags().BoolVar(&apply, "apply", false, "Re-prove every accepted record against this index, then delete")
	cmd.Flags().StringVar(&expectedFrontier, "expected-frontier-digest", "", "Compaction frontier this plan was built against")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "SQLite index to compact; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the compaction")
	addMutationFlags(cmd, &mutation)
	opts.resolveRelays = true
	return cmd
}

// withCompactionEngine opens the index and builds the folding engine both the
// plan and apply paths need.
func withCompactionEngine(cmd *cobra.Command, opts *indexedReadOptions, fn func(context.Context, indexstore.Store, *indexer.Indexer) error) error {
	return withIndexedStore(cmd, opts, func(ctx context.Context, store indexstore.Store) error {
		engine, err := indexer.New(store, localindex.NewIndexedPolicyAuthorizer(opts.relays, store), nil, indexer.Options{
			Materializer: materializer.Config{
				ProtocolVersion:     localindex.DefaultProtocolVersion,
				MaterializerVersion: localindex.DefaultMaterializerVersion,
			},
		})
		if err != nil {
			return err
		}
		return fn(ctx, store, engine)
	})
}

func runCompactionPlan(cmd *cobra.Command, opts *indexedReadOptions, quiet bool) error {
	return withCompactionEngine(cmd, opts, func(ctx context.Context, _ indexstore.Store, engine *indexer.Indexer) error {
		result, err := engine.CompactRepository(ctx, opts.repoAddr, indexer.CompactionOptions{})
		if err != nil {
			return compactionExit(err)
		}
		if quiet {
			return nil
		}
		return writeCompactionResult(cmd, "plan", result)
	})
}

func runCompactionSign(cmd *cobra.Command, opts *indexedReadOptions, mutation mutationOptions, expectedFrontier string) error {
	var result indexer.CompactionResult
	if err := withCompactionEngine(cmd, opts, func(ctx context.Context, _ indexstore.Store, engine *indexer.Indexer) error {
		// The proof is re-run here rather than trusting a plan from a previous
		// invocation. A record is signed against what is true now, not against
		// what a --plan printed before the corpus moved underneath it.
		var err error
		result, err = engine.CompactRepository(ctx, opts.repoAddr, indexer.CompactionOptions{})
		return compactionExit(err)
	}); err != nil {
		return err
	}
	if len(result.Plan.Candidates) == 0 {
		return exitError(exitUsage, fmt.Errorf("nothing to compact: refusing to sign a record that prunes nothing"))
	}
	record, err := indexer.CompactionRecord(result, time.Now().UTC().Unix())
	if err != nil {
		return exitError(exitUsage, err)
	}
	signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
	if err != nil {
		return err
	}
	operation, err := protocol.BuildCompactionRecordOperation(record, result.Plan.RepositoryPolicy, result.Plan.RepositoryPolicyEventID)
	if err != nil {
		return exitError(exitUsage, err)
	}
	event, err := nip34.BuildManifestOperationEvent(operation, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": record.Repository, "compaction_event": event}
	if trimmed := strings.TrimSpace(expectedFrontier); trimmed != "" {
		params["expected_frontier_digest"] = trimmed
	}
	command, err := buildAgentCommand("retention-compact", mutation, params)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("compaction\t%s\t%s\t%d", record.Repository, event.ID.Hex(), len(record.PrunedEvents))
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: compactionResultSchema, operation: "retention-compact", command: command,
		public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event),
	}, mutation, signer, map[string]any{
		"repository": record.Repository, "compaction_event_id": event.ID.Hex(),
		"pruned_event_count": len(record.PrunedEvents), "projection_digest": record.ProjectionDigest,
	})
}

func runCompactionApply(cmd *cobra.Command, opts *indexedReadOptions) error {
	return withCompactionEngine(cmd, opts, func(ctx context.Context, _ indexstore.Store, engine *indexer.Indexer) error {
		result, err := engine.ApplyCompactionRecords(ctx, opts.repoAddr, indexer.CompactionOptions{})
		if err != nil {
			return compactionExit(err)
		}
		return writeCompactionResult(cmd, "apply", result)
	})
}

// compactionExit maps a refusal onto an exit code an operator can branch on. A
// refusal to delete is not an internal error and must not read like one.
func compactionExit(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, indexer.ErrNoRetentionPolicy), errors.Is(err, indexer.ErrNoCompactionRecord):
		return exitError(exitUsage, err)
	case errors.Is(err, indexer.ErrCompactionUnsafe):
		return exitError(exitHygiene, err)
	default:
		return err
	}
}

func writeCompactionResult(cmd *cobra.Command, phase string, result indexer.CompactionResult) error {
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), map[string]any{
			"schema": "manifest.compaction-result.v1", "phase": phase,
			"repository": result.Plan.Repository, "verified": result.Verified,
			"candidates": len(result.Plan.Candidates), "deleted": result.Deleted,
			"skipped_uncheckpointed": result.Plan.SkippedUncheckpointed,
			"truncated":              result.Plan.Truncated,
			"projection_digest":      result.ProjectionDigest,
			"basis_checkpoints":      result.Plan.BasisCheckpoints,
		})
	}
	// "candidates" and "skipped" are printed separately and always, because an
	// empty plan has two very different causes -- nothing is old enough, or
	// nothing has been checkpointed -- and one number cannot distinguish them.
	if _, err := fmt.Fprintf(cmd.OutOrStdout(),
		"compaction-%s\t%s\tverified=%t\tcandidates=%d\tskipped_uncheckpointed=%d\tdeleted=%d\n",
		phase, result.Plan.Repository, result.Verified,
		len(result.Plan.Candidates), result.Plan.SkippedUncheckpointed, result.Deleted); err != nil {
		return err
	}
	if result.Plan.Truncated > 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(),
			"note\t%d further candidates were left for a later run: one signed record is bounded at %d events\n",
			result.Plan.Truncated, protocol.MaxCompactionPrunedEvents); err != nil {
			return err
		}
	}
	return nil
}
