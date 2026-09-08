package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newCreateCmd(options *globalOptions) *cobra.Command {
	args := bdcompat.CreateArgs{}
	var title string
	cmd := &cobra.Command{
		Use:   "create [title]",
		Short: "Create a task through a signed coordinated mutation",
		Args:  bdArgs(cobra.MaximumNArgs(1)),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		// One title source only: accepting both would leave which one wins
		// undefined.
		if len(positional) == 1 {
			if strings.TrimSpace(title) != "" {
				return bdcompat.UsageError("create", "title_conflict",
					fmt.Errorf("pass the title positionally or with --title, not both"))
			}
			args.Title = positional[0]
		} else {
			args.Title = title
		}
		args.EstimateSet = cmd.Flags().Changed("estimate")
		return withMutation(cmd, options, "", func(mutation mutationContext) (string, map[string]any, error) {
			fields, err := args.Fields()
			if err != nil {
				return "", nil, err
			}
			// task/create is the only task method with no existing task to
			// resolve its repository and identity from, so both are supplied
			// here. Without them a real coordinator refuses the request.
			params, err := bdcompat.CreateParams(bdcompat.CreateRequest{
				Repository: mutation.config.RepositoryAddr,
				Fields:     fields,
				At:         options.runtime().Now(),
			})
			return cliapp.OpTaskCreate, params, err
		})
	}
	flags := cmd.Flags()
	flags.StringVar(&title, "title", "", "Task title; alternative to the positional form")
	flags.StringVar(&args.Description, "description", "", "Task description")
	flags.StringVar(&args.Status, "status", "", "Initial bd status")
	flags.StringVar(&args.Priority, "priority", "", "Priority 0..4 or P0..P4")
	flags.StringVar(&args.IssueType, "type", "", "Issue type")
	flags.StringVar(&args.Assignee, "assignee", "", "Assignee")
	flags.StringVar(&args.Parent, "parent", "", "Parent task identifier")
	flags.StringArrayVar(&args.Labels, "label", nil, "Label; repeat to add several")
	flags.StringVar(&args.Due, "due", "", "Due date as an RFC3339 timestamp")
	flags.IntVar(&args.Estimate, "estimate", 0, "Estimate in points")
	flags.StringVar(&args.ID, "id", "", "Requested bd-style display alias; never the canonical ID")
	flags.StringVar(&args.Design, "design", "", "Design notes")
	flags.StringVar(&args.Acceptance, "acceptance", "", "Acceptance criteria")
	return cmd
}

func newUpdateCmd(options *globalOptions) *cobra.Command {
	args := bdcompat.UpdateArgs{}
	var claim bool
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update task fields through a signed coordinated mutation",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		flags := cmd.Flags()
		args.TitleSet = flags.Changed("title")
		args.DescriptionSet = flags.Changed("description")
		args.AssigneeSet = flags.Changed("assignee")
		args.ParentSet = flags.Changed("parent")
		args.DueSet = flags.Changed("due")
		args.EstimateSet = flags.Changed("estimate")
		args.DesignSet = flags.Changed("design")
		args.AcceptanceSet = flags.Changed("acceptance")
		args.NotesSet = flags.Changed("notes")

		if claim {
			// No landed method claims and edits fields atomically, so combining
			// them would publish two mutations and could leave the task claimed
			// with the edit rejected.
			if hasFieldFlags(cmd) {
				return bdcompat.UsageError("update", "claim_with_fields", fmt.Errorf(
					"--claim cannot be combined with field updates; run bd claim, then bd update"))
			}
			return runClaim(cmd, options, positional[0])
		}
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			fields, err := args.Fields()
			if err != nil {
				return "", nil, err
			}
			request := cliapp.TaskMutationRequest{
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				Fields:      fields,
			}
			// A V3-only write cites the strict-V3 base as well. The base this
			// CLI normally sends is the compatibility revision, which does not
			// move when only V3-only state changes, so without this a second
			// `bd update --design` built on the same revision would be admitted
			// and would discard the first with no conflict reported. V2-only
			// writes are left exactly as they were.
			if cliapp.WritesV3OnlyFields(request) {
				request.ExpectedFrontierDigest = mutation.revision.FrontierDigest
			}
			params, err := cliapp.TaskParams(request)
			return cliapp.OpTaskUpdate, params, err
		})
	}
	flags := cmd.Flags()
	flags.StringVar(&args.Title, "title", "", "New title")
	flags.StringVar(&args.Description, "description", "", "New description")
	flags.StringVar(&args.Status, "status", "", "New bd status")
	flags.StringVar(&args.Priority, "priority", "", "Priority 0..4 or P0..P4")
	flags.StringVar(&args.IssueType, "type", "", "Issue type")
	flags.StringVar(&args.Assignee, "assignee", "", "Assignee; empty clears it")
	flags.StringVar(&args.Parent, "parent", "", "Parent task identifier; empty clears it")
	flags.StringArrayVar(&args.AddLabels, "label", nil, "Label to add; repeat for several")
	flags.StringArrayVar(&args.RemoveLabels, "remove-label", nil, "Label to remove; repeat for several")
	flags.StringVar(&args.Due, "due", "", "Due date as RFC3339; empty clears it")
	flags.IntVar(&args.Estimate, "estimate", 0, "Estimate in points")
	flags.StringVar(&args.Design, "design", "", "Design notes")
	flags.StringVar(&args.Acceptance, "acceptance", "", "Acceptance criteria")
	flags.StringVar(&args.Notes, "notes", "", "Notes")
	flags.BoolVar(&claim, "claim", false, "Claim the task through coordinated leasing")
	return cmd
}

