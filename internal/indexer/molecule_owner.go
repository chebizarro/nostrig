package indexer

import (
	"bytes"
	"context"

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
		// Selection uses the single moleculeRunSupersedes predicate shared with the
		// rebuildFormulaMoleculeGateProjections walk so a full rebuild converges on
		// exactly this run (nostrig-38sr). A run is still recorded as applied (an
		// idempotent no-op) when it is a byte-identical duplicate that merely lost the
		// same-revision id tie; every other non-superseding run -- a plan change, a
		// revision regression, or a changed-content run at an unchanged revision -- is
		// a rejected molecule conflict.
		selectCandidate = moleculeRunSupersedes(current, candidate)
		accepted = selectCandidate || bytes.Equal(current.RunJSON, candidate.RunJSON)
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

// moleculeRunSupersedes reports whether candidate should replace current as the
// molecule-run projection winner. It is the single acceptance predicate shared by
// the live processMoleculeRun fold and the rebuildFormulaMoleculeGateProjections
// walk, so a full-history rebuild converges on exactly the run the live fold
// selected (nostrig-38sr) instead of the two folds hand-rolling divergent walks.
//
// Molecule-run resolution is a lifecycle-progression fold, NOT a replaceable
// created_at/id tie-break. A run advances the winner only by STRICTLY increasing
// its lifecycle revision under an unchanged plan digest and non-decreasing
// lifecycle rank. A run at the SAME revision whose content changed is a conflict,
// not an advance: pour/promote/burn bump the revision on every legitimate
// transition and reject changed inputs under a fixed instance key with
// molecule_plan_conflict (docs/designs/formula-molecule-runtime-contract.md:
// "Molecule runs reject plan changes and non-monotonic lifecycle revisions"), so
// a same-revision content change never overwrites the incumbent. Byte-identical
// duplicates at the same revision keep the highest (created_at,event_id); that
// only relabels which duplicate event id is cited, never which state wins, and is
// deliberately not routed through replaceableEntityWins because web resolves
// molecule-run by supersedes() lifecycle-blind (nostrig-9xac).
func moleculeRunSupersedes(current, candidate indexstore.MoleculeRunRecord) bool {
	if candidate.Run.PlanDigest != current.Run.PlanDigest {
		return false
	}
	if moleculeLifecycleRank(candidate.Run.Lifecycle) < moleculeLifecycleRank(current.Run.Lifecycle) {
		return false
	}
	if candidate.Run.LifecycleRevision != current.Run.LifecycleRevision {
		return candidate.Run.LifecycleRevision > current.Run.LifecycleRevision
	}
	if !bytes.Equal(current.RunJSON, candidate.RunJSON) {
		return false
	}
	return current.EventCreatedAt < candidate.EventCreatedAt ||
		current.EventCreatedAt == candidate.EventCreatedAt && current.EventID < candidate.EventID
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
