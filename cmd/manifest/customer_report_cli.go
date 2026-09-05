package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/customerreport"
)

// newCustomerReportCmd derives the customer/SLA attainment report from
// retained canonical history. A report is a derivation citing its evidence
// frontier: nothing is stored, and rerunning it over the same corpus at the
// same frontier reproduces the same bytes.
func newCustomerReportCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var window, customer, tier string
	cmd := &cobra.Command{Use: "report --window <from>..<to> [--customer <id>|--tier <t>]", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		from, to, err := customerreport.ParseWindow(window)
		if err != nil {
			return exitError(exitUsage, err)
		}
		if strings.TrimSpace(customer) != "" && strings.TrimSpace(tier) != "" {
			return exitError(exitUsage, fmt.Errorf("--customer and --tier are mutually exclusive"))
		}
		store, repo, _, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		report, err := customerreport.Derive(cmd.Context(), store, customerreport.Request{
			Repository: repo, WindowFrom: from, WindowTo: to,
			Filter: customerreport.Filter{Customer: strings.TrimSpace(customer), Tier: strings.TrimSpace(tier)},
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), report)
		}
		out := cmd.OutOrStdout()
		if _, err := fmt.Fprintf(out, "window\t%d..%d\ncompleteness\t%s\n", report.WindowFrom, report.WindowTo, report.Completeness); err != nil {
			return err
		}
		for _, reason := range report.CompletenessReasons {
			if _, err := fmt.Fprintf(out, "reason\t%s\n", reason); err != nil {
				return err
			}
		}
		row := func(scope string, a customerreport.AggregateV1) error {
			_, err := fmt.Fprintf(out, "%s\tsubmitted=%d admitted=%d decided=%d withdrawn=%d\tresponse a/b/o=%d/%d/%d\tresolution a/b/o=%d/%d/%d\n",
				scope, a.Submitted, a.Admitted, a.Decided, a.Withdrawn,
				a.ResponseAttained, a.ResponseBreached, a.ResponseOpen,
				a.ResolutionAttained, a.ResolutionBreached, a.ResolutionOpen)
			return err
		}
		if err := row("totals", report.Totals); err != nil {
			return err
		}
		for _, entry := range report.Customers {
			if err := row("customer:"+entry.Customer, entry.Aggregate); err != nil {
				return err
			}
		}
		for _, entry := range report.Tiers {
			if err := row("tier:"+entry.Tier, entry.Aggregate); err != nil {
				return err
			}
		}
		_, err = fmt.Fprintf(out, "frontier\t%s\nfacts\t%s\n", report.EvidenceFrontierDigest, report.FactsDigest)
		return err
	}}
	cmd.Flags().StringVar(&window, "window", "", "Report window as <from>..<to> (unix seconds or RFC3339)")
	cmd.Flags().StringVar(&customer, "customer", "", "Restrict to one customer directory ID")
	cmd.Flags().StringVar(&tier, "tier", "", "Restrict to one customer tier")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
