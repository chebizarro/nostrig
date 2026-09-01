package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/history"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/search"
	"github.com/spf13/cobra"
)

func newHistoryCmd(options *globalOptions) *cobra.Command {
	var limit int
	var cursor string
	cmd := &cobra.Command{
		Use:   "history <id>",
		Short: "Show the indexed timeline for a task",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().Timeline(ctx, store, cliapp.TimelineRequest{
				Repository: config.RepositoryAddr, Identifier: args[0], Limit: limit,
				Cursor: cursor, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			payload := map[string]any{
				"id":           bdcompat.DisplayIdentifier(result.Identifier.Key.TaskID, result.Identifier.DisplayAlias, ""),
				"canonical_id": result.Identifier.Key.TaskID,
				"entries":      nonNilEntries(result.Entries),
				"next_cursor":  result.NextCursor,
				"evidence":     result.Evidence,
			}
			return emit(cmd, options, "history", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "occurred_at\tevent_id\tactor\toperation\tdisposition\teffect"); err != nil {
					return err
				}
				for _, entry := range result.Entries {
					occurred := entry.OccurredAt
					if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
						timestampCell(&occurred), entry.EventID, cell(entry.Actor),
						entry.Operation, entry.Disposition, entry.Effect); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum timeline entries to return")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque pagination cursor from a previous page")
	return cmd
}

func newDiffCmd(options *globalOptions) *cobra.Command {
	var from, to string
	var localVsRelay bool
	cmd := &cobra.Command{
		Use:   "diff <id>",
		Short: "Diff two task revisions or local against relay",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// --from/--to and --local-vs-relay stay mutually exclusive, matching the
		// native command: a mixed request has no single meaning.
		if localVsRelay && (strings.TrimSpace(from) != "" || strings.TrimSpace(to) != "") {
			return bdcompat.UsageError("diff", "diff_selector_conflict",
				fmt.Errorf("--local-vs-relay cannot be combined with --from or --to"))
		}
		if !localVsRelay && strings.TrimSpace(from) == "" && strings.TrimSpace(to) == "" {
			return bdcompat.UsageError("diff", "diff_selector_required",
				fmt.Errorf("provide --from and --to, or --local-vs-relay"))
		}
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			if localVsRelay {
				// Relay comparison needs network evidence this offline read path
				// deliberately does not acquire.
				return cliapp.NotImplemented("diff_local_vs_relay_unavailable",
					"use manifest task diff --local-vs-relay, which owns the relay comparison path",
					fmt.Errorf("bd diff --local-vs-relay requires the native relay diff path"))
			}
			result, err := options.runtime().Diff(ctx, store, cliapp.DiffRequest{
				Repository: config.RepositoryAddr, Identifier: args[0],
				Request: history.DiffRequest{
					From:            history.RevisionSelector{EventID: strings.TrimSpace(from)},
					To:              history.RevisionSelector{EventID: strings.TrimSpace(to)},
					AllowIncomplete: options.allowIncomplete,
				},
				AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			payload := map[string]any{
				"id":           bdcompat.DisplayIdentifier(result.Identifier.Key.TaskID, result.Identifier.DisplayAlias, ""),
				"canonical_id": result.Identifier.Key.TaskID,
				"from":         result.Diff.From,
				"to":           result.Diff.To,
				"diffs":        nonNilDiffs(result.Diff.Diffs),
			}
			return emit(cmd, options, "diff", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "path\tkind\tbefore\tafter"); err != nil {
					return err
				}
				for _, diff := range result.Diff.Diffs {
					if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
						diff.Path, diff.Kind, cell(string(diff.Before)), cell(string(diff.After))); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().StringVar(&from, "from", "", "Source revision event ID")
	cmd.Flags().StringVar(&to, "to", "", "Target revision event ID")
	cmd.Flags().BoolVar(&localVsRelay, "local-vs-relay", false, "Compare the local revision against relays")
	return cmd
}

func newDuplicatesCmd(options *globalOptions) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "duplicates <id>",
		Short: "List recorded duplicate links for a task",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().Duplicates(ctx, store, cliapp.DuplicatesRequest{
				Repository: config.RepositoryAddr, Identifier: args[0], Limit: limit,
				AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			payload := map[string]any{
				"id":           bdcompat.DisplayIdentifier(result.Identifier.Key.TaskID, result.Identifier.DisplayAlias, ""),
				"canonical_id": result.Identifier.Key.TaskID,
				"links":        nonNilLinks(result.Result.Links),
				"evidence":     result.Result.Evidence,
			}
			return emit(cmd, options, "duplicates", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "mode\tsource\ttarget"); err != nil {
					return err
				}
				for _, link := range result.Result.Links {
					if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n",
						link.Mode, link.Source.Key.TaskID, link.TargetTaskID); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum duplicate links to return")
	return cmd
}

func newFindDuplicatesCmd(options *globalOptions) *cobra.Command {
	var threshold int32
	var limit int
	var includeLinked bool
	cmd := &cobra.Command{
		Use:   "find-duplicates",
		Short: "Score likely duplicate task pairs lexically",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// An out-of-range threshold is a bad argument, not an internal failure.
		// Validating here keeps the classification honest: unset means "use the
		// documented default", and anything else must name a real score.
		if threshold < 0 || threshold > search.DuplicateScoreMaxPPM {
			return bdcompat.WithCommand("find-duplicates", cliapp.Usage("invalid_threshold",
				fmt.Errorf("--threshold-ppm must be between 1 and %d, or omitted for the default of %d",
					search.DuplicateScoreMaxPPM, indexer.DefaultDuplicateThresholdPPM)))
		}
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().FindDuplicates(ctx, store, indexer.FindDuplicatesQuery{
				Repository: config.RepositoryAddr, ThresholdPPM: threshold,
				IncludeLinked: includeLinked, Limit: limit,
			}, options.allowIncomplete)
			if err != nil {
				return err
			}
			payload := map[string]any{
				"scoring_version": result.ScoringVersion, "threshold_ppm": result.ThresholdPPM,
				"pairs": nonNilPairs(result.Pairs), "next_cursor": result.NextCursor,
				"evidence": result.Evidence,
			}
			return emit(cmd, options, "find-duplicates", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "score_ppm\tclassification\tleft\tright\tshared_terms"); err != nil {
					return err
				}
				for _, pair := range result.Pairs {
					if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\n",
						pair.ScorePPM, pair.Classification, pair.Left.Key.TaskID,
						pair.Right.Key.TaskID, pair.SharedTerms); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().Int32Var(&threshold, "threshold-ppm", 0,
		fmt.Sprintf("Minimum similarity score in parts per million (1-%d; default %d)",
			search.DuplicateScoreMaxPPM, indexer.DefaultDuplicateThresholdPPM))
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum candidate pairs to return")
	cmd.Flags().BoolVar(&includeLinked, "include-linked", false, "Include pairs already linked as duplicates")
	return cmd
}

func nonNilEntries(entries []history.HistoryEntry) []history.HistoryEntry {
	if entries == nil {
		return []history.HistoryEntry{}
	}
	return entries
}

func nonNilDiffs(diffs []history.FieldDiff) []history.FieldDiff {
	if diffs == nil {
		return []history.FieldDiff{}
	}
	return diffs
}

func nonNilLinks(links []indexer.TaskDuplicateLink) []indexer.TaskDuplicateLink {
	if links == nil {
		return []indexer.TaskDuplicateLink{}
	}
	return links
}

func nonNilPairs(pairs []indexer.TaskDuplicatePair) []indexer.TaskDuplicatePair {
	if pairs == nil {
		return []indexer.TaskDuplicatePair{}
	}
	return pairs
}
