package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/analytics"
)

// newAnalyticsCmd groups the analytics derivations. A series is a derivation
// citing its evidence frontier: nothing is stored, and rerunning it over the
// same corpus at the same frontier reproduces the same bytes.
func newAnalyticsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "analytics", Short: "Derive analytics series from retained canonical history"}
	cmd.AddCommand(newAnalyticsSeriesCmd())
	return cmd
}

func newAnalyticsSeriesCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var measure, dimension, window, bucket string
	cmd := &cobra.Command{Use: "series --measure <m> --dimension <d> --window <from>..<to> [--bucket day|week]", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		from, to, err := analytics.ParseWindow(window)
		if err != nil {
			return exitError(exitUsage, err)
		}
		request := analytics.Request{
			Measure: analytics.MeasureV1(measure), Dimension: analytics.DimensionV1(dimension),
			WindowFrom: from, WindowTo: to, Bucket: analytics.BucketV1(bucket),
		}
		if !request.Measure.Valid() || !request.Dimension.Valid() {
			return exitError(exitUsage, fmt.Errorf("--measure is one of throughput|cycle_time|lead_time|wip|scope_change|points and --dimension one of team|project|cycle|state_category|assignee|customer_tier; both vocabularies are closed"))
		}
		if bucket == "" {
			request.Bucket = analytics.BucketWindow
		}
		if !request.Bucket.Valid() {
			return exitError(exitUsage, fmt.Errorf("--bucket is day or week, or omitted for one whole-window bucket"))
		}
		store, repo, _, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		request.Repository = repo
		series, err := analytics.Derive(cmd.Context(), store, request)
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), series)
		}
		out := cmd.OutOrStdout()
		if _, err := fmt.Fprintf(out, "measure\t%s\ndimension\t%s\nwindow\t%d..%d\nbucket\t%s\ncompleteness\t%s\n",
			series.Measure, series.Dimension, series.WindowFrom, series.WindowTo, series.Bucket, series.Completeness); err != nil {
			return err
		}
		for _, reason := range series.CompletenessReasons {
			if _, err := fmt.Fprintf(out, "reason\t%s\n", reason); err != nil {
				return err
			}
		}
		row := func(scope string, from, to int64, a analytics.BucketAggregateV1) error {
			_, err := fmt.Fprintf(out, "%s\t%d..%d\ttasks=%d estimated=%d points=%d\tsamples=%d sum_seconds=%d\tadded=%d removed=%d\n",
				scope, from, to, a.Tasks, a.EstimatedTasks, a.Points, a.Samples, a.SumSeconds, a.PointsAdded, a.PointsRemoved)
			return err
		}
		emit := func(scope string, group analytics.GroupSeriesV1) error {
			for _, bucket := range group.Buckets {
				if err := row(scope, bucket.From, bucket.To, bucket.Aggregate); err != nil {
					return err
				}
			}
			return row(scope+":total", series.WindowFrom, series.WindowTo, group.Aggregate)
		}
		if err := emit("totals", series.Totals); err != nil {
			return err
		}
		for _, group := range series.Groups {
			if err := emit(string(series.Dimension)+":"+group.Value, group); err != nil {
				return err
			}
		}
		_, err = fmt.Fprintf(out, "frontier\t%s\nfacts\t%s\n", series.EvidenceFrontierDigest, series.FactsDigest)
		return err
	}}
	cmd.Flags().StringVar(&measure, "measure", "", "Series measure (throughput|cycle_time|lead_time|wip|scope_change|points)")
	cmd.Flags().StringVar(&dimension, "dimension", "", "Series dimension (team|project|cycle|state_category|assignee|customer_tier)")
	cmd.Flags().StringVar(&window, "window", "", "Series window as <from>..<to> (unix seconds or RFC3339)")
	cmd.Flags().StringVar(&bucket, "bucket", "", "Bucket width: day or week; omitted means one whole-window bucket")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
