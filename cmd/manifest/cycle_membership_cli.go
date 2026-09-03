package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const cycleRolloverResultSchema = "manifest.cycle-rollover-result.v1"

// newCycleMembershipCmd builds the add-task and remove-task commands.
//
// Both require the task's own base revision. Membership is an ordinary task
// write, so it is based on the task's current revision and conflicts on the
// task: two people moving one task into two cycles at once is a conflict on the
// task, which is exactly where it belongs.
func newCycleMembershipCmd(add bool) *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var baseEventID, expectedCycleEventID, expectedCurrentCycle string
	use, short, operation := "add-task <cycle-coordinate> <task-id>", "Assign a task to a cycle", "cycle-add-task"
	if !add {
		use, short, operation = "remove-task <cycle-coordinate> <task-id>", "Remove a task from a cycle", "cycle-remove-task"
	}
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(baseEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--base-event-id is required: membership is based on the task's own revision"))
			}
			params := map[string]any{
				"repo_addr": strings.TrimSpace(repository), "cycle": strings.TrimSpace(args[0]),
				"task_id": strings.TrimSpace(args[1]), "base_event_id": strings.TrimSpace(baseEventID),
			}
			for key, value := range map[string]string{
				"expected_cycle_event_id": expectedCycleEventID,
				"expected_current_cycle":  expectedCurrentCycle,
			} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			event, err := buildAgentCommand(operation, opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "cycle."+strings.TrimSuffix(operation, "-task"), event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "The task revision this change is based on")
	cmd.Flags().StringVar(&expectedCycleEventID, "expected-cycle-event-id", "", "Cycle revision the caller was looking at")
	cmd.Flags().StringVar(&expectedCurrentCycle, "expected-current-cycle", "",
		"Cycle the task is expected to be in already; pass \"none\" to assert it is in no cycle")
	addMutationFlags(cmd, &opts)
	return cmd
}

// cycleScopeEnvelope is the deterministic report of one cycle's live scope.
type cycleScopeEnvelope struct {
	Schema     string          `json:"schema"`
	Repository string          `json:"repository"`
	Coordinate string          `json:"coordinate"`
	Phase      string          `json:"phase"`
	Scope      cycle.LiveScope `json:"scope"`
}

// newCycleScopeCmd reads one cycle's current capacity and scope against its own
// signed targets.
//
// It measures with exactly the definitions a close signs, so a team watching
// "points completed" during a cycle sees the number the close will record rather
// than a second figure computed a different way.
func newCycleScopeCmd() *cobra.Command {
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var indexDB, at string
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "scope <cycle-coordinate>", Short: "Read one cycle's live capacity and scope against its targets", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			resolver, snapshots, resolvedRepo, closeStore, err := openCycleEvidence(cmd, indexDB, repository)
			if err != nil {
				return err
			}
			defer closeStore()
			evaluated, err := cycleInstant(at)
			if err != nil {
				return err
			}
			coordinate := strings.TrimSpace(args[0])
			decision, err := resolver.ResolveCurrent(ctx, cycle.ResolutionRequest{
				Repository: resolvedRepo, Coordinate: coordinate, RequireComplete: !allowIncomplete,
			})
			if err != nil {
				return exitError(exitIncomplete, err)
			}
			if !decision.Found {
				return exitError(exitConflict, fmt.Errorf("cycle %s is not projected", coordinate))
			}
			if decision.Resolution != indexstore.AuthorizationAllowed && !allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("cycle %s evidence is %s: %s",
					coordinate, decision.Evidence.SequenceCompleteness, decision.Evidence.Detail))
			}
			snapshot, err := cycle.ReadSnapshot(ctx, snapshots, resolvedRepo, coordinate)
			if err != nil {
				return exitError(exitIncomplete, err)
			}
			envelope := cycleScopeEnvelope{
				Schema: "manifest.cycle-scope.v1", Repository: resolvedRepo, Coordinate: coordinate,
				Phase: string(cycle.PhaseAt(decision.Cycle, evaluated)),
				Scope: cycle.MeasureLiveScope(decision.Cycle, snapshot),
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "cycle-scope\t%s\t%s\t%d\t%d\t%d\t%d\t%t\n",
				coordinate, envelope.Phase, envelope.Scope.Members, envelope.Scope.InitialScope.Points,
				envelope.Scope.CompletedScope.Points, envelope.Scope.FinalScope.Tasks, envelope.Scope.OverCapacity)
			return writeErr
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index the scope is measured from")
	cmd.Flags().StringVar(&at, "at", "", "RFC 3339 instant the phase is derived at; defaults to now")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	return cmd
}

