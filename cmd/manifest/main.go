package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/converter"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := rootCommandForInvocation(os.Args[0]).ExecuteContext(ctx); err != nil {
		if !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, err.Error())
		}
		os.Exit(commandErrorExitCode(err))
	}
}

// rootCommandForInvocation normalizes both installed names to the canonical
// Manifest command surface. The nostrig symlink therefore dispatches through
// exactly the same Cobra tree and usage text as manifest.
func rootCommandForInvocation(argv0 string) *cobra.Command {
	switch filepath.Base(argv0) {
	case "manifest", "nostrig":
		return newRootCmd()
	default:
		return newRootCmd()
	}
}

func buildCLIContextVMCommand(operation, recipient string, params any, now time.Time) (*gonostr.Event, error) {
	method, ok := taskfabric.MethodNameForCLIOperation(operation)
	if !ok {
		return nil, fmt.Errorf("unknown CLI operation %q", operation)
	}
	return nip34.BuildContextVMCommand(method, recipient, params, now)
}

func newRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "manifest",
		Short:         "Manifest relay-backed task-fabric bridge",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return validateSecurityEnvironment()
		},
	}

	cmd.AddCommand(newInitCmd(), newFetchCmd(), newPublishCmd(), newSyncCmd(), newDaemonCmd(), newIndexCmd(), newMigrateCmd(), newInterchangeExportCmd(), newBackupCmd(), newRestoreCmd(), newImportCmd(), newNIP34Cmd(), newTaskCmd(), newEpicCmd(), newSwarmCmd(), newDispatchCmd(), newFormulaCmd(), newMoleculeCmd(), newMemoryCmd(), newOrgCmd(), newTeamCmd(), newGrantCmd(), newWorkflowCmd(), newTemplateCmd(), newRecurrenceCmd(), newProjectCmd(), newCustomerCmd(), newConversationCmd(), newSLACmd(), newAbuseBudgetCmd(), newRetentionCmd(), newIdentityCmd(), newRoutingCmd(), newInitiativeCmd(), newRoadmapCmd(), newCycleCmd(), newViewCmd(), newDashboardCmd(), newAppCmd(), newIntakeCmd(), newTriageCmd(), newAnalyticsCmd(), newInboxCmd(), newNotifyPrefsCmd(), newNotifyCmd(), newAutomationCmd(), newCreateCmd(), newClaimCmd(), newAssignCmd(), newUpdateCmd(), newCloseCmd(), newDeleteCmd(), newQueueCmd(), newServeCmd(), newOutboxCmd(), newStaleCmd(), newLintCmd(), newOrphansCmd(), newDoctorCmd(), newStatsCmd(), newPreflightCmd(), newDeployReporterCmd())
	return cmd
}

func newFetchCmd() *cobra.Command {
	var repoID string
	var owner string
	var relays []string
	var outDir string
	var idFormat string
	var idPrefix string

	fetchCmd := &cobra.Command{
		Use:   "fetch",
		Short: "Fetch a single repo's NIP-34 events and write .beads JSONL artifacts",
		RunE: func(cmd *cobra.Command, args []string) error {
			format, ownerHex, err := parseFetchInputs(repoID, owner, idFormat)
			if err != nil {
				return err
			}
			if outDir == "" {
				return fmt.Errorf("--out is required")
			}

			opts := converter.FetchOptions{RepoID: repoID, Owner: ownerHex, Relays: relaysWithEnv(relays), OutDir: outDir, IDFormat: format, IDPrefix: idPrefix}
			return converter.NewPipeline().Run(cmd.Context(), opts)
		},
	}

	addFetchFlags(fetchCmd, &repoID, &owner, &relays, &idFormat, &idPrefix)
	fetchCmd.Flags().StringVar(&outDir, "out", ".", "Output directory (writes <out>/.beads/*.jsonl)")

	return fetchCmd
}

func newPublishCmd() *cobra.Command {
	var repoID string
	var owner string
	var relays []string
	var idFormat string
	var idPrefix string
	var canonicalAuthor string
	var signing signingOptions

	publishCmd := &cobra.Command{
		Use:   "publish",
		Short: "Publish converted NIP-34 work items as canonical task-fabric events",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			format, ownerHex, err := parseFetchInputs(repoID, owner, idFormat)
			if err != nil {
				return err
			}

			result, err := converter.NewPipeline().Export(ctx, converter.FetchOptions{RepoID: repoID, Owner: ownerHex, Relays: relaysWithEnv(relays), IDFormat: format, IDPrefix: idPrefix})
			if err != nil {
				return err
			}
			signer, _, err := signerFromOptions(ctx, signing, !signing.dryRun)
			if err != nil {
				return err
			}
			author := strings.ToLower(strings.TrimSpace(canonicalAuthor))
			if signer != nil {
				signerAuthor, err := publicKeyFromSigner(ctx, signer)
				if err != nil {
					return err
				}
				if author != "" && author != strings.ToLower(signerAuthor) {
					return fmt.Errorf("--canonical-author does not match signer pubkey")
				}
				author = strings.ToLower(signerAuthor)
			}
			events, err := nip34.BuildCanonicalEvents(result.Export, author, time.Now().UTC())
			if err != nil {
				return err
			}
			if len(events) == 0 {
				return fmt.Errorf("no canonical events generated")
			}
			if signing.dryRun {
				if signer != nil {
					if err := signEvents(ctx, signer, events); err != nil {
						return err
					}
				}
				return writeEvents(cmd, events)
			}

			if _, err := nip34.NewPublisher().Publish(ctx, result.Relays, signer, events); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "published %d event(s) to %d relay(s)\n", len(events), len(result.Relays))
			return err
		},
	}

	addFetchFlags(publishCmd, &repoID, &owner, &relays, &idFormat, &idPrefix)
	publishCmd.Flags().StringVar(&canonicalAuthor, "canonical-author", "", "Canonical ledger author pubkey; defaults to signer pubkey")
	addSigningFlags(publishCmd, &signing)
	return publishCmd
}

