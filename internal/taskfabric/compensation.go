package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const RevertImportSource = materializer.RevertImportSource

type CompensationStatus = materializer.CompensationStatus
type CompensationReason = materializer.CompensationReason
type TaskCompensationOutcome = materializer.TaskCompensationOutcome
type TaskCompensationAnalysis = materializer.TaskCompensationAnalysis

const (
	CompensationPlanned                = materializer.CompensationPlanned
	CompensationSkipped                = materializer.CompensationSkipped
	CompensationConflict               = materializer.CompensationConflict
	CompensationNonReversible          = materializer.CompensationNonReversible
	ReasonAlreadyReverted              = materializer.ReasonAlreadyReverted
	ReasonAlreadySuperseded            = materializer.ReasonAlreadySuperseded
	ReasonPostImportEdit               = materializer.ReasonPostImportEdit
	ReasonConcurrentWinner             = materializer.ReasonConcurrentWinner
	ReasonMissingExactBasis            = materializer.ReasonMissingExactBasis
	ReasonPermanentDisplayAlias        = materializer.ReasonPermanentDisplayAlias
	ReasonImmutableNote                = materializer.ReasonImmutableNote
	ReasonDependencyChanged            = materializer.ReasonDependencyChanged
	ReasonTaskCreateHasPostBatchEdits  = materializer.ReasonTaskCreateHasPostBatchEdits
	ReasonResourceMissing              = materializer.ReasonResourceMissing
	ReasonPolicyRejected               = materializer.ReasonPolicyRejected
	ReasonStaleProjection              = materializer.ReasonStaleProjection
	ReasonUnsupportedOriginalOperation = materializer.ReasonUnsupportedOriginalOperation
)

func AnalyzeTaskCompensation(basis materializer.ReplayBasis, originalBatchID, revertBatchID string) (TaskCompensationAnalysis, error) {
	return materializer.AnalyzeTaskCompensation(basis, originalBatchID, revertBatchID)
}

type MemoryCompensationAnalysis struct {
	OriginalEventID string                        `json:"original_event_id"`
	Status          CompensationStatus            `json:"status"`
	Reason          CompensationReason            `json:"reason,omitempty"`
	InversePayload  *protocol.MemoryAppendPayload `json:"-"`
	PlanDigest      string                        `json:"plan_digest"`
}

// AnalyzeMemoryCompensation reconstructs the exact pre-import winner from the
// current complete replay basis. A later winner is preserved rather than reset.
func AnalyzeMemoryCompensation(record *indexstore.MemoryRecord, contribution indexstore.ImportContributionRecord, originalBatchID, revertBatchID string) (MemoryCompensationAnalysis, error) {
	analysis := MemoryCompensationAnalysis{OriginalEventID: contribution.EventID}
	if record == nil {
		analysis.Status, analysis.Reason = CompensationConflict, ReasonResourceMissing
		analysis.PlanDigest = memoryCompensationDigest(analysis)
		return analysis, nil
	}
	if record.Completeness != indexstore.CompletenessComplete || record.MissingSeedProvenance || len(record.ReplayBasisJSON) == 0 {
		analysis.Status, analysis.Reason = CompensationNonReversible, ReasonMissingExactBasis
		analysis.PlanDigest = memoryCompensationDigest(analysis)
		return analysis, nil
	}
	var basis memoryreducer.ReplayBasis
	if err := json.Unmarshal(record.ReplayBasisJSON, &basis); err != nil {
		return MemoryCompensationAnalysis{}, fmt.Errorf("decode memory replay basis: %w", err)
	}
	if contribution.BatchID != originalBatchID || contribution.MemoryID != record.Key.MemoryID || contribution.Domain != protocol.DomainMemory {
		return MemoryCompensationAnalysis{}, fmt.Errorf("memory contribution identity disagrees with current resource")
	}
	var original *memoryreducer.OperationRecord
	for i := range basis.Operations {
		if basis.Operations[i].EventID == contribution.EventID {
			copy := basis.Operations[i]
			original = &copy
			break
		}
	}
	if original == nil {
		analysis.Status, analysis.Reason = CompensationNonReversible, ReasonMissingExactBasis
		analysis.PlanDigest = memoryCompensationDigest(analysis)
		return analysis, nil
	}
	if record.Snapshot.WinnerEventID != contribution.EventID {
		analysis.Status, analysis.Reason = CompensationSkipped, ReasonAlreadySuperseded
		analysis.PlanDigest = memoryCompensationDigest(analysis)
		return analysis, nil
	}
	ancestors := memoryAncestors(basis.Operations)
	prior := make([]memoryreducer.OperationRecord, 0)
	for _, operation := range basis.Operations {
		if _, before := ancestors[contribution.EventID][operation.EventID]; before {
			prior = append(prior, operation)
		}
	}
	previous := memoryWinner(prior, memoryAncestors(prior))
	payload := original.Payload
	if previous == nil || previous.Payload.Action == protocol.MemoryActionForget {
		payload = protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
			MemoryID: original.Payload.MemoryID, Key: original.Payload.Key, Scope: original.Payload.Scope, ScopeRef: original.Payload.ScopeRef, Owner: original.Payload.Owner}
	} else {
		payload = previous.Payload
		payload.Schema = protocol.SchemaMemoryAppendV1
	}
	analysis.Status, analysis.InversePayload = CompensationPlanned, &payload
	analysis.PlanDigest = memoryCompensationDigest(analysis)
	_ = revertBatchID
	return analysis, nil
}

