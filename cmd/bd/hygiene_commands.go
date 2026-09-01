package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// hygieneRun is one report's shared shape: the status that decides the exit,
// the JSON payload, and the deterministic text rendering.
type hygieneRun struct {
	status  hygiene.ReportStatus
	payload any
	text    func(io.Writer) error
	failure error
}

// runHygiene applies the frozen hygiene output and exit contract.
//
// An authoritative failure still prints its report on stdout and only then
// exits 8, because the findings are the answer. Unproven evidence prints
// nothing at all unless the caller opted in, and always exits 7. The two stay
// distinct so "the repository is unhealthy" is never confused with "the check
// could not be proven".
func runHygiene(cmd *cobra.Command, options *globalOptions, command string, run hygieneRun) error {
	if err := cliapp.PreRenderHygieneGate(run.status, options.allowIncomplete); err != nil {
		return bdcompat.WithCommand(command, err)
	}
	if err := emit(cmd, options, command, run.payload, run.text); err != nil {
		return err
	}
	return bdcompat.WithCommand(command, cliapp.HygieneVerdict(run.status, options.allowIncomplete, run.failure))
}

// hygieneCommand builds one report command. Sharing the construction keeps the
// six reports byte-consistent in flags, evidence anchoring, and exit behavior.
func hygieneCommand(options *globalOptions, name, short string,
	run func(context.Context, hygiene.Service, string, time.Time) (hygieneRun, error),
	withGit bool, extraFlags func(*cobra.Command)) *cobra.Command {

	var at string
	cmd := &cobra.Command{Use: name, Short: short, Args: noArgs()}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		evaluatedAt, err := bdcompat.ParseEvaluationTime(at, nil)
		if err != nil {
			return err
		}
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			request := cliapp.HygieneRequest{
				Repository: config.RepositoryAddr, DependencyPolicy: options.dependencyPolicy,
				AllowIncomplete: options.allowIncomplete,
			}
			service := options.runtime().NewHygieneService(store, request)
			if withGit {
				service = options.runtime().NewHygieneServiceWithGit(store, request)
			}
			result, err := run(ctx, service, config.RepositoryAddr, evaluatedAt)
			if err != nil {
				return err
			}
			return runHygiene(cmd, options, name, result)
		})
	}
	cmd.Flags().StringVar(&at, "at", "", "Evaluation instant as RFC3339; defaults to now (UTC)")
	if extraFlags != nil {
		extraFlags(cmd)
	}
	return cmd
}

