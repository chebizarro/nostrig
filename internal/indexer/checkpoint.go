package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// processCheckpoint retains every verified checkpoint and deterministically
// selects only authorization- and version-eligible seeds. Selection is separate
// from publication and never supersedes a complete operation-history task.
func (i *Indexer) processCheckpoint(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, checkpoint protocol.TaskCheckpointV3, attempt uint64) (IngestResult, error) {
	decision := i.decideCheckpoint(ctx, authorizationEvent(record, source), checkpoint)
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	key := indexstore.TaskKey{Repository: checkpoint.Repository, TaskID: checkpoint.Task.ID}
	if _, err := i.ensureActiveGeneration(ctx, key.Repository); err != nil {
		return IngestResult{}, err
	}
	gate := i.repositoryGate(key.Repository)
	gate.RLock()
	defer gate.RUnlock()
	owner := i.taskOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	var generation string
	var active indexstore.TaskRecord
	var activeFound bool
	var candidates []indexstore.CheckpointCandidate
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var err error
		generation, ok, err = tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		active, activeFound, err = tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		candidates, err = tx.ListCheckpointCandidates(ctx, key)
		return err
	}); err != nil {
		return IngestResult{}, err
	}

	checkpointJSON, err := json.Marshal(checkpoint)
	if err != nil {
		return IngestResult{}, err
	}
	checkpointJSON, err = indexstore.CanonicalJSON(checkpointJSON)
	if err != nil {
		return IngestResult{}, err
	}
	candidate := indexstore.CheckpointCandidate{
		EventID: record.EventID, Task: key, PubKey: record.PubKey, CreatedAt: record.CreatedAt,
		CheckpointJSON: checkpointJSON, CheckpointDigest: indexstore.DigestBytes(checkpointJSON),
		SeedQuality:     indexstore.SeedQualityCheckpointOnly,
		ProtocolVersion: checkpoint.ProtocolVersion, MaterializerVersion: checkpoint.MaterializerVersion,
		CompatibilityRevision: checkpoint.CompatibilityRevision,
	}
	if decision.Resolution == indexstore.AuthorizationUnresolved {
		candidate.SelectionReason = indexstore.ReasonAuthorizationUnresolved
	} else if decision.Resolution == indexstore.AuthorizationDenied {
		candidate.SelectionReason = indexstore.ReasonAuthorizationDenied
	} else if checkpoint.ProtocolVersion != i.options.Materializer.ProtocolVersion || checkpoint.MaterializerVersion != i.options.Materializer.MaterializerVersion {
		candidate.SelectionReason = indexstore.ReasonVersionIncompatible
	} else if activeFound && active.SnapshotDigest == candidate.CheckpointDigest && len(active.ReplayBasisJSON) != 0 {
		var basis materializer.ReplayBasis
		if err := json.Unmarshal(active.ReplayBasisJSON, &basis); err == nil {
			if _, restoreErr := materializer.RestoreTask(i.options.Materializer, localCheckpointEvent(checkpoint), &basis, allowMutationDecision()); restoreErr == nil {
				candidate.SeedQuality = indexstore.SeedQualityExactBasis
				candidate.ReplayBasisJSON = append([]byte(nil), active.ReplayBasisJSON...)
				candidate.ReplayBasisDigest = active.ReplayBasisDigest
			}
		}
	}

	candidates = replaceCandidate(candidates, candidate)
	winnerID := selectCheckpointCandidate(candidates)
	for index := range candidates {
		if !checkpointCandidateEligible(candidates[index]) {
			continue
		}
		if candidates[index].EventID == winnerID {
			candidates[index].SelectionReason = ""
		} else {
			candidates[index].SelectionReason = indexstore.ReasonInferiorCheckpointSeed
		}
	}
	for _, stored := range candidates {
		if stored.EventID == candidate.EventID {
			candidate = stored
			break
		}
	}

	var projection indexstore.TaskRecord
	projectionAvailable := false
	shouldProject := winnerID != "" && (!activeFound || active.MissingSeedProvenance)
	if shouldProject {
		winner := checkpointCandidateByID(candidates, winnerID)
		var selected protocol.TaskCheckpointV3
		if err := json.Unmarshal(winner.CheckpointJSON, &selected); err != nil {
			return IngestResult{}, fmt.Errorf("%w: decode selected checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
		}
		var basis *materializer.ReplayBasis
		if winner.SeedQuality == indexstore.SeedQualityExactBasis {
			basis = &materializer.ReplayBasis{}
			if err := json.Unmarshal(winner.ReplayBasisJSON, basis); err != nil {
				return IngestResult{}, fmt.Errorf("%w: decode selected replay basis: %v", indexstore.ErrCorruptReplayBasis, err)
			}
		}
		engine, err := materializer.RestoreTask(i.options.Materializer, localCheckpointEvent(selected), basis, allowMutationDecision())
		if err != nil {
			return IngestResult{}, err
		}
		projection, projectionAvailable, err = buildTaskRecord(key, generation, engine, i.options.Materializer)
		if err != nil {
			return IngestResult{}, err
		}
	}

	status := IngestCheckpointRetained
	disposition := indexstore.DispositionCheckpointRetained
	reason := candidate.SelectionReason
	if candidate.EventID == winnerID && checkpointCandidateEligible(candidate) {
		status, disposition, reason = IngestCheckpointRetained, indexstore.DispositionCheckpointSelected, ""
	}
	if decision.Resolution == indexstore.AuthorizationUnresolved {
		status, disposition, reason = IngestQuarantined, indexstore.DispositionAuthorizationPending, indexstore.ReasonAuthorizationUnresolved
	} else if decision.Resolution == indexstore.AuthorizationDenied {
		status, disposition, reason = IngestRejected, indexstore.DispositionRejectedAuthorization, indexstore.ReasonAuthorizationDenied
	}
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
		if decision.Resolution == indexstore.AuthorizationUnresolved {
			if err := tx.SetQuarantine(ctx, indexstore.QuarantineRecord{EventID: record.EventID, Reason: reason, AttemptCount: attempt, UpdatedAt: now, LastError: decision.Reason}); err != nil {
				return err
			}
			if err := tx.OpenGap(ctx, eventGap(record.EventID, "authorization", key.Repository, source, reason, decision.Reason)); err != nil {
				return err
			}
		} else if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
			return err
		}
		for _, stored := range candidates {
			if err := tx.PutCheckpointCandidate(ctx, stored); err != nil {
				return err
			}
			candidateDisposition := indexstore.DispositionCheckpointRetained
			candidateReason := stored.SelectionReason
			if stored.EventID == winnerID && checkpointCandidateEligible(stored) {
				candidateDisposition, candidateReason = indexstore.DispositionCheckpointSelected, ""
			}
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
				Repository: key.Repository, GenerationID: generation, EventID: stored.EventID,
				Task: key, Disposition: candidateDisposition, Reason: candidateReason, AppliedAt: now,
			}); err != nil {
				return err
			}
		}
		if projectionAvailable {
			expected := uint64(0)
			if activeFound {
				expected = active.RowRevision
			}
			if _, err := tx.ReplaceTaskProjection(ctx, projection, expected); err != nil {
				return err
			}
		}
		return tx.SetDisposition(ctx, indexstore.DispositionRecord{
			Repository: key.Repository, GenerationID: generation, EventID: record.EventID,
			Task: key, Disposition: disposition, Reason: reason, AppliedAt: now,
		})
	})
	if err != nil {
		return IngestResult{}, err
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved {
		_ = i.closeGap(ctx, eventGapID(record.EventID, "authorization"))
	}
	seedGapID := taskGapID(key, "checkpoint-seed")
	if projectionAvailable && projection.MissingSeedProvenance {
		_ = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.OpenGap(ctx, taskGap(key, "checkpoint-seed", source, indexstore.ReasonMissingSeedProvenance, "checkpoint has no exact local replay basis"))
		})
	} else if projectionAvailable {
		_ = i.closeGap(ctx, seedGapID)
	}
	return IngestResult{
		Status: status, EventID: record.EventID, RawDigest: record.RawDigest, Task: key,
		Disposition: disposition, Reason: reason, ProjectionRevision: projection.ProjectionRevision,
	}, nil
}