// newCycleCloseCmd signs the terminal revision of a cycle.
//
// The facts are derived from the local index and then re-derived by the service
// before publication, so a velocity record is a number both sides computed from
// the same events rather than one side asserted.
func newCycleCloseCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var expectedEventID, closedAt, at, indexDB string
	cmd := &cobra.Command{
		Use: "close <cycle-coordinate>", Short: "Publish a caller-signed close with its velocity source facts", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			resolver, snapshots, resolvedRepo, closeStore, err := openCycleEvidence(cmd, indexDB, repository)
			if err != nil {
				return err
			}
			defer closeStore()
			repository = resolvedRepo
			coordinate := strings.TrimSpace(args[0])
			evaluated, err := cycleInstant(at)
			if err != nil {
				return err
			}
			closedInstant, err := cycleInstant(closedAt)
			if err != nil {
				return err
			}
			current, err := resolveCurrentCycle(ctx, resolver, strings.TrimSpace(repository), coordinate)
			if err != nil {
				return err
			}
			if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" && trimmed != current.EventID {
				return exitError(exitConflict, fmt.Errorf("cycle %s is at revision %s, not %s", coordinate, current.EventID, trimmed))
			}
			plan, err := cycle.PlanClose(ctx, snapshots, current.Cycle, current.EventID, closedInstant, evaluated)
			if err != nil {
				return exitError(exitConflict, err)
			}
			signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
			if err != nil {
				return err
			}
			entityEvent, err := nip34.BuildCycleEntityEvent(plan.Revision, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(ctx, signer, entityEvent); err != nil {
				return err
			}
			command, err := buildAgentCommand("cycle-close", opts, map[string]any{
				"repo_addr": strings.TrimSpace(repository), "cycle_event": entityEvent,
				"expected_event_id": current.EventID,
			})
			if err != nil {
				return err
			}
			facts := plan.Revision.CloseSnapshot
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: cycleResultSchema, operation: "cycle-close", command: command,
				public:      []*gonostr.Event{entityEvent},
				textRow:     cycleTextRow(plan.Revision, entityEvent.ID.Hex(), string(protocol.CyclePhaseClosed), ""),
				evidenceIDs: signedEventIDs(entityEvent),
			}, opts, signer, map[string]any{
				"repository": plan.Revision.Repository, "coordinate": plan.Revision.CycleCoordinate,
				"entity_event_id": entityEvent.ID.Hex(), "cycle_event_id": entityEvent.ID.Hex(),
				"closed_at": facts.ClosedAt, "evidence_generation": facts.EvidenceGeneration,
				"facts_digest": facts.FactsDigest, "evidence_frontier_digest": facts.EvidenceFrontierDigest,
				"initial_scope": facts.InitialScope, "final_scope": facts.FinalScope,
				"completed_scope": facts.CompletedScope, "cycle_event": entityEvent,
			})
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Cycle revision the caller was looking at")
	cmd.Flags().StringVar(&closedAt, "closed-at", "", "RFC 3339 close instant; defaults to now")
	cmd.Flags().StringVar(&at, "at", "", "RFC 3339 instant the cycle's phase is evaluated at; defaults to now")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index the facts are derived from")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newCycleRolloverCmd signs a close-with-successor transition.
