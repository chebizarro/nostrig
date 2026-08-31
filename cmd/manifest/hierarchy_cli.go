package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

type taskChildrenEnvelope struct {
	Schema           string                      `json:"schema"`
	Repository       string                      `json:"repository"`
	ActiveGeneration string                      `json:"active_generation"`
	HierarchyDigest  string                      `json:"hierarchy_digest"`
	Evidence         indexer.TaskReadEvidence    `json:"evidence"`
	Root             indexer.TaskHierarchyNode   `json:"root"`
	Results          []indexer.TaskHierarchyNode `json:"results"`
	NextCursor       string                      `json:"next_cursor,omitempty"`
}

type epicStatusEnvelope struct {
	Schema           string                   `json:"schema"`
	Repository       string                   `json:"repository"`
	ActiveGeneration string                   `json:"active_generation"`
	HierarchyDigest  string                   `json:"hierarchy_digest"`
	Evidence         indexer.TaskReadEvidence `json:"evidence"`
	Result           indexer.EpicStatusResult `json:"result"`
}

type epicCloseOutcome struct {
	Eligibility indexer.EpicEligibilityResult `json:"eligibility"`
	Mutation    *mutationEnvelope             `json:"mutation,omitempty"`
}

type epicCloseEligibleEnvelope struct {
	Schema           string                   `json:"schema"`
	Repository       string                   `json:"repository"`
	ActiveGeneration string                   `json:"active_generation"`
	HierarchyDigest  string                   `json:"hierarchy_digest"`
	Evidence         indexer.TaskReadEvidence `json:"evidence"`
	Results          []epicCloseOutcome       `json:"results"`
	NextCursor       string                   `json:"next_cursor,omitempty"`
}

func newTaskChildrenCmd() *cobra.Command {
	opts := indexedReadOptions{}
	var recursive, includeDeleted bool
	var maxDepth, limit int
	var cursor string
	cmd := &cobra.Command{
		Use: "children <id>", Args: cobra.ExactArgs(1), Short: "Read direct children or descendants from the active hierarchy index",
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 || limit > 500 {
				return exitError(exitUsage, fmt.Errorf("--limit must be between 1 and 500"))
			}
			if maxDepth < 1 || maxDepth > indexstore.MaxHierarchyDepth {
				return exitError(exitUsage, fmt.Errorf("--max-depth must be between 1 and %d", indexstore.MaxHierarchyDepth))
			}
			if !recursive && cmd.Flags().Changed("max-depth") {
				return exitError(exitUsage, fmt.Errorf("--max-depth requires --recursive"))
			}
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				result, err := indexer.ReadTaskChildren(ctx, store, indexstore.HierarchyQuery{
					Repository: opts.repoAddr, RootTaskID: args[0], Recursive: recursive, IncludeDeleted: includeDeleted,
					MaxDepth: maxDepth, Limit: limit, Cursor: cursor, AllowIncomplete: opts.allowIncomplete,
				})
				if err != nil {
					return err
				}
				if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
					return err
				}
				envelope := taskChildrenEnvelope{Schema: "nostrig.task-children.v1", Repository: result.Repository,
					ActiveGeneration: result.GenerationID, HierarchyDigest: result.Proof.HierarchyDigest, Evidence: result.Evidence,
					Root: result.Root, Results: append([]indexer.TaskHierarchyNode(nil), result.Nodes...), NextCursor: result.NextCursor}
				if agentJSON(cmd) {
					return writeJSON(cmd.OutOrStdout(), envelope)
				}
				for _, node := range envelope.Results {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%d\t%s\t%s\n", node.Key.TaskID, node.ParentID, node.Depth, node.Task.Status, node.Task.Title); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().BoolVar(&recursive, "recursive", false, "Traverse the descendant tree breadth-first")
	cmd.Flags().IntVar(&maxDepth, "max-depth", indexstore.DefaultHierarchyMaxDepth, "Maximum recursive depth")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include deleted descendants")
	cmd.Flags().IntVar(&limit, "limit", 100, "Hierarchy page size (1-500)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque generation-bound hierarchy cursor")
	return cmd
}

func newEpicCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "epic", Short: "Indexed epic hierarchy and close eligibility"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newEpicStatusCmd(), newEpicCloseEligibleCmd())
	return cmd
}

