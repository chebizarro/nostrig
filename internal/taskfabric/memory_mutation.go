package taskfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// MemoryMutationRequest carries the caller-signed operation unchanged across
// the ContextVM boundary. The service signs only the derived snapshot entity.
type MemoryMutationRequest struct {
	CommandID       string
	CommandSigner   string
	Repository      string
	SignedOperation gonostr.Event
	Policy          PolicyReference
}

// MemoryPreparingLedger is the additive non-task preparation seam.
type MemoryPreparingLedger interface {
	PrepareMemoryMutation(context.Context, MemoryMutationRequest) (*MutationBundle, error)
}

// MemoryRuntimeConfig contains deterministic local projection inputs.
type MemoryRuntimeConfig struct {
	ProjectionGeneration string
}

type MemoryMutationPlanRequest struct {
	Mutation       MemoryMutationRequest
	SnapshotSigner nip34.Signer
	Current        *indexstore.MemoryRecord
	Config         MemoryRuntimeConfig
}

// MemoryStateRepository owns the active-generation CAS boundary used after
// operation quorum and before snapshot publication.
type MemoryStateRepository interface {
	LoadMemory(context.Context, indexstore.MemoryKey) (*indexstore.MemoryRecord, error)
	CompareAndSwapMemory(context.Context, indexstore.MemoryKey, string, protocol.MemorySnapshotV1, json.RawMessage) (*indexstore.MemoryRecord, error)
}

// IndexstoreMemoryStateRepository adapts the backend-neutral indexstore.
type IndexstoreMemoryStateRepository struct{ Store indexstore.Store }

func (r IndexstoreMemoryStateRepository) LoadMemory(ctx context.Context, key indexstore.MemoryKey) (*indexstore.MemoryRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("memory indexstore is unavailable")
	}
	var output *indexstore.MemoryRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !found {
			if err == nil {
				err = fmt.Errorf("active memory generation is unavailable")
			}
			return err
		}
		record, found, err := tx.Memory(ctx, key, generation)
		if err != nil || !found {
			return err
		}
		copy := record
		output = &copy
		return nil
	})
	return output, err
}

func (r IndexstoreMemoryStateRepository) LoadImportContribution(ctx context.Context, repository, eventID string) (*indexstore.ImportContributionRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("memory import indexstore is unavailable")
	}
	var output *indexstore.ImportContributionRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		query := indexstore.ImportContributionQuery{Limit: 1000}
		for {
			page, err := tx.ListImportContributions(ctx, repository, query)
			if err != nil {
				return err
			}
			for _, contribution := range page.Contributions {
				if contribution.EventID == eventID {
					copy := contribution
					output = &copy
					return nil
				}
			}
			if page.NextEventID == "" {
				return nil
			}
			query.AfterCreatedAt, query.AfterEventID = page.NextCreatedAt, page.NextEventID
		}
	})
	return output, err
}

func (r IndexstoreMemoryStateRepository) CompareAndSwapMemory(ctx context.Context, key indexstore.MemoryKey, expectedDigest string, snapshot protocol.MemorySnapshotV1, basisJSON json.RawMessage) (*indexstore.MemoryRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("memory indexstore is unavailable")
	}
	generation := ""
	var current *indexstore.MemoryRecord
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		generation, found, err = tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !found {
			if err == nil {
				err = fmt.Errorf("active memory generation is unavailable")
			}
			return err
		}
		record, present, err := tx.Memory(ctx, key, generation)
		if err != nil {
			return err
		}
		if present {
			copy := record
			current = &copy
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if current != nil && current.ProjectionDigest == memoryProjectionDigest(snapshot, basisJSON) {
		return current, nil
	}
	actualDigest := ""
	expectedRevision := uint64(0)
	if current != nil {
		actualDigest, expectedRevision = current.ProjectionDigest, current.RowRevision
	}
	if actualDigest != expectedDigest {
		return nil, &ConflictError{Resource: "memory", Reason: "stale_projection", ExpectedEventID: expectedDigest, ActualEventID: actualDigest}
	}
	record, err := memoryRecordForState(key, generation, snapshot, basisJSON)
	if err != nil {
		return nil, err
	}
	var revision uint64
	if err := r.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		var err error
		revision, err = tx.ReplaceMemoryProjection(ctx, record, expectedRevision)
		return err
	}); err != nil {
		if errors.Is(err, indexstore.ErrProjectionConflict) {
			return nil, &ConflictError{Resource: "memory", Reason: "stale_projection"}
		}
		return nil, err
	}
	record.RowRevision = revision
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil {
			return err
		}
		if !found || active != generation {
			return indexstore.ErrGenerationChanged
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &record, nil
}