func newMigrateCmd() *cobra.Command {
	var outDir string
	var canonicalAuthor string
	var relays []string
	var signing signingOptions
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Publish existing .beads JSONL as canonical task-fabric events",
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := signerFromOptions(cmd.Context(), signing, !signing.dryRun)
			if err != nil {
				return err
			}
			author := strings.ToLower(strings.TrimSpace(canonicalAuthor))
			if signer != nil {
				signerAuthor, err := publicKeyFromSigner(cmd.Context(), signer)
				if err != nil {
					return err
				}
				if author != "" && author != strings.ToLower(signerAuthor) {
					return fmt.Errorf("--canonical-author does not match signer pubkey")
				}
				author = strings.ToLower(signerAuthor)
			}
			result, err := taskfabric.Migrate(cmd.Context(), taskfabric.MigrateOptions{OutDir: outDir, CanonicalAuthor: author, Relays: relaysWithEnv(relays), Signer: signer, DryRun: signing.dryRun})
			if err != nil {
				return err
			}
			if signing.dryRun {
				return writeEvents(cmd, result.Events)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "migrated %d issue(s), %d epic(s), published %d event(s)\n", len(result.Export.Issues), len(result.Export.Epics), result.PublishedCount)
			return err
		},
	}
	cmd.Flags().StringVar(&outDir, "out", ".", "Directory containing .beads/issues.jsonl and optional epics.jsonl")
	cmd.Flags().StringVar(&canonicalAuthor, "canonical-author", "", "Canonical ledger author pubkey; defaults to signer pubkey")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	return cmd
}

func newCreateCmd() *cobra.Command {
	var taskID, title, description, status, priority, epic, assignee, recipient string
	var repoAddr, repoID, owner string
	var labels, dependsOn, relays []string
	var signing signingOptions
	var response responseOptions

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Publish a ContextVM task/create command",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(title) == "" {
				return fmt.Errorf("--title is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			params := map[string]any{"task_id": strings.TrimSpace(taskID), "title": strings.TrimSpace(title)}
			addr := strings.TrimSpace(repoAddr)
			if addr == "" && (strings.TrimSpace(repoID) != "" || strings.TrimSpace(owner) != "") {
				if strings.TrimSpace(repoID) == "" || strings.TrimSpace(owner) == "" {
					return fmt.Errorf("provide both --repo-id and --owner when --repo-addr is not set")
				}
				ownerHex, err := resolveOwner(owner)
				if err != nil {
					return fmt.Errorf("invalid owner: %w", err)
				}
				addr = nip34.RepoAddress(ownerHex, strings.TrimSpace(repoID))
			}
			if addr != "" {
				params["repo_addr"] = addr
			}
			if v := strings.TrimSpace(description); v != "" {
				params["description"] = v
			}
			if v := strings.TrimSpace(status); v != "" {
				params["status"] = v
			}
			if v := strings.TrimSpace(priority); v != "" {
				params["priority"] = v
			}
			if v := strings.TrimSpace(epic); v != "" {
				params["epic"] = v
			}
			if v := strings.TrimSpace(assignee); v != "" {
				params["assignee"] = v
			}
			if values := cleanStrings(labels); len(values) > 0 {
				params["labels"] = values
			}
			if values := cleanStrings(dependsOn); len(values) > 0 {
				params["depends_on"] = values
			}
			event, err := buildCLIContextVMCommand("task-create", recipient, params, time.Now().UTC())
			if err != nil {
				return err
			}
			return publishContextVMCommand(cmd, event, relays, signing, response, fmt.Sprintf("published create for %s", taskID))
		},
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task id to create (required)")
	cmd.Flags().StringVar(&title, "title", "", "Task title (required)")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (30617:<owner>:<repo-id>)")
	cmd.Flags().StringVar(&repoID, "repo-id", "", "Repository id used with --owner to derive --repo-addr")
	cmd.Flags().StringVar(&owner, "owner", "", "Repository owner hex/npub used with --repo-id to derive --repo-addr")
	cmd.Flags().StringVar(&description, "description", "", "Task description")
	cmd.Flags().StringVar(&status, "status", "open", "Initial task status")
	cmd.Flags().StringVar(&priority, "priority", "", "Task priority (P0-P4 or 0-4)")
	cmd.Flags().StringVar(&epic, "epic", "", "Parent epic id")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Initial task assignee")
	cmd.Flags().StringSliceVar(&labels, "label", nil, "Task label(s), repeatable")
	cmd.Flags().StringSliceVar(&dependsOn, "depends-on", nil, "Dependency task id(s), repeatable")
	cmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	addResponseFlags(cmd, &response)
	return cmd
}

func newClaimCmd() *cobra.Command {
	var taskID string
	var claimer string
	var baseEventID string
	var recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions

	claimCmd := &cobra.Command{
		Use:   "claim",
		Short: "Publish a ContextVM task/claim command for a worker/agent",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			if !cmd.Flags().Changed("base-event-id") {
				return fmt.Errorf("--base-event-id is required")
			}
			signer, _, err := signerFromOptions(ctx, signing, !signing.dryRun)
			if err != nil {
				return err
			}
			if strings.TrimSpace(claimer) == "" && signer != nil {
				claimer, err = publicKeyFromSigner(ctx, signer)
				if err != nil {
					return err
				}
			}
			if strings.TrimSpace(claimer) == "" {
				return fmt.Errorf("--claimer is required when no signer public key is available")
			}

			event, err := buildCLIContextVMCommand("task-claim", recipient, map[string]string{"task_id": taskID, "claimer": claimer, "base_event_id": baseEventID, "dispatch": "fleet-worker"}, time.Now().UTC())
			if err != nil {
				return err
			}
			events := []*gonostr.Event{event}
			if signing.dryRun {
				if signer != nil {
					if err := signEvents(ctx, signer, events); err != nil {
						return err
					}
				}
				return writeEvents(cmd, events)
			}

			relays = relaysWithEnv(relays)
			if len(relays) == 0 {
				return fmt.Errorf("at least one --relay or NOSTR_RELAY is required")
			}
			if _, err := nip34.NewPublisher().Publish(ctx, relays, signer, events); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "published claim for %s to %d relay(s)\n", taskID, len(relays)); err != nil {
				return err
			}
			return maybeWaitForResponse(cmd, relays, event, response)
		},
	}

	claimCmd.Flags().StringVar(&taskID, "task-id", "", "Task id to claim (required)")
	claimCmd.Flags().StringVar(&claimer, "claimer", "", "Claiming agent/worker pubkey or stable id; defaults to signer pubkey when available")
	claimCmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical task event ID being claimed (required)")
	claimCmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	claimCmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(claimCmd, &signing)
	addResponseFlags(claimCmd, &response)
	return claimCmd
}