// hasFieldFlags reports whether any field-setting flag was supplied.
func hasFieldFlags(cmd *cobra.Command) bool {
	changed := false
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		switch flag.Name {
		case "claim", "json", "repo", "repo-addr", "index-db", "relay", "recipient",
			"timeout", "allow-incomplete", "dependency-policy", "dry-run", "no-wait", "revision":
		default:
			changed = true
		}
	})
	return changed
}

func newClaimCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "claim <id>",
		Short: "Claim a task through coordinated leasing",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return runClaim(cmd, options, positional[0])
	}
	return cmd
}

// runClaim delegates to the coordinated claim method.
//
// A claim is never a local state edit: it requires online coordination so the
// coordinator can arbitrate between competing workers and issue exactly one
// lease.
func runClaim(cmd *cobra.Command, options *globalOptions, identifier string) error {
	return withMutation(cmd, options, identifier, func(mutation mutationContext) (string, map[string]any, error) {
		params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
			TaskID:      mutation.revision.Identifier.Key.TaskID,
			BaseEventID: mutation.revision.BaseEventID,
		})
		return cliapp.OpTaskClaim, params, err
	})
}

func newCloseCmd(options *globalOptions) *cobra.Command {
	lifecycle := bdcompat.LifecycleArgs{}
	cmd := &cobra.Command{
		Use:   "close <id>",
		Short: "Close a task",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				Fields:      lifecycle.CloseFields(),
			})
			return cliapp.OpTaskClose, params, err
		})
	}
	cmd.Flags().StringVar(&lifecycle.Reason, "reason", "", "Close reason")
	return cmd
}

// lifecycleCommand builds one simple identifier-plus-revision lifecycle command.
func lifecycleCommand(options *globalOptions, name, short, operation string,
	extra func(mutationContext) (map[string]any, error), flags func(*cobra.Command)) *cobra.Command {

	cmd := &cobra.Command{Use: name + " <id>", Short: short, Args: exactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			fields := map[string]any{}
			if extra != nil {
				var err error
				if fields, err = extra(mutation); err != nil {
					return "", nil, err
				}
			}
			request := cliapp.TaskMutationRequest{
				Operation:   operation,
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				Fields:      fields,
			}
			// A lifecycle method whose whole effect is V3-only cites the
			// strict-V3 base as well, for the same reason `bd update --design`
			// does: the compatibility revision this CLI sends as base_event_id
			// does not move across such a write, so it cannot refuse a
			// concurrent one. `bd defer` is the case that matters most --
			// re-deferring an already-deferred task moves nothing V2 can see,
			// and a deadline that loses is gone, not merely restated.
			//
			// Lifecycle methods that also move the projected status -- undefer,
			// reopen, purge -- are left exactly as they were; base_event_id
			// already refuses their concurrent writer.
			if cliapp.WritesV3OnlyFields(request) {
				request.ExpectedFrontierDigest = mutation.revision.FrontierDigest
			}
			params, err := cliapp.TaskParams(request)
			return operation, params, err
		})
	}
	if flags != nil {
		flags(cmd)
	}
	return cmd
}