//
// Both revisions are signed here because both are statements about what this
// author decided; the task moves between them are ordinary coordinator-signed
// operations. The service re-derives the whole plan before journaling anything.
func newCycleRolloverCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var successorID, successorName, startDate, endDate, expectedEventID, closedAt, at, indexDB string
	cmd := &cobra.Command{
		Use: "rollover <cycle-coordinate>", Short: "Close a cycle and move its unfinished work to a successor", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(successorID) == "" {
				return exitError(exitUsage, fmt.Errorf("--successor-id is required"))
			}
			resolver, snapshots, resolvedRepo, closeStore, err := openCycleEvidence(cmd, indexDB, repository)
			if err != nil {
				return err
			}
			defer closeStore()
			repository = resolvedRepo
			evaluated, err := cycleInstant(at)
			if err != nil {
				return err
			}
			closedInstant, err := cycleInstant(closedAt)
			if err != nil {
				return err
			}
			signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(ctx, signer)
			if err != nil {
				return err
			}
			coordinate := strings.TrimSpace(args[0])
			current, err := resolveCurrentCycle(ctx, resolver, strings.TrimSpace(repository), coordinate)
			if err != nil {
				return err
			}
			if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" && trimmed != current.EventID {
				return exitError(exitConflict, fmt.Errorf("cycle %s is at revision %s, not %s", coordinate, current.EventID, trimmed))
			}
			plan, err := cycle.PlanRollover(ctx, snapshots, current.Cycle, current.EventID, cycle.RolloverRequest{
				SuccessorID: strings.TrimSpace(successorID), SuccessorName: strings.TrimSpace(successorName),
				SuccessorAuthor: author, StartDate: strings.TrimSpace(startDate), EndDate: strings.TrimSpace(endDate),
				ClosedAt: closedInstant, At: evaluated,
			})
			if err != nil {
				return exitError(exitConflict, err)
			}
			successorEvent, err := nip34.BuildCycleEntityEvent(plan.Successor, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(ctx, signer, successorEvent); err != nil {
				return err
			}
			// The closing revision names the successor's event, so the successor
			// must be signed first: the two revisions point at each other, and
			// that is what makes a half-published rollover recognisable as one
			// transition rather than two unrelated cycles.
			closing, err := cycle.FinalizeRolloverClosing(plan, successorEvent.ID.Hex())
			if err != nil {
				return exitError(exitUsage, err)
			}
			closeEvent, err := nip34.BuildCycleEntityEvent(closing, time.Now().UTC().Add(time.Second))
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(ctx, signer, closeEvent); err != nil {
				return err
			}
			command, err := buildAgentCommand("cycle-rollover", opts, map[string]any{
				"repo_addr": strings.TrimSpace(repository), "successor_event": successorEvent,
				"close_event": closeEvent, "expected_event_id": current.EventID,
			})
			if err != nil {
				return err
			}
			skipped := make([]map[string]string, 0, len(plan.SkippedTaskIDs))
			for _, id := range plan.SkippedTaskIDs {
				skipped = append(skipped, map[string]string{"task_id": id, "reason": string(plan.Skipped[id])})
			}
			moved := plan.MovedTaskIDs
			if moved == nil {
				moved = []string{}
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: cycleRolloverResultSchema, operation: "cycle-rollover", command: command,
				public:      []*gonostr.Event{successorEvent, closeEvent},
				textRow:     cycleRolloverTextRow(plan, successorEvent.ID.Hex(), closeEvent.ID.Hex()),
				evidenceIDs: signedEventIDs(successorEvent, closeEvent),
			}, opts, signer, map[string]any{
				"repository": plan.Source.Repository, "source_cycle": plan.Source.CycleCoordinate,
				"source_event_id": plan.SourceEventID, "successor_cycle": plan.Successor.CycleCoordinate,
				"successor_event_id": successorEvent.ID.Hex(), "close_event_id": closeEvent.ID.Hex(),
				"entity_event_id": closeEvent.ID.Hex(),
				"manifest_digest": plan.ManifestDigest, "policy": string(plan.Source.RolloverPolicy),
				"moved_task_ids": moved, "skipped": skipped,
				"evidence_generation": plan.Snapshot.Generation, "evidence_digest": plan.Snapshot.Digest,
				"successor_event": successorEvent, "close_event": closeEvent,
			})
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&successorID, "successor-id", "", "Identifier of the cycle the work moves into")
	cmd.Flags().StringVar(&successorName, "successor-name", "", "Display name of the successor; defaults to its identifier")
	cmd.Flags().StringVar(&startDate, "start-date", "", "Successor start date; defaults to one cooldown after this cycle ends")
	cmd.Flags().StringVar(&endDate, "end-date", "", "Successor end date; defaults to the same duration as this cycle")
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Cycle revision the caller was looking at")
	cmd.Flags().StringVar(&closedAt, "closed-at", "", "RFC 3339 close instant; defaults to now")
	cmd.Flags().StringVar(&at, "at", "", "RFC 3339 instant the cycle's phase is evaluated at; defaults to now")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index the plan is derived from")
	addMutationFlags(cmd, &opts)
	return cmd
}