func newEpicStatusCmd() *cobra.Command {
	opts := indexedReadOptions{}
	cmd := &cobra.Command{
		Use: "status <id>", Args: cobra.ExactArgs(1), Short: "Roll up status and progress across an epic descendant tree",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				result, err := indexer.ReadEpicStatus(ctx, store, indexer.EpicStatusQuery{
					Repository: opts.repoAddr, RootTaskID: args[0], AllowIncomplete: opts.allowIncomplete,
				})
				if err != nil {
					return err
				}
				if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
					return err
				}
				envelope := epicStatusEnvelope{Schema: "nostrig.epic-status.v1", Repository: result.Repository,
					ActiveGeneration: result.GenerationID, HierarchyDigest: result.Proof.HierarchyDigest, Evidence: result.Evidence, Result: result}
				if agentJSON(cmd) {
					return writeJSON(cmd.OutOrStdout(), envelope)
				}
				r := result.Rollup
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n", result.Root.Key.TaskID, result.Root.Task.Status,
					r.DirectDescendantCount, r.TotalDescendantCount, r.CompletedNumerator, r.ActionableDenominator, r.ProgressPPM, len(r.BlockingDescendantIDs))
				return err
			})
		},
	}
	addIndexedReadFlags(cmd, &opts)
	return cmd
}

func newEpicCloseEligibleCmd() *cobra.Command {
	opts := indexedReadOptions{}
	mutation := defaultMutationOptions()
	var limit int
	var cursor, reason string
	var closeEligible bool
	var acceptanceEvidence []string
	cmd := &cobra.Command{
		Use: "close-eligible", Short: "Evaluate live root epics and optionally close each eligible proof",
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 || limit > 500 {
				return exitError(exitUsage, fmt.Errorf("--limit must be between 1 and 500"))
			}
			if closeEligible && opts.allowIncomplete {
				return exitError(exitUsage, fmt.Errorf("--close rejects --allow-incomplete"))
			}
			if !closeEligible {
				for _, flag := range []string{"recipient", "relay", "response-timeout", "no-wait", "dry-run", "reason", "acceptance-evidence-id"} {
					if cmd.Flags().Changed(flag) {
						return exitError(exitUsage, fmt.Errorf("--%s requires --close", flag))
					}
				}
			}
			return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
				page, err := indexer.ReadTasks(ctx, store, indexstore.TaskQuery{
					Repository: opts.repoAddr, IssueTypes: []string{"epic"}, RootOnly: true, IncludeDeleted: false,
					Sort: indexstore.TaskSortTaskID, Direction: indexstore.SortAscending, Limit: limit, Cursor: cursor,
				})
				if err != nil {
					return err
				}
				if err := requireReadEvidence(page.Evidence, opts.allowIncomplete); err != nil {
					return err
				}
				envelope := epicCloseEligibleEnvelope{Schema: "nostrig.epic-close-eligible.v1", Repository: opts.repoAddr,
					ActiveGeneration: page.Evidence.GenerationID, Evidence: page.Evidence, Results: []epicCloseOutcome{}, NextCursor: page.NextCursor}
				for _, record := range page.Tasks {
					eligibility, err := indexer.ReadEpicCloseEligibility(ctx, store, indexer.EpicEligibilityQuery{
						Repository: opts.repoAddr, RootTaskID: record.Key.TaskID, AllowIncomplete: opts.allowIncomplete,
					})
					if err != nil {
						return err
					}
					if eligibility.Root.Task.ArchivedAt != nil || eligibility.Root.Task.DeletedAt != nil {
						continue
					}
					envelope.Results = append(envelope.Results, epicCloseOutcome{Eligibility: eligibility})
				}
				sort.Slice(envelope.Results, func(i, j int) bool {
					return envelope.Results[i].Eligibility.Root.Key.TaskID < envelope.Results[j].Eligibility.Root.Key.TaskID
				})
				envelope.HierarchyDigest = eligibilityPageDigest(envelope.Results)
				var firstErr error
				if closeEligible {
					for i := range envelope.Results {
						eligibility := envelope.Results[i].Eligibility
						if !eligibility.Eligible {
							continue
						}
						params := map[string]any{
							"repo_addr": opts.repoAddr, "epic_task_id": eligibility.Root.Key.TaskID,
							"expected_generation":          eligibility.GenerationID,
							"expected_hierarchy_digest":    eligibility.Proof.HierarchyDigest,
							"expected_projection_revision": eligibility.Root.ProjectionRevision,
						}
						if strings.TrimSpace(reason) != "" {
							params["close_reason"] = strings.TrimSpace(reason)
						}
						evidence := cleanStrings(acceptanceEvidence)
						if len(evidence) != 0 {
							params["acceptance_evidence_ids"] = evidence
						}
						event, buildErr := buildAgentCommand("epic-close-eligible", mutation, params)
						if buildErr != nil {
							return buildErr
						}
						outcome, mutationErr := captureAgentMutation(cmd, event, mutation, evidence)
						envelope.Results[i].Mutation = &outcome
						if firstErr == nil && mutationErr != nil {
							firstErr = mutationErr
						}
					}
				}
				if agentJSON(cmd) {
					err = writeJSON(cmd.OutOrStdout(), envelope)
				} else {
					err = emitEpicEligibilityText(cmd, envelope.Results)
				}
				if err != nil {
					return err
				}
				return firstErr
			})
		},
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().IntVar(&limit, "limit", 100, "Root epic page size (1-500)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque generation-bound root epic cursor")
	cmd.Flags().BoolVar(&closeEligible, "close", false, "Submit every eligible epic through protected task close")
	cmd.Flags().StringVar(&reason, "reason", "", "Close reason used with --close")
	cmd.Flags().StringSliceVar(&acceptanceEvidence, "acceptance-evidence-id", nil, "Acceptance or validation evidence ID used with --close")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func eligibilityPageDigest(results []epicCloseOutcome) string {
	type item struct {
		TaskID             string `json:"task_id"`
		HierarchyDigest    string `json:"hierarchy_digest"`
		ProjectionRevision string `json:"projection_revision"`
	}
	items := make([]item, 0, len(results))
	for _, result := range results {
		items = append(items, item{TaskID: result.Eligibility.Root.Key.TaskID,
			HierarchyDigest: result.Eligibility.Proof.HierarchyDigest, ProjectionRevision: result.Eligibility.Root.ProjectionRevision})
	}
	body, _ := json.Marshal(items)
	return indexstore.DigestBytes(body)
}

