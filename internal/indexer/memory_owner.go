package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (i *Indexer) processMemoryOperation(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.MemoryAppendPayload, attempt uint64) (IngestResult, error) {
	decision := i.decideMemoryOperation(ctx, authorizationEvent(record, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistMemoryNonMaterialized(ctx, source, record, decision, attempt)
	}
	key := indexstore.MemoryKey{Repository: operation.Repository, MemoryID: payload.MemoryID}
	generation, release, err := i.beginRepositoryRound(ctx, key.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	owner := i.memoryOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	reducer, rowRevision, operations, beforePending, err := i.loadMemoryReducer(ctx, key, generation)
	if err != nil {
		return IngestResult{}, err
	}
	result := reducer.Apply(source.Event)
	operations[record.EventID] = operation
	projection, available, err := buildMemoryRecord(key, generation, reducer, operations)
	if err != nil {
		return IngestResult{}, err
	}
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	status, disposition, reason := mapMemoryApplyResult(result)
	afterPending := pendingIDs(reducer.PendingOperations())
	released := difference(beforePending, afterPending)
	now := receivedAt(source)
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutValidEvent(ctx, record); err != nil {
			return err
		}
		if source.Relay != "" {
			if err := tx.ObserveValidEvent(ctx, validObservation(record, source)); err != nil {
				return err
			}
		}
		if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
			return err
		}
		if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
			return err
		}
		if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: record.EventID, Memory: key, Disposition: disposition, Reason: reason, AppliedAt: now}); err != nil {
			return err
		}
		for _, eventID := range released {
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: eventID, Memory: key, Disposition: indexstore.DispositionApplied, AppliedAt: now}); err != nil {
				return err
			}
		}
		if available {
			if _, err := tx.ReplaceMemoryProjection(ctx, projection, rowRevision); err != nil {
				return err
			}
		}
		if result.Status == memoryreducer.ApplyPendingParent {
			return tx.OpenGap(ctx, eventGap(record.EventID, "pending", key.Repository, source, indexstore.ReasonMissingParent, fmt.Sprint(result.MissingParents)))
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	var gapErr error
	if result.Status != memoryreducer.ApplyPendingParent {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(record.EventID, "pending")))
	}
	for _, eventID := range released {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(eventID, "pending")))
	}
	if gapErr != nil {
		return IngestResult{}, gapErr
	}
	return IngestResult{Status: status, EventID: record.EventID, RawDigest: record.RawDigest, Memory: key, Disposition: disposition, Reason: reason, ProjectionRevision: projection.ProjectionDigest, ReleasedPendingIDs: released}, nil
}

func (i *Indexer) processMemorySnapshot(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, snapshot protocol.MemorySnapshotV1, attempt uint64) (IngestResult, error) {
	decision := i.decideMemorySnapshot(ctx, authorizationEvent(record, source), snapshot)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistMemoryNonMaterialized(ctx, source, record, decision, attempt)
	}
	key := indexstore.MemoryKey{Repository: snapshot.Repository, MemoryID: snapshot.MemoryID}
	generation, release, err := i.beginRepositoryRound(ctx, key.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	owner := i.memoryOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	var existing indexstore.MemoryRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		existing, found, readErr = tx.Memory(ctx, key, generation)
		return readErr
	}); err != nil {
		return IngestResult{}, err
	}
	snapshotJSON, _ := json.Marshal(snapshot)
	snapshotJSON, err = indexstore.CanonicalJSON(snapshotJSON)
	if err != nil {
		return IngestResult{}, err
	}
	candidate := indexstore.MemorySnapshotCandidate{EventID: record.EventID, Memory: key, PubKey: record.PubKey, CreatedAt: record.CreatedAt, SnapshotJSON: snapshotJSON, SnapshotDigest: indexstore.DigestBytes(snapshotJSON), SeedQuality: indexstore.SeedQualityCheckpointOnly, StateDigest: snapshot.StateDigest, FrontierDigest: snapshot.FrontierDigest}
	var replacement indexstore.MemoryRecord
	var replace bool
	disposition := indexstore.DispositionCheckpointRetained
	if found && existing.Snapshot.StateDigest == snapshot.StateDigest && len(existing.ReplayBasisJSON) != 0 && !existing.MissingSeedProvenance {
		candidate.SeedQuality = indexstore.SeedQualityExactBasis
		candidate.ReplayBasisJSON = append([]byte(nil), existing.ReplayBasisJSON...)
		candidate.ReplayBasisDigest = existing.ReplayBasisDigest
	} else if !found {
		reducer, restoreErr := memoryreducer.Restore(snapshot, nil)
		if restoreErr != nil {
			return IngestResult{}, restoreErr
		}
		bounded, snapshotErr := reducer.Snapshot(snapshot.Policy, snapshot.PolicyEventID)
		if snapshotErr != nil {
			return IngestResult{}, snapshotErr
		}
		replacement, err = memoryRecordFromSnapshot(key, generation, bounded, nil, nil)
		if err != nil {
			return IngestResult{}, err
		}
		replace = true
		disposition = indexstore.DispositionCheckpointSelected
	}
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutValidEvent(ctx, record); err != nil {
			return err
		}
		if source.Relay != "" {
			if err := tx.ObserveValidEvent(ctx, validObservation(record, source)); err != nil {
				return err
			}
		}
		if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
			return err
		}
		if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
			return err
		}
		if err := tx.PutMemorySnapshotCandidate(ctx, candidate); err != nil {
			return err
		}
		if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: record.EventID, Memory: key, Disposition: disposition, AppliedAt: receivedAt(source)}); err != nil {
			return err
		}
		if replace {
			_, err := tx.ReplaceMemoryProjection(ctx, replacement, 0)
			return err
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestCheckpointRetained, EventID: record.EventID, RawDigest: record.RawDigest, Memory: key, Disposition: disposition, ProjectionRevision: replacement.ProjectionDigest}, nil
}

