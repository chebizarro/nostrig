package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

const (
	queueStatusSchema = "manifest.mutation-queue-status.v1"
	queueFlushSchema  = "manifest.mutation-queue-flush.v1"
	queueRebaseSchema = "manifest.mutation-queue-rebase.v1"
)

// queueStatusEnvelope is the redacted inspection view. It never carries request
// content, acknowledgement payloads, relay endpoints, or signer material.
type queueStatusEnvelope struct {
	Schema  string                      `json:"schema"`
	Count   int                         `json:"count"`
	Entries []cliapp.QueuedMutationView `json:"entries"`
}

type queueFlushEnvelope struct {
	Schema       string                      `json:"schema"`
	Attempted    int                         `json:"attempted"`
	Materialized int                         `json:"materialized"`
	Published    int                         `json:"published"`
	Conflicted   int                         `json:"conflicted"`
	Rejected     int                         `json:"rejected"`
	Failed       int                         `json:"failed"`
	Outcomes     []cliapp.QueuedFlushOutcome `json:"outcomes"`
}

type queueRebaseEnvelope struct {
	Schema          string                    `json:"schema"`
	PreviousQueueID string                    `json:"previous_queue_id"`
	QueueID         string                    `json:"queue_id"`
	Entry           cliapp.QueuedMutationView `json:"entry"`
}

// registerMutationQueueCommands is additive: the authoritative enqueue,
// dequeue, list, and claim-next commands keep their existing meaning, and the
// offline client queue is addressed by its own verbs.
func registerMutationQueueCommands(cmd *cobra.Command) {
	cmd.AddCommand(newQueuePendingCmd(), newQueueStatusCmd(), newQueueFlushCmd(), newQueueRebaseCmd())
}

// queueWorkspaceRoot enforces strict discovery. The queue is workspace state,
// so a command run outside a workspace must fail before any file is created.
func queueWorkspaceRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", exitError(exitUsage, err)
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		if errors.Is(err, workspace.ErrWorkspaceNotFound) {
			return "", exitError(exitUsage,
				fmt.Errorf("the offline mutation queue requires a Manifest workspace; run manifest init"))
		}
		return "", exitError(exitUsage, err)
	}
	return discovery.Root, nil
}

// queueContext resolves the workspace root and the repository the queue
// reconciles against. Several task mutations legitimately omit repo_addr
// because the coordinator resolves it from the task, but a durable local record
// still needs the scope it belongs to.
func queueContext() (cliapp.QueueContext, error) {
	root, err := queueWorkspaceRoot()
	if err != nil {
		return cliapp.QueueContext{}, err
	}
	resolved, err := workspace.Resolve(workspace.ResolveOptions{})
	if err != nil {
		return cliapp.QueueContext{}, exitError(exitUsage, err)
	}
	return cliapp.QueueContext{WorkspaceRoot: root, Repository: resolved.RepositoryAddr}, nil
}

func newQueuePendingCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pending",
		Short: "List locally queued mutations that still owe an authoritative outcome",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := queueWorkspaceRoot()
			if err != nil {
				return err
			}
			entries, err := cliapp.NewRuntime(cliapp.Dependencies{}).PendingMutationQueue(cmd.Context(), root)
			if err != nil {
				return nativeMutationExit(err)
			}
			return emitQueueEntries(cmd, entries)
		},
	}
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	return cmd
}

func newQueueStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status [queue-id]",
		Short: "Show every locally queued mutation, or one by queue ID",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := queueWorkspaceRoot()
			if err != nil {
				return err
			}
			var queueID string
			if len(args) == 1 {
				queueID = strings.TrimSpace(args[0])
			}
			entries, err := cliapp.NewRuntime(cliapp.Dependencies{}).MutationQueueStatus(cmd.Context(), root, queueID)
			if err != nil {
				return nativeMutationExit(err)
			}
			return emitQueueEntries(cmd, entries)
		},
	}
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	return cmd
}

