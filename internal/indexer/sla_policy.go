package indexer

import (
	"context"
	"fmt"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type slaPolicyOwner struct{ mu sync.Mutex }

func (i *Indexer) slaPolicyOwner(repository string) *slaPolicyOwner {
	value, _ := i.slaPolicies.LoadOrStore(repository, &slaPolicyOwner{})
	return value.(*slaPolicyOwner)
}

// processSLAPolicy folds one owner-or-admin-signed sla-policy revision into
// the repository's single replaceable projection. The winner is decided by
// (created_at, event_id) over every retained authorized revision, so replay
// and permutation reach the same current table.
func (i *Indexer) processSLAPolicy(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.SLAPolicyV1, attempt uint64) (IngestResult, error) {
	decision := i.decideSLAPolicy(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if payload.Repository != event.Repository || entity.Scope != payload.Repository || entity.ID != protocol.SLAPolicyEntityID {
		return IngestResult{}, errIntegrity("sla policy identity mismatch")
	}
	owner := i.slaPolicyOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalSLAPolicyRecord(indexstore.SLAPolicyRecord{
		Repository: event.Repository, ProjectionGeneration: generation, SLAPolicy: payload,
		EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.SLAPolicyRecord
	var current indexstore.SLAPolicyRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListSLAPolicyRevisions(ctx, generation, indexstore.SLAPolicyQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.SLAPolicy(ctx, event.Repository, generation)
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
		if err := tx.PutSLAPolicyRevision(ctx, candidate); err != nil {
			return err
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceSLAPolicyProjection(ctx, winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}

// rebuildSLAPolicyProjections re-derives the sla-policy projection for a
// staging generation from the same retained inputs live ingestion folded.
func (i *Indexer) rebuildSLAPolicyProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[string][]indexstore.SLAPolicyRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntitySLAPolicy)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeSLAPolicy(*entity)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalSLAPolicyRecord(indexstore.SLAPolicyRecord{
			Repository: payload.Repository, ProjectionGeneration: generation, SLAPolicy: payload,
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
				if err := tx.PutSLAPolicyRevision(ctx, record); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceSLAPolicyProjection(ctx, winner, 0)
			return err
		}); err != nil {
			return fmt.Errorf("rebuild sla policy %s: %w", repository, err)
		}
	}
	return nil
}