// MemoryMutationPreparer is a reusable implementation for service composition.
type MemoryMutationPreparer struct {
	State          MemoryStateRepository
	SnapshotSigner nip34.Signer
	Config         MemoryRuntimeConfig
}

func (p *MemoryMutationPreparer) PrepareMemoryMutation(ctx context.Context, request MemoryMutationRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("memory mutation state is unavailable")
	}
	operation, payload, err := validateMemoryMutationRequest(request)
	if err != nil {
		return nil, err
	}
	current, err := p.State.LoadMemory(ctx, indexstore.MemoryKey{Repository: operation.Repository, MemoryID: payload.MemoryID})
	if err != nil {
		return nil, err
	}
	return PlanMemoryMutation(ctx, MemoryMutationPlanRequest{Mutation: request, SnapshotSigner: p.SnapshotSigner, Current: current, Config: p.Config})
}

// PlanMemoryMutation verifies and folds one pre-signed memory operation and
// creates a fully signed entity without publishing or mutating local state.
func PlanMemoryMutation(ctx context.Context, request MemoryMutationPlanRequest) (*MutationBundle, error) {
	if ctx == nil || request.SnapshotSigner == nil {
		return nil, fmt.Errorf("context and snapshot signer are required")
	}
	operation, payload, err := validateMemoryMutationRequest(request.Mutation)
	if err != nil {
		return nil, err
	}
	key := indexstore.MemoryKey{Repository: operation.Repository, MemoryID: payload.MemoryID}
	var reducer *memoryreducer.Reducer
	previousDigest := ""
	if request.Current == nil {
		reducer, err = memoryreducer.New(key.Repository, key.MemoryID)
	} else {
		if request.Current.Key != key {
			return nil, fmt.Errorf("current memory projection identity mismatch")
		}
		if request.Current.Completeness != indexstore.CompletenessComplete && request.Current.Completeness != indexstore.CompletenessPendingParents || request.Current.MissingSeedProvenance || len(request.Current.ReplayBasisJSON) == 0 {
			return nil, fmt.Errorf("current memory projection lacks an exact replay basis")
		}
		var basis memoryreducer.ReplayBasis
		if err = json.Unmarshal(request.Current.ReplayBasisJSON, &basis); err != nil {
			return nil, fmt.Errorf("decode current memory replay basis: %w", err)
		}
		reducer, err = memoryreducer.Restore(request.Current.Snapshot, &basis)
		previousDigest = request.Current.ProjectionDigest
	}
	if err != nil {
		return nil, err
	}
	applied := reducer.Apply(&request.Mutation.SignedOperation)
	if applied.Status == memoryreducer.ApplyRejected {
		return nil, fmt.Errorf("memory operation rejected: %s", applied.RejectionCode)
	}
	snapshot, err := reducer.Snapshot(request.Mutation.Policy.Coordinate, request.Mutation.Policy.EventID)
	if err != nil {
		return nil, err
	}
	basis, err := reducer.ExportReplayBasis()
	if err != nil {
		return nil, err
	}
	basisJSON, err := json.Marshal(basis)
	if err != nil {
		return nil, err
	}
	entity, err := nip34.BuildMemorySnapshotEvent(snapshot, time.Unix(snapshot.UpdatedAt, 0).UTC())
	if err != nil {
		return nil, err
	}
	if err := request.SnapshotSigner.SignEvent(ctx, entity); err != nil {
		return nil, fmt.Errorf("sign memory snapshot: %w", err)
	}
	if entity.ID == gonostr.ZeroID || !casnostr.VerifyEvent((*casnostr.Event)(entity)) {
		return nil, fmt.Errorf("snapshot signer did not produce a valid event identity/signature")
	}
	projection, err := memoryRecordForState(key, request.Config.ProjectionGeneration, snapshot, basisJSON)
	if err != nil {
		return nil, err
	}
	bundle := &MutationBundle{
		BundleID:   stableMutationID("memory-bundle", request.Mutation.SignedOperation.ID.Hex(), key.MemoryID),
		Repository: key.Repository, ResourceKind: ResourceKindMemory, ResourceID: key.MemoryID,
		Operations:  []PreparedOperation{{Event: cloneBundleEvent(request.Mutation.SignedOperation), LogicalOrdinal: 0}},
		EntityEvent: cloneBundleEventPointer(entity), ResultMemory: &snapshot,
		MemoryReplayBasis: append(json.RawMessage(nil), basisJSON...), MemoryPreviousDigest: previousDigest,
		ExpectedFrontier: append([]string(nil), snapshot.Frontier...), ExpectedSnapshotDigest: projection.ProjectionDigest,
	}
	return cloneMutationBundle(bundle), nil
}