func newQueueFlushCmd() *cobra.Command {
	var values workspaceFlagValues
	opts := defaultMutationOptions()
	cmd := &cobra.Command{
		Use:   "flush [queue-id...]",
		Short: "Republish queued mutations and record their authoritative outcome",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := queueWorkspaceRoot()
			if err != nil {
				return err
			}
			resolved, err := resolveWorkspaceFlags(cmd, values, false)
			if err != nil {
				return exitError(exitUsage, err)
			}
			relays := opts.relays
			if len(relays) == 0 {
				relays = resolved.Relays
			}
			flush, flushErr := cliapp.NewRuntime(cliapp.Dependencies{}).FlushMutationQueue(cmd.Context(),
				cliapp.FlushMutationQueueRequest{
					WorkspaceRoot: root, IndexPath: resolved.IndexPath, QueueIDs: args,
					Relays: relays, Timeout: opts.timeout,
				})
			if renderErr := emitQueueFlush(cmd, flush); renderErr != nil {
				return renderErr
			}
			return nativeMutationExit(flushErr)
		},
	}
	cmd.Flags().StringVar(&values.repositoryAddr, "repo-addr", "", "Canonical repository address override")
	cmd.Flags().StringVar(&values.indexPath, "index-db", "", "Workspace index path used to prove materialization")
	cmd.Flags().StringVar(&values.signerRef, "signer-ref", "", "Workspace signer reference override")
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newQueueRebaseCmd() *cobra.Command {
	var baseEventID string
	var expectedFrontierDigest string
	cmd := &cobra.Command{
		Use:   "rebase QUEUE-ID --base-event-id REV",
		Short: "Re-sign a conflicted or rejected queued mutation against a newer revision",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := queueWorkspaceRoot()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("base-event-id") || strings.TrimSpace(baseEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--base-event-id is required"))
			}
			result, err := cliapp.NewRuntime(cliapp.Dependencies{}).RebaseQueuedMutation(cmd.Context(),
				cliapp.RebaseQueuedMutationRequest{
					WorkspaceRoot: root, QueueID: strings.TrimSpace(args[0]),
					BaseEventID:            strings.TrimSpace(baseEventID),
					ExpectedFrontierDigest: strings.TrimSpace(expectedFrontierDigest),
					Now:                    time.Now().UTC(),
				})
			if err != nil {
				return nativeMutationExit(err)
			}
			envelope := queueRebaseEnvelope{
				Schema: queueRebaseSchema, PreviousQueueID: strings.TrimSpace(args[0]),
				QueueID: result.Entry.QueueID, Entry: cliapp.ViewQueuedMutation(result.Entry),
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\trebased\t%s\n",
				result.Entry.CLIOperation, strings.TrimSpace(args[0]), result.Entry.QueueID)
			return err
		},
	}
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Exact canonical task event ID to rebase onto (required)")
	cmd.Flags().StringVar(&expectedFrontierDigest, "expected-frontier-digest", "",
		"Current causal frontier digest to rebase onto. A queued entry never inherits the one it "+
			"was signed with, because that digest is stale by definition once the entry has conflicted. "+
			"Omit it to rebase on base-event-id alone, which leaves V3-only fields last-writer-wins")
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	return cmd
}

func emitQueueEntries(cmd *cobra.Command, entries []mutationqueue.Entry) error {
	cliapp.SortQueuedEntries(entries)
	views := cliapp.ViewQueuedMutations(entries)
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), queueStatusEnvelope{
			Schema: queueStatusSchema, Count: len(views), Entries: views,
		})
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(),
		"queue_id\tstate\toperation\tresource_id\tcreated_at\tattempts\terror_code"); err != nil {
		return err
	}
	for _, view := range views {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			view.QueueID, view.State, view.CLIOperation, view.ResourceID,
			view.CreatedAt.Format(time.RFC3339), view.Attempts, view.ErrorCode); err != nil {
			return err
		}
	}
	return nil
}

func emitQueueFlush(cmd *cobra.Command, flush cliapp.QueueFlushResult) error {
	if agentJSON(cmd) {
		outcomes := flush.Outcomes
		if outcomes == nil {
			outcomes = []cliapp.QueuedFlushOutcome{}
		}
		return writeJSON(cmd.OutOrStdout(), queueFlushEnvelope{
			Schema: queueFlushSchema, Attempted: flush.Attempted, Materialized: flush.Materialized,
			Published: flush.Published, Conflicted: flush.Conflicted, Rejected: flush.Rejected,
			Failed: flush.Failed, Outcomes: outcomes,
		})
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "queue_id\toperation\tstate\tcode"); err != nil {
		return err
	}
	for _, outcome := range flush.Outcomes {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n",
			outcome.QueueID, outcome.CLIOperation, outcome.State, outcome.Code); err != nil {
			return err
		}
	}
	return nil
}
