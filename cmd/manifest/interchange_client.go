package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/chebizarro/nostrig/internal/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

type interchangeClient struct {
	opts          mutationOptions
	signer        nip34.Signer
	repository    string
	policy        string
	policyEventID string
	mu            sync.Mutex
	bases         map[string]string
}

func newInterchangeClient(cmd *cobra.Command, opts mutationOptions, policy, policyEventID string) (*interchangeClient, error) {
	if opts.noWait {
		return nil, exitError(exitUsage, fmt.Errorf("--no-wait is not supported for deterministic imports"))
	}
	if opts.timeout <= 0 {
		return nil, exitError(exitUsage, fmt.Errorf("--response-timeout must be positive"))
	}
	repository, _ := cmd.Flags().GetString("repo-addr")
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
	if err != nil {
		return nil, err
	}
	return &interchangeClient{opts: opts, signer: signer, repository: strings.TrimSpace(repository), policy: strings.TrimSpace(policy), policyEventID: strings.TrimSpace(policyEventID), bases: map[string]string{}}, nil
}

func (c *interchangeClient) PrepareTask(ctx context.Context, value beads.PlannedTaskImport) (beads.PreparedImportOperation, error) {
	preview, err := c.exchange(ctx, false, taskfabric.BeadsImportMutationRequest{Repository: value.Desired.Repository, Resource: taskfabric.BeadsImportResourceTask,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		Desired: &value.Desired, BaseEventID: value.BaseEventID})
	if err == nil {
		c.setBase(value.Desired.ID, firstNonEmpty(preview.CompatibilityRevision, value.BaseEventID))
	}
	return preparedPreview(preview), err
}

func (c *interchangeClient) ApplyTask(ctx context.Context, value beads.PlannedTaskImport) (beads.AppliedImportOperation, error) {
	preview, err := c.exchange(ctx, true, taskfabric.BeadsImportMutationRequest{Repository: value.Desired.Repository, Resource: taskfabric.BeadsImportResourceTask,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		Desired: &value.Desired, BaseEventID: value.BaseEventID})
	if err == nil {
		c.setBase(value.Desired.ID, firstNonEmpty(preview.CompatibilityRevision, value.BaseEventID))
	}
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) PrepareComment(ctx context.Context, value beads.PlannedCommentImport) (beads.PreparedImportOperation, error) {
	preview, err := c.exchange(ctx, false, taskfabric.BeadsImportMutationRequest{Repository: c.repositoryFromImport(value.Import), Resource: taskfabric.BeadsImportResourceComment,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		TaskID: value.TaskID, BaseEventID: c.base(value.TaskID), Comment: &value.Payload})
	if err == nil && preview.CompatibilityRevision != "" {
		c.setBase(value.TaskID, preview.CompatibilityRevision)
	}
	return preparedPreview(preview), err
}

func (c *interchangeClient) ApplyComment(ctx context.Context, value beads.PlannedCommentImport) (beads.AppliedImportOperation, error) {
	preview, err := c.exchange(ctx, true, taskfabric.BeadsImportMutationRequest{Repository: c.repositoryFromImport(value.Import), Resource: taskfabric.BeadsImportResourceComment,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		TaskID: value.TaskID, BaseEventID: c.base(value.TaskID), Comment: &value.Payload})
	if err == nil && preview.CompatibilityRevision != "" {
		c.setBase(value.TaskID, preview.CompatibilityRevision)
	}
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) PrepareMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.PreparedImportOperation, error) {
	preview, err := c.memoryExchange(ctx, false, value)
	return preparedPreview(preview), err
}

func (c *interchangeClient) ApplyMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.AppliedImportOperation, error) {
	preview, err := c.memoryExchange(ctx, true, value)
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) PrepareTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.PreparedImportOperation, error) {
	preview, err := c.revertExchange(ctx, false, taskfabric.BeadsRevertMutationRequest{Repository: value.Repository, Resource: taskfabric.BeadsRevertResourceTask,
		ResourceID: value.TaskID, CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339),
		Policy: c.policy, PolicyEventID: c.policyEventID, OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID,
		BaseEventID: value.BaseEventID, PlanDigest: value.PlanDigest})
	return beads.PreparedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) ApplyTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.AppliedImportOperation, error) {
	preview, err := c.revertExchange(ctx, true, taskfabric.BeadsRevertMutationRequest{Repository: value.Repository, Resource: taskfabric.BeadsRevertResourceTask,
		ResourceID: value.TaskID, CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339),
		Policy: c.policy, PolicyEventID: c.policyEventID, OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID,
		BaseEventID: value.BaseEventID, PlanDigest: value.PlanDigest})
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) PrepareMemoryRevert(ctx context.Context, value beads.PlannedMemoryRevert) (beads.PreparedImportOperation, error) {
	preview, err := c.memoryRevertExchange(ctx, false, value)
	return beads.PreparedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) ApplyMemoryRevert(ctx context.Context, value beads.PlannedMemoryRevert) (beads.AppliedImportOperation, error) {
	preview, err := c.memoryRevertExchange(ctx, true, value)
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *interchangeClient) memoryRevertExchange(ctx context.Context, apply bool, value beads.PlannedMemoryRevert) (taskfabric.BeadsRevertMutationPreview, error) {
	body, err := json.Marshal(value.Payload)
	if err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	operation := protocol.Operation{Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: value.Repository, Policy: c.policy, PolicyEventID: c.policyEventID, Parents: append([]string(nil), value.Frontier...), Value: body,
		Import: &protocol.ImportMetadata{BatchID: value.RevertBatchID, Source: taskfabric.RevertImportSource, SourceID: value.OriginalBatchID + "/" + value.OriginalEventID}}
	event, err := nip34.BuildManifestOperationEvent(operation, value.At)
	if err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	if err := c.signer.SignEvent(ctx, event); err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	return c.revertExchange(ctx, apply, taskfabric.BeadsRevertMutationRequest{Repository: value.Repository, Resource: taskfabric.BeadsRevertResourceMemory,
		ResourceID: value.MemoryID, CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339),
		Policy: c.policy, PolicyEventID: c.policyEventID, OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID,
		ProjectionDigest: value.ProjectionDigest, PlanDigest: value.PlanDigest, OriginalEventID: value.OriginalEventID, OperationEvent: event})
}