func newLifecycleCommands(options *globalOptions) []*cobra.Command {
	deferArgs := bdcompat.LifecycleArgs{}
	undeferArgs := bdcompat.LifecycleArgs{}
	purgeArgs := bdcompat.LifecycleArgs{}
	var pinOff, hookOff bool

	pin := &cobra.Command{Use: "pin <id>", Short: "Pin or unpin a task", Args: exactArgs(1)}
	pin.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			// `pinned` is V3-only, so the compatibility revision does not move
			// across a pin and cannot refuse a concurrent unpin. The strict-V3
			// base is the only token that can.
			params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
				Operation:              bdcompat.PinOperation(pinOff),
				TaskID:                 mutation.revision.Identifier.Key.TaskID,
				BaseEventID:            mutation.revision.BaseEventID,
				ExpectedFrontierDigest: mutation.revision.FrontierDigest,
			})
			return bdcompat.PinOperation(pinOff), params, err
		})
	}
	pin.Flags().BoolVar(&pinOff, "off", false, "Unpin instead of pinning")

	hook := &cobra.Command{Use: "hook <id>", Short: "Hook or unhook a task", Args: exactArgs(1)}
	hook.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			// `hooked` is V3-only on the same terms as `pinned`.
			params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
				Operation:              bdcompat.HookOperation(hookOff),
				TaskID:                 mutation.revision.Identifier.Key.TaskID,
				BaseEventID:            mutation.revision.BaseEventID,
				ExpectedFrontierDigest: mutation.revision.FrontierDigest,
			})
			return bdcompat.HookOperation(hookOff), params, err
		})
	}
	hook.Flags().BoolVar(&hookOff, "off", false, "Unhook instead of hooking")

	return []*cobra.Command{
		lifecycleCommand(options, "reopen", "Reopen a closed task", cliapp.OpTaskReopen, nil, nil),
		lifecycleCommand(options, "delete", "Recoverably delete a task", cliapp.OpTaskDelete, nil, nil),
		lifecycleCommand(options, "restore", "Restore a deleted task", cliapp.OpTaskRestore, nil, nil),
		lifecycleCommand(options, "purge", "Purge a deleted task with a recorded reason", cliapp.OpTaskPurge,
			func(mutationContext) (map[string]any, error) { return purgeArgs.PurgeFields() },
			func(cmd *cobra.Command) {
				cmd.Flags().StringVar(&purgeArgs.Reason, "reason", "", "Required reason for the purge")
			}),
		lifecycleCommand(options, "defer", "Defer a task until an RFC3339 deadline", cliapp.OpTaskDefer,
			func(mutationContext) (map[string]any, error) { return deferArgs.DeferFields() },
			func(cmd *cobra.Command) {
				cmd.Flags().StringVar(&deferArgs.Until, "until", "", "Required RFC3339 deadline")
			}),
		lifecycleCommand(options, "undefer", "Undefer a deferred task", cliapp.OpTaskUndefer,
			func(mutationContext) (map[string]any, error) { return undeferArgs.UndeferFields() },
			func(cmd *cobra.Command) {
				cmd.Flags().StringVar(&undeferArgs.Status, "status", "",
					"Destination status: open (the default), in_progress, or blocked")
			}),
		pin, hook,
	}
}

