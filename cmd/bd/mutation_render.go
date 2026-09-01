package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

// mutationView is the bd-facing projection of a mutation outcome. It is
// intentionally not the native envelope: bd owns its own schema and Manifest
// claims no wire compatibility with bd internals.
type mutationView struct {
	Operation        string          `json:"operation"`
	DryRun           bool            `json:"dry_run"`
	CanonicalID      string          `json:"canonical_id,omitempty"`
	DisplayID        string          `json:"display_id,omitempty"`
	BaseEventID      string          `json:"base_event_id,omitempty"`
	RequestEventID   string          `json:"request_event_id,omitempty"`
	PublishedEventID string          `json:"published_event_id,omitempty"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
	ResponseEventID  string          `json:"response_event_id,omitempty"`
	Acknowledged     bool            `json:"acknowledged"`
	Ambiguous        bool            `json:"ambiguous"`
	Revision         string          `json:"revision,omitempty"`
	Result           json.RawMessage `json:"result,omitempty"`
	EvidenceIDs      []string        `json:"evidence_ids"`
	Request          any             `json:"request,omitempty"`
	// Queued reports that the request was durably held locally instead of
	// published. The fields are omitted entirely on every online and dry-run
	// path, so existing output is unchanged.
	Queued     bool   `json:"queued,omitempty"`
	QueueID    string `json:"queue_id,omitempty"`
	QueueState string `json:"queue_state,omitempty"`
}

// mutationContext is everything a bd mutation needs after identifier and
// revision resolution.
type mutationContext struct {
	config   bdcompat.ResolvedConfig
	revision cliapp.ResolvedRevision
}

// withMutation resolves the workspace, opens the index read-only to acquire the
// task's current revision, and then submits the mutation.
//
// The index is opened read-only and closed before publication: a bd mutation
// never writes SQLite or the .beads projection, it only reads the revision it
// must base the signed command on.
func withMutation(cmd *cobra.Command, options *globalOptions, identifier string,
	build func(mutationContext) (string, map[string]any, error)) error {

	command := commandPathOf(cmd)
	config, err := options.resolveWorkspace(cmd)
	if err != nil {
		return err
	}

	var mutation mutationContext
	mutation.config = config
	if identifier != "" {
		resolved := cliapp.ResolvedIndexedRead{
			RepositoryAddr: config.RepositoryAddr, IndexPath: config.IndexPath,
			Relays: config.Relays, Timeout: options.timeout,
		}
		if err := options.runtime().WithIndexedStore(cmd.Context(), resolved,
			func(ctx context.Context, store indexstore.Store) error {
				mutation.revision, err = options.runtime().ResolveRevision(ctx, store, cliapp.ResolveRevisionRequest{
					Repository: config.RepositoryAddr, Identifier: identifier, Asserted: options.revision,
				})
				return err
			}); err != nil {
			return bdcompat.WithCommand(command, err)
		}
	}

	operation, params, err := build(mutation)
	if err != nil {
		return bdcompat.WithCommand(command, err)
	}
	return submitMutation(cmd, options, command, operation, params, mutation.revision)
}

// submitMutation publishes one signed mutation and renders its outcome.
//
// The result is rendered before the error is propagated: a timeout after relay
// acceptance is ambiguous, and the request identifiers are the only way an
// operator can reconcile it. Claiming failure and discarding them would be
// worse than reporting the ambiguity.
func submitMutation(cmd *cobra.Command, options *globalOptions, command, operation string,
	params map[string]any, revision cliapp.ResolvedRevision) error {

	request := cliapp.MutationRequest{
		CLIOperation: operation, Params: params, Recipient: options.recipient,
		Relays: options.relays, Timeout: options.timeout,
		DryRun: options.dryRun, NoWait: options.noWait,
	}
	var result cliapp.MutationResult
	var runErr error
	if options.queue {
		result, runErr = queueMutation(cmd, options, command, request)
	} else {
		result, runErr = options.runtime().ExecuteMutation(cmd.Context(), request)
	}

	view := mutationView{
		Operation: result.Operation, DryRun: result.DryRun,
		CanonicalID: revision.Identifier.Key.TaskID,
		DisplayID: bdcompat.DisplayIdentifier(
			revision.Identifier.Key.TaskID, revision.Identifier.DisplayAlias, ""),
		BaseEventID: revision.BaseEventID, RequestEventID: result.RequestEventID,
		PublishedEventID: result.PublishedEventID, CorrelationID: result.CorrelationID,
		ResponseEventID: result.ResponseEventID, Acknowledged: result.Acknowledged,
		Ambiguous: result.Ambiguous, Result: result.Result,
		EvidenceIDs: nonNilStrings(result.EvidenceIDs),
		Queued:      result.Queued, QueueID: result.QueueID, QueueState: result.QueueState,
	}
	view.Revision = revisionFromACK(result.Result)
	if result.DryRun {
		view.Request = result.Event
	}

	// Nothing reached a relay — a validation, signer, or build failure — so
	// there is no outcome to report and nothing may be printed.
	if runErr != nil && result.RequestEventID == "" {
		return bdcompat.WithCommand(command, runErr)
	}
	if err := emit(cmd, options, command, view, func(w io.Writer) error {
		return writeMutationText(w, view)
	}); err != nil {
		return err
	}
	return bdcompat.WithCommand(command, runErr)
}

// queueMutation holds one eligible mutation in the workspace queue.
//
// The request is built before queueing so the stored bytes are exactly the
// bytes a later flush republishes; nothing contacts a relay on this path, and
// nothing is rendered until the durable commit succeeded.
func queueMutation(cmd *cobra.Command, options *globalOptions, command string,
	request cliapp.MutationRequest) (cliapp.MutationResult, error) {

	workspace, err := options.queueContext(cmd)
	if err != nil {
		return cliapp.MutationResult{}, err
	}
	event, err := cliapp.BuildMutationCommand(request.CLIOperation, request.Recipient,
		request.Params, options.runtime().Now())
	if err != nil {
		return cliapp.MutationResult{}, bdcompat.WithCommand(command, err)
	}
	queued, err := options.runtime().ExecuteOrQueueMutation(cmd.Context(), request, event,
		cliapp.QueueAlways, workspace)
	if err != nil {
		return queued.MutationResult, bdcompat.WithCommand(command, err)
	}
	return queued.MutationResult, nil
}

func writeMutationText(w io.Writer, view mutationView) error {
	rows := [][2]string{
		{"operation", view.Operation},
		{"id", view.DisplayID},
		{"canonical_id", view.CanonicalID},
		{"base_event_id", view.BaseEventID},
		{"request_event_id", view.RequestEventID},
		{"revision", view.Revision},
		{"acknowledged", boolCell(view.Acknowledged)},
	}
	if view.Queued {
		rows = append(rows,
			[2]string{"queue_id", view.QueueID},
			[2]string{"queue_state", view.QueueState},
			[2]string{"queued", "yes"})
	}
	if view.Ambiguous {
		rows = append(rows, [2]string{"ambiguous", "yes"})
	}
	if view.DryRun {
		rows = append(rows, [2]string{"dry_run", "yes"})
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
}

// revisionFromACK extracts the new revision an acknowledgement reports, so the
// caller can chain a follow-up mutation without re-reading the index.
func revisionFromACK(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var body struct {
		Revision string `json:"revision"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return body.Revision
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