func newAssignCmd() *cobra.Command {
	var taskID string
	var assignee string
	var baseEventID string
	var recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions

	assignCmd := &cobra.Command{
		Use:   "assign",
		Short: "Publish a ContextVM task/assign command",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(assignee) == "" {
				return fmt.Errorf("--assignee is required")
			}
			if !cmd.Flags().Changed("base-event-id") {
				return fmt.Errorf("--base-event-id is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			signer, _, err := signerFromOptions(ctx, signing, !signing.dryRun)
			if err != nil {
				return err
			}
			event, err := buildCLIContextVMCommand("task-assign", recipient, map[string]string{"task_id": taskID, "assignee": assignee, "base_event_id": baseEventID}, time.Now().UTC())
			if err != nil {
				return err
			}
			events := []*gonostr.Event{event}
			if signing.dryRun {
				if signer != nil {
					if err := signEvents(ctx, signer, events); err != nil {
						return err
					}
				}
				return writeEvents(cmd, events)
			}
			relays = relaysWithEnv(relays)
			if len(relays) == 0 {
				return fmt.Errorf("at least one --relay or NOSTR_RELAY is required")
			}
			if _, err := nip34.NewPublisher().Publish(ctx, relays, signer, events); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "published assignment for %s to %d relay(s)\n", taskID, len(relays)); err != nil {
				return err
			}
			return maybeWaitForResponse(cmd, relays, event, response)
		},
	}

	assignCmd.Flags().StringVar(&taskID, "task-id", "", "Task id to assign (required)")
	assignCmd.Flags().StringVar(&assignee, "assignee", "", "Assignee agent/worker pubkey or stable id (required)")
	assignCmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical task event ID being assigned (required)")
	assignCmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	assignCmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(assignCmd, &signing)
	addResponseFlags(assignCmd, &response)
	return assignCmd
}

func newUpdateCmd() *cobra.Command {
	var taskID string
	var baseEventID string
	var recipient string
	var status string
	var assignee string
	var title string
	var description string
	var priority string
	var epic string
	var setLabels []string
	var addLabels []string
	var removeLabels []string
	var addDeps []string
	var removeDeps []string
	var relays []string
	var signing signingOptions
	var response responseOptions

	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Publish a ContextVM task/update command",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			if !cmd.Flags().Changed("base-event-id") {
				return fmt.Errorf("--base-event-id is required")
			}
			params := map[string]any{"task_id": taskID, "base_event_id": baseEventID}
			if strings.TrimSpace(status) != "" {
				params["status"] = strings.TrimSpace(status)
			}
			if cmd.Flags().Changed("assignee") {
				params["assignee"] = strings.TrimSpace(assignee)
			}
			if cmd.Flags().Changed("title") {
				params["title"] = strings.TrimSpace(title)
			}
			if cmd.Flags().Changed("description") {
				params["description"] = description
			}
			if cmd.Flags().Changed("priority") {
				params["priority"] = strings.TrimSpace(priority)
			}
			if cmd.Flags().Changed("epic") {
				params["epic"] = strings.TrimSpace(epic)
			}
			if cmd.Flags().Changed("set-label") {
				params["set_labels"] = cleanStrings(setLabels)
			}
			if values := cleanStrings(addLabels); len(values) > 0 {
				params["add_labels"] = values
			}
			if values := cleanStrings(removeLabels); len(values) > 0 {
				params["remove_labels"] = values
			}
			if values := cleanStrings(addDeps); len(values) > 0 {
				params["add_dependencies"] = values
			}
			if values := cleanStrings(removeDeps); len(values) > 0 {
				params["remove_dependencies"] = values
			}
			if len(params) == 2 {
				return fmt.Errorf("provide at least one update field")
			}
			signer, _, err := signerFromOptions(ctx, signing, !signing.dryRun)
			if err != nil {
				return err
			}
			event, err := buildCLIContextVMCommand("task-update", recipient, params, time.Now().UTC())
			if err != nil {
				return err
			}
			events := []*gonostr.Event{event}
			if signing.dryRun {
				if signer != nil {
					if err := signEvents(ctx, signer, events); err != nil {
						return err
					}
				}
				return writeEvents(cmd, events)
			}
			relays = relaysWithEnv(relays)
			if len(relays) == 0 {
				return fmt.Errorf("at least one --relay or NOSTR_RELAY is required")
			}
			if _, err := nip34.NewPublisher().Publish(ctx, relays, signer, events); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "published update for %s to %d relay(s)\n", taskID, len(relays)); err != nil {
				return err
			}
			return maybeWaitForResponse(cmd, relays, event, response)
		},
	}

	updateCmd.Flags().StringVar(&taskID, "task-id", "", "Task id to update (required)")
	updateCmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical task event ID being updated (required)")
	updateCmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	updateCmd.Flags().StringVar(&status, "status", "", "New task status")
	updateCmd.Flags().StringVar(&assignee, "assignee", "", "New task assignee")
	updateCmd.Flags().StringVar(&title, "title", "", "New task title")
	updateCmd.Flags().StringVar(&description, "description", "", "New task description")
	updateCmd.Flags().StringVar(&priority, "priority", "", "New task priority (P0-P4 or 0-4)")
	updateCmd.Flags().StringVar(&epic, "epic", "", "New parent epic id; empty clears it")
	updateCmd.Flags().StringSliceVar(&setLabels, "set-label", nil, "Replace task labels (repeatable)")
	updateCmd.Flags().StringSliceVar(&addLabels, "add-label", nil, "Add task label(s), repeatable")
	updateCmd.Flags().StringSliceVar(&removeLabels, "remove-label", nil, "Remove task label(s), repeatable")
	updateCmd.Flags().StringSliceVar(&addDeps, "add-dep", nil, "Add dependency task id(s), repeatable")
	updateCmd.Flags().StringSliceVar(&removeDeps, "remove-dep", nil, "Remove dependency task id(s), repeatable")
	updateCmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(updateCmd, &signing)
	addResponseFlags(updateCmd, &response)
	return updateCmd
}

func newCloseCmd() *cobra.Command {
	var taskID string
	var baseEventID string
	var recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions

	closeCmd := &cobra.Command{
		Use:   "close",
		Short: "Publish a ContextVM task/close command",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			if !cmd.Flags().Changed("base-event-id") {
				return fmt.Errorf("--base-event-id is required")
			}
			event, err := buildCLIContextVMCommand("task-close", recipient, map[string]string{"task_id": taskID, "base_event_id": baseEventID}, time.Now().UTC())
			if err != nil {
				return err
			}
			return publishContextVMCommand(cmd, event, relays, signing, response, fmt.Sprintf("published close for %s", taskID))
		},
	}
	closeCmd.Flags().StringVar(&taskID, "task-id", "", "Task id to close (required)")
	closeCmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical task event ID being closed (required)")
	closeCmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	closeCmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(closeCmd, &signing)
	addResponseFlags(closeCmd, &response)
	return closeCmd
}

