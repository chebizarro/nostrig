package main

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// withStore resolves the workspace, opens one read-only index for the bounded
// invocation, and guarantees the handle is closed. Every bd read runs through
// exactly this path, so no command can invent its own store lifecycle.
func withStore(cmd *cobra.Command, options *globalOptions, fn func(context.Context, indexstore.Store, bdcompat.ResolvedConfig) error) error {
	config, err := options.resolveWorkspace(cmd)
	if err != nil {
		return err
	}
	command := commandPathOf(cmd)
	resolved := cliapp.ResolvedIndexedRead{
		RepositoryAddr: config.RepositoryAddr, IndexPath: config.IndexPath,
		Relays: config.Relays, Timeout: options.timeout, AllowIncomplete: options.allowIncomplete,
	}
	err = options.runtime().WithIndexedStore(cmd.Context(), resolved, func(ctx context.Context, store indexstore.Store) error {
		return fn(ctx, store, config)
	})
	return bdcompat.WithCommand(command, err)
}

func addListFilterFlags(cmd *cobra.Command, filter *bdcompat.ListFilter) {
	flags := cmd.Flags()
	flags.StringArrayVar(&filter.Statuses, "status", nil, "Filter by bd status: open, in_progress, blocked, deferred, closed")
	flags.StringArrayVar(&filter.Priorities, "priority", nil, "Filter by priority 0..4 or P0..P4")
	flags.StringVar(&filter.Assignee, "assignee", "", "Filter by assignee")
	flags.StringVar(&filter.IssueType, "type", "", "Filter by issue type")
	flags.StringArrayVar(&filter.Labels, "label", nil, "Require a label; repeat to require several")
	flags.StringVar(&filter.Parent, "parent", "", "Filter by parent task identifier")
	flags.IntVar(&filter.Limit, "limit", 0, "Maximum rows to return")
	flags.StringVar(&filter.Cursor, "cursor", "", "Opaque pagination cursor from a previous page")
	flags.StringVar(&filter.Sort, "sort", "", "Sort by created, updated, priority, or id")
	flags.BoolVar(&filter.Reverse, "reverse", false, "Reverse the sort direction")
	flags.BoolVar(&filter.IncludeDeleted, "include-deleted", false, "Include recoverably deleted tasks")
}

func newShowCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show one task from the local index",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().Show(ctx, store, cliapp.ShowRequest{
				Repository: config.RepositoryAddr, Identifier: args[0], AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			view := taskViewFrom(result.Show.Task, result.Identifier.DisplayAlias)
			if err := qualifyViews([]bdcompat.TaskView{view}, options.allowIncomplete); err != nil {
				return err
			}
			payload := map[string]any{
				"task":          view,
				"resolved_by":   string(result.Identifier.Kind),
				"dependencies":  nonNilDependencies(result.Show.Dependencies),
				"comment_count": len(result.Show.Comments),
				"evidence":      result.Show.Evidence,
			}
			return emit(cmd, options, "show", payload, func(w io.Writer) error {
				return writeShowText(w, view, result)
			})
		})
	}
	return cmd
}

func writeShowText(w io.Writer, view bdcompat.TaskView, result cliapp.ShowResult) error {
	rows := [][2]string{
		{"id", view.DisplayID},
		{"canonical_id", view.CanonicalID},
		{"status", string(view.Status)},
		{"priority", priorityCell(view)},
		{"pinned", boolCell(view.Pinned)},
		{"hooked", boolCell(view.Hooked)},
		{"title", cell(view.Title)},
		{"assignee", cell(result.Show.Task.Assignee)},
		{"created_at", timestampCell(result.Show.Task.CreatedAt)},
		{"updated_at", timestampCell(result.Show.Task.UpdatedAt)},
		{"dependencies", strconv.Itoa(len(result.Show.Dependencies))},
		{"comments", strconv.Itoa(len(result.Show.Comments))},
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(w, "%s\t%s\n", row[0], row[1]); err != nil {
			return err
		}
	}
	if view.Canceled {
		if _, err := fmt.Fprintf(w, "canceled\tyes\n"); err != nil {
			return err
		}
	}
	for _, reason := range view.IncompleteReasons {
		if _, err := fmt.Fprintf(w, "incomplete\t%s\n", cell(reason)); err != nil {
			return err
		}
	}
	return nil
}

