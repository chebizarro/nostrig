package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/importbatch"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// newImportReverseCmd is the batch-core reversal: the same signed merge-aware
// compensation as `import revert`, executed in reverse dependency order of the
// batch's own imported references, with every item-wise refusal citing the
// interfering event IDs.
func newImportReverseCmd() *cobra.Command {
	indexed := indexedReadOptions{timeout: indexedReadTimeout}
	mutation := defaultMutationOptions()
	var policy, policyEventID string
	cmd := &cobra.Command{
		Use: "reverse <batch-id>", Short: "Reverse one import batch through ordered signed inverse operations", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			if mutation.noWait {
				return exitError(exitUsage, fmt.Errorf("--no-wait is not supported for reversals"))
			}
			batchID := strings.TrimSpace(args[0])
			if batchID == "" || strings.TrimSpace(indexed.repoAddr) == "" || strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("batch-id, --repo-addr, --policy, and --policy-event-id are required"))
			}
			return withIndexedStore(cmd, &indexed, func(ctx context.Context, store indexstore.Store) error {
				plan, err := importbatch.PlanReversal(ctx, store, importbatch.ReversalRequest{Repository: indexed.repoAddr,
					BatchID: batchID, Policy: policy, PolicyEventID: policyEventID})
				if err != nil {
					return err
				}
				client, err := newInterchangeClient(cmd, mutation, policy, policyEventID)
				if err != nil {
					return err
				}
				report, executeErr := importbatch.ExecuteReversal(ctx, plan, client, mutation.dryRun)
				if writeErr := writeJSON(cmd.OutOrStdout(), report); writeErr != nil {
					return writeErr
				}
				if executeErr != nil {
					return executeErr
				}
				// A coordinator refusal is a rejection even though it also
				// stops the batch from being executable; only a plan that
				// never passed local validation is incomplete.
				if !plan.Plan.Executable {
					return exitError(exitIncomplete, fmt.Errorf("reversal preflight failed"))
				}
				if report.Report.Counts.Rejected != 0 {
					return exitError(exitRejected, fmt.Errorf("reversal completed with rejected records"))
				}
				if !report.Report.Executable {
					return exitError(exitIncomplete, fmt.Errorf("reversal preflight failed"))
				}
				if report.Report.Counts.Conflicts != 0 {
					return exitError(exitConflict, fmt.Errorf("reversal refused conflicted records item-wise"))
				}
				if report.Report.Counts.NonReversible != 0 {
					return exitError(exitRejected, fmt.Errorf("reversal contains non-reversible records"))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&indexed.repoAddr, "repo-addr", indexed.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&indexed.indexDB, "index-db", indexed.indexDB, "Read-only SQLite index used for reversal planning; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&indexed.timeout, "index-timeout", indexed.timeout, "Bound for authoritative reversal planning")
	cmd.Flags().StringVar(&policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	addMutationFlags(cmd, &mutation)
	return cmd
}
