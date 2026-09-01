package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// newExportCmd streams the Beads interchange projection.
//
// Export is the deliberate streaming exception to the bd output contract:
// stdout carries JSONL in both modes, because a JSONL stream is the interchange
// format and wrapping it in an envelope would make it unusable. The report goes
// to stderr so stdout stays a clean stream.
func newExportCmd(options *globalOptions) *cobra.Command {
	var output string
	var full bool
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export the Beads interchange projection as JSONL",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			source := beads.IndexExportSource{Store: store}
			exportOptions := beads.ExportOptions{Repository: config.RepositoryAddr, Full: full}

			var report beads.ExportReport
			var err error
			if target := strings.TrimSpace(output); target == "" || target == "-" {
				// Spooled first so a mid-stream failure cannot leave a
				// truncated JSONL stream on stdout.
				transaction := cliapp.NewOutputTransaction(0, "")
				defer transaction.Close()
				if report, err = beads.Export(ctx, source, transaction, exportOptions); err != nil {
					return err
				}
				if err = transaction.CommitTo(ctx, cmd.OutOrStdout()); err != nil {
					return err
				}
			} else if report, err = beads.ExportFile(ctx, source, target, exportOptions); err != nil {
				return err
			}
			return writeExportReport(cmd, options, report)
		})
	}
	cmd.Flags().StringVar(&output, "out", "-", "Output JSONL path; '-' or omitted writes stdout")
	cmd.Flags().BoolVar(&full, "full", false, "Also emit dependency, label, comment, and batch extension records")
	return cmd
}

func writeExportReport(cmd *cobra.Command, options *globalOptions, report beads.ExportReport) error {
	stderr := cmd.ErrOrStderr()
	if options.json {
		encoder := json.NewEncoder(stderr)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(report)
	}
	_, err := fmt.Fprintf(stderr,
		"export\trepository=%s\tgeneration=%s\trecords=%d\tissues=%d\tbytes=%d\tsha256=%s\tauthoritative=%t\n",
		report.Repository, report.Evidence.ActiveGeneration, report.RecordCount,
		report.IssueCount, report.ByteCount, report.SHA256, report.Evidence.Authoritative)
	return err
}

// newImportCmd imports a Beads interchange file through signed mutations.
//
// Import is a batch of signed per-operation mutations, not a transaction. A
// partial failure is reported with completed and rejected counts rather than
// implying a rollback that never happened.
func newImportCmd(options *globalOptions) *cobra.Command {
	var policy, policyEventID, owner string
	var deduplicateByTitle bool
	cmd := &cobra.Command{
		Use:   "import [file]",
		Short: "Import a Beads interchange file through signed mutations",
		Args:  bdArgs(cobra.MaximumNArgs(1)),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		if options.noWait {
			return bdcompat.UsageError("import", "no_wait_unsupported",
				fmt.Errorf("--no-wait is not supported for deterministic imports"))
		}
		if strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
			return bdcompat.UsageError("import", "policy_required",
				fmt.Errorf("--policy and --policy-event-id are required"))
		}
		resolvedOwner := strings.TrimSpace(owner)
		if resolvedOwner == "" {
			parts := strings.SplitN(config.RepositoryAddr, ":", 3)
			if len(parts) != 3 {
				return bdcompat.UsageError("import", "owner_required",
					fmt.Errorf("--owner is required when the repository author cannot be derived"))
			}
			resolvedOwner = strings.ToLower(parts[1])
		}

		sourceName := "-"
		if len(positional) == 1 {
			sourceName = strings.TrimSpace(positional[0])
		}
		reader, closeReader, err := openImportInput(cmd, sourceName)
		if err != nil {
			return bdcompat.WithCommand("import", err)
		}
		defer closeReader()

		scanned, err := beads.ScanImport(cmd.Context(), reader, sourceName, beads.DefaultInterchangeLimits())
		if err != nil {
			return bdcompat.WithCommand("import", err)
		}
		defer scanned.Close()

		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, _ bdcompat.ResolvedConfig) error {
			plan, err := beads.PlanImport(ctx, beads.IndexExportSource{Store: store}, scanned, beads.ImportPlanOptions{
				Repository: config.RepositoryAddr, Policy: policy, PolicyEventID: policyEventID,
				Owner: resolvedOwner, DeduplicateByTitle: deduplicateByTitle,
				Now:    options.runtime().Now,
				Limits: beads.DefaultInterchangeLimits(),
			})
			if err != nil {
				return err
			}
			client, err := options.runtime().NewInterchangeClient(ctx, cliapp.InterchangeClientRequest{
				Recipient: options.recipient, Relays: options.relays, Timeout: options.timeout,
				NoWait: options.noWait, Repository: config.RepositoryAddr,
				Policy: policy, PolicyEventID: policyEventID,
			})
			if err != nil {
				return err
			}
			report, executeErr := beads.ExecuteImport(ctx, plan, client, options.dryRun)

			// The report is published before any failure is propagated: a
			// partial import has already committed some acknowledged
			// operations, and the counts are the only record of which.
			if emitErr := emit(cmd, options, "import", report, func(w io.Writer) error {
				return writeImportReport(w, report)
			}); emitErr != nil {
				return emitErr
			}
			if executeErr != nil {
				return executeErr
			}
			// A record the coordinator refused is a remote rejection, not
			// missing evidence, and is classified as one even though the
			// refusal also stops the batch from being executable. Only a plan
			// that never passed local validation -- and so reached no
			// coordinator at all -- is incomplete.
			if !plan.Executable {
				return cliapp.Incomplete("import_preflight_failed",
					"resolve the reported preflight diagnostics and retry",
					fmt.Errorf("import preflight failed"))
			}
			if report.Counts.Rejected != 0 || report.Counts.Blocked != 0 {
				return cliapp.Rejected("import_partially_rejected", fmt.Errorf(
					"import rejected %d and blocked %d record(s)",
					report.Counts.Rejected, report.Counts.Blocked))
			}
			if !report.Executable {
				return cliapp.Incomplete("import_preflight_failed",
					"resolve the reported preflight diagnostics and retry",
					fmt.Errorf("import preflight failed"))
			}
			return nil
		})
	}
	flags := cmd.Flags()
	flags.StringVar(&policy, "policy", "", "Current repository policy coordinate")
	flags.StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	flags.StringVar(&owner, "owner", "", "Repository owner; defaults to the repository coordinate author")
	flags.BoolVar(&deduplicateByTitle, "deduplicate-by-title", false,
		"Map a source issue to exactly one current task with the same normalized title")
	return cmd
}

func openImportInput(cmd *cobra.Command, name string) (io.Reader, func(), error) {
	if trimmed := strings.TrimSpace(name); trimmed == "" || trimmed == "-" {
		return cmd.InOrStdin(), func() {}, nil
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, func() {}, err
	}
	return file, func() { _ = file.Close() }, nil
}

// writeImportReport renders the batch outcome. Counts are always shown, because
// a partial import is the normal failure mode and the operator needs to know
// exactly how far it got.
func writeImportReport(w io.Writer, report beads.ImportReport) error {
	_, err := fmt.Fprintf(w,
		"batch\t%s\nexecutable\t%s\napplied\t%d\nrejected\t%d\nblocked\t%d\nskipped\t%d\n",
		report.BatchID, boolCell(report.Executable), report.Counts.Applied,
		report.Counts.Rejected, report.Counts.Blocked, report.Counts.Skipped)
	return err
}