func captureAgentMutation(parent *cobra.Command, event *gonostr.Event, opts mutationOptions, evidence []string) (mutationEnvelope, error) {
	var output bytes.Buffer
	capture := &cobra.Command{}
	capture.SetContext(parent.Context())
	capture.SetOut(&output)
	capture.Flags().Bool("json", true, "")
	err := runAgentCommand(capture, "task.close", event, opts, evidence)
	var envelope mutationEnvelope
	if output.Len() != 0 {
		if decodeErr := json.Unmarshal(output.Bytes(), &envelope); decodeErr != nil {
			return mutationEnvelope{Schema: "nostrig.mutation.v1", Operation: "task.close", Error: decodeErr.Error()}, err
		}
	}
	if err != nil && envelope.Error == "" {
		envelope.Schema, envelope.Operation, envelope.Error = "nostrig.mutation.v1", "task.close", err.Error()
	}
	return envelope, err
}

func emitEpicEligibilityText(cmd *cobra.Command, results []epicCloseOutcome) error {
	for _, outcome := range results {
		reasons := make([]string, 0, len(outcome.Eligibility.Reasons))
		for _, reason := range outcome.Eligibility.Reasons {
			reasons = append(reasons, string(reason.Code)+":"+reason.TaskID)
		}
		mutationState := ""
		if outcome.Mutation != nil {
			mutationState = "submitted"
			if outcome.Mutation.Error != "" {
				mutationState = "error:" + outcome.Mutation.Error
			} else if outcome.Mutation.Acknowledged {
				mutationState = "closed"
			} else if outcome.Mutation.DryRun {
				mutationState = "dry-run"
			}
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%t\t%s\t%s\n", outcome.Eligibility.Root.Key.TaskID,
			outcome.Eligibility.Eligible, strings.Join(reasons, ","), mutationState); err != nil {
			return err
		}
	}
	return nil
}