func newStaleCmd(options *globalOptions) *cobra.Command {
	days := hygiene.DefaultStaleDays
	cmd := hygieneCommand(options, "stale", "Report open work with no recent activity",
		func(ctx context.Context, service hygiene.Service, repository string, at time.Time) (hygieneRun, error) {
			if days < 1 || days > hygiene.MaxStaleDays {
				return hygieneRun{}, bdcompat.UsageError("stale", "days_invalid",
					fmt.Errorf("--days must be between 1 and %d", hygiene.MaxStaleDays))
			}
			report, err := service.Stale(ctx, hygiene.StaleRequest{
				Repository: repository, EvaluatedAt: at, Days: days,
				AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return hygieneRun{}, err
			}
			return hygieneRun{
				status: report.Status, payload: report,
				text: func(w io.Writer) error {
					return writeFindingTable(w, "task_id\tstatus\treason\tseverity\tremediation",
						len(report.Findings), func(i int) []string {
							f := report.Findings[i]
							return []string{f.TaskID, cell(f.Status), string(f.Reason), string(f.Severity), string(f.Remediation)}
						}, report.Diagnostics)
				},
				failure: fmt.Errorf("stale check failed: %d stale task(s) older than %d day(s)", len(report.Findings), report.Days),
			}, nil
		}, false, func(cmd *cobra.Command) {
			cmd.Flags().IntVar(&days, "days", days, "Exact 24-hour day cutoff measured back from the evaluation instant")
		})
	return cmd
}

func newLintCmd(options *globalOptions) *cobra.Command {
	return hygieneCommand(options, "lint", "Check task descriptions against the frozen template rules",
		func(ctx context.Context, service hygiene.Service, repository string, at time.Time) (hygieneRun, error) {
			report, err := service.Lint(ctx, hygiene.LintRequest{
				Repository: repository, EvaluatedAt: at, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return hygieneRun{}, err
			}
			return hygieneRun{
				status: report.Status, payload: report,
				text: func(w io.Writer) error {
					return writeFindingTable(w, "task_id\tcode\tseverity\tissue_type\tsection\tremediation",
						len(report.Findings), func(i int) []string {
							f := report.Findings[i]
							return []string{f.TaskID, f.Code, string(f.Severity), cell(f.IssueType), cell(f.Section), string(f.Remediation)}
						}, report.Diagnostics)
				},
				failure: fmt.Errorf("lint check failed: %d finding(s) against %s", len(report.Findings), report.RuleSetVersion),
			}, nil
		}, false, nil)
}

func newOrphansCmd(options *globalOptions) *cobra.Command {
	var gitRoot string
	var maxCommits int
	return hygieneCommand(options, "orphans", "Report still-open tasks referenced by reachable commits",
		func(ctx context.Context, service hygiene.Service, repository string, at time.Time) (hygieneRun, error) {
			report, err := service.Orphans(ctx, hygiene.OrphansRequest{
				Repository: repository, GitRoot: gitRoot, MaxCommits: maxCommits,
				ObservedAt: at, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return hygieneRun{}, err
			}
			return hygieneRun{
				status: report.Status, payload: report,
				text: func(w io.Writer) error {
					return writeFindingTable(w, "task_id\tstatus\tseverity\tremediation",
						len(report.Findings), func(i int) []string {
							f := report.Findings[i]
							return []string{f.TaskID, cell(f.Status), string(f.Severity), string(f.Remediation)}
						}, report.Diagnostics)
				},
				failure: fmt.Errorf("orphan check failed: %d still-open task(s) referenced by reachable commits", len(report.Findings)),
			}, nil
		}, true, func(cmd *cobra.Command) {
			cmd.Flags().StringVar(&gitRoot, "git-root", "", "Git repository root to scan")
			cmd.Flags().IntVar(&maxCommits, "max-commits", 0, "Maximum commits to scan")
		})
}

func newStatsCmd(options *globalOptions) *cobra.Command {
	return hygieneCommand(options, "stats", "Report task statistics",
		func(ctx context.Context, service hygiene.Service, repository string, at time.Time) (hygieneRun, error) {
			report, err := service.Stats(ctx, hygiene.StatsRequest{
				Repository: repository, EvaluatedAt: at, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return hygieneRun{}, err
			}
			return hygieneRun{
				status: report.Status, payload: report,
				text:    func(w io.Writer) error { return writeStatsText(w, report) },
				failure: fmt.Errorf("stats reported %d diagnostic(s)", len(report.Diagnostics)),
			}, nil
		}, false, nil)
}

func newPreflightCmd(options *globalOptions) *cobra.Command {
	return hygieneCommand(options, "preflight", "Run the pre-review hygiene bundle",
		func(ctx context.Context, service hygiene.Service, repository string, at time.Time) (hygieneRun, error) {
			report, err := service.Preflight(ctx, hygiene.PreflightRequest{
				Repository: repository, EvaluatedAt: at, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return hygieneRun{}, err
			}
			return hygieneRun{
				status: report.Status, payload: report,
				text:    func(w io.Writer) error { return writePreflightText(w, report) },
				failure: fmt.Errorf("preflight failed"),
			}, nil
		}, true, nil)
}

// writeFindingTable renders a fixed header plus rows and then the report's
// diagnostics, so a report with no findings still proves it ran.
func writeFindingTable(w io.Writer, header string, count int, row func(int) []string, diagnostics []hygiene.Diagnostic) error {
	if _, err := fmt.Fprintln(w, header); err != nil {
		return err
	}
	for index := 0; index < count; index++ {
		values := row(index)
		for position, value := range values {
			separator := "\t"
			if position == len(values)-1 {
				separator = "\n"
			}
			if _, err := fmt.Fprint(w, value, separator); err != nil {
				return err
			}
		}
	}
	return writeDiagnostics(w, diagnostics)
}

func writeStatsText(w io.Writer, report hygiene.StatsReport) error {
	if _, err := fmt.Fprintf(w, "total_tasks\t%d\n", report.TotalTasks); err != nil {
		return err
	}
	if report.ReadyCount != nil {
		if _, err := fmt.Fprintf(w, "ready\t%d\n", *report.ReadyCount); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w, "group\tkey\tcount"); err != nil {
		return err
	}
	groups := []struct {
		name   string
		counts []hygiene.Count
	}{
		{"status", report.ByStatus},
		{"status_category", report.ByStatusCategory},
		{"priority", report.ByPriority},
		{"issue_type", report.ByIssueType},
		{"assignee", report.ByAssignee},
	}
	for _, group := range groups {
		for _, count := range group.counts {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%d\n", group.name, cell(count.Key), count.Count); err != nil {
				return err
			}
		}
	}
	return writeDiagnostics(w, report.Diagnostics)
}

func writePreflightText(w io.Writer, report hygiene.PreflightReport) error {
	if _, err := fmt.Fprintln(w, "component\tstatus\tfindings\tnot_executed\tdetail"); err != nil {
		return err
	}
	for _, component := range report.Components {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n",
			component.Name, component.Status, component.Findings,
			boolCell(component.NotExecuted), cell(component.Detail)); err != nil {
			return err
		}
	}
	return nil
}

func writeDiagnostics(w io.Writer, diagnostics []hygiene.Diagnostic) error {
	for _, diagnostic := range diagnostics {
		if _, err := fmt.Fprintf(w, "diagnostic\t%s\t%s\t%s\t%s\t%s\n",
			diagnostic.Code, cell(diagnostic.TaskID), diagnostic.Severity,
			diagnostic.Remediation, cell(diagnostic.Message)); err != nil {
			return err
		}
	}
	return nil
}