// supersedeFrontierPair reduces the two resolved frontier digests to the pair
// bd will actually cite: both, or neither.
//
// A digest is empty when that task has no V3 checkpoint. When exactly one side
// is in that state the pair cannot be formed, and neither available answer is
// free: citing only the known side is the half-protection nostrig-jarc exists
// to make unrepresentable, and refusing outright would fail a supersede that
// works today for a state the operator did not choose and cannot fix.
//
// Collapsing to neither is the established single-task convention -- no
// checkpoint, no token (internal/cliapp/revision.go) -- and leaves the command
// exactly as protected as it was before rather than less. It is a named
// residual gap, recorded in
// docs/designs/compatibility-revision-cas-contract.md.
func supersedeFrontierPair(primary, replacement string) (string, string) {
	primary = strings.TrimSpace(primary)
	replacement = strings.TrimSpace(replacement)
	if primary == "" || replacement == "" {
		return "", ""
	}
	return primary, replacement
}

func newSupersedeCmd(options *globalOptions) *cobra.Command {
	var with string
	cmd := &cobra.Command{
		Use:   "supersede <old-id>",
		Short: "Supersede one task with another",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		if strings.TrimSpace(with) == "" {
			return bdcompat.UsageError("supersede", "with_required",
				fmt.Errorf("--with is required and names the superseding task"))
		}
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		// The superseding task is resolved to a revision, not merely to an
		// identity: task/supersede links two tasks and checks both against the
		// revisions the caller believed it was linking, which is the
		// revision-bound link the contract promises. Sending only the
		// replacement's ID under `superseded_by` -- a name the method reads
		// nowhere -- left the coordinator with neither half of the link
		// (nostrig-j1c).
		var replacement cliapp.ResolvedRevision
		resolved := cliapp.ResolvedIndexedRead{
			RepositoryAddr: config.RepositoryAddr, IndexPath: config.IndexPath,
			Relays: config.Relays, Timeout: options.timeout,
		}
		if err := options.runtime().WithIndexedStore(cmd.Context(), resolved,
			func(ctx context.Context, store indexstore.Store) error {
				replacement, err = options.runtime().ResolveRevision(ctx, store,
					cliapp.ResolveRevisionRequest{Repository: config.RepositoryAddr, Identifier: with})
				return err
			}); err != nil {
			return bdcompat.WithCommand("supersede", err)
		}
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			// A supersede writes V3-only state on BOTH linked tasks:
			// `superseded_by` on the primary and a `supersedes` edge on the
			// replacement. Neither compatibility revision above moves across
			// its own side of that write, so the two base_event_ids cannot
			// refuse a concurrent writer on either task -- the same defect
			// nostrig-gsg6 closed for `bd update --design`, on two tasks at
			// once.
			//
			// Both frontiers are therefore cited, and cited together.
			//
			// A frontier digest is empty when a task has no V3 checkpoint at
			// all. If exactly one side is in that state the pair cannot be
			// formed, and neither available answer is free:
			//
			//   - citing only the known side is the half-protection this whole
			//     change exists to make unrepresentable, and
			//   - refusing would fail a supersede that works today, for a state
			//     the operator did not choose and cannot fix.
			//
			// So the pair collapses to neither, which is precisely the
			// established single-task convention -- no checkpoint, no token
			// (internal/cliapp/revision.go) -- and leaves the command exactly as
			// protected as it was before nostrig-jarc rather than less. It is a
			// named residual gap, not an oversight: see
			// docs/designs/compatibility-revision-cas-contract.md, and
			// TestSupersedeCollapsesToNeitherTokenWhenOneSideHasNoCheckpoint
			// pins it so it cannot drift into half-protection silently.
			primary, replacementDigest := supersedeFrontierPair(
				mutation.revision.FrontierDigest, replacement.FrontierDigest)
			params, err := cliapp.SupersedeParams(cliapp.SupersedeMutationRequest{
				TaskID:                            mutation.revision.Identifier.Key.TaskID,
				BaseEventID:                       mutation.revision.BaseEventID,
				ReplacementTaskID:                 replacement.Identifier.Key.TaskID,
				ReplacementBaseEventID:            replacement.BaseEventID,
				ExpectedPrimaryFrontierDigest:     primary,
				ExpectedReplacementFrontierDigest: replacementDigest,
			})
			return cliapp.OpTaskSupersede, params, err
		})
	}
	cmd.Flags().StringVar(&with, "with", "", "Identifier of the superseding task")
	return cmd
}