func decodeMemoryOperationParam(params map[string]any) (*gonostr.Event, *protocol.Operation, protocol.MemoryAppendPayload, error) {
	raw, present := params["operation_event"]
	if !present || raw == nil {
		return nil, nil, protocol.MemoryAppendPayload{}, fmt.Errorf("operation_event is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, protocol.MemoryAppendPayload{}, fmt.Errorf("encode operation_event: %w", err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(encoded, &event); err != nil {
		return nil, nil, protocol.MemoryAppendPayload{}, fmt.Errorf("decode operation_event: %w", err)
	}
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, nil, protocol.MemoryAppendPayload{}, fmt.Errorf("operation_event has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, nil, protocol.MemoryAppendPayload{}, err
	}
	payload, _, err := protocol.CanonicalMemoryAppendPayload(operation, event.PubKey.Hex())
	if err != nil {
		return nil, nil, protocol.MemoryAppendPayload{}, err
	}
	return &event, operation, payload, nil
}

func validateMemoryMutationRequest(request MemoryMutationRequest) (*protocol.Operation, protocol.MemoryAppendPayload, error) {
	event := request.SignedOperation
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.MemoryAppendPayload{}, fmt.Errorf("memory operation has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, protocol.MemoryAppendPayload{}, err
	}
	if operation.Domain != protocol.DomainMemory || operation.Op != protocol.OpMemoryAppend {
		return nil, protocol.MemoryAppendPayload{}, fmt.Errorf("memory mutation requires memory/append operation")
	}
	payload, _, err := protocol.CanonicalMemoryAppendPayload(operation, event.PubKey.Hex())
	if err != nil {
		return nil, protocol.MemoryAppendPayload{}, err
	}
	if strings.TrimSpace(request.Repository) == "" || request.Repository != operation.Repository {
		return nil, protocol.MemoryAppendPayload{}, fmt.Errorf("memory operation repository mismatch")
	}
	if signer := strings.ToLower(strings.TrimSpace(request.CommandSigner)); signer == "" || signer != event.PubKey.Hex() {
		return nil, protocol.MemoryAppendPayload{}, fmt.Errorf("command signer must equal memory operation signer")
	}
	if request.Policy.Coordinate == "" || request.Policy.EventID == "" || operation.Policy != request.Policy.Coordinate || operation.PolicyEventID != request.Policy.EventID {
		return nil, protocol.MemoryAppendPayload{}, fmt.Errorf("memory operation policy evidence mismatch")
	}
	return operation, payload, nil
}

func memoryRecordForState(key indexstore.MemoryKey, generation string, snapshot protocol.MemorySnapshotV1, basisJSON json.RawMessage) (indexstore.MemoryRecord, error) {
	var basis memoryreducer.ReplayBasis
	if err := json.Unmarshal(basisJSON, &basis); err != nil {
		return indexstore.MemoryRecord{}, err
	}
	reducer, err := memoryreducer.Restore(snapshot, &basis)
	if err != nil {
		return indexstore.MemoryRecord{}, err
	}
	pending := reducer.PendingOperations()
	pendingRecords := make([]indexstore.MemoryPendingRecord, 0, len(pending))
	for _, item := range pending {
		pendingRecords = append(pendingRecords, indexstore.MemoryPendingRecord{EventID: item.Operation.EventID, Memory: key, Reason: indexstore.ReasonMissingParent, MissingParents: append([]string(nil), item.MissingParents...)})
	}
	completeness := indexstore.CompletenessComplete
	if len(pendingRecords) != 0 {
		completeness = indexstore.CompletenessPendingParents
	}
	return indexstore.CanonicalMemoryRecord(indexstore.MemoryRecord{
		Key: key, ProjectionGeneration: generation, Snapshot: snapshot, ReplayBasisJSON: basisJSON,
		Frontier: append([]string(nil), snapshot.Frontier...), Pending: pendingRecords, Completeness: completeness,
	})
}

func memoryProjectionDigest(snapshot protocol.MemorySnapshotV1, basisJSON json.RawMessage) string {
	record, err := memoryRecordForState(indexstore.MemoryKey{Repository: snapshot.Repository, MemoryID: snapshot.MemoryID}, "", snapshot, basisJSON)
	if err != nil {
		return ""
	}
	return record.ProjectionDigest
}

func sameMemoryPlan(left, right protocol.MemorySnapshotV1, leftBasis, rightBasis json.RawMessage) bool {
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return bytes.Equal(leftJSON, rightJSON) && bytes.Equal(leftBasis, rightBasis)
}