func newListCmd(options *globalOptions) *cobra.Command {
	filter := bdcompat.ListFilter{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tasks from the local index",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			query, err := filter.TaskQuery(config.RepositoryAddr)
			if err != nil {
				return err
			}
			result, err := options.runtime().List(ctx, store, cliapp.ListRequest{
				Query: query, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			views, err := taskViewsFromRecords(result.Tasks)
			if err != nil {
				return err
			}
			if err := qualifyViews(views, options.allowIncomplete); err != nil {
				return err
			}
			payload := map[string]any{
				"tasks": views, "count": len(views),
				"next_cursor": result.NextCursor, "evidence": result.Evidence,
			}
			return emit(cmd, options, "list", payload, func(w io.Writer) error {
				return writeTaskTable(w, views)
			})
		})
	}
	addListFilterFlags(cmd, &filter)
	return cmd
}

func newCountCmd(options *globalOptions) *cobra.Command {
	filter := bdcompat.ListFilter{}
	cmd := &cobra.Command{
		Use:   "count",
		Short: "Count tasks matching a filter",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			query, err := filter.TaskQuery(config.RepositoryAddr)
			if err != nil {
				return err
			}
			result, err := options.runtime().Count(ctx, store, cliapp.ListRequest{
				Query: query, AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			payload := map[string]any{"count": result.Count, "evidence": result.Evidence}
			return emit(cmd, options, "count", payload, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "%d\n", result.Count)
				return err
			})
		})
	}
	addListFilterFlags(cmd, &filter)
	return cmd
}

func newSearchCmd(options *globalOptions) *cobra.Command {
	filter := bdcompat.ListFilter{}
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search tasks lexically in the local index",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			query, err := filter.TaskQuery(config.RepositoryAddr)
			if err != nil {
				return err
			}
			result, err := options.runtime().Search(ctx, store, cliapp.SearchRequest{
				Query: indexstore.SearchQuery{
					Text: args[0], Filter: query, Limit: query.Limit, Cursor: query.Cursor,
				},
				AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			hits := make([]map[string]any, 0, len(result.Hits))
			views := make([]bdcompat.TaskView, 0, len(result.Hits))
			for _, hit := range result.Hits {
				projected, err := taskViewsFromRecords([]indexstore.TaskRecord{hit.Task})
				if err != nil {
					return err
				}
				views = append(views, projected[0])
				hits = append(hits, map[string]any{
					"task": projected[0], "score": hit.Score,
					"matched_fields": hit.MatchedFields, "snippet": hit.Snippet,
				})
			}
			if err := qualifyViews(views, options.allowIncomplete); err != nil {
				return err
			}
			payload := map[string]any{
				"terms": result.Terms, "hits": hits, "count": len(hits),
				"next_cursor": result.NextCursor, "evidence": result.Evidence,
			}
			return emit(cmd, options, "search", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "score\t"+taskTableHeader); err != nil {
					return err
				}
				for index, view := range views {
					if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
						result.Hits[index].Score, view.DisplayID, view.Status, priorityCell(view),
						boolCell(view.Pinned), boolCell(view.Hooked), cell(view.Title)); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	addListFilterFlags(cmd, &filter)
	return cmd
}

// nonNilDependencies keeps empty collections as arrays rather than null, which
// is the documented JSON contract for every bd read result.
func nonNilDependencies(records []indexstore.DependencyRecord) []indexstore.DependencyRecord {
	if records == nil {
		return []indexstore.DependencyRecord{}
	}
	return records
}
