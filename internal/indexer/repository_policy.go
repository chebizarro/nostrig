package indexer

import (
	"context"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type repositoryPolicyOwner struct{ mu sync.Mutex }

func (i *Indexer) repositoryPolicyOwner(repository string) *repositoryPolicyOwner {
	value, _ := i.policies.LoadOrStore(repository, &repositoryPolicyOwner{})
	return value.(*repositoryPolicyOwner)
}

// processPolicy folds one owner-signed repository-policy revision into the
// repository's single replaceable projection. The winner is decided by
// (created_at, event_id) over every retained authorized revision, so replay and
// permutation reach the same current policy.
//
// Unlike the other replaceable families this fold also consults the durable
// revision floor. Replaceable newest-wins can only move forwards while the
// newest revision is still retained; once it has been compacted away a rebuilt
// fold would select an older winner and re-pin a coordinator the owner has
// already rotated away from. A winner below the floor is refused rather than
// projected, so "current policy" cannot move backwards.
func (i *Indexer) processPolicy(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.RepositoryPolicy, attempt uint64) (IngestResult, error) {
	decision := i.decidePolicy(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if entity.Scope != event.Repository || entity.Type != protocol.EntityPolicy || entity.ID != "current" {
		return IngestResult{}, errIntegrity("repository policy identity mismatch")
	}
	owner := i.repositoryPolicyOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalPolicyRecord(indexstore.PolicyRecord{
		Repository: event.Repository, ProjectionGeneration: generation, Policy: payload,
		EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.PolicyRecord
	var current indexstore.PolicyRecord
	var found bool
	var floor indexstore.PolicyRevisionFloorRecord
	var floorFound bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListPolicyRevisions(ctx, generation, indexstore.PolicyQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.Policy(ctx, event.Repository, generation)
		if e != nil {
			return e
		}
		floor, floorFound, e = tx.PolicyRevisionFloor(ctx, event.Repository)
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
	if floorFound && !policyFloorAllows(floor, winner) {
		// Retain the signed revision -- it is valid history -- but never let it
		// replace a newer projection or lower the floor.
		class := ingestClassification{incoming: eventStanding{
			disposition: indexstore.DispositionRejectedMaterializer,
			reason:      indexstore.ReasonPolicyBelowFloor,
		}}
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
				return err
			}
			return tx.PutPolicyRevision(ctx, candidate)
		})
		if err != nil {
			return IngestResult{}, err
		}
		return IngestResult{
			Status: IngestRejected, EventID: event.EventID, RawDigest: event.RawDigest,
			Disposition: indexstore.DispositionRejectedMaterializer, Reason: indexstore.ReasonPolicyBelowFloor,
		}, nil
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutPolicyRevision(ctx, candidate); err != nil {
			return err
		}
		expected := uint64(0)
		if found && current.ProjectionDigest != winner.ProjectionDigest {
			expected = current.RowRevision
		}
		if _, err := tx.ReplacePolicyProjection(ctx, winner, expected); err != nil {
			return err
		}
		_, err := tx.AdvancePolicyRevisionFloor(ctx, policyFloorFromRecord(winner))
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}

func policyFloorAllows(floor indexstore.PolicyRevisionFloorRecord, winner indexstore.PolicyRecord) bool {
	// "At or above the floor" means the winner is the floor revision itself or
	// supersedes it under the NIP-01 replaceable rule (lowest event id wins on an
	// equal created_at). Deriving it from replaceableEntityWins keeps this gate
	// consistent with winner selection; the old highest-id ">=" rejected the
	// NIP-01 winner of a same-second pair as ReasonPolicyBelowFloor and wedged the
	// repository fail-closed.
	if floor.CreatedAt == winner.CreatedAt && floor.EventID == winner.EventID {
		return true
	}
	return replaceableEntityWins(floor.CreatedAt, floor.EventID, winner.CreatedAt, winner.EventID)
}

func policyFloorFromRecord(record indexstore.PolicyRecord) indexstore.PolicyRevisionFloorRecord {
	return indexstore.PolicyRevisionFloorRecord{Repository: record.Repository, CreatedAt: record.CreatedAt, EventID: record.EventID}
}

// rebuildPolicyProjections re-derives the repository-policy projection for a
// staging generation from the same retained inputs live ingestion folded.
//
// The durable floor is consulted here too: if the newest retained revision is
// below it, the staging projection is written bounded-incomplete with
// ReasonPolicyBelowFloor rather than regressing to an older winner.
func (i *Indexer) rebuildPolicyProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[string][]indexstore.PolicyRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityPolicy)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeRepositoryPolicy(*entity)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalPolicyRecord(indexstore.PolicyRecord{
			Repository: entity.Scope, ProjectionGeneration: generation, Policy: payload,
			EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[entity.Scope] = append(revisions[entity.Scope], record)
	}
	for repository, records := range revisions {
		// Route the winner through replaceableEntityWins so this rebuild agrees
		// with the live fold in processPolicy on the NIP-01 tie-break (lowest event
		// id on an equal created_at); an ascending sort + last element would pick
		// the highest id and diverge from live.
		winner := records[0]
		for _, r := range records[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		var floor indexstore.PolicyRevisionFloorRecord
		var floorFound bool
		if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
			var e error
			floor, floorFound, e = tx.PolicyRevisionFloor(ctx, repository)
			return e
		}); err != nil {
			return err
		}
		projection := winner
		if floorFound && !policyFloorAllows(floor, winner) {
			projection = winner.Clone()
			projection.Completeness = indexstore.CompletenessBoundedIncomplete
			projection.Reason = indexstore.ReasonPolicyBelowFloor
			projection.ProjectionDigest = ""
			projection.RowRevision = 0
			var err error
			projection, err = indexstore.CanonicalPolicyRecord(projection)
			if err != nil {
				return err
			}
		}
		if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, record := range records {
				if err := tx.PutPolicyRevision(ctx, record); err != nil {
					return err
				}
			}
			if _, err := tx.ReplacePolicyProjection(ctx, projection, 0); err != nil {
				return err
			}
			if floorFound && !policyFloorAllows(floor, winner) {
				return nil
			}
			_, err := tx.AdvancePolicyRevisionFloor(ctx, policyFloorFromRecord(winner))
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
