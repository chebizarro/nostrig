package cliapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// InterchangeClient executes a planned Beads import as a batch of signed
// per-operation mutations.
//
// It is shared so `manifest import beads` and `bd import` apply exactly the
// same provenance, revision chaining, and ambiguity semantics. There is no
// transaction: each operation is independently signed and acknowledged, and the
// caller's report discloses partial progress rather than implying a rollback.
type InterchangeClient struct {
	runtime       *Runtime
	signer        nip34.Signer
	recipient     string
	relays        []string
	timeout       time.Duration
	repository    string
	policy        string
	policyEventID string
	mu            sync.Mutex
	bases         map[string]string
}

// InterchangeClientRequest configures one import client.
type InterchangeClientRequest struct {
	Recipient     string
	Relays        []string
	Timeout       time.Duration
	NoWait        bool
	Repository    string
	Policy        string
	PolicyEventID string
}

// NewInterchangeClient resolves a signer and prepares the shared import client.
//
// --no-wait is refused: a deterministic import must observe each
// acknowledgement before chaining the next operation's base revision.
func (r *Runtime) NewInterchangeClient(ctx context.Context, request InterchangeClientRequest) (*InterchangeClient, error) {
	if request.NoWait {
		return nil, Usage("no_wait_unsupported", fmt.Errorf("--no-wait is not supported for deterministic imports"))
	}
	if request.Timeout <= 0 {
		return nil, Usage("timeout_invalid", fmt.Errorf("--response-timeout must be positive"))
	}
	bounded, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	signer, _, err := ResolveSigner(bounded, SignerOptions{}, true)
	if err != nil {
		return nil, err
	}
	return &InterchangeClient{
		runtime: r, signer: signer,
		recipient: strings.TrimSpace(request.Recipient), relays: append([]string(nil), request.Relays...),
		timeout:    request.Timeout,
		repository: strings.TrimSpace(request.Repository),
		policy:     strings.TrimSpace(request.Policy), policyEventID: strings.TrimSpace(request.PolicyEventID),
		bases: map[string]string{},
	}, nil
}

func (c *InterchangeClient) now() time.Time { return c.runtime.Now() }

func (c *InterchangeClient) PrepareTask(ctx context.Context, value beads.PlannedTaskImport) (beads.PreparedImportOperation, error) {
	preview, err := c.exchange(ctx, false, taskfabric.BeadsImportMutationRequest{Repository: value.Desired.Repository, Resource: taskfabric.BeadsImportResourceTask,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		Desired: &value.Desired, BaseEventID: value.BaseEventID})
	if err == nil {
		c.setBase(value.Desired.ID, firstNonEmpty(preview.CompatibilityRevision, value.BaseEventID))
	}
	return preparedPreview(preview), err
}

func (c *InterchangeClient) ApplyTask(ctx context.Context, value beads.PlannedTaskImport) (beads.AppliedImportOperation, error) {
	preview, err := c.exchange(ctx, true, taskfabric.BeadsImportMutationRequest{Repository: value.Desired.Repository, Resource: taskfabric.BeadsImportResourceTask,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		Desired: &value.Desired, BaseEventID: value.BaseEventID})
	if err == nil {
		c.setBase(value.Desired.ID, firstNonEmpty(preview.CompatibilityRevision, value.BaseEventID))
	}
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) PrepareComment(ctx context.Context, value beads.PlannedCommentImport) (beads.PreparedImportOperation, error) {
	preview, err := c.exchange(ctx, false, taskfabric.BeadsImportMutationRequest{Repository: c.repositoryFromImport(value.Import), Resource: taskfabric.BeadsImportResourceComment,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		TaskID: value.TaskID, BaseEventID: c.base(value.TaskID), Comment: &value.Payload})
	if err == nil && preview.CompatibilityRevision != "" {
		c.setBase(value.TaskID, preview.CompatibilityRevision)
	}
	return preparedPreview(preview), err
}

func (c *InterchangeClient) ApplyComment(ctx context.Context, value beads.PlannedCommentImport) (beads.AppliedImportOperation, error) {
	preview, err := c.exchange(ctx, true, taskfabric.BeadsImportMutationRequest{Repository: c.repositoryFromImport(value.Import), Resource: taskfabric.BeadsImportResourceComment,
		CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339), Policy: c.policy, PolicyEventID: c.policyEventID, Import: value.Import,
		TaskID: value.TaskID, BaseEventID: c.base(value.TaskID), Comment: &value.Payload})
	if err == nil && preview.CompatibilityRevision != "" {
		c.setBase(value.TaskID, preview.CompatibilityRevision)
	}
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) PrepareMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.PreparedImportOperation, error) {
	preview, err := c.memoryExchange(ctx, false, value)
	return preparedPreview(preview), err
}

