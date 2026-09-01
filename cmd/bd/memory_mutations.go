package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

// memoryIdentityFlags are the policy coordinates a signed memory mutation
// requires. They mirror the native flags exactly; no bd-specific shortcut is
// offered, because a memory written under the wrong policy is not authorized.
type memoryIdentityFlags struct {
	policy        string
	policyEventID string
	scope         string
	scopeRef      string
	owner         string
}

func addMemoryIdentityFlags(cmd *cobra.Command, flags *memoryIdentityFlags) {
	set := cmd.Flags()
	set.StringVar(&flags.policy, "policy", "", "Memory policy coordinate; defaults to MANIFEST_MEMORY_POLICY")
	set.StringVar(&flags.policyEventID, "policy-event-id", "", "Memory policy event ID; defaults to MANIFEST_MEMORY_POLICY_EVENT_ID")
	set.StringVar(&flags.scope, "scope", "", "Memory scope: personal, agent, team, or repository")
	set.StringVar(&flags.scopeRef, "scope-ref", "", "Scope reference for agent or team scope")
	set.StringVar(&flags.owner, "owner", "", "Owner pubkey; defaults to the signer")
}

func (f memoryIdentityFlags) resolved() (string, string) {
	policy := strings.TrimSpace(f.policy)
	if policy == "" {
		policy = strings.TrimSpace(memoryEnv("MANIFEST_MEMORY_POLICY"))
	}
	eventID := strings.TrimSpace(f.policyEventID)
	if eventID == "" {
		eventID = strings.TrimSpace(memoryEnv("MANIFEST_MEMORY_POLICY_EVENT_ID"))
	}
	return policy, eventID
}

// memoryEnv reads a Manifest environment variable, honoring the same
// deprecated NOSTRIG_* fallback the native command accepts.
func memoryEnv(key string) string { return envutil.Get(key) }

func newRememberCmd(options *globalOptions) *cobra.Command {
	identity := memoryIdentityFlags{}
	var key, title, sensitivity, expires string
	var tags, sourceTasks, sourceEvents []string

	cmd := &cobra.Command{
		Use:   "remember <body>",
		Short: "Append a signed durable memory",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		policy, policyEventID := identity.resolved()

		// A dry run renders the request offline, exactly as every task mutation
		// does. The signer is therefore optional here: when one is configured
		// the rendered event is the signed event that would be published, and
		// when none is, the operation is built unsigned against an explicitly
		// declared --owner.
		//
		// The owner cannot be defaulted away, because it feeds the derived
		// memory key and memory ID: rendering a request under a guessed author
		// would print identifiers that differ from what publishing produces.
		signer, _, err := options.runtime().ResolveSigner(cmd.Context(), cliapp.SignerOptions{}, !options.dryRun)
		if err != nil {
			return bdcompat.WithCommand("remember", err)
		}
		var pubkey string
		if signer != nil {
			if pubkey, err = cliapp.PublicKeyFromSigner(cmd.Context(), signer); err != nil {
				return bdcompat.WithCommand("remember", err)
			}
		} else if strings.TrimSpace(identity.owner) == "" {
			return bdcompat.UsageError("remember", "owner_required",
				fmt.Errorf("--owner is required for --dry-run without a configured signer, because the owner determines the memory key and ID"))
		}
		payload, err := cliapp.BuildMemoryAppendPayload(cliapp.MemoryAppendRequest{
			Repository: config.RepositoryAddr, Key: key, Title: title, Body: positional[0],
			Scope: identity.scope, ScopeRef: identity.scopeRef, Owner: identity.owner,
			Tags: tags, SourceTaskIDs: sourceTasks, SourceEventIDs: sourceEvents,
			Sensitivity: sensitivity, ExpiresAt: expires,
		}, pubkey)
		if err != nil {
			return bdcompat.WithCommand("remember", err)
		}
		operationEvent, err := cliapp.BuildMemoryOperationEvent(cmd.Context(), signer,
			config.RepositoryAddr, policy, policyEventID, nil, payload, nil, options.runtime().Now())
		if err != nil {
			return bdcompat.WithCommand("remember", err)
		}
		params := map[string]any{"repo_addr": config.RepositoryAddr, "operation_event": operationEvent}
		return submitMemoryMutation(cmd, options, "remember", cliapp.OpMemoryRemember, params, payload)
	}
	addMemoryIdentityFlags(cmd, &identity)
	flags := cmd.Flags()
	flags.StringVar(&key, "key", "", "Explicit memory key; derived from content when omitted")
	flags.StringVar(&title, "title", "", "Memory title")
	flags.StringArrayVar(&tags, "tag", nil, "Tag; repeat to add several")
	flags.StringArrayVar(&sourceTasks, "source-task", nil, "Source task identifier")
	flags.StringArrayVar(&sourceEvents, "source-event", nil, "Source event ID")
	flags.StringVar(&sensitivity, "sensitivity", "", "Memory sensitivity")
	flags.StringVar(&expires, "expires-at", "", "Expiry as an RFC3339 timestamp")
	return cmd
}