func newDeleteCmd() *cobra.Command {
	var taskID, baseEventID, recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Publish a ContextVM task/delete command",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(taskID) == "" {
				return fmt.Errorf("--task-id is required")
			}
			if strings.TrimSpace(recipient) == "" {
				return fmt.Errorf("--recipient is required")
			}
			if !cmd.Flags().Changed("base-event-id") {
				return fmt.Errorf("--base-event-id is required")
			}
			event, err := buildCLIContextVMCommand("task-delete", recipient, map[string]any{"task_id": strings.TrimSpace(taskID), "base_event_id": baseEventID}, time.Now().UTC())
			if err != nil {
				return err
			}
			return publishContextVMCommand(cmd, event, relays, signing, response, fmt.Sprintf("published delete for %s", taskID))
		},
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task id to delete (required)")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical task event ID being deleted (required)")
	cmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	addResponseFlags(cmd, &response)
	return cmd
}

func newQueueCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "queue", Short: "Publish ContextVM queue commands"}
	cmd.AddCommand(newQueueEnqueueCmd(), newQueueDequeueCmd(), newAgentQueueListCmd(), newQueueClaimNextCmd())
	// The offline client queue is additive: enqueue, dequeue, list, and
	// claim-next keep their authoritative meaning.
	registerMutationQueueCommands(cmd)
	return cmd
}

func newQueueEnqueueCmd() *cobra.Command {
	var repoAddr, queue, taskID, baseEventID, recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions
	cmd := &cobra.Command{Use: "enqueue", Short: "Publish a ContextVM queue/enqueue command", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(taskID) == "" {
			return fmt.Errorf("--task-id is required")
		}
		if strings.TrimSpace(recipient) == "" {
			return fmt.Errorf("--recipient is required")
		}
		if strings.TrimSpace(repoAddr) == "" {
			return fmt.Errorf("--repo-addr is required")
		}
		if !cmd.Flags().Changed("base-event-id") {
			return fmt.Errorf("--base-event-id is required")
		}
		ev, err := buildCLIContextVMCommand("queue-enqueue", recipient, map[string]string{"repo_addr": repoAddr, "queue": queue, "task_id": taskID, "base_event_id": baseEventID}, time.Now().UTC())
		if err != nil {
			return err
		}
		return publishContextVMCommand(cmd, ev, relays, signing, response, fmt.Sprintf("published enqueue for %s", taskID))
	}}
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (required)")
	cmd.Flags().StringVar(&queue, "queue", "backlog", "Queue name")
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task id to enqueue (required)")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical queue event ID being updated (required; pass empty for an absent queue)")
	cmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	addResponseFlags(cmd, &response)
	return cmd
}

func newQueueDequeueCmd() *cobra.Command {
	var repoAddr, queue, baseEventID, recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions
	cmd := &cobra.Command{Use: "dequeue", Short: "Publish a ContextVM queue/dequeue command", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(recipient) == "" {
			return fmt.Errorf("--recipient is required")
		}
		if strings.TrimSpace(repoAddr) == "" {
			return fmt.Errorf("--repo-addr is required")
		}
		if !cmd.Flags().Changed("base-event-id") {
			return fmt.Errorf("--base-event-id is required")
		}
		ev, err := buildCLIContextVMCommand("queue-claim-next", recipient, map[string]string{"repo_addr": repoAddr, "queue": queue, "base_event_id": baseEventID}, time.Now().UTC())
		if err != nil {
			return err
		}
		return publishContextVMCommand(cmd, ev, relays, signing, response, fmt.Sprintf("published dequeue for %s", queue))
	}}
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (required)")
	cmd.Flags().StringVar(&queue, "queue", "backlog", "Queue name")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Canonical queue event ID being reserved (required)")
	cmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	addResponseFlags(cmd, &response)
	return cmd
}

func newQueueListCmd() *cobra.Command {
	var repoAddr, queue, recipient string
	var relays []string
	var signing signingOptions
	var response responseOptions
	cmd := &cobra.Command{Use: "list", Short: "Publish a ContextVM queue/list command", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(recipient) == "" {
			return fmt.Errorf("--recipient is required")
		}
		if strings.TrimSpace(repoAddr) == "" {
			return fmt.Errorf("--repo-addr is required")
		}
		ev, err := buildCLIContextVMCommand("queue-list", recipient, map[string]string{"repo_addr": repoAddr, "queue": queue}, time.Now().UTC())
		if err != nil {
			return err
		}
		return publishContextVMCommand(cmd, ev, relays, signing, response, fmt.Sprintf("published list for %s", queue))
	}}
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (required)")
	cmd.Flags().StringVar(&queue, "queue", "backlog", "Queue name")
	cmd.Flags().StringVar(&recipient, "recipient", "", "ContextVM recipient pubkey (required)")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	addResponseFlags(cmd, &response)
	return cmd
}

