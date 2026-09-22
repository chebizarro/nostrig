package indexer

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type appRegistrationOwner struct{ mu sync.Mutex }

// appOriginVerdict is one revision's standing against the signed HTTPS-origin
// allowlist revision it pins.
//
// The verdict is computed from the PINNED revision rather than from whatever
// allowlist is current, for the same reason a conversation link pins its
// origins: a registration admitted today must be re-derivable tomorrow from the
// same bytes, and an allowlist that has since changed must not silently change
// what was already signed.
type appOriginVerdict uint8

const (
	appOriginReady appOriginVerdict = iota
	// appOriginMissing means the pinned allowlist revision has not been
	// retained yet. It is pending, not denied: evidence that has not arrived is
	// not evidence against.
	appOriginMissing
	appOriginDenied
)

func (i *Indexer) appRegistrationOwner(key indexstore.AppRegistrationKey) *appRegistrationOwner {
	value, _ := i.appRegistrations.LoadOrStore(key, &appRegistrationOwner{})
	return value.(*appRegistrationOwner)
}

// appRegistrationOriginVerdicts resolves the allowlist standing of every
// revision in one lineage in a single read transaction, so the fold that
// follows stays a pure function of records and verdicts.
func (i *Indexer) appRegistrationOriginVerdicts(ctx context.Context, generation, repository string, records []indexstore.AppRegistrationRecord) (map[string]appOriginVerdict, error) {
	verdicts := map[string]appOriginVerdict{}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		cache := map[string]*indexstore.ConversationOriginsRecord{}
		for _, record := range records {
			if _, done := verdicts[record.EventID]; done {
				continue
			}
			pin := record.App.OriginsEventID
			origins, cached := cache[pin]
			if !cached {
				loaded, found, err := tx.ConversationOriginsRevision(ctx, repository, generation, pin)
				if err != nil {
					return err
				}
				if found {
					origins = &loaded
				}
				cache[pin] = origins
			}
			if origins == nil {
				verdicts[record.EventID] = appOriginMissing
				continue
			}
			// An allowlist revision published after the registration cannot be
			// what the registration was checked against.
			if origins.CreatedAt > record.CreatedAt {
				verdicts[record.EventID] = appOriginDenied
				continue
			}
			if _, ok := protocol.AppRegistrationOriginsAllowed(origins.Origins, record.App); !ok {
				verdicts[record.EventID] = appOriginDenied
				continue
			}
			verdicts[record.EventID] = appOriginReady
		}
		return nil
	})
	return verdicts, err
}