// newForgetCmd tombstones one memory.
//
// Forget first recalls exactly one unambiguous memory and then submits a causal
// tombstone. Nothing is deleted locally: forgetting is itself a signed,
// replayable operation, so the record of what was forgotten survives.
func newForgetCmd(options *globalOptions) *cobra.Command {
	identity := memoryIdentityFlags{}
	var reason string
	cmd := &cobra.Command{
		Use:   "forget <key>",
		Short: "Tombstone a durable memory",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		params, err := cliapp.MemoryQuery{
			Repository: config.RepositoryAddr, Keys: []string{positional[0]},
			Scope: identity.scope, ScopeRef: identity.scopeRef, Owner: identity.owner,
		}.Params(nil)
		if err != nil {
			return bdcompat.WithCommand("forget", err)
		}
		raw, _, err := options.runtime().ExecuteQuery(cmd.Context(), cliapp.MutationRequest{
			CLIOperation: cliapp.OpMemoryRecall, Params: params, Recipient: options.recipient,
			Relays: options.relays, Timeout: options.timeout,
		})
		if err != nil {
			return bdcompat.WithCommand("forget", err)
		}
		memoryID, err := singleMemoryID(raw, positional[0])
		if err != nil {
			return bdcompat.WithCommand("forget", err)
		}
		forgetParams, err := cliapp.ForgetParams(cliapp.MemoryMutationRequest{
			Key: positional[0], MemoryID: memoryID, Reason: reason,
		})
		if err != nil {
			return bdcompat.WithCommand("forget", err)
		}
		forgetParams["repo_addr"] = config.RepositoryAddr
		return submitMutation(cmd, options, "forget", cliapp.OpMemoryForget, forgetParams, cliapp.ResolvedRevision{})
	}
	addMemoryIdentityFlags(cmd, &identity)
	cmd.Flags().StringVar(&reason, "reason", "", "Reason recorded with the tombstone")
	return cmd
}

// singleMemoryID requires exactly one match. An ambiguous key fails closed
// rather than tombstoning an arbitrary memory.
func singleMemoryID(raw json.RawMessage, key string) (string, error) {
	var envelope struct {
		Memories []struct {
			MemoryID string `json:"memory_id"`
			Key      string `json:"key"`
		} `json:"memories"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", cliapp.Outcome(cliapp.ErrorInternal, "memory_response_invalid", "",
			fmt.Errorf("recall response could not be decoded: %w", err))
	}
	switch len(envelope.Memories) {
	case 0:
		return "", cliapp.NotFound("memory_not_found", fmt.Errorf("no memory matches key %q", key))
	case 1:
		return envelope.Memories[0].MemoryID, nil
	default:
		return "", &cliapp.OutcomeError{
			Kind: cliapp.ErrorConflict, Code: "ambiguous_memory", Ambiguous: true,
			Remediation: "narrow the query with --scope, --scope-ref, or --owner",
			Err:         fmt.Errorf("%d memories match key %q", len(envelope.Memories), key),
		}
	}
}

// submitMemoryMutation publishes a memory append and reports the derived
// identity alongside the transport outcome.
func submitMemoryMutation(cmd *cobra.Command, options *globalOptions, command, operation string,
	params map[string]any, payload protocol.MemoryAppendPayload) error {

	request := cliapp.MutationRequest{
		CLIOperation: operation, Params: params, Recipient: options.recipient,
		Relays: options.relays, Timeout: options.timeout,
		DryRun: options.dryRun, NoWait: options.noWait,
	}
	var result cliapp.MutationResult
	var runErr error
	if options.queue {
		// The memory operation event is already signed, so the queued request
		// is complete: a later flush republishes it rather than re-signing a
		// new operation under a new identity.
		result, runErr = queueMutation(cmd, options, command, request)
	} else {
		result, runErr = options.runtime().ExecuteMutation(cmd.Context(), request)
	}
	view := map[string]any{
		"operation": result.Operation, "dry_run": result.DryRun,
		"memory_id": payload.MemoryID, "key": payload.Key,
		"scope": string(payload.Scope), "owner": payload.Owner,
		"request_event_id": result.RequestEventID, "correlation_id": result.CorrelationID,
		"acknowledged": result.Acknowledged, "ambiguous": result.Ambiguous,
	}
	if result.Queued {
		view["queued"], view["queue_id"], view["queue_state"] = true, result.QueueID, result.QueueState
	}
	if result.DryRun {
		view["request"] = result.Event
	}
	if runErr != nil && result.RequestEventID == "" {
		return bdcompat.WithCommand(command, runErr)
	}
	if err := emit(cmd, options, command, view, func(w io.Writer) error {
		rows := [][2]string{
			{"operation", result.Operation}, {"key", payload.Key}, {"memory_id", payload.MemoryID},
			{"request_event_id", result.RequestEventID}, {"acknowledged", boolCell(result.Acknowledged)},
		}
		if result.Queued {
			rows = append(rows,
				[2]string{"queue_id", result.QueueID},
				[2]string{"queue_state", result.QueueState},
				[2]string{"queued", "yes"})
		}
		for _, row := range rows {
			if row[1] == "" {
				continue
			}
			if _, err := fmt.Fprintf(w, "%s\t%s\n", row[0], cell(row[1])); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return bdcompat.WithCommand(command, runErr)
}