func newServeCmd() *cobra.Command {
	var relays []string
	var ledgerRelays []string
	var mirrorRelays []string
	var repoAddrs []string
	var signing signingOptions
	var pubkey string
	var syncNIP34Status bool
	var observabilityAllowExternal bool
	var qualityProject string
	var qualityAuthors []string
	var observabilityAddr string
	var outboxCriticalThreshold int
	var aclFile string
	var authorizationMode, teamPolicyIndexDB string
	var signedGrantRepos []string
	var teamAuthMaxSkew time.Duration
	var ackQuorum int
	var signerTimeout, commandProgressTimeout time.Duration
	var publishTimeout time.Duration
	var retryBaseBackoff time.Duration
	var retryMaxBackoff time.Duration
	var retryMaxAttempts int
	var circuitFailureLimit int
	var circuitCooldown time.Duration
	var outboxDrainInterval time.Duration
	var instanceLockPath string
	var commandJournalPath string
	var commandRetention time.Duration
	var dualWrite bool
	var mode string
	var fromMode string
	var materializerStatePath string
	var v3ProtocolVersion string
	var v3MaterializerVersion string
	var v3PolicyReferences []string
	var repositoryPolicyRelays []string
	var repositoryPolicyCacheDuration time.Duration
	var v3MigrationCapabilities []string
	var hierarchyIndexPath string
	var dependencyPolicies []string
	outboxPath := defaultOutboxPath()
	cmd := &cobra.Command{Use: "serve", Short: "Serve incoming ContextVM task and queue intents", RunE: func(cmd *cobra.Command, args []string) error {
		instanceLock, err := acquireInstanceLock(instanceLockPath)
		if err != nil {
			return err
		}
		defer instanceLock.Close()
		if signerTimeout <= 0 || commandProgressTimeout <= 0 {
			return fmt.Errorf("signer and command progress timeouts must be positive")
		}
		signer, _, err := cliapp.ResolveSigner(cmd.Context(), cliapp.SignerOptions{
			PrivateKey: signing.privateKey, BunkerURL: signing.bunkerURL,
			ClientSecretKey: signing.clientSecretKey, OperationTimeout: signerTimeout,
		}, true)
		if err != nil {
			return err
		}
		path := strings.TrimSpace(aclFile)
		if path == "" {
			path = strings.TrimSpace(envutil.Get("MANIFEST_ACL_FILE"))
		}
		if path == "" {
			return fmt.Errorf("--acl-file or MANIFEST_ACL_FILE is required")
		}
		authz, err := taskfabric.LoadAuthorizationConfig(path)
		if err != nil {
			return err
		}
		// An explicit flag may only tighten the document's own declaration, and
		// the two must agree. A flag that silently overrode a legacy file into
		// signed mode would change which authority a running service trusts.
		if requested := strings.TrimSpace(authorizationMode); requested != "" {
			mode := taskfabric.AuthorizationMode(requested)
			if !mode.Valid() {
				return fmt.Errorf("--authorization-mode must be legacy-static or signed-grants")
			}
			if authz.ResolvedMode() != mode {
				return fmt.Errorf("--authorization-mode %s disagrees with the ACL file, which declares %s", mode, authz.ResolvedMode())
			}
		}
		teamPolicyIndex := strings.TrimSpace(teamPolicyIndexDB)
		if teamPolicyIndex == "" {
			teamPolicyIndex = strings.TrimSpace(envutil.Get("MANIFEST_TEAM_POLICY_INDEX_DB"))
		}
		if authz.ResolvedMode() == taskfabric.AuthorizationModeSignedGrants {
			if teamPolicyIndex == "" {
				teamPolicyIndex = strings.TrimSpace(hierarchyIndexPath)
			}
			if teamPolicyIndex == "" {
				return fmt.Errorf("signed-grants mode requires --team-policy-index-db or --hierarchy-index")
			}
		}
		if teamAuthMaxSkew < 0 {
			return fmt.Errorf("--team-auth-max-skew must not be negative")
		}
		required := cleanStrings(ledgerRelays)
		if len(required) == 0 {
			required = append(required, splitEnvList(envutil.Get("MANIFEST_LEDGER_RELAYS"))...)
		}
		if len(required) == 0 {
			required = relaysWithEnv(relays)
		}
		mirrors := cleanStrings(append(append([]string(nil), mirrorRelays...), splitEnvList(envutil.Get("MANIFEST_MIRROR_RELAYS"))...))
		trustedQualityAuthors := cleanStrings(qualityAuthors)
		if len(trustedQualityAuthors) == 0 {
			trustedQualityAuthors = cleanStrings(splitEnvList(envutil.Get("MANIFEST_QUALITY_AUTHORS")))
		}
		resolvedQualityProject := strings.TrimSpace(qualityProject)
		if resolvedQualityProject == "" {
			resolvedQualityProject = strings.TrimSpace(envutil.Get("MANIFEST_QUALITY_PROJECT"))
		}
		publication := nip34.ReliablePublisherOptions{
			RequiredRelays: required, MirrorRelays: mirrors, AckQuorum: ackQuorum, OutboxPath: outboxPath,
			PublishTimeout: publishTimeout, BaseBackoff: retryBaseBackoff, MaxBackoff: retryMaxBackoff,
			MaxAttempts: retryMaxAttempts, CircuitFailureLimit: circuitFailureLimit, CircuitCooldown: circuitCooldown,
			DrainInterval: outboxDrainInterval,
		}
		journalPath := strings.TrimSpace(commandJournalPath)
		if journalPath == "" {
			journalPath = defaultCommandJournalPath(outboxPath)
		}
		resolvedMode, err := resolveServeMode(cmd, mode, fromMode, dualWrite)
		if err != nil {
			return err
		}
		statePath := strings.TrimSpace(materializerStatePath)
		if statePath == "" && resolvedMode != taskfabric.ModeLegacy {
			statePath = filepath.Join(filepath.Dir(outboxPath), "materializer-state.json")
		}
		policies, err := parseV3PolicyReferences(append(v3PolicyReferences, splitPolicyReferenceEnv(envutil.Get("MANIFEST_V3_POLICY_REFERENCES"))...))
		if err != nil {
			return err
		}
		capabilities, err := parseV3MigrationCapabilities(append(v3MigrationCapabilities, splitEnvList(envutil.Get("MANIFEST_V3_MIGRATION_CAPABILITIES"))...))
		if err != nil {
			return err
		}
		resolvedPolicyRelays := cleanStrings(append(append(repositoryPolicyRelays, splitEnvList(envutil.Get("MANIFEST_POLICY_RELAYS"))...), splitEnvList(envutil.Get("MANIFEST_REPOSITORY_POLICY_RELAYS"))...))
		return taskfabric.Serve(cmd.Context(), taskfabric.ServeOptions{
			Relays: relaysWithEnv(relays), RepoAddrs: repoAddrsWithEnv(repoAddrs), Signer: signer, PubKey: pubkey,
			PolicyRelays: resolvedPolicyRelays, PolicyCacheDuration: repositoryPolicyCacheDuration,
			SyncNIP34Status: syncNIP34Status, QualityProject: resolvedQualityProject, QualityAuthors: trustedQualityAuthors, ObservabilityAddr: observabilityAddr, ObservabilityAllowExternal: observabilityAllowExternal,
			OutboxCriticalThreshold: outboxCriticalThreshold, Authorization: authz, Publication: publication,
			CommandJournalPath: journalPath, CommandRetention: commandRetention,
			SignerTimeout: signerTimeout, CommandProgressTimeout: commandProgressTimeout,
			HierarchyIndexPath:  strings.TrimSpace(hierarchyIndexPath),
			TeamPolicyIndexPath: teamPolicyIndex,
			SignedGrantRepositories: cleanStrings(append(append([]string(nil), signedGrantRepos...),
				splitEnvList(envutil.Get("MANIFEST_SIGNED_GRANT_REPOS"))...)),
			TeamAuthMaxSkew: teamAuthMaxSkew,
			DependencyPolicyPaths: cleanStrings(append(append([]string(nil), dependencyPolicies...),
				splitEnvList(envutil.Get("MANIFEST_DEPENDENCY_POLICY"))...)),
			DualWrite: taskfabric.DualWriteConfig{
				Mode: resolvedMode, MaterializerStatePath: statePath, ProtocolVersion: v3ProtocolVersion, MaterializerVersion: v3MaterializerVersion,
				PolicyReferences: policies, MigrationAuthorization: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: capabilities},
			},
		})
	}}
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to subscribe/publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	cmd.Flags().StringSliceVar(&ledgerRelays, "ledger-relay", nil, "Required ledger relay(s), repeatable; defaults to --relay or MANIFEST_LEDGER_RELAYS")
	cmd.Flags().StringSliceVar(&mirrorRelays, "mirror-relay", nil, "Optional mirror relay(s), repeatable; also reads MANIFEST_MIRROR_RELAYS")
	cmd.Flags().StringSliceVar(&repoAddrs, "repo-addr", nil, "Allowed canonical repository address(es), repeatable; falls back to MANIFEST_REPO_ADDR/MANIFEST_REPO_ADDRS")
	cmd.Flags().StringVar(&pubkey, "pubkey", "", "Server recipient pubkey; defaults to signer pubkey when available")
	cmd.Flags().BoolVar(&syncNIP34Status, "sync-nip34-status", false, "Opt-in: publish NIP-34 issue status events when linked tasks change")
	cmd.Flags().StringVar(&qualityProject, "quality-project", "", "PSTF project used to scope quality events; required with trusted authors, defaults to MANIFEST_QUALITY_PROJECT")
	cmd.Flags().StringSliceVar(&qualityAuthors, "quality-author", nil, "Trusted PSTF/Harbormaster quality signer pubkey (repeatable; defaults to MANIFEST_QUALITY_AUTHORS)")
	cmd.Flags().StringVar(&observabilityAddr, "observability-addr", "127.0.0.1:8080", "HTTP address for /livez, /readyz, /metrics, and redacted /diagnostics")
	cmd.Flags().BoolVar(&observabilityAllowExternal, "observability-allow-external", false, "Acknowledge binding the observability endpoint off loopback")
	cmd.Flags().IntVar(&outboxCriticalThreshold, "outbox-critical-threshold", 1000, "Readiness fails at or above this durable outbox depth")
	cmd.Flags().StringVar(&aclFile, "acl-file", "", "Caller ACL JSON file; defaults to MANIFEST_ACL_FILE")
	cmd.Flags().StringVar(&authorizationMode, "authorization-mode", "", "Assert the ACL file's mode: legacy-static (default) or signed-grants")
	cmd.Flags().StringVar(&teamPolicyIndexDB, "team-policy-index-db", "", "SQLite index signed-grant authorization resolves from; defaults to --hierarchy-index")
	cmd.Flags().StringSliceVar(&signedGrantRepos, "signed-grant-repo", nil, "Repository restricted to signed-grant authorization (repeatable); defaults to every served repository")
	cmd.Flags().DurationVar(&teamAuthMaxSkew, "team-auth-max-skew", 0, "Narrow the security clock-skew window; clamped to the frozen 5m protocol maximum")
	cmd.Flags().IntVar(&ackQuorum, "relay-ack-quorum", 0, "Required-relay acknowledgements needed; 0 means all required relays")
	cmd.Flags().StringVar(&outboxPath, "outbox-path", outboxPath, "Durable outbound spool; defaults to MANIFEST_OUTBOX_PATH")
	cmd.Flags().StringVar(&commandJournalPath, "command-journal-path", strings.TrimSpace(envutil.Get("MANIFEST_COMMAND_JOURNAL_PATH")), "Durable command ledger; defaults beside the outbox")
	cmd.Flags().DurationVar(&commandRetention, "command-retention", 30*24*time.Hour,
		"Completed-command response retention and replay age limit (raised to 24h if shorter: a restart re-scans that much gift-wrap history)")
	cmd.Flags().StringVar(&instanceLockPath, "instance-lock", strings.TrimSpace(envutil.Get("MANIFEST_INSTANCE_LOCK")), "Exclusive local lock file preventing duplicate active instances")
	cmd.Flags().DurationVar(&signerTimeout, "signer-timeout", taskfabric.DefaultSignerTimeout, "Deadline for each remote signer operation")
	cmd.Flags().DurationVar(&commandProgressTimeout, "command-progress-timeout", taskfabric.DefaultCommandProgressTimeout, "Readiness fails when pending commands make no progress for this long")
	cmd.Flags().DurationVar(&publishTimeout, "relay-publish-timeout", 10*time.Second, "Per-relay publication timeout")
	cmd.Flags().DurationVar(&retryBaseBackoff, "relay-retry-base", time.Second, "Initial relay retry backoff")
	cmd.Flags().DurationVar(&retryMaxBackoff, "relay-retry-max", time.Minute, "Maximum relay retry backoff")
	cmd.Flags().IntVar(&retryMaxAttempts, "relay-retry-attempts", 10, "Attempts per relay before dead-lettering")
	cmd.Flags().IntVar(&circuitFailureLimit, "relay-circuit-failures", 3, "Consecutive failures before opening a relay circuit")
	cmd.Flags().DurationVar(&circuitCooldown, "relay-circuit-cooldown", 30*time.Second, "Relay circuit-breaker cooldown")
	cmd.Flags().DurationVar(&outboxDrainInterval, "outbox-drain-interval", time.Second, "How often to drain due outbox deliveries")
	cmd.Flags().StringVar(&mode, "mode", "", "Runtime authority mode: legacy (default, V2-only), shadow, dual-write, or v3-authoritative; also reads MANIFEST_MODE")
	cmd.Flags().StringVar(&fromMode, "from-mode", strings.TrimSpace(envutil.Get("MANIFEST_FROM_MODE")), "Last-served mode; startup fails closed if moving to --mode is not a single adjacent rollout step")
	cmd.Flags().BoolVar(&dualWrite, "dual-write", envBool("MANIFEST_DUAL_WRITE", false), "Deprecated alias for --mode=dual-write; removed after the cutover")
	cmd.Flags().StringVar(&materializerStatePath, "materializer-state-path", strings.TrimSpace(envutil.Get("MANIFEST_MATERIALIZER_STATE_PATH")), "Exact V3 materializer state; defaults beside the outbox")
	cmd.Flags().StringVar(&hierarchyIndexPath, "hierarchy-index-db", strings.TrimSpace(envutil.Get("MANIFEST_INDEX_DB")), "Writable indexed projection database used for hierarchy validation and display-ID reservations")
	cmd.Flags().StringArrayVar(&dependencyPolicies, "dependency-policy", nil, "Strict dependency policy document for one served repository (repeatable; also reads MANIFEST_DEPENDENCY_POLICY). Without one every dependency mutation is refused as dependency_policy_unresolved")
	cmd.Flags().StringVar(&v3ProtocolVersion, "v3-protocol-version", envDefault("MANIFEST_V3_PROTOCOL_VERSION", "3"), "V3 protocol version persisted in checkpoints")
	cmd.Flags().StringVar(&v3MaterializerVersion, "v3-materializer-version", envDefault("MANIFEST_V3_MATERIALIZER_VERSION", "nostrig-v3-v1"), "V3 materializer implementation version")
	cmd.Flags().StringArrayVar(&v3PolicyReferences, "v3-policy-reference", nil, "Repository policy as repo=coordinate,event-id (repeatable; env entries separated by semicolons)")
	cmd.Flags().StringSliceVar(&repositoryPolicyRelays, "policy-relay", nil, "Relay carrying verified repository policy events (repeatable; defaults to ledger relays)")
	cmd.Flags().DurationVar(&repositoryPolicyCacheDuration, "policy-cache-duration", 30*time.Second, "Bounded current repository policy cache duration")
	cmd.Flags().StringSliceVar(&v3MigrationCapabilities, "v3-migration-capability", nil, "Migration authority capability (repeatable; defaults to the full fixed capability set)")
	addSigningFlags(cmd, &signing)
	return cmd
}