func (c *interchangeClient) memoryExchange(ctx context.Context, apply bool, value beads.PlannedMemoryImport) (taskfabric.BeadsImportMutationPreview, error) {
	operation, err := beads.MemoryImportOperation(value.Document, value.Context)
	if err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	event, err := nip34.BuildManifestOperationEvent(operation, value.At)
	if err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	if err := c.signer.SignEvent(ctx, event); err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	return c.exchange(ctx, apply, taskfabric.BeadsImportMutationRequest{Repository: value.Context.Repository, Resource: taskfabric.BeadsImportResourceMemory,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import, OperationEvent: event})
}

func (c *interchangeClient) exchange(parent context.Context, apply bool, request taskfabric.BeadsImportMutationRequest) (taskfabric.BeadsImportMutationPreview, error) {
	operation := "beads-import-plan"
	if apply {
		operation = "beads-import-apply"
	}
	body, err := json.Marshal(request)
	if err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	var params map[string]any
	if err := json.Unmarshal(body, &params); err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	event, err := buildAgentCommand(operation, c.opts, params)
	if err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	ctx, cancel := context.WithTimeout(parent, c.opts.timeout)
	defer cancel()
	result, err := exchangeSignedAgentRequest(ctx, event, c.opts, c.signer, true)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return taskfabric.BeadsImportMutationPreview{}, &beads.ImportAmbiguousError{Err: exitError(exitTimeout, err)}
		}
		if result.ambiguous {
			return taskfabric.BeadsImportMutationPreview{}, &beads.ImportAmbiguousError{Err: err}
		}
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	if result.remoteError != "" {
		code := exitRejected
		lower := strings.ToLower(result.remoteError)
		if result.remoteCode == taskfabric.ConflictErrorCode || strings.Contains(lower, "conflict") || strings.Contains(lower, "stale") {
			code = exitConflict
		}
		return taskfabric.BeadsImportMutationPreview{}, exitError(code, fmt.Errorf("remote import rejected: %s", result.remoteError))
	}
	var preview taskfabric.BeadsImportMutationPreview
	if err := json.Unmarshal(result.result, &preview); err != nil {
		return preview, fmt.Errorf("decode import mutation response: %w", err)
	}
	return preview, nil
}

func (c *interchangeClient) revertExchange(parent context.Context, apply bool, request taskfabric.BeadsRevertMutationRequest) (taskfabric.BeadsRevertMutationPreview, error) {
	operation := "beads-revert-plan"
	if apply {
		operation = "beads-revert-apply"
	}
	body, err := json.Marshal(request)
	if err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	var params map[string]any
	if err := json.Unmarshal(body, &params); err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	event, err := buildAgentCommand(operation, c.opts, params)
	if err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	ctx, cancel := context.WithTimeout(parent, c.opts.timeout)
	defer cancel()
	result, err := exchangeSignedAgentRequest(ctx, event, c.opts, c.signer, true)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || result.ambiguous {
			return taskfabric.BeadsRevertMutationPreview{}, &beads.ImportAmbiguousError{Err: exitError(exitTimeout, err)}
		}
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	if result.remoteError != "" {
		code := exitRejected
		lower := strings.ToLower(result.remoteError)
		if result.remoteCode == taskfabric.ConflictErrorCode || strings.Contains(lower, "conflict") || strings.Contains(lower, "stale") {
			code = exitConflict
		}
		return taskfabric.BeadsRevertMutationPreview{}, exitError(code, fmt.Errorf("remote revert rejected: %s", result.remoteError))
	}
	var preview taskfabric.BeadsRevertMutationPreview
	if err := json.Unmarshal(result.result, &preview); err != nil {
		return preview, fmt.Errorf("decode revert mutation response: %w", err)
	}
	return preview, nil
}

func (c *interchangeClient) setBase(taskID, base string) {
	if base == "" {
		return
	}
	c.mu.Lock()
	c.bases[taskID] = base
	c.mu.Unlock()
}
func (c *interchangeClient) base(taskID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bases[taskID]
}
func (c *interchangeClient) repositoryFromImport(_ protocol.ImportMetadata) string {
	return c.repository
}
func preparedPreview(value taskfabric.BeadsImportMutationPreview) beads.PreparedImportOperation {
	return beads.PreparedImportOperation{EventIDs: value.EventIDs, Already: value.Already}
}
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

const timeRFC3339 = "2006-01-02T15:04:05Z07:00"

var _ beads.ImportExecutor = (*interchangeClient)(nil)
var _ beads.RevertExecutor = (*interchangeClient)(nil)
