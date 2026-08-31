package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// hygieneOptions extends the shared indexed-read options with the single
// evaluation instant every hygiene report is anchored to.
type hygieneOptions struct {
	read indexedReadOptions
	at   string
}

// staleEnvelope is the versioned nostrig.stale.v1 contract. The report is
// embedded so the schema field is always first and the report fields stay
// additive.
type staleEnvelope struct {
	Schema string `json:"schema"`
	hygiene.StaleReport
}

// lintEnvelope is the versioned nostrig.lint.v1 contract.
type lintEnvelope struct {
	Schema string `json:"schema"`
	hygiene.LintReport
}

func addHygieneFlags(cmd *cobra.Command, opts *hygieneOptions) {
	addIndexedReadFlags(cmd, &opts.read)
	cmd.Flags().StringVar(&opts.at, "at", "", "Evaluation instant as RFC3339 or Unix seconds; defaults to now (UTC)")
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
}

// hygieneEvaluationTime resolves exactly one UTC evaluation instant for the
// whole report so no two findings can be measured against different clocks.
func hygieneEvaluationTime(value string) (time.Time, error) {
	seconds, err := parseCLITime(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid --at: %w", err)
	}
	if seconds == nil {
		return taskCommandNow().UTC(), nil
	}
	return time.Unix(*seconds, 0).UTC(), nil
}

func newStaleCmd() *cobra.Command {
	opts := hygieneOptions{}
	days := hygiene.DefaultStaleDays
	cmd := &cobra.Command{
		Use:   "stale",
		Short: "Report open work with no activity since an explicit evaluation-time cutoff",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if days < 1 || days > hygiene.MaxStaleDays {
			return exitError(exitUsage, fmt.Errorf("--days must be between 1 and %d", hygiene.MaxStaleDays))
		}
		evaluatedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts.read, func(ctx context.Context, store indexstore.Store) error {
			report, err := (hygiene.Service{Store: store}).Stale(ctx, hygiene.StaleRequest{
				Repository: strings.TrimSpace(opts.read.repoAddr), EvaluatedAt: evaluatedAt,
				Days: days, AllowIncomplete: opts.read.allowIncomplete,
			})
			if err != nil {
				return err
			}
			return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
				staleEnvelope{Schema: "nostrig.stale.v1", StaleReport: report},
				func(w io.Writer) error { return emitStaleText(w, report) },
				fmt.Errorf("stale check failed: %d stale task(s) older than %d day(s)", len(report.Findings), report.Days))
		})
	}
	addHygieneFlags(cmd, &opts)
	cmd.Flags().IntVar(&days, "days", days, "Exact 24-hour day cutoff measured back from the evaluation instant")
	return cmd
}

func newLintCmd() *cobra.Command {
	opts := hygieneOptions{}
	cmd := &cobra.Command{
		Use:   "lint",
		Short: "Check task descriptions against the frozen issue-type template rules",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Description rules are time-independent, but `--at` is accepted on
		// every hygiene command so one instant can be threaded uniformly
		// through an aggregate run. Lint records it as provenance only.
		evaluatedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts.read, func(ctx context.Context, store indexstore.Store) error {
			report, err := (hygiene.Service{Store: store}).Lint(ctx, hygiene.LintRequest{
				Repository:  strings.TrimSpace(opts.read.repoAddr),
				EvaluatedAt: evaluatedAt, AllowIncomplete: opts.read.allowIncomplete,
			})
			if err != nil {
				return err
			}
			return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
				lintEnvelope{Schema: "nostrig.lint.v1", LintReport: report},
				func(w io.Writer) error { return emitLintText(w, report) },
				fmt.Errorf("lint check failed: %d finding(s) against %s", len(report.Findings), report.RuleSetVersion))
		})
	}
	addHygieneFlags(cmd, &opts)
	return cmd
}

// emitHygieneReport applies the shared rendering and exit contract. Unproven
// evidence is never rendered as an ordinary result unless the operator asked
// for best-effort output, and it always exits 7; an authoritative failure
// exits 8.
func emitHygieneReport(cmd *cobra.Command, status hygiene.ReportStatus, allowIncomplete bool,
	envelope any, text func(io.Writer) error, failure error) error {
	incomplete := fmt.Errorf("%w: hygiene evidence is not authoritative; rerun with --allow-incomplete for explicitly qualified output",
		indexstore.ErrHistoryIncomplete)
	if status == hygiene.ReportIncomplete && !allowIncomplete {
		return exitError(exitIncomplete, incomplete)
	}
	if agentJSON(cmd) {
		if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
			return err
		}
	} else if err := text(cmd.OutOrStdout()); err != nil {
		return err
	}
	switch status {
	case hygiene.ReportIncomplete:
		return exitError(exitIncomplete, incomplete)
	case hygiene.ReportError:
		// An internal execution failure is not an authoritative hygiene
		// verdict, so it must not borrow the hygiene-failure exit code.
		return exitError(exitGeneral, failure)
	case hygiene.ReportFail:
		return exitError(exitHygiene, failure)
	default:
		return nil
	}
}

func hygieneCell(value string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(value)
}

func hygieneTimestamp(value *int64) string {
	if value == nil {
		return "-"
	}
	return time.Unix(*value, 0).UTC().Format(time.RFC3339)
}

func emitStaleText(w io.Writer, report hygiene.StaleReport) error {
	if _, err := fmt.Fprintln(w, "task_id\tstatus\treason\tseverity\tlast_activity_at\tactivity_source\tremediation"); err != nil {
		return err
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", finding.TaskID, hygieneCell(finding.Status),
			finding.Reason, finding.Severity, hygieneTimestamp(finding.LastActivityAt),
			finding.ActivitySource, finding.Remediation); err != nil {
			return err
		}
	}
	return emitHygieneDiagnosticsText(w, report.Diagnostics)
}

func emitLintText(w io.Writer, report hygiene.LintReport) error {
	if _, err := fmt.Fprintln(w, "task_id\tcode\tseverity\tissue_type\tsection\tremediation\tmessage"); err != nil {
		return err
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", finding.TaskID, finding.Code, finding.Severity,
			hygieneCell(finding.IssueType), hygieneCell(finding.Section), finding.Remediation,
			hygieneCell(finding.Message)); err != nil {
			return err
		}
	}
	return emitHygieneDiagnosticsText(w, report.Diagnostics)
}

func emitHygieneDiagnosticsText(w io.Writer, diagnostics []hygiene.Diagnostic) error {
	for _, diagnostic := range diagnostics {
		if _, err := fmt.Fprintf(w, "diagnostic\t%s\t%s\t%s\t%s\t%s\n", diagnostic.Code, hygieneCell(diagnostic.TaskID),
			diagnostic.Severity, diagnostic.Remediation, hygieneCell(diagnostic.Message)); err != nil {
			return err
		}
	}
	return nil
}