// resolveServeMode resolves the runtime authority mode from --mode, the
// MANIFEST_MODE env, and the deprecated --dual-write/MANIFEST_DUAL_WRITE alias,
// then enforces the rollback matrix against --from-mode. Precedence: an explicit
// --mode wins (and refuses to also carry --dual-write); MANIFEST_MODE is next;
// the deprecated alias is last and prints a one-time notice. The default is
// legacy (V2-only), which is the historical default before dual-write existed.
func resolveServeMode(cmd *cobra.Command, mode, fromMode string, dualWrite bool) (taskfabric.DualWriteMode, error) {
	resolved := taskfabric.ModeLegacy
	switch {
	case cmd.Flags().Changed("mode"):
		if cmd.Flags().Changed("dual-write") {
			return "", fmt.Errorf("set --mode or the deprecated --dual-write, not both")
		}
		resolved = taskfabric.DualWriteMode(strings.TrimSpace(mode))
		if !taskfabric.ValidDualWriteMode(resolved) {
			return "", fmt.Errorf("unknown --mode %q: expected legacy, shadow, dual-write, or v3-authoritative", mode)
		}
	case strings.TrimSpace(envutil.Get("MANIFEST_MODE")) != "":
		env := strings.TrimSpace(envutil.Get("MANIFEST_MODE"))
		resolved = taskfabric.DualWriteMode(env)
		if !taskfabric.ValidDualWriteMode(resolved) {
			return "", fmt.Errorf("unknown MANIFEST_MODE %q: expected legacy, shadow, dual-write, or v3-authoritative", env)
		}
	case dualWrite:
		fmt.Fprintln(os.Stderr, "warning: --dual-write/MANIFEST_DUAL_WRITE is deprecated; use --mode=dual-write (or shadow / v3-authoritative). This alias will be removed after the cutover.")
		resolved = taskfabric.ModeDualWrite
	}
	if from := strings.TrimSpace(fromMode); from != "" {
		fm := taskfabric.DualWriteMode(from)
		if !taskfabric.ValidDualWriteMode(fm) {
			return "", fmt.Errorf("unknown --from-mode %q: expected legacy, shadow, dual-write, or v3-authoritative", from)
		}
		if !taskfabric.ModeTransitionAllowed(fm, resolved) {
			return "", fmt.Errorf("mode transition %s -> %s is not a single adjacent rollout step; move one stage at a time (legacy<->shadow<->dual-write<->v3-authoritative)", fm, resolved)
		}
	}
	return resolved, nil
}

