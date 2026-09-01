package main

import (
	"context"
	"fmt"
	"io"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/spf13/cobra"
)

// newDoctorCmd audits index schema, integrity, coverage, dependency policy, and
// relay health.
//
// Unlike the other hygiene reports it does not run inside withStore: the
// diagnostic handle must open indexes the ordinary read-only store refuses, so
// an unmigrated or damaged index still produces actionable findings instead of
// a bare open failure.
func newDoctorCmd(options *globalOptions) *cobra.Command {
	var at string
	var policyRelays []string
	probeTimeout := hygiene.DefaultProbeTimeout

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Audit index schema, integrity, coverage, dependency policy, and relay health",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		observedAt, err := bdcompat.ParseEvaluationTime(at, nil)
		if err != nil {
			return err
		}
		if probeTimeout <= 0 {
			return bdcompat.UsageError("doctor", "probe_timeout_invalid",
				fmt.Errorf("--probe-timeout must be positive"))
		}
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		if options.timeout <= 0 {
			return bdcompat.UsageError("doctor", "timeout_invalid", fmt.Errorf("--timeout must be positive"))
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), options.timeout)
		defer cancel()

		doctor, err := options.runtime().NewDoctorService(ctx, cliapp.DoctorServiceRequest{
			Repository: config.RepositoryAddr, IndexPath: config.IndexPath,
			DependencyPolicy: options.dependencyPolicy,
			PolicyRelays:     policyRelays, ProbeRelays: config.Relays,
		})
		if err != nil {
			return bdcompat.WithCommand("doctor", err)
		}
		defer doctor.Close()

		report, err := doctor.Service.Doctor(ctx, hygiene.DoctorRequest{
			Repository: config.RepositoryAddr, Relays: config.Relays,
			ProbeTimeout: probeTimeout, ObservedAt: observedAt,
			AllowIncomplete: options.allowIncomplete,
		})
		if err != nil {
			return bdcompat.WithCommand("doctor", err)
		}
		return runHygiene(cmd, options, "doctor", hygieneRun{
			status: report.Status, payload: report,
			text:    func(w io.Writer) error { return writeDoctorText(w, report) },
			failure: fmt.Errorf("doctor check failed: %d failing diagnostic(s)", report.FailedChecks),
		})
	}
	cmd.Flags().StringVar(&at, "at", "", "Observation instant as RFC3339; defaults to now (UTC)")
	cmd.Flags().StringArrayVar(&policyRelays, "policy-relay", nil, "Relay to resolve the coordination policy from")
	cmd.Flags().DurationVar(&probeTimeout, "probe-timeout", probeTimeout, "Per-relay probe timeout")
	return cmd
}

func writeDoctorText(w io.Writer, report hygiene.DoctorReport) error {
	if _, err := fmt.Fprintf(w, "schema_state\t%s\npassed\t%d\nwarnings\t%d\nfailed\t%d\nskipped\t%d\n",
		report.SchemaState, report.PassedChecks, report.WarningChecks,
		report.FailedChecks, report.SkippedChecks); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "code\tstatus\tseverity\tsubject\tremediation\tdetail"); err != nil {
		return err
	}
	for _, diagnostic := range report.Diagnostics {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			diagnostic.Code, diagnostic.Status, diagnostic.Severity, cell(diagnostic.Subject),
			diagnostic.Remediation, cell(diagnostic.Detail)); err != nil {
			return err
		}
	}
	return nil
}