func (i *Indexer) processAppRegistration(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.AppRegistrationV1, attempt uint64) (IngestResult, error) {
	decision := i.decideAppRegistration(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key, err := indexstore.AppRegistrationKeyForCoordinate(payload.AppCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntityAppRegistration {
		return IngestResult{}, errIntegrity("app registration identity disagrees with its entity")
	}
	owner := i.appRegistrationOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: generation, App: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.AppRegistrationRecord
	var current indexstore.AppRegistrationRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListAppRegistrationRevisions(ctx, generation, indexstore.AppRegistrationQuery{Repository: key.Repository, ID: key.ID, IncludeRevoked: true})
		if e != nil {
			return e
		}
		current, found, e = tx.AppRegistration(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	inputs := append(replaceAppRegistrationRevision(revisions, candidate), candidate)
	verdicts, err := i.appRegistrationOriginVerdicts(ctx, generation, key.Repository, inputs)
	if err != nil {
		return IngestResult{}, err
	}
	fold := foldAppRegistrationRevisions(inputs, candidate, verdicts)
	class, err := i.classifyIngest(ctx, generation, event, appRegistrationStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutAppRegistrationRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceAppRegistrationProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	digest := ""
	if fold.hasWinner {
		digest = fold.winner.ProjectionDigest
	}
	return IngestResult{Status: class.incoming.status(), EventID: event.EventID, RawDigest: event.RawDigest, Disposition: class.incoming.disposition, Reason: class.incoming.reason, ProjectionRevision: digest}, nil
}

type appRegistrationFold struct {
	winner    indexstore.AppRegistrationRecord
	hasWinner bool
	retained  []indexstore.AppRegistrationRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldAppRegistrationRevisions resolves one app lineage. It is the customer
// fold's shape with one extra eligibility rule — the pinned origin allowlist —
// and every loser is retained rather than dropped, so a caller holding a
// refused revision is told why instead of being told it does not exist.
func foldAppRegistrationRevisions(revisions []indexstore.AppRegistrationRecord, incoming indexstore.AppRegistrationRecord, verdicts map[string]appOriginVerdict) appRegistrationFold {
	unique := map[string]indexstore.AppRegistrationRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.AppRegistrationRecord, 0, len(unique))
	for _, revision := range unique {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})
	rootCoordinate := ""
	for _, revision := range ordered {
		if revision.PreviousEventID == "" && (rootCoordinate == "" || revision.Coordinate < rootCoordinate) {
			rootCoordinate = revision.Coordinate
		}
	}
	fold := appRegistrationFold{pending: map[string]struct{}{}, rejected: map[string]indexstore.ReasonCode{}}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := appRegistrationEligibility(revision, unique, eligible, rootCoordinate, verdicts)
		qualified := revision
		switch reason {
		case "":
			eligible[revision.EventID] = true
			qualified.Completeness = indexstore.CompletenessComplete
			qualified.Reason = ""
		case indexstore.ReasonMissingParent:
			fold.pending[revision.EventID] = struct{}{}
			qualified.Completeness = indexstore.CompletenessPendingParents
			qualified.Reason = reason
		default:
			fold.rejected[revision.EventID] = reason
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = reason
		}
		canonical, err := indexstore.CanonicalAppRegistrationRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = revision.RowRevision
		fold.retained = append(fold.retained, canonical)
		if reason == "" && (!fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, canonical.CreatedAt, canonical.EventID)) {
			fold.winner, fold.hasWinner = canonical, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
		canonical, _ := indexstore.CanonicalAppRegistrationRecord(fold.winner)
		canonical.RowRevision = fold.winner.RowRevision
		fold.winner = canonical
	}
	return fold
}

func appRegistrationEligibility(revision indexstore.AppRegistrationRecord, all map[string]indexstore.AppRegistrationRecord, eligible map[string]bool, root string, verdicts map[string]appOriginVerdict) indexstore.ReasonCode {
	if root != "" && revision.Coordinate != root {
		return indexstore.ReasonAppRegistrationIdentityConflict
	}
	switch verdicts[revision.EventID] {
	case appOriginMissing:
		return indexstore.ReasonMissingParent
	case appOriginDenied:
		return indexstore.ReasonAppRegistrationOriginDenied
	}
	if revision.PreviousEventID == "" {
		return ""
	}
	previous, ok := all[revision.PreviousEventID]
	if !ok || !eligible[previous.EventID] {
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(previous.CreatedAt, previous.EventID, revision.CreatedAt, revision.EventID) {
		return indexstore.ReasonAppRegistrationSuccessionInvalid
	}
	if err := protocol.ValidateAppRegistrationSuccession(previous.App, revision.App); err != nil {
		return indexstore.ReasonAppRegistrationSuccessionInvalid
	}
	return ""
}

func replaceAppRegistrationRevision(records []indexstore.AppRegistrationRecord, candidate indexstore.AppRegistrationRecord) []indexstore.AppRegistrationRecord {
	out := make([]indexstore.AppRegistrationRecord, 0, len(records)+1)
	for _, record := range records {
		if record.EventID != candidate.EventID {
			out = append(out, record)
		}
	}
	return out
}

func appRegistrationStanding(fold appRegistrationFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

// rebuildAppRegistrationProjections re-derives every app lineage from the
// retained signed entity inputs, applying the same pinned-allowlist evidence
// live ingestion applied. It runs after the conversation-origins rebuild so the
// pinned revisions it reads are already projected in this generation.
func (i *Indexer) rebuildAppRegistrationProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[indexstore.AppRegistrationKey][]indexstore.AppRegistrationRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityAppRegistration)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeAppRegistration(*entity)
		if err != nil {
			return err
		}
		key, err := indexstore.AppRegistrationKeyForCoordinate(payload.AppCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
			Key: key, ProjectionGeneration: generation, App: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[key] = append(revisions[key], record)
	}
	keys := make([]indexstore.AppRegistrationKey, 0, len(revisions))
	for key := range revisions {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a].ID < keys[b].ID })
	for _, key := range keys {
		verdicts, err := i.appRegistrationOriginVerdicts(ctx, generation, key.Repository, revisions[key])
		if err != nil {
			return err
		}
		fold := foldAppRegistrationRevisions(revisions[key], indexstore.AppRegistrationRecord{}, verdicts)
		err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutAppRegistrationRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceAppRegistrationProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// refoldAppRegistration re-derives one app lineage from its retained revisions
// under the current allowlist evidence, and replaces the projection when the
// verdict changed.
func (i *Indexer) refoldAppRegistration(ctx context.Context, generation string, key indexstore.AppRegistrationKey) error {
	var revisions []indexstore.AppRegistrationRecord
	var current indexstore.AppRegistrationRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListAppRegistrationRevisions(ctx, generation, indexstore.AppRegistrationQuery{Repository: key.Repository, ID: key.ID, IncludeRevoked: true})
		if e != nil {
			return e
		}
		current, found, e = tx.AppRegistration(ctx, key, generation)
		return e
	}); err != nil {
		return err
	}
	if len(revisions) == 0 {
		return nil
	}
	verdicts, err := i.appRegistrationOriginVerdicts(ctx, generation, key.Repository, revisions)
	if err != nil {
		return err
	}
	fold := foldAppRegistrationRevisions(revisions, indexstore.AppRegistrationRecord{}, verdicts)
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, revision := range fold.retained {
			if err := tx.PutAppRegistrationRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceAppRegistrationProjection(ctx, fold.winner, expected)
		return err
	})
}

// refreshRepositoryAppRegistrations re-folds every app lineage in a repository.
//
// It exists for the same reason refreshRepositoryConversations does, and closes
// the same gap: a registration's admission depends on an allowlist revision
// that may arrive AFTER it. Without this refresh a registration that arrived
// first would stay pending forever in live ingestion while a rebuild from the
// identical corpus decided it — and two honest derivations of one corpus
// disagreeing is the failure the whole projection model exists to prevent.
func (i *Indexer) refreshRepositoryAppRegistrations(ctx context.Context, generation, repository string) error {
	var revisions []indexstore.AppRegistrationRecord
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListAppRegistrationRevisions(ctx, generation, indexstore.AppRegistrationQuery{Repository: repository, IncludeRevoked: true})
		return e
	}); err != nil {
		return err
	}
	keys := map[indexstore.AppRegistrationKey]struct{}{}
	for _, revision := range revisions {
		keys[revision.Key] = struct{}{}
	}
	ordered := make([]indexstore.AppRegistrationKey, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Slice(ordered, func(a, b int) bool { return ordered[a].ID < ordered[b].ID })
	for _, key := range ordered {
		owner := i.appRegistrationOwner(key)
		owner.mu.Lock()
		err := i.refoldAppRegistration(ctx, generation, key)
		owner.mu.Unlock()
		if err != nil {
			return fmt.Errorf("refresh app registration %s: %w", key.ID, err)
		}
	}
	return nil
}
