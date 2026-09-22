package indexer

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (i *Indexer) processMoleculeRun(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, run protocol.MoleculeRunV1, attempt uint64) (IngestResult, error) {
	decision := i.decideMoleculeRun(ctx, authorizationEvent(event, source), run)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key := indexstore.MoleculeRunKey{Repository: event.Repository, RunID: run.RunID}
	owner := i.moleculeOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	var current indexstore.MoleculeRunRecord
	var found bool
	if err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.MoleculeRun(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalMoleculeRunRecord(indexstore.MoleculeRunRecord{Key: key, ProjectionGeneration: generation, Run: run, EventID: event.EventID, Author: event.PubKey, EventCreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence), Completeness: indexstore.CompletenessComplete})
	if err != nil {
		return IngestResult{}, err
	}
	accepted := true
	selectCandidate := !found
	if found {
		currentJSON, _ := json.Marshal(current.Run)
		candidateJSON, _ := json.Marshal(candidate.Run)
		if run.PlanDigest != current.Run.PlanDigest || run.LifecycleRevision < current.Run.LifecycleRevision || moleculeLifecycleRank(run.Lifecycle) < moleculeLifecycleRank(current.Run.Lifecycle) {
			accepted = false
		} else if run.LifecycleRevision == current.Run.LifecycleRevision {
			if !bytes.Equal(currentJSON, candidateJSON) {
				accepted = false
			} else {
				// Reached only for BYTE-IDENTICAL runs at the same LifecycleRevision
				// (the bytes.Equal branch). This is deliberately NOT the NIP-01
				// replaceable tie-break: molecule-run resolution is a
				// lifecycle-progression fold, and here both events carry identical
				// content, so the choice only picks which duplicate event id is cited
				// -- never which state wins. It keeps highest-id to match the rebuild
				// fold in rebuildFormulaMoleculeGateProjections rather than routing
				// through replaceableEntityWins. web's projectEntity resolves
				// molecule-run by supersedes() but is lifecycle-blind, so flipping this
				// tie would not reconcile the two models and would only relabel an
				// identical run. See nostrig-9xac.
				selectCandidate = current.EventCreatedAt < candidate.EventCreatedAt || current.EventCreatedAt == candidate.EventCreatedAt && current.EventID < candidate.EventID
			}
		} else {
			selectCandidate = true
		}
	}
	disposition := indexstore.DispositionApplied
	reason := indexstore.ReasonCode("")
	status := IngestApplied
	if !accepted {
		disposition = indexstore.DispositionRejectedMaterializer
		reason = indexstore.ReasonMaterializerRejected
		status = IngestRejected
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, e := tx.PutValidEvent(ctx, event); e != nil {
			return e
		}
		if source.Relay != "" {
			if e := tx.ObserveValidEvent(ctx, validObservation(event, source)); e != nil {
				return e
			}
		}
		if e := tx.PutAuthorizationEvidence(ctx, evidence); e != nil {
			return e
		}
		if e := tx.ClearQuarantine(ctx, event.EventID); e != nil {
			return e
		}
		if e := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: event.EventID, Disposition: disposition, Reason: reason, AppliedAt: receivedAt(source)}); e != nil {
			return e
		}
		if accepted && selectCandidate {
			expected := uint64(0)
			if found {
				expected = current.RowRevision
			}
			_, e := tx.ReplaceMoleculeRunProjection(ctx, candidate, expected)
			return e
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeGap(ctx, eventGapID(event.EventID, "authorization")); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: status, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: disposition, Reason: reason, ProjectionRevision: candidate.ProjectionDigest}, nil
}

func moleculeLifecycleRank(l protocol.MoleculeLifecycle) int {
	switch l {
	case protocol.MoleculeLifecyclePreparing:
		return 0
	case protocol.MoleculeLifecycleActive:
		return 1
	case protocol.MoleculeLifecyclePromoted:
		return 2
	case protocol.MoleculeLifecycleBurning:
		return 3
	case protocol.MoleculeLifecycleBurned:
		return 4
	default:
		return -1
	}
}
