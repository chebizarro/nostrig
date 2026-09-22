package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/spf13/cobra"
)

type swarmValidationEnvelope struct {
	Schema string `json:"schema"`
	dependency.SwarmReport
}

func newSwarmCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "swarm", Short: "Read-only swarm planning validation"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newSwarmValidateCmd())
	return cmd
}

func newSwarmValidateCmd() *cobra.Command {
	opts := indexedReadOptions{}
	var policyPath, at string
	var maxDepth int
	cmd := &cobra.Command{
		Use: "validate <epic>", Args: cobra.ExactArgs(1),
		Short: "Validate an epic hierarchy and blocks subgraph without executing it",
		RunE: func(cmd *cobra.Command, args []string) error {
			evaluatedAt, err := readinessEvaluationTime(at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			policy, err := resolveSwarmSubgraphInputs(cmd, &opts, policyPath, maxDepth)
			if err != nil {
				return err
			}
			report, err := analyzeSwarmSubgraph(cmd, opts, policy, args[0], evaluatedAt, maxDepth)
			if err != nil {
				return err
			}
			incomplete := swarmReportIncomplete(report)
			if incomplete && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("swarm dependency evidence is incomplete"))
			}
			envelope := swarmValidationEnvelope{Schema: "nostrig.swarm-validation.v1", SwarmReport: report}
			if agentJSON(cmd) {
				err = writeJSON(cmd.OutOrStdout(), envelope)
			} else {
				err = emitSwarmValidationText(cmd, report)
			}
			if err != nil {
				return err
			}
			if swarmReportStructurallyInvalid(report) {
				return exitError(exitConflict, fmt.Errorf("swarm validation failed"))
			}
			return nil
		},
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().StringVar(&policyPath, "dependency-policy", strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY")), "Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	cmd.Flags().StringVar(&at, "at", "", "Evaluation time in RFC3339; defaults to command start time")
	cmd.Flags().IntVar(&maxDepth, "max-depth", dependency.DefaultSwarmMaxDepth, "Maximum hierarchy depth")
	return cmd
}

// analyzeSwarmSubgraph is the one place a swarm report is produced.
//
// `manifest dispatch` acts on *the validator's* waves -- the plan's own wording
// -- so it must not compute its own report from its own snapshot. Two loaders
// would be two answers to "what is ready", and dispatch would be acting on a
// classification `swarm validate` never made. Both commands call this.
func analyzeSwarmSubgraph(cmd *cobra.Command, opts indexedReadOptions, policy dependency.Policy,
	rootIdentifier string, evaluatedAt time.Time, maxDepth int) (dependency.SwarmReport, error) {
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	store, err := indexsqlite.OpenReadOnly(ctx, strings.TrimSpace(opts.indexDB), indexsqlite.Options{})
	if err != nil {
		return dependency.SwarmReport{}, exitError(exitIncomplete, fmt.Errorf("open swarm index: %w", err))
	}
	defer store.Close()
	provider := fixedDependencyPolicy{policy: policy}
	analyzer := dependency.SwarmAnalyzer{Source: dependency.NewIndexStoreSource(store, provider), Policies: provider}
	report, err := analyzer.Analyze(ctx, dependency.SwarmRequest{
		Repository: policy.Repository, RootIdentifier: rootIdentifier, At: evaluatedAt, MaxDepth: maxDepth,
	})
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return dependency.SwarmReport{}, err
		case errors.Is(err, dependency.ErrSwarmNodeLimit), errors.Is(err, dependency.ErrSwarmEdgeLimit):
			return dependency.SwarmReport{}, exitError(exitIncomplete, err)
		default:
			return dependency.SwarmReport{}, err
		}
	}
	return report, nil
}