func envDefault(name, fallback string) string {
	if value := strings.TrimSpace(envutil.Get(name)); value != "" {
		return value
	}
	return fallback
}

func envBool(name string, fallback bool) bool {
	parsed, err := envBoolStrict(name, fallback)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v; using default %t\n", err, fallback)
		return fallback
	}
	return parsed
}

func envBoolStrict(name string, fallback bool) (bool, error) {
	value := strings.TrimSpace(envutil.Get(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback, fmt.Errorf("%s must be a boolean, got %q", name, value)
	}
	return parsed, nil
}

func validateSecurityEnvironment() error {
	_, err := envBoolStrict("NOTIFY_PREFS_REQUIRE_COORDINATOR", false)
	return err
}

func splitPolicyReferenceEnv(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool { return r == ';' || r == '\n' })
}

func parseV3PolicyReferences(values []string) (map[string]taskfabric.PolicyReference, error) {
	out := make(map[string]taskfabric.PolicyReference, len(values))
	for _, raw := range values {
		repository, reference, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok || strings.TrimSpace(repository) == "" {
			return nil, fmt.Errorf("invalid V3 policy reference %q; want repo=coordinate,event-id", raw)
		}
		coordinate, eventID, ok := strings.Cut(reference, ",")
		if !ok || strings.TrimSpace(coordinate) == "" || strings.TrimSpace(eventID) == "" {
			return nil, fmt.Errorf("invalid V3 policy reference %q; want repo=coordinate,event-id", raw)
		}
		repository = strings.TrimSpace(repository)
		if _, exists := out[repository]; exists {
			return nil, fmt.Errorf("duplicate V3 policy reference for repository %s", repository)
		}
		out[repository] = taskfabric.PolicyReference{Coordinate: strings.TrimSpace(coordinate), EventID: strings.TrimSpace(eventID)}
	}
	return out, nil
}