func (c *InterchangeClient) ApplyMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.AppliedImportOperation, error) {
	preview, err := c.memoryExchange(ctx, true, value)
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) PrepareTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.PreparedImportOperation, error) {
	preview, err := c.revertExchange(ctx, false, taskfabric.BeadsRevertMutationRequest{Repository: value.Repository, Resource: taskfabric.BeadsRevertResourceTask,
		ResourceID: value.TaskID, CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339),
		Policy: c.policy, PolicyEventID: c.policyEventID, OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID,
		BaseEventID: value.BaseEventID, PlanDigest: value.PlanDigest})
	return beads.PreparedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) ApplyTaskRevert(ctx context.Context, value beads.PlannedTaskRevert) (beads.AppliedImportOperation, error) {
	preview, err := c.revertExchange(ctx, true, taskfabric.BeadsRevertMutationRequest{Repository: value.Repository, Resource: taskfabric.BeadsRevertResourceTask,
		ResourceID: value.TaskID, CommandID: value.CommandID, GenerationToken: value.GenerationToken, At: value.At.Format(timeRFC3339),
		Policy: c.policy, PolicyEventID: c.policyEventID, OriginalBatchID: value.OriginalBatchID, RevertBatchID: value.RevertBatchID,
		BaseEventID: value.BaseEventID, PlanDigest: value.PlanDigest})
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) PrepareMemoryRevert(ctx context.Context, value beads.PlannedMemoryRevert) (beads.PreparedImportOperation, error) {
	preview, err := c.memoryRevertExchange(ctx, false, value)
	return beads.PreparedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) ApplyMemoryRevert(ctx context.Context, value beads.PlannedMemoryRevert) (beads.AppliedImportOperation, error) {
	preview, err := c.memoryRevertExchange(ctx, true, value)
	return beads.AppliedImportOperation{EventIDs: preview.EventIDs, Already: preview.Already}, err
}

func (c *InterchangeClient) memoryRevertExchange(ctx context.Context, apply bool, value beads.PlannedMemoryRevert) (taskfabric.BeadsRevertMutationPreview, error) {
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

func (c *InterchangeClient) memoryExchange(ctx context.Context, apply bool, value beads.PlannedMemoryImport) (taskfabric.BeadsImportMutationPreview, error) {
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

func (c *InterchangeClient) exchange(parent context.Context, apply bool, request taskfabric.BeadsImportMutationRequest) (taskfabric.BeadsImportMutationPreview, error) {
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
	event, err := BuildMutationCommand(operation, c.recipient, params, c.now())
	if err != nil {
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	result, err := c.runtime.ExecuteSignedMutation(ctx, MutationRequest{
		CLIOperation: operation, Recipient: c.recipient, Relays: c.relays, Timeout: c.timeout,
	}, event)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return taskfabric.BeadsImportMutationPreview{}, &beads.ImportAmbiguousError{Err: Timeout("import_timeout", err)}
		}
		if result.Ambiguous {
			return taskfabric.BeadsImportMutationPreview{}, &beads.ImportAmbiguousError{Err: err}
		}
		return taskfabric.BeadsImportMutationPreview{}, err
	}
	if result.Error != "" {
		return taskfabric.BeadsImportMutationPreview{}, RemoteRejection("import: "+result.Error, result.ErrorCode, result.ErrorData)
	}
	var preview taskfabric.BeadsImportMutationPreview
	if err := json.Unmarshal(result.Result, &preview); err != nil {
		return preview, fmt.Errorf("decode import mutation response: %w", err)
	}
	return preview, nil
}

func (c *InterchangeClient) revertExchange(parent context.Context, apply bool, request taskfabric.BeadsRevertMutationRequest) (taskfabric.BeadsRevertMutationPreview, error) {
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
	event, err := BuildMutationCommand(operation, c.recipient, params, c.now())
	if err != nil {
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	result, err := c.runtime.ExecuteSignedMutation(ctx, MutationRequest{
		CLIOperation: operation, Recipient: c.recipient, Relays: c.relays, Timeout: c.timeout,
	}, event)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || result.Ambiguous {
			return taskfabric.BeadsRevertMutationPreview{}, &beads.ImportAmbiguousError{Err: Timeout("import_timeout", err)}
		}
		return taskfabric.BeadsRevertMutationPreview{}, err
	}
	if result.Error != "" {
		return taskfabric.BeadsRevertMutationPreview{}, RemoteRejection("revert: "+result.Error, result.ErrorCode, result.ErrorData)
	}
	var preview taskfabric.BeadsRevertMutationPreview
	if err := json.Unmarshal(result.Result, &preview); err != nil {
		return preview, fmt.Errorf("decode revert mutation response: %w", err)
	}
	return preview, nil
}

func (c *InterchangeClient) setBase(taskID, base string) {
	if base == "" {
		return
	}
	c.mu.Lock()
	c.bases[taskID] = base
	c.mu.Unlock()
}
func (c *InterchangeClient) base(taskID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bases[taskID]
}
func (c *InterchangeClient) repositoryFromImport(_ protocol.ImportMetadata) string {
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

var _ beads.ImportExecutor = (*InterchangeClient)(nil)
var _ beads.RevertExecutor = (*InterchangeClient)(nil)