func replaceCandidate(input []indexstore.CheckpointCandidate, candidate indexstore.CheckpointCandidate) []indexstore.CheckpointCandidate {
	output := append([]indexstore.CheckpointCandidate(nil), input...)
	for index := range output {
		if output[index].EventID == candidate.EventID {
			output[index] = candidate
			return output
		}
	}
	return append(output, candidate)
}

func selectCheckpointCandidate(candidates []indexstore.CheckpointCandidate) string {
	eligible := make([]indexstore.CheckpointCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if checkpointCandidateEligible(candidate) {
			eligible = append(eligible, candidate)
		}
	}
	if len(eligible) == 0 {
		return ""
	}
	sort.Slice(eligible, func(left, right int) bool {
		if eligible[left].SeedQuality != eligible[right].SeedQuality {
			return eligible[left].SeedQuality == indexstore.SeedQualityCheckpointOnly
		}
		if eligible[left].CreatedAt != eligible[right].CreatedAt {
			return eligible[left].CreatedAt < eligible[right].CreatedAt
		}
		return eligible[left].EventID < eligible[right].EventID
	})
	return eligible[len(eligible)-1].EventID
}

func checkpointCandidateEligible(candidate indexstore.CheckpointCandidate) bool {
	switch candidate.SelectionReason {
	case indexstore.ReasonAuthorizationDenied, indexstore.ReasonAuthorizationUnresolved, indexstore.ReasonVersionIncompatible:
		return false
	default:
		return candidate.ProtocolVersion != "" && candidate.MaterializerVersion != ""
	}
}

func checkpointCandidateByID(candidates []indexstore.CheckpointCandidate, eventID string) indexstore.CheckpointCandidate {
	for _, candidate := range candidates {
		if candidate.EventID == eventID {
			return candidate
		}
	}
	return indexstore.CheckpointCandidate{}
}