func parseV3MigrationCapabilities(values []string) ([]materializer.AuthorityCapability, error) {
	if len(cleanStrings(values)) == 0 {
		values = []string{
			string(materializer.CapabilityCoordination), string(materializer.CapabilityGate), string(materializer.CapabilityMutation),
			string(materializer.CapabilityProtectedTransition), string(materializer.CapabilityPurge), string(materializer.CapabilityReview),
		}
	}
	seen := make(map[materializer.AuthorityCapability]struct{}, len(values))
	out := make([]materializer.AuthorityCapability, 0, len(values))
	for _, value := range values {
		capability := materializer.AuthorityCapability(strings.TrimSpace(value))
		switch capability {
		case materializer.CapabilityMutation, materializer.CapabilityCoordination, materializer.CapabilityProtectedTransition,
			materializer.CapabilityReview, materializer.CapabilityGate, materializer.CapabilityPurge:
		default:
			return nil, fmt.Errorf("invalid V3 migration capability %q", value)
		}
		if _, exists := seen[capability]; exists {
			return nil, fmt.Errorf("duplicate V3 migration capability %q", capability)
		}
		seen[capability] = struct{}{}
		out = append(out, capability)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func publishContextVMCommand(cmd *cobra.Command, event *gonostr.Event, relays []string, signing signingOptions, response responseOptions, msg string) error {
	ctx := cmd.Context()
	signer, _, err := signerFromOptions(ctx, signing, !signing.dryRun)
	if err != nil {
		return err
	}
	if signing.dryRun {
		if signer != nil {
			if err := signEvents(ctx, signer, []*gonostr.Event{event}); err != nil {
				return err
			}
		}
		return writeEvents(cmd, []*gonostr.Event{event})
	}
	relays = relaysWithEnv(relays)
	if len(relays) == 0 {
		return fmt.Errorf("at least one --relay or NOSTR_RELAY is required")
	}
	contextSigner, err := commandContextVMSigner(signer)
	if err != nil {
		return err
	}
	recipient, _ := nip34.TagFirst(event, "p")
	outer, inner, err := cascontextvm.WrapEventNIP59(ctx, contextSigner, recipient, event, cascontextvm.StoredGiftWrap)
	if err != nil {
		return err
	}
	var resp *taskfabric.ContextVMResponseWaiter
	if response.wait {
		resp, err = taskfabric.PrepareWrappedContextVMResponseWait(ctx, relays, (*gonostr.Event)(inner), recipient, response.timeout, contextSigner)
		if err != nil {
			return err
		}
		defer resp.Close()
	}
	accepted, err := casnostr.Publish(ctx, relays, *outer)
	if err != nil {
		return err
	}
	if accepted == 0 {
		return fmt.Errorf("no relay accepted ContextVM gift wrap")
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s to %d relay(s)\n", msg, len(relays)); err != nil {
		return err
	}
	if !response.wait {
		return nil
	}
	result, err := resp.Wait()
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

func commandContextVMSigner(s nip34.Signer) (casnostr.Signer, error) {
	return cliapp.ContextVMSigner(s)
}
func addFetchFlags(cmd *cobra.Command, repoID *string, owner *string, relays *[]string, idFormat *string, idPrefix *string) {
	cmd.Flags().StringVar(repoID, "repo-id", "", "Repository id (d tag) to fetch (required)")
	cmd.Flags().StringVar(owner, "owner", "", "Repository owner pubkey (hex or npub). Recommended to disambiguate.")
	cmd.Flags().StringSliceVar(relays, "relay", nil, "Relay websocket URL(s) to use (repeatable)")
	cmd.Flags().StringVar(idFormat, "id-format", "spec", "ID format for beads ids: legacy|spec")
	cmd.Flags().StringVar(idPrefix, "id-prefix", "", "Identifier prefix override for spec format (optional)")
}

type signingOptions struct {
	privateKey      string
	bunkerURL       string
	clientSecretKey string
	dryRun          bool
}

type responseOptions struct {
	wait    bool
	timeout time.Duration
}

func addSigningFlags(cmd *cobra.Command, opts *signingOptions) {
	cmd.Flags().StringVar(&opts.bunkerURL, "signer-bunker-url", "", "Signet/NIP-46 bunker URL; defaults to MANIFEST_SIGNER_BUNKER_URL")
	cmd.Flags().StringVar(&opts.clientSecretKey, "signer-client-secret-key", "", "NIP-46 client secret key (hex); defaults to MANIFEST_SIGNER_CLIENT_SECRET_KEY and may be ephemeral if omitted")
	cmd.Flags().StringVar(&opts.privateKey, "private-key", "", "Local-dev Nostr private key (hex); defaults to NOSTR_PRIVATE_KEY and is forbidden when MANIFEST_ENV=production")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Print generated events as JSONL instead of publishing")
}

func addResponseFlags(cmd *cobra.Command, opts *responseOptions) {
	cmd.Flags().BoolVar(&opts.wait, "wait-response", false, "Wait for a correlated ContextVM JSON-RPC response after publishing")
	cmd.Flags().DurationVar(&opts.timeout, "response-timeout", 30*time.Second, "Maximum time to wait for --wait-response")
}

func parseFetchInputs(repoID, owner, idFormat string) (converter.IDFormat, string, error) {
	if strings.TrimSpace(repoID) == "" {
		return "", "", fmt.Errorf("--repo-id is required")
	}
	format, err := converter.ParseIDFormat(idFormat)
	if err != nil {
		return "", "", err
	}
	ownerHex, err := resolveOwner(owner)
	if err != nil {
		return "", "", fmt.Errorf("invalid owner: %w", err)
	}
	return format, ownerHex, nil
}

// resolveOwner converts an npub to hex, or returns hex as-is.
func resolveOwner(owner string) (string, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return "", nil
	}

	if strings.HasPrefix(owner, "npub1") {
		prefix, value, err := nip19.Decode(owner)
		if err != nil {
			return "", fmt.Errorf("failed to decode npub: %w", err)
		}
		if prefix != "npub" {
			return "", fmt.Errorf("expected npub, got %s", prefix)
		}
		hex, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("decoded value is not a string")
		}
		return hex, nil
	}

	return owner, nil
}

func resolvePrivateKey(privateKey string) (string, error) {
	return cliapp.ResolvePrivateKey(privateKey)
}

func resolveClientSecretKey(clientSecretKey string) (string, error) {
	return cliapp.ResolveClientSecretKey(clientSecretKey)
}

// signerFromOptions delegates to the shared signer resolution both binaries
// use, so a compatibility caller can never obtain a weaker signing identity
// than the native command would.
func signerFromOptions(ctx context.Context, opts signingOptions, required bool) (nip34.Signer, bool, error) {
	return cliapp.ResolveSigner(ctx, cliapp.SignerOptions{
		PrivateKey: opts.privateKey, BunkerURL: opts.bunkerURL, ClientSecretKey: opts.clientSecretKey,
	}, required)
}
func isProductionEnv() bool { return cliapp.IsProductionEnv() }

func publicKeyFromSigner(ctx context.Context, signer nip34.Signer) (string, error) {
	return cliapp.PublicKeyFromSigner(ctx, signer)
}

func signEvents(ctx context.Context, signer nip34.Signer, events []*gonostr.Event) error {
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if err := signer.SignEvent(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func writeEvents(cmd *cobra.Command, events []*gonostr.Event) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}
	return nil
}

func maybeWaitForResponse(cmd *cobra.Command, relays []string, event *gonostr.Event, opts responseOptions) error {
	if !opts.wait {
		return nil
	}
	resp, err := taskfabric.WaitForContextVMResponse(cmd.Context(), relays, event, opts.timeout)
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(resp)
}

func relaysWithEnv(relays []string) []string { return cliapp.RelaysWithEnv(relays) }

func repoAddrsWithEnv(repoAddrs []string) []string {
	out := append([]string(nil), repoAddrs...)
	if len(cleanStrings(out)) == 0 {
		out = append(out, splitEnvList(envutil.Get("MANIFEST_REPO_ADDRS"))...)
		out = append(out, splitEnvList(envutil.Get("MANIFEST_REPO_ADDR"))...)
	}
	return cleanStrings(out)
}

func splitEnvList(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
}

func cleanStrings(in []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
