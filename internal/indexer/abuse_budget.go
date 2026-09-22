package indexer

import (
	"context"
	"fmt"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type abuseBudgetOwner struct{ mu sync.Mutex }

func (i *Indexer) abuseBudgetOwner(repository string) *abuseBudgetOwner {
	value, _ := i.abuseBudgets.LoadOrStore(repository, &abuseBudgetOwner{})
	return value.(*abuseBudgetOwner)
}

// processAbuseBudget folds one owner-signed abuse-budget revision into the
// repository's single replaceable projection. The winner is decided by
// (created_at, event_id) over every retained authorized revision, so replay and
// permutation reach the same current ceiling table.
func (i *Indexer) processAbuseBudget(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.AbuseBudgetV1, attempt uint64) (IngestResult, error) {
	decision := i.decideAbuseBudget(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if payload.Repository != event.Repository || entity.Scope != payload.Repository || entity.ID != protocol.AbuseBudgetEntityID {
		return IngestResult{}, errIntegrity("abuse budget identity mismatch")
	}
	owner := i.abuseBudgetOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalAbuseBudgetRecord(indexstore.AbuseBudgetRecord{
		Repository: event.Repository, ProjectionGeneration: generation, AbuseBudget: payload,
		EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.AbuseBudgetRecord
	var current indexstore.AbuseBudgetRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListAbuseBudgetRevisions(ctx, generation, indexstore.AbuseBudgetQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.AbuseBudget(ctx, event.Repository, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	winner := candidate
	for _, revision := range revisions {
		if replaceableEntityWins(winner.CreatedAt, winner.EventID, revision.CreatedAt, revision.EventID) {
			winner = revision
		}
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutAbuseBudgetRevision(ctx, candidate); err != nil {
			return err
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceAbuseBudgetProjection(ctx, winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}

// rebuildAbuseBudgetProjections re-derives the abuse-budget projection for a
// staging generation from the same retained inputs live ingestion folded.
func (i *Indexer) rebuildAbuseBudgetProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[string][]indexstore.AbuseBudgetRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityAbuseBudget)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeAbuseBudget(*entity)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalAbuseBudgetRecord(indexstore.AbuseBudgetRecord{
			Repository: payload.Repository, ProjectionGeneration: generation, AbuseBudget: payload,
			EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[payload.Repository] = append(revisions[payload.Repository], record)
	}
	for repository, records := range revisions {
		// Route the winner through replaceableEntityWins so this rebuild agrees
		// with the live fold on the NIP-01 tie-break (lowest event id on an equal
		// created_at); an ascending sort + last element would pick the highest id
		// and diverge from live.
		winner := records[0]
		for _, r := range records[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, record := range records {
				if err := tx.PutAbuseBudgetRevision(ctx, record); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceAbuseBudgetProjection(ctx, winner, 0)
			return err
		}); err != nil {
			return fmt.Errorf("rebuild abuse budget %s: %w", repository, err)
		}
	}
	return nil
}