func (i *Indexer) persistMemoryNonMaterialized(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, decision AuthorizationResult, attempt uint64) (IngestResult, error) {
	// Reached before the memory owner takes its own round, never inside one, so
	// the read hold cannot nest.
	generation, release, err := i.beginRepositoryRound(ctx, record.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	key := indexstore.MemoryKey{Repository: record.Repository, MemoryID: record.MemoryID}
	status, disposition, reason := IngestRejected, indexstore.DispositionRejectedAuthorization, indexstore.ReasonAuthorizationDenied
	if decision.Resolution == indexstore.AuthorizationUnresolved {
		status, disposition, reason = IngestQuarantined, indexstore.DispositionAuthorizationPending, indexstore.ReasonAuthorizationUnresolved
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutValidEvent(ctx, record); err != nil {
			return err
		}
		if source.Relay != "" {
			if err := tx.ObserveValidEvent(ctx, validObservation(record, source)); err != nil {
				return err
			}
		}
		if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
			return err
		}
		if decision.Resolution == indexstore.AuthorizationUnresolved {
			if err := tx.SetQuarantine(ctx, indexstore.QuarantineRecord{EventID: record.EventID, Reason: reason, AttemptCount: attempt, UpdatedAt: record.FirstSeenAt, LastError: decision.Reason}); err != nil {
				return err
			}
			if err := tx.OpenGap(ctx, eventGap(record.EventID, "authorization", record.Repository, source, reason, decision.Reason)); err != nil {
				return err
			}
		} else if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
			return err
		}
		return tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: record.Repository, GenerationID: generation, EventID: record.EventID, Memory: key, Disposition: disposition, Reason: reason, AppliedAt: record.FirstSeenAt})
	})
	if err != nil {
		return IngestResult{}, err
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved {
		if err := i.closeGap(ctx, eventGapID(record.EventID, "authorization")); err != nil {
			return IngestResult{}, err
		}
	}
	return IngestResult{Status: status, EventID: record.EventID, RawDigest: record.RawDigest, Memory: key, Disposition: disposition, Reason: reason}, nil
}

func (i *Indexer) activeGeneration(ctx context.Context, repository string) (string, error) {
	var generation string
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		generation, found, readErr = tx.ActiveGeneration(ctx, repository)
		return readErr
	})
	if err == nil && !found {
		err = fmt.Errorf("active generation disappeared for %s", repository)
	}
	return generation, err
}

