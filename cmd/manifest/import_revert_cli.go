package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newImportRevertCmd() *cobra.Command {
	indexed := indexedReadOptions{timeout: indexedReadTimeout}
	mutation := defaultMutationOptions()
	var policy, policyEventID string
	cmd := &cobra.Command{
		Use: "revert <batch-id>", Short: "Plan and apply signed merge-aware compensation for one import batch", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			if mutation.noWait {
				return exitError(exitUsage, fmt.Errorf("--no-wait is not supported for reverts"))
			}
			batchID := strings.TrimSpace(args[0])
			if batchID == "" || strings.TrimSpace(indexed.repoAddr) == "" || strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("batch-id, --repo-addr, --policy, and --policy-event-id are required"))
			}
			return withIndexedStore(cmd, &indexed, func(ctx context.Context, store indexstore.Store) error {
				plan, err := beads.PlanRevert(ctx, store, beads.RevertRequest{Repository: indexed.repoAddr, BatchID: batchID, Policy: policy, PolicyEventID: policyEventID})
				if err != nil {
					return err
				}
				client, err := newInterchangeClient(cmd, mutation, policy, policyEventID)
				if err != nil {
					return err
				}
				report, executeErr := beads.ExecuteRevert(ctx, plan, client, mutation.dryRun)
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
					return exitError(exitIncomplete, fmt.Errorf("revert preflight failed"))
				}
				if report.Counts.Rejected != 0 {
					return exitError(exitRejected, fmt.Errorf("revert completed with rejected records"))
				}
				if !report.Executable {
					return exitError(exitIncomplete, fmt.Errorf("revert preflight failed"))
				}
				if report.Counts.Conflicts != 0 {
					return exitError(exitConflict, fmt.Errorf("revert completed with conflicts"))
				}
				if report.Counts.NonReversible != 0 {
					return exitError(exitRejected, fmt.Errorf("revert contains non-reversible records"))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&indexed.repoAddr, "repo-addr", indexed.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&indexed.indexDB, "index-db", indexed.indexDB, "Read-only SQLite index used for revert planning; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&indexed.timeout, "index-timeout", indexed.timeout, "Bound for authoritative revert planning")
	cmd.Flags().StringVar(&policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	addMutationFlags(cmd, &mutation)
	return cmd
}