func memoryAncestors(operations []memoryreducer.OperationRecord) map[string]map[string]struct{} {
	byID := map[string]memoryreducer.OperationRecord{}
	for _, operation := range operations {
		byID[operation.EventID] = operation
	}
	out := map[string]map[string]struct{}{}
	for _, operation := range operations {
		seen := map[string]struct{}{}
		var visit func(string)
		visit = func(id string) {
			if _, ok := seen[id]; ok || id == operation.EventID {
				return
			}
			seen[id] = struct{}{}
			for _, parent := range byID[id].Parents {
				visit(parent)
			}
		}
		for _, parent := range operation.Parents {
			visit(parent)
		}
		out[operation.EventID] = seen
	}
	return out
}

func memoryWinner(operations []memoryreducer.OperationRecord, ancestors map[string]map[string]struct{}) *memoryreducer.OperationRecord {
	if len(operations) == 0 {
		return nil
	}
	frontier := make([]memoryreducer.OperationRecord, 0)
	for _, candidate := range operations {
		dominated := false
		for _, other := range operations {
			if other.EventID != candidate.EventID {
				if _, before := ancestors[other.EventID][candidate.EventID]; before {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			frontier = append(frontier, candidate)
		}
	}
	maxForgets := make([]memoryreducer.OperationRecord, 0)
	for _, candidate := range operations {
		if candidate.Payload.Action != protocol.MemoryActionForget {
			continue
		}
		dominated := false
		for _, other := range operations {
			if other.EventID != candidate.EventID && other.Payload.Action == protocol.MemoryActionForget {
				if _, before := ancestors[other.EventID][candidate.EventID]; before {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			maxForgets = append(maxForgets, candidate)
		}
	}
	less := func(a, b memoryreducer.OperationRecord) bool {
		return a.CreatedAt < b.CreatedAt || a.CreatedAt == b.CreatedAt && a.EventID < b.EventID
	}
	if len(maxForgets) != 0 {
		sort.Slice(maxForgets, func(i, j int) bool { return less(maxForgets[i], maxForgets[j]) })
		forget := maxForgets[len(maxForgets)-1]
		recreations := make([]memoryreducer.OperationRecord, 0)
		for _, candidate := range frontier {
			if candidate.Payload.Action == protocol.MemoryActionRemember {
				if _, descends := ancestors[candidate.EventID][forget.EventID]; descends {
					recreations = append(recreations, candidate)
				}
			}
		}
		if len(recreations) == 0 {
			copy := forget
			return &copy
		}
		sort.Slice(recreations, func(i, j int) bool { return less(recreations[i], recreations[j]) })
		copy := recreations[len(recreations)-1]
		return &copy
	}
	sort.Slice(frontier, func(i, j int) bool { return less(frontier[i], frontier[j]) })
	copy := frontier[len(frontier)-1]
	return &copy
}

func memoryCompensationDigest(value MemoryCompensationAnalysis) string {
	raw, _ := json.Marshal(struct {
		OriginalEventID string                        `json:"original_event_id"`
		Status          CompensationStatus            `json:"status"`
		Reason          CompensationReason            `json:"reason,omitempty"`
		Payload         *protocol.MemoryAppendPayload `json:"payload,omitempty"`
	}{value.OriginalEventID, value.Status, value.Reason, value.InversePayload})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

type MemoryCompensationRequest struct {
	Mutation                 MemoryMutationRequest
	OriginalBatchID          string
	RevertBatchID            string
	OriginalEventID          string
	ExpectedProjectionDigest string
	ExpectedPlanDigest       string
}

type MemoryCompensationPreparingLedger interface {
	PrepareMemoryCompensation(context.Context, MemoryCompensationRequest) (*MutationBundle, MemoryCompensationAnalysis, error)
}

type importContributionLoader interface {
	LoadImportContribution(context.Context, string, string) (*indexstore.ImportContributionRecord, error)
}

func (p *MemoryMutationPreparer) PrepareMemoryCompensation(ctx context.Context, request MemoryCompensationRequest) (*MutationBundle, MemoryCompensationAnalysis, error) {
	if p == nil || p.State == nil {
		return nil, MemoryCompensationAnalysis{}, fmt.Errorf("memory compensation state is unavailable")
	}
	loader, ok := p.State.(importContributionLoader)
	if !ok {
		return nil, MemoryCompensationAnalysis{}, fmt.Errorf("memory state does not expose immutable import provenance")
	}
	contribution, err := loader.LoadImportContribution(ctx, request.Mutation.Repository, request.OriginalEventID)
	if err != nil || contribution == nil {
		if err == nil {
			err = fmt.Errorf("original memory contribution is unavailable")
		}
		return nil, MemoryCompensationAnalysis{}, err
	}
	operation, payload, err := validateMemoryMutationRequest(request.Mutation)
	if err != nil {
		return nil, MemoryCompensationAnalysis{}, err
	}
	current, err := p.State.LoadMemory(ctx, indexstore.MemoryKey{Repository: request.Mutation.Repository, MemoryID: contribution.MemoryID})
	if err != nil {
		return nil, MemoryCompensationAnalysis{}, err
	}
	analysis, err := AnalyzeMemoryCompensation(current, *contribution, request.OriginalBatchID, request.RevertBatchID)
	if err != nil {
		return nil, analysis, err
	}
	if request.ExpectedPlanDigest != "" && request.ExpectedPlanDigest != analysis.PlanDigest {
		return nil, analysis, &ConflictError{Resource: "memory:" + contribution.MemoryID, Reason: "stale_revert_plan", ExpectedEventID: request.ExpectedPlanDigest, ActualEventID: analysis.PlanDigest}
	}
	if analysis.Status != CompensationPlanned || analysis.InversePayload == nil {
		return &MutationBundle{BundleID: stableMutationID("bundle", request.Mutation.CommandID, request.Mutation.Repository, contribution.MemoryID),
			Repository: request.Mutation.Repository, ResourceKind: ResourceKindMemory, ResourceID: contribution.MemoryID, Unchanged: true}, analysis, nil
	}
	if current == nil || current.ProjectionDigest != request.ExpectedProjectionDigest {
		actual := ""
		if current != nil {
			actual = current.ProjectionDigest
		}
		return nil, analysis, &ConflictError{Resource: "memory:" + contribution.MemoryID, Reason: string(ReasonStaleProjection), ExpectedEventID: request.ExpectedProjectionDigest, ActualEventID: actual}
	}
	want, _ := json.Marshal(analysis.InversePayload)
	got, _ := json.Marshal(payload)
	if string(want) != string(got) || operation.Import == nil || operation.Import.BatchID != request.RevertBatchID ||
		operation.Import.Source != RevertImportSource || operation.Import.SourceID != request.OriginalBatchID+"/"+request.OriginalEventID {
		return nil, analysis, fmt.Errorf("signed memory compensation does not match the independently derived inverse")
	}
	bundle, err := PlanMemoryMutation(ctx, MemoryMutationPlanRequest{Mutation: request.Mutation, SnapshotSigner: p.SnapshotSigner, Current: current, Config: p.Config})
	return bundle, analysis, err
}

type TaskCompensationRequest struct {
	CommandID           string
	Repository          string
	TaskID              string
	ExpectedBaseEventID string
	OriginalBatchID     string
	RevertBatchID       string
	ExpectedPlanDigest  string
	At                  time.Time
	Policy              PolicyReference
}

type CompensationPreparingLedger interface {
	PrepareTaskCompensation(context.Context, TaskCompensationRequest) (*MutationBundle, TaskCompensationAnalysis, error)
}

type TaskCompensationPlanRequest struct {
	CommandID                      string
	Repository                     string
	TaskID                         string
	OriginalBatchID                string
	RevertBatchID                  string
	ExpectedPlanDigest             string
	At                             time.Time
	Policy                         PolicyReference
	Config                         materializer.Config
	Signer                         nip34.Signer
	Authorization                  materializer.AuthorizationDecision
	CurrentCheckpointEvent         *gonostr.Event
	CurrentCheckpointAuthorization materializer.AuthorizationDecision
	ReplayBasis                    materializer.ReplayBasis
}

// PlanTaskCompensation signs only operations independently derived from the
// exact current replay basis, then uses the normal materializer/checkpoint path.
func PlanTaskCompensation(ctx context.Context, request TaskCompensationPlanRequest) (*MutationBundle, TaskCompensationAnalysis, error) {
	analysis, err := AnalyzeTaskCompensation(request.ReplayBasis, request.OriginalBatchID, request.RevertBatchID)
	if err != nil {
		return nil, TaskCompensationAnalysis{}, err
	}
	if request.ExpectedPlanDigest != "" && request.ExpectedPlanDigest != analysis.PlanDigest {
		return nil, analysis, &ConflictError{Resource: "task:" + request.TaskID, Reason: "stale_revert_plan", ExpectedEventID: request.ExpectedPlanDigest, ActualEventID: analysis.PlanDigest}
	}
	fold, err := materializer.RestoreTask(request.Config, request.CurrentCheckpointEvent, &request.ReplayBasis, request.CurrentCheckpointAuthorization)
	if err != nil {
		return nil, analysis, fmt.Errorf("restore current task for compensation: %w", err)
	}
	operations := make([]protocol.Operation, 0)
	for _, outcome := range analysis.Outcomes {
		if outcome.Status != CompensationPlanned || outcome.Inverse == nil {
			continue
		}
		op := *outcome.Inverse
		op.Repository, op.TaskID = request.Repository, request.TaskID
		op.Policy, op.PolicyEventID = request.Policy.Coordinate, request.Policy.EventID
		if err := validateCompensationOperation(op, request); err != nil {
			return nil, analysis, err
		}
		operations = append(operations, op)
	}
	bundle := &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, request.Repository, request.TaskID),
		Repository: request.Repository, ResourceKind: ResourceKindTask, ResourceID: request.TaskID, TaskID: request.TaskID}
	if len(operations) == 0 {
		bundle.Unchanged = true
		return bundle, analysis, nil
	}
	if err := applyMutationOperations(ctx, bundle, fold, operations, request.At, request.Signer, request.Authorization); err != nil {
		return nil, analysis, err
	}
	if err := finalizeMutationBundle(ctx, bundle, fold, request.At, request.Signer); err != nil {
		return nil, analysis, err
	}
	return cloneMutationBundle(bundle), analysis, nil
}

func validateCompensationOperation(op protocol.Operation, request TaskCompensationPlanRequest) error {
	if op.Repository != request.Repository || op.TaskID != request.TaskID || op.Import == nil ||
		op.Import.BatchID != request.RevertBatchID || op.Import.Source != RevertImportSource || !strings.HasPrefix(op.Import.SourceID, request.OriginalBatchID+"/") {
		return fmt.Errorf("compensation operation identity is invalid")
	}
	switch op.Op {
	case protocol.OpFieldSet, protocol.OpFieldClear, protocol.OpSetRemove, protocol.OpDependencyRemove, protocol.OpCommentAppend, protocol.OpDeleteSoft:
		return nil
	default:
		return fmt.Errorf("unsupported compensation operation %q", op.Op)
	}
}
