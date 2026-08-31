package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newInterchangeExportCmd() *cobra.Command {
	opts := indexedReadOptions{
		indexDB:  strings.TrimSpace(envutil.Get("MANIFEST_INDEX_DB")),
		repoAddr: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")),
		timeout:  indexedReadTimeout,
	}
	var output string
	var full bool
	var jsonReport bool
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a completeness-qualified Beads JSONL interchange stream",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withIndexedStore(cmd, opts, func(ctx context.Context, store indexstore.Store) error {
				source := beads.IndexExportSource{Store: store}
				exportOptions := beads.ExportOptions{Repository: opts.repoAddr, Full: full}
				var report beads.ExportReport
				var err error
				if strings.TrimSpace(output) == "" || strings.TrimSpace(output) == "-" {
					report, err = beads.Export(ctx, source, cmd.OutOrStdout(), exportOptions)
				} else {
					report, err = beads.ExportFile(ctx, source, output, exportOptions)
				}
				if err != nil {
					return err
				}
				if jsonReport {
					return writeJSON(cmd.ErrOrStderr(), report)
				}
				return writeInterchangeExportText(cmd, report)
			})
		},
	}
	cmd.Flags().StringVar(&output, "out", "-", "Output JSONL path; '-' or omitted writes stdout")
	cmd.Flags().BoolVar(&full, "full", false, "Also emit namespaced dependency, label, comment, and batch extension records")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "Read-only SQLite index; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the indexed export")
	cmd.Flags().BoolVar(&jsonReport, "json", false, "Write the versioned export report as JSON to stderr")
	return cmd
}

func writeInterchangeExportText(cmd *cobra.Command, report beads.ExportReport) error {
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(),
		"%s\trepository=%s\tgeneration=%s\tfull=%t\toutput=%s\trecords=%d\tissues=%d\tdependencies=%d\tlabels=%d\tcomments=%d\tmemories=%d\tbatches=%d\thistory=%d\tbytes=%d\tsha256=%s\tauthoritative=%t\n",
		report.Schema, report.Repository, report.Evidence.ActiveGeneration, report.Full, report.Output,
		report.RecordCount, report.IssueCount, report.DependencyCount, report.LabelCount, report.CommentCount,
		report.MemoryCount, report.BatchCount, report.HistoryCount, report.ByteCount, report.SHA256, report.Evidence.Authoritative); err != nil {
		return err
	}
	diagnostics := append([]beads.ExportDiagnostic(nil), report.Diagnostics...)
	sort.Slice(diagnostics, func(i, j int) bool {
		if diagnostics[i].Code != diagnostics[j].Code {
			return diagnostics[i].Code < diagnostics[j].Code
		}
		return diagnostics[i].Message < diagnostics[j].Message
	})
	for _, diagnostic := range diagnostics {
		if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "diagnostic\tcode=%s\tmessage=%s\n", diagnostic.Code, diagnostic.Message); err != nil {
			return err
		}
	}
	return nil
}
