package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/importbatch"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newImportStatusCmd() *cobra.Command {
	opts := indexedReadOptions{timeout: indexedReadTimeout}
	cmd := &cobra.Command{
		Use: "status <batch-id>", Short: "Derive one import batch manifest purely from canonical history", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			batchID := strings.TrimSpace(args[0])
			if batchID == "" {
				return exitError(exitUsage, fmt.Errorf("batch-id is required"))
			}
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				manifest, err := importbatch.DeriveManifest(ctx, store, opts.repoAddr, batchID)
				if err != nil {
					return err
				}
				return writeJSON(cmd.OutOrStdout(), manifest)
			})
		},
	}
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "Read-only SQLite index; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the indexed manifest derivation")
	return cmd
}
