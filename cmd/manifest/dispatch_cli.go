package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	dispatchPlanSchema = "nostrig.dispatch-plan.v1"
	dispatchRunSchema  = "manifest.dispatch-run.v1"
)

// Automatic dispatch acts on the swarm validator's waves without a human
// choosing each task, and it does so under the caller's own authority.
//
// Dispatch has no method of its own and no role of its own; both are decisions
// rather than omissions, recorded in docs/designs/dispatch-caller-authority.md.
// Every command this file emits is an ordinary `task/claim`, signed with the
// operator's own key through the same runtime every other mutation uses,
// authorized by the caller's ordinary claim authority, and published through the
// ordinary path. A `dispatch/run` method would be a registered name with no
// distinct handler behind it, and a dispatcher-worker grant would gate nothing.
//
// What makes that safe is that the caller supplies almost nothing and can name
// nobody. The evaluation instant is explicit rather than read from a clock, the
// candidate set is the validator's own `ready_task_ids`, the compare-and-swap
// basis is the revision the plan was computed against, and the `claimer`
// parameter is never sent -- so the coordinator derives the authorized worker
// from the signature, and a caller cannot dispatch work onto anybody else.
//
// The `task/claim` descriptor also accepts an optional `dispatch` parameter.
// This command does not send it: no handler reads it, and populating a
// parameter with nothing behind it is the same defect as registering a method
// with nothing behind it.
type dispatchPlanEnvelope struct {
	Schema string `json:"schema"`
	dependency.DispatchPlan
}

type dispatchRunEnvelope struct {
	Schema string `json:"schema"`
	dependency.DispatchPlan
	At         int64               `json:"at"`
	DryRun     bool                `json:"dry_run,omitempty"`
	Planned    int                 `json:"planned"`
	Claimed    int                 `json:"claimed"`
	Failed     int                 `json:"failed"`
	Dispatched []dispatchClaimItem `json:"dispatched"`
}

type dispatchClaimItem struct {
	dependency.DispatchClaim
	Status         string `json:"status"`
	Error          string `json:"error,omitempty"`
	RequestEventID string `json:"request_event_id,omitempty"`
}

type dispatchOptions struct {
	read       indexedReadOptions
	policyPath string
	at         string
	max        int
	maxDepth   int
	to         []string
}

func newDispatchCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "dispatch", Short: "Claim the swarm validator's ready waves under your own authority"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newDispatchPlanCmd(), newDispatchRunCmd())
	return cmd
}

