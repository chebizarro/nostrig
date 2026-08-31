package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/spf13/cobra"
)

// statsEnvelope is the versioned nostrig.stats.v1 contract.
type statsEnvelope struct {
	Schema string `json:"schema"`
	hygiene.StatsReport
}

// preflightEnvelope is the versioned nostrig.preflight.v1 contract.
type preflightEnvelope struct {
	Schema string `json:"schema"`
	hygiene.PreflightReport
}

func newStatsCmd() *cobra.Command {
	opts := hygieneOptions{}
	dependencyPolicy := strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY"))
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Summarize repository tasks and derive the ready count from the dependency engine",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		evaluatedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts.read, func(ctx context.Context, store indexstore.Store) error {
			repository := strings.TrimSpace(opts.read.repoAddr)
			service := hygiene.Service{Store: store}
			if err := attachDependencyChecks(&service, store, repository, dependencyPolicy); err != nil {
				return err
			}
			report, err := service.Stats(ctx, hygiene.StatsRequest{
				Repository: repository, EvaluatedAt: evaluatedAt, AllowIncomplete: opts.read.allowIncomplete})
			if err != nil {
				return err
			}
			return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
				statsEnvelope{Schema: "nostrig.stats.v1", StatsReport: report},
				func(w io.Writer) error { return emitStatsText(w, report) },
				fmt.Errorf("stats reported %d diagnostic(s)", len(report.Diagnostics)))
		})
	}
	addHygieneFlags(cmd, &opts)
	cmd.Flags().StringVar(&dependencyPolicy, "dependency-policy", dependencyPolicy,
		"Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	return cmd
}

func newPreflightCmd() *cobra.Command {
	opts := hygieneOptions{}
	dependencyPolicy := strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY"))
	days := hygiene.DefaultStaleDays
	gitRoot := "."
	maxCommits := hygiene.DefaultMaxCommits
	var relays, policyRelays []string
	probeTimeout := hygiene.DefaultProbeTimeout
	cmd := &cobra.Command{
		Use:   "preflight",
		Short: "Run doctor, lint, orphans, and stale over one shared observation",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		opts.read.relays, opts.read.resolveRelays = relays, true
		if err := resolveIndexedReadOptions(cmd, &opts.read); err != nil {
			return err
		}
		if days < 1 || days > hygiene.MaxStaleDays {
			return exitError(exitUsage, fmt.Errorf("--days must be between 1 and %d", hygiene.MaxStaleDays))
		}
		if maxCommits < 1 {
			return exitError(exitUsage, fmt.Errorf("--max-commits must be positive"))
		}
		if probeTimeout <= 0 {
			return exitError(exitUsage, fmt.Errorf("--probe-timeout must be positive"))
		}
		evaluatedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}
		repository := strings.TrimSpace(opts.read.repoAddr)
		if repository == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
		}
		indexDB := strings.TrimSpace(opts.read.indexDB)
		if indexDB == "" {
			return exitError(exitIncomplete, fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required"))
		}
		if opts.read.timeout <= 0 {
			return exitError(exitUsage, fmt.Errorf("--timeout must be positive"))
		}

		ctx, cancel := context.WithTimeout(cmd.Context(), opts.read.timeout)
		defer cancel()
		diagnostic, err := indexsqlite.OpenDiagnosticReadOnly(ctx, indexDB, indexsqlite.Options{})
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("open diagnostic index: %w", err))
		}
		defer diagnostic.Close()
		inspection, err := diagnostic.InspectSchema(ctx)
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("inspect index schema: %w", err))
		}
		adapter := diagnosticStoreAdapter{store: diagnostic, cached: translateSchemaInspection(inspection)}
		service := hygiene.Service{SchemaInspector: adapter, PhysicalIntegrityChecker: adapter,
			GitScanner: hygiene.CommandGitScanner{}}
		if inspection.State == indexsqlite.SchemaStateCurrent {
			store, openErr := indexsqlite.OpenReadOnly(ctx, indexDB, indexsqlite.Options{})
			if openErr != nil {
				service.IntegrityChecker = failedIntegrityChecker{err: fmt.Errorf("open task index: %w", openErr)}
			} else {
				defer store.Close()
				service.Store, service.IntegrityChecker = store, store
				if err := attachDependencyChecks(&service, store, repository, dependencyPolicy); err != nil {
					return err
				}
			}
		}
		if resolved := cleanStrings(policyRelays); len(resolved) != 0 {
			service.RepositoryPolicyProbe = repositoryPolicyAdapter{loader: coordination.NewPolicyLoader(
				coordination.PolicyLoaderOptions{Fetcher: nip34.NewClient(), Relays: resolved})}
		}
		probeRelays := opts.read.relays
		if len(probeRelays) != 0 {
			service.RelayProbe = hygiene.BoundedRelayProbe{Fetcher: nip34.NewClient()}
		}

		report, err := service.Preflight(ctx, hygiene.PreflightRequest{
			Repository: repository, EvaluatedAt: evaluatedAt, Days: days, GitRoot: gitRoot,
			MaxCommits: maxCommits, Relays: probeRelays, ProbeTimeout: probeTimeout,
			AllowIncomplete: opts.read.allowIncomplete,
		})
		if err != nil {
			return err
		}
		return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
			preflightEnvelope{Schema: "nostrig.preflight.v1", PreflightReport: report},
			func(w io.Writer) error { return emitPreflightText(w, report) },
			fmt.Errorf("preflight failed: %s", preflightFailureSummary(report)))
	}
	addHygieneFlags(cmd, &opts)
	cmd.Flags().IntVar(&days, "days", days, "Exact 24-hour day cutoff for the stale component")
	cmd.Flags().StringVar(&gitRoot, "git-repo", gitRoot, "Git working tree to scan read-only")
	cmd.Flags().IntVar(&maxCommits, "max-commits", maxCommits, "Maximum reachable commits to scan")
	cmd.Flags().StringVar(&dependencyPolicy, "dependency-policy", dependencyPolicy,
		"Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay WebSocket URL to probe (repeatable)")
	cmd.Flags().StringSliceVar(&policyRelays, "policy-relay", nil, "Relay WebSocket URL for the coordination policy probe (repeatable)")
	cmd.Flags().DurationVar(&probeTimeout, "probe-timeout", probeTimeout, "Per-relay connectivity probe timeout")
	return cmd
}

