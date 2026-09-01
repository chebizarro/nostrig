package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// withGraph loads exactly one policy-bound dependency snapshot for the
// invocation. Every graph command shares it, so the ready set, the tree, and
// the cycle report can never describe different generations.
func withGraph(cmd *cobra.Command, options *globalOptions, fn func(context.Context, dependency.GraphSnapshot, dependency.Policy) error) error {
	return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
		policy, err := cliapp.LoadDependencyPolicy(options.dependencyPolicy, config.RepositoryAddr)
		if err != nil {
			return err
		}
		snapshot, err := options.runtime().LoadGraph(ctx, store, cliapp.GraphRequest{
			Repository: config.RepositoryAddr, Policy: policy,
		})
		if err != nil {
			return err
		}
		if err := cliapp.QualifyGraph(snapshot, options.allowIncomplete); err != nil {
			return err
		}
		return fn(ctx, snapshot, policy)
	})
}

func newReadyCmd(options *globalOptions) *cobra.Command {
	var explain bool
	var at string
	cmd := &cobra.Command{
		Use:   "ready",
		Short: "List ready tasks, optionally with --explain reasons",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		evaluatedAt, err := bdcompat.ParseEvaluationTime(at, nil)
		if err != nil {
			return err
		}
		return withGraph(cmd, options, func(ctx context.Context, snapshot dependency.GraphSnapshot, policy dependency.Policy) error {
			result, err := options.runtime().EvaluateReadiness(ctx, cliapp.ReadinessRequest{
				Repository: snapshot.Repository, Policy: policy, Snapshot: snapshot, EvaluatedAt: evaluatedAt,
			})
			if err != nil {
				return err
			}
			views, err := readyViews(snapshot, result)
			if err != nil {
				return err
			}
			if err := qualifyViews(views, options.allowIncomplete); err != nil {
				return err
			}
			payload := map[string]any{
				"ready": views, "ready_count": len(views),
				"generation_id": result.GenerationID, "snapshot_token": result.SnapshotToken,
				"policy_revision": result.PolicyRevision, "evaluated_at": result.EvaluatedAt,
				"completeness": result.Completeness, "gaps": nonNilGaps(result.Gaps),
			}
			if explain {
				// --explain must account for every task the graph excluded, so
				// the caller can see why work is not ready, not merely what is.
				payload["excluded"] = nonNilExcluded(result.Excluded)
				payload["excluded_count"] = len(result.Excluded)
			}
			return emit(cmd, options, "ready", payload, func(w io.Writer) error {
				if err := writeTaskTable(w, views); err != nil {
					return err
				}
				if !explain {
					return nil
				}
				for _, excluded := range result.Excluded {
					for _, reason := range excluded.Reasons {
						if _, err := fmt.Fprintf(w, "excluded\t%s\t%s\t%s\t%s\t%s\t%s\n",
							excluded.TaskID, reason.Code, reason.Relation, reason.EdgeID,
							reason.Target, cell(reason.Detail)); err != nil {
							return err
						}
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().BoolVar(&explain, "explain", false, "Also report every excluded task and the reasons it is not ready")
	cmd.Flags().StringVar(&at, "at", "", "Evaluation instant as RFC3339; defaults to now (UTC)")
	return cmd
}

func readyViews(snapshot dependency.GraphSnapshot, result dependency.ReadinessResult) ([]bdcompat.TaskView, error) {
	tasks := make(map[string]dependency.GraphTask, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		tasks[task.TaskID] = task
	}
	views := make([]bdcompat.TaskView, 0, len(result.Ready))
	for _, ready := range result.Ready {
		task, ok := tasks[ready.TaskID]
		if !ok {
			return nil, cliapp.Integrity("ready_task_missing", fmt.Errorf(
				"readiness reported task %s that is absent from its own snapshot", ready.TaskID))
		}
		views = append(views, taskViewFrom(task.State, ""))
	}
	return views, nil
}

func newDepCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "dep",
		Short:         "Inspect the dependency graph",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			return bdcompat.UsageError(cmd.CommandPath(), "unknown_command",
				fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
		},
	}
	cmd.AddCommand(newDepTreeCmd(options), newDepCyclesCmd(options), newDepAddCmd(options), newDepRemoveCmd(options))
	return cmd
}

func newDepTreeCmd(options *globalOptions) *cobra.Command {
	var direction string
	var maxDepth, maxNodes int
	cmd := &cobra.Command{
		Use:   "tree <id>",
		Short: "Inspect the dependency tree around a task",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			resolved, err := options.runtime().ResolveTaskIdentifier(ctx, store, cliapp.ResolveTaskIdentifierRequest{
				Repository: config.RepositoryAddr, Identifier: args[0],
			})
			if err != nil {
				return err
			}
			policy, err := cliapp.LoadDependencyPolicy(options.dependencyPolicy, config.RepositoryAddr)
			if err != nil {
				return err
			}
			snapshot, err := options.runtime().LoadGraph(ctx, store, cliapp.GraphRequest{
				Repository: config.RepositoryAddr, Policy: policy,
			})
			if err != nil {
				return err
			}
			report, err := options.runtime().InspectTree(snapshot, policy, dependency.TreeRequest{
				RootTaskID: resolved.Key.TaskID,
				Direction:  dependency.TreeDirection(strings.TrimSpace(direction)),
				MaxDepth:   maxDepth, MaxNodes: maxNodes,
			})
			if err != nil {
				return err
			}
			// A bounded traversal is not the whole tree. Without an explicit
			// opt-in, a truncated report is withheld rather than presented as
			// complete.
			if report.Truncated && !options.allowIncomplete {
				return cliapp.Incomplete("tree_truncated",
					"rerun with --allow-incomplete, or narrow --max-depth/--max-nodes",
					fmt.Errorf("dependency tree for %s is truncated (%s)", resolved.Key.TaskID, report.TruncationReason))
			}
			return emit(cmd, options, "dep tree", report, func(w io.Writer) error {
				return writeTreeText(w, report)
			})
		})
	}
	cmd.Flags().StringVar(&direction, "direction", string(dependency.TreeDependencies),
		"Traversal direction: dependencies, dependents, or both")
	cmd.Flags().IntVar(&maxDepth, "max-depth", 0, "Maximum traversal depth")
	cmd.Flags().IntVar(&maxNodes, "max-nodes", 0, "Maximum nodes to expand")
	return cmd
}

func writeTreeText(w io.Writer, report dependency.TreeReport) error {
	if _, err := fmt.Fprintln(w, "depth\tid\tstatus\tboundary\tmissing\ttitle"); err != nil {
		return err
	}
	for _, node := range report.Nodes {
		if _, err := fmt.Fprintf(w, "%d\t%s%s\t%s\t%s\t%s\t%s\n",
			node.Depth, strings.Repeat("  ", node.Depth), node.TaskID, cell(node.Status),
			boolCell(node.Boundary), boolCell(node.Missing), cell(node.Title)); err != nil {
			return err
		}
	}
	for _, edge := range report.Edges {
		if _, err := fmt.Fprintf(w, "edge\t%s\t%s\t%s\t%s\n",
			edge.Source, edge.Target, edge.Relation, edge.EdgeID); err != nil {
			return err
		}
	}
	if report.Truncated {
		if _, err := fmt.Fprintf(w, "truncated\t%s\n", cell(report.TruncationReason)); err != nil {
			return err
		}
	}
	return nil
}

func newDepCyclesCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cycles",
		Short: "Report dependency cycles",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withGraph(cmd, options, func(ctx context.Context, snapshot dependency.GraphSnapshot, policy dependency.Policy) error {
			report := options.runtime().FindCycles(snapshot, policy)
			return emit(cmd, options, "dep cycles", report, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "cycle\ttasks"); err != nil {
					return err
				}
				for index, cycle := range report.Cycles {
					if _, err := fmt.Fprintf(w, "%d\t%s\n", index, strings.Join(cycle.Tasks, ",")); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	return cmd
}

func nonNilGaps(gaps []dependency.ReadinessGap) []dependency.ReadinessGap {
	if gaps == nil {
		return []dependency.ReadinessGap{}
	}
	return gaps
}

func nonNilExcluded(excluded []dependency.ExcludedTask) []dependency.ExcludedTask {
	if excluded == nil {
		return []dependency.ExcludedTask{}
	}
	return excluded
}