func addDispatchPlanningFlags(cmd *cobra.Command, opts *dispatchOptions) {
	// The indexed-read flags are registered one by one rather than through
	// addIndexedReadFlags, because that helper also registers
	// `--allow-incomplete` and dispatch must not offer it.
	//
	// `swarm validate` may serve an explicitly qualified incomplete answer: it
	// only reports, and a reader can see the qualification. Dispatch acts, and
	// a signed claim carries no qualification -- so an allowance to act on
	// partial evidence is one dispatch would have to ignore, and a flag with
	// nothing behind it is the same defect as a method with nothing behind it.
	opts.read.timeout = indexedReadTimeout
	cmd.Flags().StringVar(&opts.read.indexDB, "index-db", opts.read.indexDB,
		"Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&opts.read.repoAddr, "repo-addr", opts.read.repoAddr,
		"Canonical repository selector; defaults to environment and workspace")
	cmd.Flags().DurationVar(&opts.read.timeout, "timeout", opts.read.timeout, "Bound for the indexed read")
	cmd.Flags().StringVar(&opts.policyPath, "dependency-policy", strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY")),
		"Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	cmd.Flags().StringVar(&opts.at, "at", "", "Explicit RFC3339 evaluation instant (required)")
	cmd.Flags().IntVar(&opts.max, "max", dependency.DefaultDispatchMax, "Maximum claims to plan")
	cmd.Flags().IntVar(&opts.maxDepth, "max-depth", dependency.DefaultSwarmMaxDepth, "Maximum hierarchy depth")
	cmd.Flags().StringSliceVar(&opts.to, "to", nil, "Explicit roster of worker principals to assign tasks across (repeatable); validated against active role grants")
}

// planDispatch runs the unchanged validator and then the pure planner. Both
// subcommands go through here, so `dispatch plan` and `dispatch run --dry-run`
// cannot disagree about what would be claimed.
func planDispatch(cmd *cobra.Command, opts *dispatchOptions, root string) (dependency.DispatchPlan, time.Time, error) {
	// The evaluation instant is explicit rather than read from a clock. That is
	// what makes a rerun, a replay, a second operator, and a relay-direct
	// client compute the same plan from the same signed state. `swarm validate`
	// may default it because it only reports; dispatch acts, so it may not.
	instant, err := time.Parse(time.RFC3339, strings.TrimSpace(opts.at))
	if err != nil {
		return dependency.DispatchPlan{}, time.Time{},
			exitError(exitUsage, fmt.Errorf("--at must be an RFC3339 instant: %w", err))
	}
	instant = instant.UTC()
	policy, err := resolveSwarmSubgraphInputs(cmd, &opts.read, opts.policyPath, opts.maxDepth)
	if err != nil {
		return dependency.DispatchPlan{}, time.Time{}, err
	}
	report, err := analyzeSwarmSubgraph(cmd, opts.read, policy, root, instant, opts.maxDepth)
	if err != nil {
		return dependency.DispatchPlan{}, time.Time{}, err
	}
	roster, err := resolveDispatchRoster(cmd, opts, policy, report)
	if err != nil {
		return dependency.DispatchPlan{}, time.Time{}, err
	}
	plan, err := dependency.PlanDispatch(report, dependency.DispatchRequest{Max: opts.max, Roster: roster})
	if err != nil {
		return dependency.DispatchPlan{}, time.Time{}, dispatchPlanningError(err)
	}
	return plan, instant, nil
}

// resolveDispatchRoster validates the --to roster against active role grants.
// A nil opts.to means --to was not provided (self-claim). An empty slice means
// --to was provided with no arguments, which is refused. Non-empty slices are
// validated against ListRoleGrants to ensure every principal holds an active
// worker grant for this repository.
func resolveDispatchRoster(cmd *cobra.Command, opts *dispatchOptions, policy dependency.Policy, report dependency.SwarmReport) ([]string, error) {
	if opts.to == nil {
		return nil, nil
	}
	if len(opts.to) == 0 {
		return nil, cliapp.Usage(cliapp.ReasonDispatchRosterEmpty, fmt.Errorf("dispatch --to roster is empty; provide at least one worker principal"))
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.read.timeout)
	defer cancel()
	store, err := indexsqlite.OpenReadOnly(ctx, strings.TrimSpace(opts.read.indexDB), indexsqlite.Options{})
	if err != nil {
		return nil, exitError(exitIncomplete, fmt.Errorf("open dispatch index for roster validation: %w", err))
	}
	defer store.Close()

	var grants []indexstore.RoleGrantRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var viewErr error
		grants, viewErr = tx.ListRoleGrants(ctx, report.GenerationID, indexstore.RoleGrantQuery{
			Repository: policy.Repository,
		})
		return viewErr
	}); err != nil {
		return nil, exitError(exitIncomplete, fmt.Errorf("list role grants for roster validation: %w", err))
	}

	activeWorkers := make(map[string]bool, len(grants))
	for _, grant := range grants {
		if grant.State != protocol.RoleGrantActive {
			continue
		}
		for _, role := range grant.Roles {
			if role == protocol.GrantRoleWorker {
				activeWorkers[grant.Key.Principal] = true
				break
			}
		}
	}
	for _, principal := range opts.to {
		if !activeWorkers[strings.TrimSpace(principal)] {
			return nil, cliapp.Rejected(cliapp.ReasonDispatchRosterUnauthorized,
				fmt.Errorf("roster principal %q does not hold an active worker grant for repository %q", principal, policy.Repository))
		}
	}
	return opts.to, nil
}

// dispatchPlanningError maps the planner's refusals onto the CLI's exit codes.
// Incomplete evidence is a different operator problem from an invalid subgraph:
// one waits for the index, the other fixes the graph.
func dispatchPlanningError(err error) error {
	switch {
	case errors.Is(err, dependency.ErrDispatchMaxOutOfRange):
		return exitError(exitUsage, err)
	case errors.Is(err, dependency.ErrDispatchEvidenceIncomplete):
		return exitError(exitIncomplete, err)
	default:
		return exitError(exitConflict, err)
	}
}

func newDispatchPlanCmd() *cobra.Command {
	opts := dispatchOptions{}
	cmd := &cobra.Command{
		Use: "plan <epic>", Args: cobra.ExactArgs(1),
		Short: "Report the claims dispatch would submit, without publishing anything",
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, _, err := planDispatch(cmd, &opts, args[0])
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), dispatchPlanEnvelope{Schema: dispatchPlanSchema, DispatchPlan: plan})
			}
			return emitDispatchPlanText(cmd, plan)
		},
	}
	addDispatchPlanningFlags(cmd, &opts)
	return cmd
}

