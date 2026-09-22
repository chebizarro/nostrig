package indexer

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (i *Indexer) processFormula(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, formula protocol.FormulaV1, attempt uint64) (IngestResult, error) {
	decision := i.decideFormula(ctx, authorizationEvent(event, source), formula)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key := indexstore.FormulaKey{Repository: event.Repository, FormulaID: formula.FormulaID}
	owner := i.formulaOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	var current indexstore.FormulaRecord
	var found bool
	if err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.Formula(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalFormulaRecord(indexstore.FormulaRecord{Key: key, ProjectionGeneration: generation, Formula: formula, EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence), Completeness: indexstore.CompletenessComplete})
	if err != nil {
		return IngestResult{}, err
	}
	// Formula is a kind-30910 replaceable entity, so a same-created_at pair resolves
	// to the NIP-01 winner (lowest event id on the tie) via replaceableEntityWins --
	// matching web supersedes() and the rebuild path in
	// rebuildFormulaMoleculeGateProjections. Do not reintroduce a highest-id tie
	// here: two different-content revisions in the same second would then resolve one
	// way live and another on the web (nostrig-9xac).
	selectCandidate := !found || replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID)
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
		if e := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: event.EventID, Disposition: indexstore.DispositionApplied, AppliedAt: receivedAt(source)}); e != nil {
			return e
		}
		if selectCandidate {
			expected := uint64(0)
			if found {
				expected = current.RowRevision
			}
			_, e := tx.ReplaceFormulaProjection(ctx, candidate, expected)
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
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: candidate.ProjectionDigest}, nil
}

func evidenceCoordinate(e indexstore.AuthorizationEvidence) string {
	if e.CapabilityReference == "" {
		return ""
	}
	if e.PolicyRevision == "" {
		return e.CapabilityReference
	}
	return fmt.Sprintf("%s#%s", e.CapabilityReference, e.PolicyRevision)
}
