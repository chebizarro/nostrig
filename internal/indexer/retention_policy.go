package indexer

import (
	"context"
	"fmt"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type retentionPolicyOwner struct{ mu sync.Mutex }

func (i *Indexer) retentionPolicyOwner(repository string) *retentionPolicyOwner {
	value, _ := i.retentionPolicies.LoadOrStore(repository, &retentionPolicyOwner{})
	return value.(*retentionPolicyOwner)
}

// processRetentionPolicy folds one owner-signed retention-policy revision into
// the repository's single replaceable projection. The winner is decided by
// (created_at, event_id) over every retained authorized revision, so replay and
// permutation reach the same current window table.
//
// Folding a policy never deletes anything. It only records what the owner
// signed; a compaction is a separate, explicit operation that must additionally
// prove the projection is unchanged before it removes a single event.
func (i *Indexer) processRetentionPolicy(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.RetentionPolicyV1, attempt uint64) (IngestResult, error) {
	decision := i.decideRetentionPolicy(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if payload.Repository != event.Repository || entity.Scope != payload.Repository || entity.ID != protocol.RetentionPolicyEntityID {
		return IngestResult{}, errIntegrity("retention policy identity mismatch")
	}
	owner := i.retentionPolicyOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalRetentionPolicyRecord(indexstore.RetentionPolicyRecord{
		Repository: event.Repository, ProjectionGeneration: generation, RetentionPolicy: payload,
		EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.RetentionPolicyRecord
	var current indexstore.RetentionPolicyRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListRetentionPolicyRevisions(ctx, generation, indexstore.RetentionPolicyQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.RetentionPolicy(ctx, event.Repository, generation)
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
		if err := tx.PutRetentionPolicyRevision(ctx, candidate); err != nil {
			return err
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceRetentionPolicyProjection(ctx, winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}

// rebuildRetentionPolicyProjections re-derives the retention-policy projection for a
// staging generation from the same retained inputs live ingestion folded.
func (i *Indexer) rebuildRetentionPolicyProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[string][]indexstore.RetentionPolicyRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityRetentionPolicy)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeRetentionPolicy(*entity)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalRetentionPolicyRecord(indexstore.RetentionPolicyRecord{
			Repository: payload.Repository, ProjectionGeneration: generation, RetentionPolicy: payload,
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
				if err := tx.PutRetentionPolicyRevision(ctx, record); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceRetentionPolicyProjection(ctx, winner, 0)
			return err
		}); err != nil {
			return fmt.Errorf("rebuild retention policy %s: %w", repository, err)
		}
	}
	return nil
}