func (i *Indexer) loadMemoryReducer(ctx context.Context, key indexstore.MemoryKey, generation string) (*memoryreducer.Reducer, uint64, map[string]protocol.Operation, map[string]struct{}, error) {
	var existing indexstore.MemoryRecord
	var found bool
	var replay []indexstore.ReplayInput
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		existing, found, readErr = tx.Memory(ctx, key, generation)
		if readErr != nil {
			return readErr
		}
		replay, readErr = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: key.Repository, Memory: &key})
		return readErr
	})
	if err != nil {
		return nil, 0, nil, nil, err
	}
	operations := make(map[string]protocol.Operation)
	reducer, err := memoryreducer.New(key.Repository, key.MemoryID)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	applied := 0
	for _, input := range replay {
		if input.Event.Kind != protocol.KindOperation || input.Authorization.Resolution != indexstore.AuthorizationAllowed {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return nil, 0, nil, nil, err
		}
		decoded, err := protocol.DecodeEvent(&event)
		if err != nil {
			return nil, 0, nil, nil, err
		}
		operation, ok := decoded.(*protocol.Operation)
		if !ok || operation.Domain != protocol.DomainMemory {
			continue
		}
		operations[input.Event.EventID] = *operation
		result := reducer.Apply(&event)
		if result.Status != memoryreducer.ApplyRejected {
			applied++
		}
	}
	if applied == 0 && found {
		var basis *memoryreducer.ReplayBasis
		if len(existing.ReplayBasisJSON) != 0 {
			basis = &memoryreducer.ReplayBasis{}
			if err := json.Unmarshal(existing.ReplayBasisJSON, basis); err != nil {
				return nil, 0, nil, nil, err
			}
		}
		reducer, err = memoryreducer.Restore(existing.Snapshot, basis)
		if err != nil {
			return nil, 0, nil, nil, err
		}
	}
	return reducer, existing.RowRevision, operations, pendingIDs(reducer.PendingOperations()), nil
}

func buildMemoryRecord(key indexstore.MemoryKey, generation string, reducer *memoryreducer.Reducer, operations map[string]protocol.Operation) (indexstore.MemoryRecord, bool, error) {
	winnerID := reducer.WinnerEventID()
	if winnerID == "" {
		return indexstore.MemoryRecord{}, false, nil
	}
	winner, ok := operations[winnerID]
	if !ok {
		return indexstore.MemoryRecord{}, false, fmt.Errorf("winning memory operation %s has no policy evidence", winnerID)
	}
	snapshot, err := reducer.Snapshot(winner.Policy, winner.PolicyEventID)
	if err != nil {
		return indexstore.MemoryRecord{}, false, err
	}
	basis, err := reducer.ExportReplayBasis()
	if err != nil {
		return indexstore.MemoryRecord{}, false, err
	}
	basisJSON, err := json.Marshal(basis)
	if err != nil {
		return indexstore.MemoryRecord{}, false, err
	}
	pending := reducer.PendingOperations()
	record, err := memoryRecordFromSnapshot(key, generation, snapshot, basisJSON, pending)
	return record, err == nil, err
}

func memoryRecordFromSnapshot(key indexstore.MemoryKey, generation string, snapshot protocol.MemorySnapshotV1, basisJSON []byte, pending []memoryreducer.PendingOperation) (indexstore.MemoryRecord, error) {
	record := indexstore.MemoryRecord{Key: key, ProjectionGeneration: generation, Snapshot: snapshot, ReplayBasisJSON: basisJSON, Frontier: append([]string(nil), snapshot.Frontier...), MissingSeedProvenance: snapshot.MissingSeedProvenance}
	if snapshot.Completeness == protocol.MemoryCompletenessBoundedIncomplete {
		record.Completeness = indexstore.CompletenessBoundedIncomplete
	} else {
		record.Completeness = indexstore.CompletenessComplete
	}
	for _, item := range pending {
		record.Pending = append(record.Pending, indexstore.MemoryPendingRecord{EventID: item.Operation.EventID, Memory: key, Reason: indexstore.ReasonMissingParent, MissingParents: item.MissingParents})
	}
	if len(record.Pending) != 0 {
		record.Completeness = indexstore.CompletenessPendingParents
	}
	return indexstore.CanonicalMemoryRecord(record)
}

func mapMemoryApplyResult(result memoryreducer.ApplyResult) (IngestStatus, indexstore.EventDisposition, indexstore.ReasonCode) {
	switch result.Status {
	case memoryreducer.ApplyApplied, memoryreducer.ApplyDuplicate:
		return IngestApplied, indexstore.DispositionApplied, ""
	case memoryreducer.ApplyPendingParent:
		return IngestPendingParent, indexstore.DispositionPendingParent, indexstore.ReasonMissingParent
	default:
		return IngestRejected, indexstore.DispositionRejectedMaterializer, indexstore.ReasonMaterializerRejected
	}
}

func pendingIDs(items []memoryreducer.PendingOperation) map[string]struct{} {
	output := make(map[string]struct{}, len(items))
	for _, item := range items {
		output[item.Operation.EventID] = struct{}{}
	}
	return output
}

func difference(before, after map[string]struct{}) []string {
	result := []string{}
	for eventID := range before {
		if _, remains := after[eventID]; !remains {
			result = append(result, eventID)
		}
	}
	sort.Strings(result)
	return result
}
