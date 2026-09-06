package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/importinterchange"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newInterchangeExportCmd() *cobra.Command {
	opts := indexedReadOptions{timeout: indexedReadTimeout}
	var output string
	var full bool
	var jsonReport bool
	var format string
	var window string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a completeness-qualified Beads JSONL interchange stream",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				if strings.TrimSpace(format) != "" {
					return runProjectedExport(ctx, cmd, store, opts.repoAddr, output, format, window, jsonReport)
				}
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
	cmd.Flags().StringVar(&output, "out", "-", "Output path; '-' or omitted writes stdout")
	cmd.Flags().StringVar(&format, "format", "", "Projected export format: interchange or csv (omitted preserves Beads JSONL)")
	cmd.Flags().StringVar(&window, "window", "", "Optional preserved-source timestamp window FROM..TO (RFC3339; either bound may be empty)")
	cmd.Flags().BoolVar(&full, "full", false, "Also emit namespaced dependency, label, comment, and batch extension records")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "Read-only SQLite index; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the indexed export")
	cmd.Flags().BoolVar(&jsonReport, "json", false, "Write the versioned export report as JSON to stderr")
	return cmd
}

func runProjectedExport(ctx context.Context, cmd *cobra.Command, store indexstore.Store, repository, output, format, window string, jsonReport bool) error {
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "interchange" && format != "csv" {
		return fmt.Errorf("export format must be interchange or csv")
	}
	from, to, err := parseExportWindow(window)
	if err != nil {
		return err
	}
	doc, err := importinterchange.DeriveProjectedExport(ctx, store, importinterchange.ExportOptions{Repository: repository, WindowFrom: from, WindowTo: to})
	if err != nil {
		return err
	}
	if format == "csv" {
		doc = importinterchange.QualifyCSV(doc)
	}
	write := func(w io.Writer) error {
		if format == "csv" {
			return importinterchange.WriteCSV(w, doc)
		}
		return importinterchange.WriteJSON(w, doc)
	}
	if strings.TrimSpace(output) == "" || strings.TrimSpace(output) == "-" {
		if err := write(cmd.OutOrStdout()); err != nil {
			return err
		}
	} else {
		temporary := output + ".tmp"
		file, createErr := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if createErr != nil {
			return createErr
		}
		writeErr := write(file)
		if closeErr := file.Close(); writeErr == nil {
			writeErr = closeErr
		}
		if writeErr != nil {
			_ = os.Remove(temporary)
			return writeErr
		}
		if err := os.Rename(temporary, output); err != nil {
			_ = os.Remove(temporary)
			return err
		}
	}
	manifest := doc.ExportManifest
	if jsonReport {
		return writeJSON(cmd.ErrOrStderr(), manifest)
	}
	_, err = fmt.Fprintf(cmd.ErrOrStderr(), "%s\trepository=%s\tgeneration=%s\tfrontier=%s\tcompleteness=%s\treasons=%s\ttasks=%d\tformat=%s\n",
		manifest.Schema, manifest.Repository, manifest.EvidenceGeneration, manifest.EvidenceFrontierDigest, manifest.Completeness,
		strings.Join(manifest.CompletenessReasons, ","), len(doc.Tasks), format)
	return err
}

func parseExportWindow(value string) (*time.Time, *time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil, nil
	}
	parts := strings.Split(value, "..")
	if len(parts) != 2 || (strings.TrimSpace(parts[0]) == "" && strings.TrimSpace(parts[1]) == "") {
		return nil, nil, fmt.Errorf("export window must be FROM..TO with at least one RFC3339 bound")
	}
	parse := func(raw string) (*time.Time, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, nil
		}
		stamp, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, err
		}
		stamp = stamp.UTC()
		return &stamp, nil
	}
	from, err := parse(parts[0])
	if err != nil {
		return nil, nil, fmt.Errorf("export window from: %w", err)
	}
	to, err := parse(parts[1])
	if err != nil {
		return nil, nil, fmt.Errorf("export window to: %w", err)
	}
	if from != nil && to != nil && from.After(*to) {
		return nil, nil, fmt.Errorf("export window from must not be after to")
	}
	return from, to, nil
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