// resolveSwarmSubgraphInputs applies the validation both `swarm validate` and
// `dispatch` share: a repository, an index, and a dependency policy whose own
// repository matches. A dispatch that loaded a policy for a different
// repository would be judging readiness by somebody else's rules.
func resolveSwarmSubgraphInputs(cmd *cobra.Command, opts *indexedReadOptions, policyPath string,
	maxDepth int) (dependency.Policy, error) {
	if err := resolveIndexedReadOptions(cmd, opts); err != nil {
		return dependency.Policy{}, err
	}
	if maxDepth < 1 || maxDepth > dependency.MaxSwarmDepth {
		return dependency.Policy{}, exitError(exitUsage, fmt.Errorf("--max-depth must be between 1 and %d", dependency.MaxSwarmDepth))
	}
	repository := strings.TrimSpace(opts.repoAddr)
	if repository == "" {
		return dependency.Policy{}, exitError(exitUsage, fmt.Errorf("--repo-addr is required"))
	}
	if strings.TrimSpace(opts.indexDB) == "" {
		return dependency.Policy{}, exitError(exitIncomplete, fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required"))
	}
	policyPath = strings.TrimSpace(policyPath)
	if policyPath == "" {
		return dependency.Policy{}, exitError(exitIncomplete, fmt.Errorf("--dependency-policy or MANIFEST_DEPENDENCY_POLICY is required"))
	}
	body, err := os.ReadFile(policyPath)
	if err != nil {
		return dependency.Policy{}, exitError(exitIncomplete, fmt.Errorf("read dependency policy: %w", err))
	}
	policy, err := dependency.DecodePolicy(body)
	if err != nil {
		return dependency.Policy{}, exitError(exitIncomplete, fmt.Errorf("load dependency policy: %w", err))
	}
	if policy.Repository != repository {
		return dependency.Policy{}, exitError(exitIncomplete,
			fmt.Errorf("dependency policy repository %q does not match %q", policy.Repository, repository))
	}
	return policy, nil
}

func swarmReportIncomplete(report dependency.SwarmReport) bool {
	if report.Completeness != indexstore.CompletenessComplete || report.GenerationID == "" || report.SnapshotToken == "" {
		return true
	}
	for _, finding := range report.Findings {
		if finding.Code == "dependency_incomplete" {
			return true
		}
	}
	return false
}

func swarmReportStructurallyInvalid(report dependency.SwarmReport) bool {
	if !report.Connected || len(report.Cycles) != 0 {
		return true
	}
	for _, finding := range report.Findings {
		if finding.Code != "dependency_incomplete" {
			return true
		}
	}
	return false
}

func emitSwarmValidationText(cmd *cobra.Command, report dependency.SwarmReport) error {
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "proof\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%t\n", report.Repository,
		report.GenerationID, report.SnapshotToken, report.PolicyRevision, report.EvaluatedAt.Format(time.RFC3339Nano), report.Completeness,
		report.RootTaskID, report.HierarchyDigest, report.Valid, report.Connected); err != nil {
		return err
	}
	for _, gap := range report.Gaps {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "gap\t%s\t%s\t%s\t%s\t%s\t%s\n", gap.ID, gap.Relay, gap.Stream,
			gap.FilterDigest, gap.Reason, gap.ScanGeneration); err != nil {
			return err
		}
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "finding\t%s\t%s\t%s\t%s\n", finding.Code, finding.TaskID, finding.RelatedID, finding.Detail); err != nil {
			return err
		}
	}
	for _, node := range report.Nodes {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "node\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", node.TaskID, node.ParentID,
			node.Depth, node.IssueType, node.StatusCategory, node.Status, node.ProjectionRevision); err != nil {
			return err
		}
	}
	for _, edge := range report.Edges {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "edge\t%s\t%s\t%s\t%s\t%s\t%s\n", edge.Kind, edge.SourceTaskID,
			edge.TargetTaskID, edge.Relation, edge.EdgeID, edge.GateMode); err != nil {
			return err
		}
	}
	for _, boundary := range report.BoundaryDependencies {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "boundary\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\n", boundary.SourceTaskID,
			boundary.Target, boundary.TargetKind, boundary.Relation, boundary.EdgeID, boundary.GateMode, boundary.TargetPresent, boundary.TargetStatusCategory); err != nil {
			return err
		}
	}
	for _, cycle := range report.Cycles {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "cycle\t%s\t%s\n", strings.Join(cycle.Nodes, ","), strings.Join(cycle.Path, "->")); err != nil {
			return err
		}
	}
	for _, wave := range report.Waves {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "wave\t%d\t%s\t%s\n", wave.Index, strings.Join(wave.TaskIDs, ","), strings.Join(wave.ReadyTaskIDs, ",")); err != nil {
			return err
		}
	}
	for _, readiness := range report.Readiness {
		if readiness.Ready {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "readiness\t%s\tready\t\t\t\t\n", readiness.TaskID); err != nil {
				return err
			}
		}
		for _, reason := range readiness.Exclusions {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "readiness\t%s\texcluded\t%s\t%s\t%s\t%s\n", readiness.TaskID,
				reason.Code, reason.Relation, reason.Target, reason.Detail); err != nil {
				return err
			}
		}
		for _, reason := range readiness.Advisories {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "readiness\t%s\tadvisory\t%s\t%s\t%s\t%s\n", readiness.TaskID,
				reason.Code, reason.Relation, reason.Target, reason.Detail); err != nil {
				return err
			}
		}
	}
	return nil
}