// cycleRolloverTextRow is the stable non-JSON row. Its column order is fixed
// because scripts read it positionally.
func cycleRolloverTextRow(plan cycle.RolloverPlan, successorEventID, closeEventID string) string {
	return fmt.Sprintf("cycle-rollover\t%s\t%s\t%s\t%s\t%s\t%d\t%d",
		plan.Source.CycleCoordinate, plan.Successor.CycleCoordinate, successorEventID, closeEventID,
		plan.ManifestDigest, len(plan.MovedTaskIDs), len(plan.SkippedTaskIDs))
}

// openCycleEvidence opens the local index a close or rollover plan is derived
// from, resolving the workspace exactly as every other indexed read does.
//
// The plan is computed locally and re-derived by the service, so both sides
// compute the velocity facts from the same signed events. That is why the CLI
// needs the index at all: a caller signs facts, and unsigned facts would be a
// number nobody could check.
func openCycleEvidence(cmd *cobra.Command, indexDB, repository string) (*cycle.Resolver, cycle.TaskSnapshotSource, string, func(), error) {
	resolved := indexedReadOptions{indexDB: indexDB, repoAddr: repository}
	noop := func() {}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, nil, "", noop, err
	}
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), resolved.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, nil, "", noop, exitError(exitIncomplete, fmt.Errorf("open cycle index: %w", err))
	}
	resolver, err := cycle.NewResolver(store)
	if err != nil {
		store.Close()
		return nil, nil, "", noop, err
	}
	return resolver, cycle.IndexstoreTaskSnapshotSource{Store: store}, resolved.repoAddr, func() { store.Close() }, nil
}

// resolveCurrentCycle reads the revision a close or rollover replaces, and
// refuses anything less than settled evidence: a terminal revision signed over
// a contested chain could never be corrected.
func resolveCurrentCycle(ctx context.Context, resolver *cycle.Resolver, repository, coordinate string) (cycle.ResolutionDecision, error) {
	decision, err := resolver.ResolveCurrent(ctx, cycle.ResolutionRequest{
		Repository: repository, Coordinate: coordinate, RequireComplete: true,
	})
	if err != nil {
		return cycle.ResolutionDecision{}, exitError(exitIncomplete, err)
	}
	if !decision.Found {
		return cycle.ResolutionDecision{}, exitError(exitConflict, fmt.Errorf("cycle %s is not projected", coordinate))
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return cycle.ResolutionDecision{}, exitError(exitIncomplete,
			fmt.Errorf("cycle %s evidence is %s: %s", coordinate, decision.Evidence.SequenceCompleteness, decision.Evidence.Detail))
	}
	return decision, nil
}

func cycleInstant(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Now().UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return time.Time{}, exitError(exitUsage, fmt.Errorf("instant must be RFC 3339"))
	}
	return parsed.UTC(), nil
}
