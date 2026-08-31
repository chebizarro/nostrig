package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/spf13/cobra"
)

// orphansEnvelope is the versioned nostrig.orphans.v1 contract.
type orphansEnvelope struct {
	Schema string `json:"schema"`
	hygiene.OrphanReport
}

// doctorEnvelope is the versioned nostrig.doctor.v1 contract.
type doctorEnvelope struct {
	Schema string `json:"schema"`
	hygiene.DoctorReport
}

// diagnosticStoreAdapter bridges the concrete SQLite diagnostic store onto the
// backend-neutral hygiene seams. internal/hygiene must never import a concrete
// store, so the vocabulary translation lives here.
type diagnosticStoreAdapter struct {
	store *indexsqlite.DiagnosticStore
	// cached freezes the single schema observation the command already made.
	// The CLI decides whether to attach the ordinary reader from that
	// observation, so Doctor must reason about exactly the same one: a
	// concurrent migration between two inspections would otherwise let Doctor
	// believe the schema is current while the snapshot checks were skipped.
	cached hygiene.SchemaInspection
}

func (a diagnosticStoreAdapter) InspectSchema(context.Context) (hygiene.SchemaInspection, error) {
	return a.cached, nil
}

func translateSchemaInspection(inspection indexsqlite.SchemaInspection) hygiene.SchemaInspection {
	translated := hygiene.SchemaInspection{
		FoundVersion: inspection.FoundVersion, SupportedVersion: inspection.SupportedVersion,
		DriftedVersions: inspection.DriftedVersions, Detail: inspection.Detail,
	}
	switch inspection.State {
	case indexsqlite.SchemaStateCurrent:
		translated.State = hygiene.SchemaStateCurrent
	case indexsqlite.SchemaStateMigrationRequired:
		translated.State = hygiene.SchemaStateMigrationRequired
	case indexsqlite.SchemaStateTooNew:
		translated.State = hygiene.SchemaStateTooNew
	case indexsqlite.SchemaStateChecksumMismatch:
		translated.State = hygiene.SchemaStateChecksumMismatch
	default:
		translated.State = hygiene.SchemaStateCorrupt
	}
	return translated
}

func (a diagnosticStoreAdapter) CheckPhysicalIntegrity(ctx context.Context) error {
	return a.store.CheckPhysicalIntegrity(ctx)
}

// failedIntegrityChecker reports a store that could not be opened for logical
// verification. It exists so a reader failure is a visible failing diagnostic
// rather than a silently missing check.
type failedIntegrityChecker struct{ err error }

func (f failedIntegrityChecker) CheckIntegrity(context.Context) error { return f.err }

// repositoryPolicyAdapter narrows the coordination loader to the evidence
// Doctor reports. Doctor never uses the policy to authorize anything.
type repositoryPolicyAdapter struct{ loader *coordination.PolicyLoader }

func (a repositoryPolicyAdapter) ResolveCurrent(ctx context.Context, repository string) (hygiene.RepositoryPolicyEvidence, error) {
	resolved, err := a.loader.ResolveCurrent(ctx, repository)
	if err != nil {
		return hygiene.RepositoryPolicyEvidence{}, err
	}
	return hygiene.RepositoryPolicyEvidence{EventID: resolved.EventID,
		PolicyCoordinate: resolved.PolicyCoordinate, RepositoryOwner: resolved.RepositoryOwner}, nil
}

func newOrphansCmd() *cobra.Command {
	opts := hygieneOptions{}
	gitRoot := "."
	maxCommits := hygiene.DefaultMaxCommits
	cmd := &cobra.Command{
		Use:   "orphans",
		Short: "Report still-open tasks referenced by reachable Git commit messages",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if maxCommits < 1 {
			return exitError(exitUsage, fmt.Errorf("--max-commits must be positive"))
		}
		observedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts.read, func(ctx context.Context, store indexstore.Store) error {
			service := hygiene.Service{Store: store, GitScanner: hygiene.CommandGitScanner{}}
			report, err := service.Orphans(ctx, hygiene.OrphansRequest{
				Repository: strings.TrimSpace(opts.read.repoAddr), GitRoot: gitRoot,
				MaxCommits: maxCommits, ObservedAt: observedAt, AllowIncomplete: opts.read.allowIncomplete,
			})
			if err != nil {
				return err
			}
			return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
				orphansEnvelope{Schema: "nostrig.orphans.v1", OrphanReport: report},
				func(w io.Writer) error { return emitOrphansText(w, report) },
				fmt.Errorf("orphan check failed: %d still-open task(s) referenced by reachable commits", len(report.Findings)))
		})
	}
	addHygieneFlags(cmd, &opts)
	cmd.Flags().StringVar(&gitRoot, "git-repo", gitRoot, "Git working tree to scan read-only")
	cmd.Flags().IntVar(&maxCommits, "max-commits", maxCommits, "Maximum reachable commits to scan before reporting incomplete evidence")
	return cmd
}

