package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/importbatch"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newBeadsInterchangeImportCmd() *cobra.Command {
	indexed := indexedReadOptions{timeout: indexedReadTimeout}
	mutation := defaultMutationOptions()
	var policy, policyEventID, owner, journalPath string
	var deduplicateByTitle bool
	cmd := &cobra.Command{
		Use: "beads [file-or-stdin]", Short: "Stream and import a Beads interchange file through signed ContextVM mutations", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			if mutation.noWait {
				return exitError(exitUsage, fmt.Errorf("--no-wait is not supported for imports"))
			}
			if strings.TrimSpace(indexed.repoAddr) == "" || strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
			}
			if strings.TrimSpace(owner) == "" {
				parts := strings.SplitN(indexed.repoAddr, ":", 3)
				if len(parts) != 3 {
					return exitError(exitUsage, fmt.Errorf("--owner is required when repository author cannot be derived"))
				}
				owner = strings.ToLower(parts[1])
			}
			sourceName := "-"
			if len(args) == 1 {
				sourceName = strings.TrimSpace(args[0])
			}
			reader, closeReader, err := openInterchangeInput(cmd, sourceName)
			if err != nil {
				return err
			}
			defer closeReader()
			scanned, err := beads.ScanImport(cmd.Context(), reader, sourceName, beads.DefaultInterchangeLimits())
			if err != nil {
				return err
			}
			defer scanned.Close()
			return withIndexedStore(cmd, &indexed, func(ctx context.Context, store indexstore.Store) error {
				plan, err := beads.PlanImport(ctx, beads.IndexExportSource{Store: store}, scanned, beads.ImportPlanOptions{
					Repository: indexed.repoAddr, Policy: policy, PolicyEventID: policyEventID, Owner: owner,
					DeduplicateByTitle: deduplicateByTitle, Limits: beads.DefaultInterchangeLimits(), Now: func() time.Time { return time.Now().UTC() },
				})
				if err != nil {
					return err
				}
				client, err := newInterchangeClient(cmd, mutation, policy, policyEventID)
				if err != nil {
					return err
				}
				var executor beads.ImportExecutor = client
				if strings.TrimSpace(journalPath) != "" {
					journal, journalErr := importbatch.OpenJournal(strings.TrimSpace(journalPath), indexed.repoAddr, plan.BatchID)
					if journalErr != nil {
						return journalErr
					}
					defer journal.Close()
					executor = &importbatch.JournaledExecutor{Inner: client, Journal: journal}
				}
				report, executeErr := beads.ExecuteImport(ctx, plan, executor, mutation.dryRun)
				if writeErr := writeJSON(cmd.OutOrStdout(), report); writeErr != nil {
					return writeErr
				}
				if executeErr != nil {
					return executeErr
				}
				// A coordinator refusal is a rejection even though it also
				// stops the batch from being executable; only a plan that
				// never passed local validation is incomplete.
				if !plan.Executable {
					return exitError(exitIncomplete, fmt.Errorf("import preflight failed"))
				}
				if report.Counts.Rejected != 0 || report.Counts.Blocked != 0 {
					return exitError(exitRejected, fmt.Errorf("import completed with rejected or blocked records"))
				}
				if !report.Executable {
					return exitError(exitIncomplete, fmt.Errorf("import preflight failed"))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&deduplicateByTitle, "deduplicate-by-title", false, "Map a source issue to exactly one current task with the same normalized title")
	cmd.Flags().StringVar(&indexed.repoAddr, "repo-addr", indexed.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&indexed.indexDB, "index-db", indexed.indexDB, "Read-only SQLite index used for preflight; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&indexed.timeout, "index-timeout", indexed.timeout, "Bound for indexed preflight reads")
	cmd.Flags().StringVar(&policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	cmd.Flags().StringVar(&owner, "owner", "", "Repository memory owner; defaults to repository coordinate author")
	cmd.Flags().StringVar(&journalPath, "journal", "", "Operational resume journal path; a re-run of an interrupted import applies exactly the missing remainder")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newImportListBatchesCmd() *cobra.Command {
	opts := indexedReadOptions{timeout: indexedReadTimeout}
	cmd := &cobra.Command{Use: "list-batches", Short: "List immutable accepted import-operation provenance", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				report, err := beads.ListImportBatches(ctx, store, opts.repoAddr)
				if err != nil {
					return err
				}
				return writeJSON(cmd.OutOrStdout(), report)
			})
		},
	}
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "Read-only SQLite index; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the indexed batch query")
	return cmd
}

func openInterchangeInput(cmd *cobra.Command, name string) (io.Reader, func(), error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(name) == "-" {
		return cmd.InOrStdin(), func() {}, nil
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, func() {}, err
	}
	return file, func() { _ = file.Close() }, nil
}
