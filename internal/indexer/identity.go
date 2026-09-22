package indexer

import (
	"context"
	"fmt"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"sync"
)

type identityAuthorityOwner struct{ mu sync.Mutex }
type identityBindingOwner struct{ mu sync.Mutex }

func (i *Indexer) identityAuthorityOwner(repo string) *identityAuthorityOwner {
	v, _ := i.identityAuthorities.LoadOrStore(repo, &identityAuthorityOwner{})
	return v.(*identityAuthorityOwner)
}
func (i *Indexer) identityBindingOwner(repo, hash string) *identityBindingOwner {
	v, _ := i.identityBindings.LoadOrStore(repo+"\x00"+hash, &identityBindingOwner{})
	return v.(*identityBindingOwner)
}
func (i *Indexer) processIdentityAuthority(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, p protocol.IdentityAuthorityV1, attempt uint64) (IngestResult, error) {
	decision := i.decideIdentityAuthority(ctx, authorizationEvent(event, source), p)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	gen, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if entity.ID != protocol.IdentityAuthorityEntityID || entity.Scope != p.Repository {
		return IngestResult{}, errIntegrity("identity authority identity mismatch")
	}
	o := i.identityAuthorityOwner(p.Repository)
	o.mu.Lock()
	defer o.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalIdentityAuthorityRecord(indexstore.IdentityAuthorityRecord{Repository: p.Repository, ProjectionGeneration: gen, Authority: p, EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence)})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.IdentityAuthorityRecord
	var current indexstore.IdentityAuthorityRecord
	var found bool
	err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListIdentityAuthorityRevisions(ctx, gen, indexstore.IdentityAuthorityQuery{Repository: p.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.IdentityAuthority(ctx, p.Repository, gen)
		return e
	})
	if err != nil {
		return IngestResult{}, err
	}
	winner := candidate
	for _, r := range revisions {
		if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
			winner = r
		}
	}
	if found && candidate.EventID != current.EventID {
		if p.PreviousEventID != current.EventID {
			return i.persistNonMaterialized(ctx, source, event, FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("identity authority predecessor mismatch")), attempt, false)
		}
		if err := protocol.ValidateIdentityAuthoritySuccession(current.Authority, p); err != nil {
			return IngestResult{}, err
		}
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if e := i.persistVerifiedInput(ctx, tx, source, event, evidence, gen, singleEventClassification(indexstore.DispositionApplied)); e != nil {
			return e
		}
		if e := tx.PutIdentityAuthorityRevision(ctx, candidate); e != nil {
			return e
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, e := tx.ReplaceIdentityAuthorityProjection(ctx, winner, expected)
		return e
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}
func (i *Indexer) processIdentityBinding(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, p protocol.IdentityBindingV1, attempt uint64) (IngestResult, error) {
	decision := i.decideIdentityBinding(ctx, authorizationEvent(event, source), p)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	gen, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if entity.ID != p.SubjectHash || entity.Scope != p.Repository {
		return IngestResult{}, errIntegrity("identity binding identity mismatch")
	}
	o := i.identityBindingOwner(p.Repository, p.SubjectHash)
	o.mu.Lock()
	defer o.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalIdentityBindingRecord(indexstore.IdentityBindingRecord{Repository: p.Repository, SubjectHash: p.SubjectHash, ProjectionGeneration: gen, Binding: p, EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence)})
	if err != nil {
		return IngestResult{}, err
	}
	key := indexstore.IdentityBindingKey{Repository: p.Repository, SubjectHash: p.SubjectHash}
	var revisions []indexstore.IdentityBindingRecord
	var current indexstore.IdentityBindingRecord
	var found bool
	err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListIdentityBindingRevisions(ctx, gen, indexstore.IdentityBindingQuery{Repository: p.Repository, SubjectHash: p.SubjectHash})
		if e != nil {
			return e
		}
		current, found, e = tx.IdentityBinding(ctx, key, gen)
		return e
	})
	if err != nil {
		return IngestResult{}, err
	}
	if !found && p.Action != protocol.IdentityBindingBind {
		return IngestResult{}, fmt.Errorf("identity binding root must bind")
	}
	if found && candidate.EventID != current.EventID {
		if p.PreviousEventID != current.EventID {
			return IngestResult{}, fmt.Errorf("identity binding predecessor mismatch")
		}
		if err := protocol.ValidateIdentityBindingSuccession(current.Binding, p); err != nil {
			return IngestResult{}, err
		}
	}
	winner := candidate
	for _, r := range revisions {
		if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
			winner = r
		}
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if e := i.persistVerifiedInput(ctx, tx, source, event, evidence, gen, singleEventClassification(indexstore.DispositionApplied)); e != nil {
			return e
		}
		if e := tx.PutIdentityBindingRevision(ctx, candidate); e != nil {
			return e
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, e := tx.ReplaceIdentityBindingProjection(ctx, winner, expected)
		return e
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}
func (i *Indexer) rebuildIdentityProjections(ctx context.Context, gen string, inputs []indexstore.ReplayInput) error {
	authorities := map[string][]indexstore.IdentityAuthorityRecord{}
	bindings := map[string][]indexstore.IdentityBindingRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityIdentityAuthority)
		if err != nil {
			return err
		}
		if entity != nil {
			p, e := protocol.DecodeIdentityAuthority(*entity)
			if e != nil {
				return e
			}
			r, e := indexstore.CanonicalIdentityAuthorityRecord(indexstore.IdentityAuthorityRecord{Repository: p.Repository, ProjectionGeneration: gen, Authority: p, EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization)})
			if e != nil {
				return e
			}
			authorities[p.Repository] = append(authorities[p.Repository], r)
			continue
		}
		entity, err = replayCollaborationEntity(input, protocol.EntityIdentityBinding)
		if err != nil {
			return err
		}
		if entity != nil {
			p, e := protocol.DecodeIdentityBinding(*entity)
			if e != nil {
				return e
			}
			r, e := indexstore.CanonicalIdentityBindingRecord(indexstore.IdentityBindingRecord{Repository: p.Repository, SubjectHash: p.SubjectHash, ProjectionGeneration: gen, Binding: p, EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization)})
			if e != nil {
				return e
			}
			bindings[p.Repository+"\x00"+p.SubjectHash] = append(bindings[p.Repository+"\x00"+p.SubjectHash], r)
		}
	}
	for _, revisions := range authorities {
		// NIP-01 winner via replaceableEntityWins so this rebuild matches the live
		// identity fold (lowest event id on an equal created_at); do not revert to
		// an ascending sort + last element.
		winner := revisions[0]
		for _, r := range revisions[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, r := range revisions {
				if e := tx.PutIdentityAuthorityRevision(ctx, r); e != nil {
					return e
				}
			}
			_, e := tx.ReplaceIdentityAuthorityProjection(ctx, winner, 0)
			return e
		})
		if err != nil {
			return err
		}
	}
	for _, rs := range bindings {
		// NIP-01 winner via replaceableEntityWins so this rebuild matches the live
		// identity fold (lowest event id on an equal created_at); do not revert to
		// an ascending sort + last element.
		winner := rs[0]
		for _, r := range rs[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, r := range rs {
				if e := tx.PutIdentityBindingRevision(ctx, r); e != nil {
					return e
				}
			}
			_, e := tx.ReplaceIdentityBindingProjection(ctx, winner, 0)
			return e
		}); err != nil {
			return err
		}
	}
	return nil
}