func newDepAddCmd(options *globalOptions) *cobra.Command {
	var edgeType, gateMode string
	cmd := &cobra.Command{
		Use:   "add <source-id> <target-id>",
		Short: "Add a dependency edge",
		Args:  exactArgs(2),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		var target cliapp.ResolvedTaskIdentifier
		resolved := cliapp.ResolvedIndexedRead{
			RepositoryAddr: config.RepositoryAddr, IndexPath: config.IndexPath,
			Relays: config.Relays, Timeout: options.timeout,
		}
		if err := options.runtime().WithIndexedStore(cmd.Context(), resolved,
			func(ctx context.Context, store indexstore.Store) error {
				target, err = options.runtime().ResolveTaskIdentifier(ctx, store,
					cliapp.ResolveTaskIdentifierRequest{Repository: config.RepositoryAddr, Identifier: positional[1]})
				return err
			}); err != nil {
			return bdcompat.WithCommand("dep add", err)
		}
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			// Cycle and policy validation remain authoritative on the
			// coordinator; the shell only normalizes the edge shape.
			edge, err := cliapp.NormalizeEdge(cliapp.EdgeSpec{
				Target: target.Key.TaskID, Type: edgeType, GateMode: gateMode,
			})
			if err != nil {
				return "", nil, err
			}
			params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				// A dependency edge is V3-only state: relay.go pins updated_at
				// across edge changes precisely so they cannot move the
				// compatibility revision, which leaves the strict-V3 base as
				// the only token able to refuse a concurrent edge write.
				ExpectedFrontierDigest: mutation.revision.FrontierDigest,
				AddEdges:               []map[string]any{edge},
			})
			return cliapp.OpTaskUpdate, params, err
		})
	}
	cmd.Flags().StringVar(&edgeType, "type", "blocks", "Dependency relation type")
	cmd.Flags().StringVar(&gateMode, "gate-mode", "", "Gate mode for the edge")
	return cmd
}

func newDepRemoveCmd(options *globalOptions) *cobra.Command {
	var edgeID, edgeType string
	cmd := &cobra.Command{
		Use:   "remove <source-id> [target-id]",
		Short: "Remove a dependency edge",
		Args:  bdArgs(cobra.RangeArgs(1, 2)),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		target := ""
		if len(positional) == 2 {
			target = positional[1]
		}
		if strings.TrimSpace(edgeID) == "" && target == "" {
			return bdcompat.UsageError("dep remove", "edge_selector_required",
				fmt.Errorf("provide a target identifier or --edge-id"))
		}
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		var revision cliapp.ResolvedRevision
		var resolvedEdge string
		read := cliapp.ResolvedIndexedRead{
			RepositoryAddr: config.RepositoryAddr, IndexPath: config.IndexPath,
			Relays: config.Relays, Timeout: options.timeout,
		}
		if err := options.runtime().WithIndexedStore(cmd.Context(), read,
			func(ctx context.Context, store indexstore.Store) error {
				revision, resolvedEdge, err = options.runtime().ResolveEdgeRemoval(
					ctx, store, config.RepositoryAddr, positional[0], target, edgeType, edgeID)
				return err
			}); err != nil {
			return bdcompat.WithCommand("dep remove", err)
		}
		params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
			TaskID:                 revision.Identifier.Key.TaskID,
			BaseEventID:            revision.BaseEventID,
			ExpectedFrontierDigest: revision.FrontierDigest,
			RemoveEdges:            []string{resolvedEdge},
		})
		if err != nil {
			return bdcompat.WithCommand("dep remove", err)
		}
		return submitMutation(cmd, options, "dep remove", cliapp.OpTaskUpdate, params, revision)
	}
	cmd.Flags().StringVar(&edgeID, "edge-id", "", "Exact edge ID to remove")
	cmd.Flags().StringVar(&edgeType, "type", "", "Restrict the match to one relation type")
	return cmd
}
