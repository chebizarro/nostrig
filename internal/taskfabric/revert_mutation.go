package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
)

const (
	BeadsRevertResourceTask   = "task"
	BeadsRevertResourceMemory = "memory"
)

type BeadsRevertMutationRequest struct {
	Repository       string         `json:"repo_addr"`
	Resource         string         `json:"resource"`
	ResourceID       string         `json:"resource_id"`
	CommandID        string         `json:"command_id"`
	GenerationToken  string         `json:"generation_token"`
	At               string         `json:"at"`
	Policy           string         `json:"policy"`
	PolicyEventID    string         `json:"policy_event_id"`
	OriginalBatchID  string         `json:"original_batch_id"`
	RevertBatchID    string         `json:"revert_batch_id"`
	BaseEventID      string         `json:"base_event_id,omitempty"`
	ProjectionDigest string         `json:"projection_digest,omitempty"`
	PlanDigest       string         `json:"plan_digest"`
	OriginalEventID  string         `json:"original_event_id,omitempty"`
	OperationEvent   *gonostr.Event `json:"operation_event,omitempty"`
}

type BeadsRevertMutationPreview struct {
	Resource              string                    `json:"resource"`
	ResourceID            string                    `json:"resource_id"`
	CommandID             string                    `json:"command_id"`
	PlanDigest            string                    `json:"plan_digest"`
	EventIDs              []string                  `json:"event_ids"`
	CheckpointEventID     string                    `json:"checkpoint_event_id,omitempty"`
	CompatibilityRevision string                    `json:"compatibility_revision,omitempty"`
	ProjectionEventID     string                    `json:"projection_event_id,omitempty"`
	Already               bool                      `json:"already,omitempty"`
	Outcomes              []TaskCompensationOutcome `json:"outcomes,omitempty"`
}

func RevertBatchID(repository, originalBatchID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(repository) + "\x00" + strings.TrimSpace(originalBatchID)))
	return "rev-" + hex.EncodeToString(digest[:])
}

func decodeBeadsRevertMutation(params map[string]any) (BeadsRevertMutationRequest, time.Time, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return BeadsRevertMutationRequest{}, time.Time{}, err
	}
	var request BeadsRevertMutationRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return BeadsRevertMutationRequest{}, time.Time{}, err
	}
	request.Repository = strings.TrimSpace(request.Repository)
	request.Resource = strings.TrimSpace(request.Resource)
	request.ResourceID = strings.TrimSpace(request.ResourceID)
	request.CommandID = strings.TrimSpace(request.CommandID)
	request.OriginalBatchID = strings.TrimSpace(request.OriginalBatchID)
	request.RevertBatchID = strings.TrimSpace(request.RevertBatchID)
	if request.Repository == "" || request.ResourceID == "" || request.CommandID == "" || strings.TrimSpace(request.GenerationToken) == "" ||
		request.OriginalBatchID == "" || request.RevertBatchID == "" || strings.TrimSpace(request.PlanDigest) == "" ||
		strings.TrimSpace(request.Policy) == "" || strings.TrimSpace(request.PolicyEventID) == "" {
		return BeadsRevertMutationRequest{}, time.Time{}, fmt.Errorf("repository, resource, command, generation, batch, plan, and policy identities are required")
	}
	if expected := RevertBatchID(request.Repository, request.OriginalBatchID); request.RevertBatchID != expected {
		return BeadsRevertMutationRequest{}, time.Time{}, fmt.Errorf("revert batch ID does not match repository and original batch")
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(request.At))
	if err != nil {
		return BeadsRevertMutationRequest{}, time.Time{}, fmt.Errorf("invalid revert timestamp: %w", err)
	}
	return request, at.UTC(), nil
}