func newDoctorCmd() *cobra.Command {
	opts := hygieneOptions{}
	dependencyPolicy := strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY"))
	var relays, policyRelays []string
	probeTimeout := hygiene.DefaultProbeTimeout
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Audit index schema, integrity, coverage, dependency policy, and relay health",
		Args:  cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		opts.read.relays, opts.read.resolveRelays = relays, true
		if err := resolveIndexedReadOptions(cmd, &opts.read); err != nil {
			return err
		}
		if probeTimeout <= 0 {
			return exitError(exitUsage, fmt.Errorf("--probe-timeout must be positive"))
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
		observedAt, err := hygieneEvaluationTime(opts.at)
		if err != nil {
			return exitError(exitUsage, err)
		}

		ctx, cancel := context.WithTimeout(cmd.Context(), opts.read.timeout)
		defer cancel()

		// The diagnostic handle opens databases the ordinary reader refuses, so
		// an unmigrated or damaged index still receives actionable findings.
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
		service := hygiene.Service{SchemaInspector: adapter, PhysicalIntegrityChecker: adapter}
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

		report, err := service.Doctor(ctx, hygiene.DoctorRequest{
			Repository: repository, Relays: probeRelays, ProbeTimeout: probeTimeout,
			ObservedAt: observedAt, AllowIncomplete: opts.read.allowIncomplete,
		})
		if err != nil {
			return err
		}
		return emitHygieneReport(cmd, report.Status, opts.read.allowIncomplete,
			doctorEnvelope{Schema: "nostrig.doctor.v1", DoctorReport: report},
			func(w io.Writer) error { return emitDoctorText(w, report) },
			fmt.Errorf("doctor check failed: %d failing diagnostic(s)", report.FailedChecks))
	}
	addHygieneFlags(cmd, &opts)
	cmd.Flags().StringVar(&dependencyPolicy, "dependency-policy", dependencyPolicy,
		"Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay WebSocket URL to probe (repeatable)")
	cmd.Flags().StringSliceVar(&policyRelays, "policy-relay", nil, "Relay WebSocket URL for the coordination policy probe (repeatable)")
	cmd.Flags().DurationVar(&probeTimeout, "probe-timeout", probeTimeout, "Per-relay connectivity probe timeout")
	return cmd
}

// attachDependencyChecks wires the landed dependency graph engine, validator,
// and readiness engine from one policy load. An absent or invalid policy is
// reported as a diagnostic, never as a hard error, so an operator without a
// policy still gets the rest of the audit.
func attachDependencyChecks(service *hygiene.Service, store indexstore.Store, repository, policyPath string) error {
	policyPath = strings.TrimSpace(policyPath)
	if policyPath == "" {
		return nil
	}
	body, err := os.ReadFile(policyPath)
	if err != nil {
		service.GraphSource = failedGraphSource{err: fmt.Errorf("read dependency policy: %w", err)}
		service.DependencyValidator = &dependency.Validator{}
		return nil
	}
	policy, err := dependency.DecodePolicy(body)
	if err != nil {
		service.GraphSource = failedGraphSource{err: fmt.Errorf("load dependency policy: %w", err)}
		service.DependencyValidator = &dependency.Validator{}
		return nil
	}
	if policy.Repository != repository {
		service.GraphSource = failedGraphSource{err: fmt.Errorf(
			"dependency policy repository %q does not match %q", policy.Repository, repository)}
		service.DependencyValidator = &dependency.Validator{}
		return nil
	}
	provider := fixedDependencyPolicy{policy: policy}
	source := dependency.NewIndexStoreSource(store, provider)
	service.GraphSource = source
	service.DependencyValidator = &dependency.Validator{Source: source, Policies: provider}
	// The readiness engine deliberately shares the same policy and is only ever
	// driven through EvaluateSnapshot, so it can never load a second graph.
	service.ReadinessEngine = &dependency.Engine{Source: source, Policies: provider}
	return nil
}

// failedGraphSource turns a policy configuration failure into the
// dependency_policy_unresolved diagnostic Doctor already knows how to report.
type failedGraphSource struct{ err error }

func (f failedGraphSource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return dependency.GraphSnapshot{}, f.err
}

func emitOrphansText(w io.Writer, report hygiene.OrphanReport) error {
	if _, err := fmt.Fprintln(w, "task_id\tstatus\tkind\tidentifier\tcommits\tremediation"); err != nil {
		return err
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", finding.TaskID, hygieneCell(finding.Status),
			finding.Kind, hygieneCell(finding.Identifier), strings.Join(finding.Commits, ","), finding.Remediation); err != nil {
			return err
		}
	}
	if !report.ScanComplete {
		if _, err := fmt.Fprintf(w, "scan\tincomplete\t%s\t%s\n", report.ScanReason, hygieneCell(report.ScanDetail)); err != nil {
			return err
		}
	}
	return emitHygieneDiagnosticsText(w, report.Diagnostics)
}

func emitDoctorText(w io.Writer, report hygiene.DoctorReport) error {
	if _, err := fmt.Fprintln(w, "code\tstatus\tseverity\tsubject\tremediation\tdetail"); err != nil {
		return err
	}
	for _, diagnostic := range report.Diagnostics {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", diagnostic.Code, diagnostic.Status, diagnostic.Severity,
			hygieneCell(diagnostic.Subject), diagnostic.Remediation, hygieneCell(diagnostic.Detail)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "summary\t%s\tpassed=%d\twarned=%d\tfailed=%d\tskipped=%d\n",
		report.Status, report.PassedChecks, report.WarningChecks, report.FailedChecks, report.SkippedChecks)
	return err
}