func newDispatchRunCmd() *cobra.Command {
	opts := dispatchOptions{}
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "run <epic>", Args: cobra.ExactArgs(1),
		Short: "Claim every ready wave member the plan admits, as ordinary signed claims",
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, instant, err := planDispatch(cmd, &opts, args[0])
			if err != nil {
				return err
			}
			envelope := dispatchRunEnvelope{
				Schema: dispatchRunSchema, DispatchPlan: plan, At: instant.Unix(),
				DryRun: mutation.dryRun, Planned: len(plan.Claims),
				Dispatched: make([]dispatchClaimItem, 0, len(plan.Claims)),
			}

			runtime := cliapp.NewRuntime(cliapp.Dependencies{})
			for _, claim := range plan.Claims {
				item := dispatchClaimItem{DispatchClaim: claim, Status: "planned"}
				if mutation.dryRun {
					envelope.Dispatched = append(envelope.Dispatched, item)
					continue
				}
				// Only the task and the revision the plan was computed against
				// travel. No `claimer`: the coordinator derives the authorized
				// worker from the caller's own signature, so this command can
				// claim for its operator and for nobody else.
				params := map[string]any{"task_id": claim.TaskID, "base_event_id": claim.BaseEventID}
				command, buildErr := buildAgentCommand("task-claim", mutation, params)
				if buildErr != nil {
					return buildErr
				}
				result, runErr := runtime.ExecuteSignedMutation(cmd.Context(), cliapp.MutationRequest{
					CLIOperation: "task-claim", Recipient: mutation.recipient, Relays: mutation.relays,
					Timeout: mutation.timeout, NoWait: mutation.noWait,
				}, command)
				item.RequestEventID = result.RequestEventID
				switch {
				case runErr != nil || result.Error != "":
					item.Status, item.Error = "failed", dispatchFailureText(result.Error, runErr)
					envelope.Failed++
				default:
					item.Status = "claimed"
					envelope.Claimed++
				}
				envelope.Dispatched = append(envelope.Dispatched, item)
			}

			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if err := emitDispatchRunText(cmd, envelope); err != nil {
				return err
			}
			if envelope.Failed > 0 {
				return exitError(exitConflict,
					fmt.Errorf("%d of %d planned claims were refused", envelope.Failed, envelope.Planned))
			}
			return nil
		},
	}
	addDispatchPlanningFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

// emitDispatchEvidence prints the seven fields a reader needs to recompute the
// plan. A plan without them is an assertion; a plan with them is a claim
// somebody else can check.
func emitDispatchEvidence(cmd *cobra.Command, plan dependency.DispatchPlan) error {
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "proof\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", plan.Repository,
		plan.GenerationID, plan.SnapshotToken, plan.PolicyRevision, plan.EvaluatedAt.Format(time.RFC3339Nano),
		plan.Completeness, plan.RootTaskID, plan.HierarchyDigest)
	return err
}

func emitDispatchExclusions(cmd *cobra.Command, plan dependency.DispatchPlan) error {
	for _, excluded := range plan.Excluded {
		reasons := make([]string, 0, len(excluded.Reasons))
		for _, reason := range excluded.Reasons {
			reasons = append(reasons, string(reason.Code))
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "excluded\t%s\t%d\t%s\t%s\t%s\n", excluded.TaskID,
			excluded.WaveIndex, excluded.Code, strings.Join(reasons, ","), excluded.Detail); err != nil {
			return err
		}
	}
	return nil
}

func emitDispatchPlanText(cmd *cobra.Command, plan dependency.DispatchPlan) error {
	if err := emitDispatchEvidence(cmd, plan); err != nil {
		return err
	}
	for _, claim := range plan.Claims {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "claim\t%s\t%d\t%s\t%s\n", claim.TaskID,
			claim.WaveIndex, claim.BaseEventID, claim.Status); err != nil {
			return err
		}
		if err := emitDispatchAssignLine(cmd, claim); err != nil {
			return err
		}
	}
	return emitDispatchExclusions(cmd, plan)
}

func emitDispatchRunText(cmd *cobra.Command, envelope dispatchRunEnvelope) error {
	if err := emitDispatchEvidence(cmd, envelope.DispatchPlan); err != nil {
		return err
	}
	for _, item := range envelope.Dispatched {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "claim\t%s\t%d\t%s\t%s\t%s\n", item.TaskID,
			item.WaveIndex, item.BaseEventID, item.Status, item.Error); err != nil {
			return err
		}
		if err := emitDispatchAssignLine(cmd, item.DispatchClaim); err != nil {
			return err
		}
	}
	return emitDispatchExclusions(cmd, envelope.DispatchPlan)
}

// emitDispatchAssignLine emits the (task_id → assignee) companion mapping as a
// decorative annotation. It is never part of the signed operation; it is CLI
// output the caller iterates as a separate step. A claim with no Assignee
// (self-claim mode) is not annotated.
func emitDispatchAssignLine(cmd *cobra.Command, claim dependency.DispatchClaim) error {
	if claim.Assignee == "" {
		return nil
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "assign\t%s\t%s\n", claim.TaskID, claim.Assignee)
	return err
}

// dispatchFailureText prefers the coordinator's own refusal over the transport
// error, so a claim that was refused says why rather than reporting that a
// request failed. A lost race is the ordinary outcome here, not an anomaly.
func dispatchFailureText(remote string, err error) string {
	if strings.TrimSpace(remote) != "" {
		return remote
	}
	if err != nil {
		return err.Error()
	}
	return "the claim was not acknowledged"
}