func (h *Handler) prepareBeadsRevertMutation(ctx context.Context, params map[string]any, caller string) (*MutationBundle, BeadsRevertMutationPreview, MutationKind, error) {
	request, at, err := decodeBeadsRevertMutation(params)
	if err != nil {
		return nil, BeadsRevertMutationPreview{}, MutationImport, err
	}
	policy := PolicyReference{}
	if h.DualWrite != nil {
		policy = h.DualWrite.PolicyReferences[request.Repository]
	}
	if request.Policy != policy.Coordinate {
		return nil, BeadsRevertMutationPreview{}, MutationImport, fmt.Errorf("revert policy coordinate does not match configured policy")
	}
	if request.PolicyEventID != policy.EventID {
		return nil, BeadsRevertMutationPreview{}, MutationImport, fmt.Errorf("revert policy event ID does not match configured policy")
	}
	var bundle *MutationBundle
	var analysis TaskCompensationAnalysis
	actualPlanDigest := ""
	kind := MutationImport
	switch request.Resource {
	case BeadsRevertResourceTask:
		preparer, ok := h.Ledger.(CompensationPreparingLedger)
		if !ok {
			return nil, BeadsRevertMutationPreview{}, kind, fmt.Errorf("handler ledger does not support task compensation preparation")
		}
		bundle, analysis, err = preparer.PrepareTaskCompensation(ctx, TaskCompensationRequest{
			CommandID: request.CommandID, Repository: request.Repository, TaskID: request.ResourceID,
			ExpectedBaseEventID: request.BaseEventID, OriginalBatchID: request.OriginalBatchID,
			RevertBatchID: request.RevertBatchID, ExpectedPlanDigest: request.PlanDigest, At: at, Policy: policy,
		})
		kind = MutationTask
		actualPlanDigest = analysis.PlanDigest
	case BeadsRevertResourceMemory:
		if request.OperationEvent == nil || request.OriginalEventID == "" || request.ProjectionDigest == "" {
			return nil, BeadsRevertMutationPreview{}, kind, fmt.Errorf("memory revert requires operation_event, original_event_id, and projection_digest")
		}
		preparer := h.MemoryMutations
		if preparer == nil {
			preparer, _ = h.Ledger.(MemoryPreparingLedger)
		}
		compensator, ok := preparer.(MemoryCompensationPreparingLedger)
		if !ok {
			return nil, BeadsRevertMutationPreview{}, kind, fmt.Errorf("handler does not support memory compensation preparation")
		}
		var memoryAnalysis MemoryCompensationAnalysis
		bundle, memoryAnalysis, err = compensator.PrepareMemoryCompensation(ctx, MemoryCompensationRequest{
			Mutation: MemoryMutationRequest{CommandID: request.CommandID, CommandSigner: caller, Repository: request.Repository,
				SignedOperation: *request.OperationEvent, Policy: policy},
			OriginalBatchID: request.OriginalBatchID, RevertBatchID: request.RevertBatchID,
			OriginalEventID: request.OriginalEventID, ExpectedProjectionDigest: request.ProjectionDigest, ExpectedPlanDigest: request.PlanDigest,
		})
		kind = MutationMemory
		actualPlanDigest = memoryAnalysis.PlanDigest
	default:
		return nil, BeadsRevertMutationPreview{}, kind, fmt.Errorf("unsupported Beads revert resource %q", request.Resource)
	}
	if err != nil {
		return nil, BeadsRevertMutationPreview{}, kind, err
	}
	if bundle == nil {
		return nil, BeadsRevertMutationPreview{}, kind, fmt.Errorf("Beads revert preparation returned no bundle")
	}
	preview := BeadsRevertMutationPreview{Resource: request.Resource, ResourceID: request.ResourceID, CommandID: request.CommandID,
		PlanDigest: actualPlanDigest, Already: bundle.Unchanged, Outcomes: append([]TaskCompensationOutcome(nil), analysis.Outcomes...),
		CompatibilityRevision: bundle.CompatibilityRevision}
	for _, operation := range bundle.Operations {
		preview.EventIDs = append(preview.EventIDs, operation.Event.ID.Hex())
	}
	if bundle.CheckpointEvent != nil {
		preview.CheckpointEventID = bundle.CheckpointEvent.ID.Hex()
	}
	if bundle.CompatibilityEvent != nil {
		preview.CompatibilityRevision = bundle.CompatibilityEvent.ID.Hex()
	}
	if bundle.EntityEvent != nil {
		preview.ProjectionEventID = bundle.EntityEvent.ID.Hex()
	}
	_ = caller // caller identity was authorized by the closed method descriptor.
	return bundle, preview, kind, nil
}
