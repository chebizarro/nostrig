package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// roadmapListEnvelope is the stable JSON shape of a local roadmap read.
type roadmapListEnvelope struct {
	Schema     string                 `json:"schema"`
	Repository string                 `json:"repository"`
	Entries    []project.RoadmapEntry `json:"entries"`
	Proof      project.GraphProof     `json:"proof"`
	Gaps       []project.GraphGap     `json:"gaps"`
}

// projectRollupEnvelope is the stable JSON shape of a local rollup read.
type projectRollupEnvelope struct {
	Schema     string               `json:"schema"`
	Repository string               `json:"repository"`
	Rollup     project.RollupResult `json:"rollup"`
}

// openProjectGraph builds one graph snapshot from the local index.
func openProjectGraph(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, project.GraphSnapshot, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, project.GraphSnapshot{}, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, project.GraphSnapshot{}, exitError(exitIncomplete, fmt.Errorf("open project index: %w", err))
	}
	input, err := project.IndexStoreSnapshotSource{Store: store}.Snapshot(cmd.Context(), opts.repoAddr)
	if err != nil {
		store.Close()
		return nil, project.GraphSnapshot{}, err
	}
	return store, project.BuildGraph(input), nil
}

// newRoadmapCmd is the roadmap read surface. It is separate from the project
// root because a roadmap is a view over every project rather than an operation
// on one, and mixing the two would suggest `roadmap` could be mutated.
func newRoadmapCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "roadmap", Short: "Read the deterministically ordered project roadmap"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newRoadmapListCmd())
	return cmd
}

func newRoadmapListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, variant string
	var includeArchived, includeRollup bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List projects in roadmap order", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			selected := protocol.ProjectVariant(strings.TrimSpace(variant))
			if selected != "" && !selected.Valid() {
				return exitError(exitUsage, fmt.Errorf("variant must be one of project, initiative, or milestone"))
			}
			store, snapshot, err := openProjectGraph(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result := project.ListRoadmap(snapshot, project.RoadmapQuery{
				Repository: opts.repoAddr, Team: strings.TrimSpace(team), Variant: selected,
				IncludeArchived: includeArchived, IncludeRollup: includeRollup, Limit: limit,
			})
			envelope := roadmapListEnvelope{
				Schema: "manifest.roadmap-list.v1", Repository: opts.repoAddr,
				Entries: result.Entries, Proof: result.Proof, Gaps: result.Gaps,
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, entry := range result.Entries {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "roadmap\t%s\t%d\t%s\t%s\t%s\t%s\t%d\t%s\n",
						entry.Scope, entry.RoadmapRank, entry.Variant, entry.Coordinate,
						entry.Status, entry.Health, entry.TaskProgressPPM, entry.Completeness); err != nil {
						return err
					}
				}
			}
			return projectGraphExit(result.Proof, opts.allowIncomplete)
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the roadmap to one team scope")
	cmd.Flags().StringVar(&variant, "variant", "", "Restrict the roadmap to one variant")
	cmd.Flags().BoolVar(&includeArchived, "include-archived", false, "Include archived projects")
	cmd.Flags().BoolVar(&includeRollup, "include-rollup", false, "Compute each entry's task progress")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of entries to return")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newProjectRollupCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{
		Use: "rollup <project-coordinate>", Short: "Compute one project's task and subproject progress", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, snapshot, err := openProjectGraph(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result := project.ComputeRollup(snapshot, strings.TrimSpace(args[0]))
			envelope := projectRollupEnvelope{Schema: "manifest.project-rollup.v1", Repository: opts.repoAddr, Rollup: result}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if _, err := fmt.Fprintf(cmd.OutOrStdout(), "project-rollup\t%s\t%d\t%d\t%d\t%d\t%s\n",
				result.Coordinate, result.Tasks.TotalCount, result.Tasks.CompletedNumerator,
				result.Tasks.ActionableDenominator, result.Tasks.ProgressPPM, result.Proof.Completeness); err != nil {
				return err
			}
			return projectGraphExit(result.Proof, opts.allowIncomplete)
		},
	}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// projectGraphExit maps graph evidence onto the native exit table. A rollup or
// roadmap computed over a graph with a missing node, a cycle, or an unsettled
// coverage record is not authoritative, and saying so is the whole point.
func projectGraphExit(proof project.GraphProof, allowIncomplete bool) error {
	if proof.Authoritative || allowIncomplete {
		return nil
	}
	return exitError(exitIncomplete, fmt.Errorf("project graph evidence is %s: %s", proof.Completeness, proof.Reason))
}