func emitStatsText(w io.Writer, report hygiene.StatsReport) error {
	if _, err := fmt.Fprintln(w, "grouping\tkey\tcount"); err != nil {
		return err
	}
	for _, group := range []struct {
		name   string
		counts []hygiene.Count
	}{
		{"status", report.ByStatus}, {"status_category", report.ByStatusCategory},
		{"priority", report.ByPriority}, {"issue_type", report.ByIssueType},
		{"assignee", report.ByAssignee}, {"recent_activity", report.RecentActivity},
	} {
		for _, count := range group.counts {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%d\n", group.name, hygieneCell(count.Key), count.Count); err != nil {
				return err
			}
		}
	}
	ready, excluded := "-", "-"
	if report.ReadyCount != nil {
		ready = fmt.Sprintf("%d", *report.ReadyCount)
	}
	if report.ExcludedCount != nil {
		excluded = fmt.Sprintf("%d", *report.ExcludedCount)
	}
	if _, err := fmt.Fprintf(w, "summary\t%s\ttotal=%d\tready=%s\texcluded=%s\n",
		report.Status, report.TotalTasks, ready, excluded); err != nil {
		return err
	}
	return emitHygieneDiagnosticsText(w, report.Diagnostics)
}

func emitPreflightText(w io.Writer, report hygiene.PreflightReport) error {
	if _, err := fmt.Fprintln(w, "component\tstatus\tfindings\tdetail"); err != nil {
		return err
	}
	for _, component := range report.Components {
		detail := component.Detail
		if component.NotExecuted {
			detail = "not executed: " + detail
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", component.Name, component.Status,
			component.Findings, hygieneCell(detail)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "summary\t%s\n", report.Status)
	return err
}

func preflightFailureSummary(report hygiene.PreflightReport) string {
	failing := make([]string, 0, len(report.Components))
	for _, component := range report.Components {
		if component.Status == hygiene.ReportFail || component.Status == hygiene.ReportError {
			failing = append(failing, component.Name)
		}
	}
	if len(failing) == 0 {
		return string(report.Status)
	}
	return strings.Join(failing, ", ")
}
