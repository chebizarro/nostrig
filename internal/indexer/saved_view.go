package indexer

import (
	"context"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// savedViewOwner serializes one logical saved-view identity. Unlike a cycle a
// view has no cross-identity chain: nothing about one view's revisions decides
// another's, so the fold's unit is the identity rather than the whole scope.
// The repository gate remains the outer boundary, so a generation cannot
// activate while an identity is mid-fold.
type savedViewOwner struct{ mu sync.Mutex }

// viewUserIntentOwner serializes one principal's intent about one view.
type viewUserIntentOwner struct{ mu sync.Mutex }

// processSavedView projects one caller-signed saved-view revision.
//
// The projection is a fold over every retained authorized revision of the
// identity, not an incremental edit of one row. That is what makes it
// independent of arrival order: a revision whose declared predecessor has not
// been observed is retained and left pending, and that predecessor's later
// arrival releases it without a special replay path.
func (i *Indexer) processSavedView(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.SavedViewV1, attempt uint64) (IngestResult, error) {
	decision := i.decideSavedView(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntitySavedView {
		return IngestResult{}, errIntegrity("saved view identity disagrees with its entity")
	}
	if entity.Scope != key.ScopeToken || entity.ID != key.EntityID {
		return IngestResult{}, errIntegrity("saved view entity identity disagrees with its coordinate")
	}
	owner := i.savedViewOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, ProjectionGeneration: generation, View: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.SavedViewRecord
	var existing indexstore.SavedViewRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListSavedViewRevisions(ctx, generation, indexstore.SavedViewQuery{
			Repository: key.Repository, ScopeToken: key.ScopeToken, IncludeDeleted: true,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.SavedView(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldSavedViewLineage(selectSavedViewIdentity(revisions, key, candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, savedViewStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutSavedViewRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceSavedViewProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	if fold.hasWinner {
		projectionDigest = fold.winner.ProjectionDigest
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

// savedViewLineageFold is the deterministic result of reducing one identity's
// retained revisions.
type savedViewLineageFold struct {
	winner    indexstore.SavedViewRecord
	hasWinner bool
	retained  []indexstore.SavedViewRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldSavedViewLineage reduces the retained revisions of one saved-view
// identity.
//
// Two revisions may legitimately extend the same predecessor -- that is
// ordinary concurrent editing -- and the winner is the one a relay would keep.
// Two roots are different: they are two principals claiming one addressable
// identity, and only one of them can be the view every intent and every
// subscription resolves to. The loser is retained and marked rather than
// dropped, because a caller holding the loser's coordinate needs to be told its
// view is not canonical, not that it does not exist.
func foldSavedViewLineage(revisions []indexstore.SavedViewRecord, incoming indexstore.SavedViewRecord) savedViewLineageFold {
	byEvent := map[string]indexstore.SavedViewRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.SavedViewRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	// The canonical root is decided before eligibility so a lineage hanging off
	// a losing root is refused for the identity conflict rather than for a
	// missing predecessor it does have. Roots are compared by coordinate, not by
	// time: the coordinate is what an intent, a subscription, and a run all
	// name, so which root wins must not depend on which one a workspace
	// happened to see first.
	rootCoordinate := ""
	for _, revision := range ordered {
		if revision.PreviousEventID != "" {
			continue
		}
		if rootCoordinate == "" || revision.Coordinate < rootCoordinate {
			rootCoordinate = revision.Coordinate
		}
	}

	fold := savedViewLineageFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := savedViewRevisionEligibility(revision, byEvent, eligible, rootCoordinate)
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
		canonical, err := indexstore.CanonicalSavedViewRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = revision.RowRevision
		fold.retained = append(fold.retained, canonical)
		if reason != "" {
			continue
		}
		if !fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, canonical.CreatedAt, canonical.EventID) {
			fold.winner, fold.hasWinner = canonical, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		// A revision waiting for its predecessor could still supersede the
		// current winner once that predecessor arrives, so the projection is
		// qualified rather than reported as settled.
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
		if requalified, err := indexstore.CanonicalSavedViewRecord(fold.winner); err == nil {
			requalified.RowRevision = fold.winner.RowRevision
			fold.winner = requalified
		}
	}
	sort.Slice(fold.retained, func(a, b int) bool {
		if fold.retained[a].CreatedAt != fold.retained[b].CreatedAt {
			return fold.retained[a].CreatedAt < fold.retained[b].CreatedAt
		}
		return fold.retained[a].EventID < fold.retained[b].EventID
	})
	return fold
}

// savedViewRevisionEligibility reports why a revision cannot be its identity's
// current revision, or "" when it can.
func savedViewRevisionEligibility(revision indexstore.SavedViewRecord, all map[string]indexstore.SavedViewRecord, eligible map[string]bool, rootCoordinate string) indexstore.ReasonCode {
	if rootCoordinate != "" && revision.Coordinate != rootCoordinate {
		return indexstore.ReasonViewIdentityConflict
	}
	if revision.PreviousEventID == "" {
		return ""
	}
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		// The predecessor is pending, rejected, or from a losing root; a
		// successor cannot be more settled than the revision it replaces.
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		// A revision that loses replaceable resolution to the revision it claims
		// to replace could never be observed as current.
		return indexstore.ReasonViewSuccessionInvalid
	}
	if err := protocol.ValidateSavedViewRevisionSuccession(predecessor.View, revision.View); err != nil {
		// This is also where a successor of a tombstone is refused: deletion is
		// terminal, so an identity cannot be brought back by revising it.
		return indexstore.ReasonViewSuccessionInvalid
	}
	return ""
}

// savedViewStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func savedViewStanding(fold savedViewLineageFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func savedViewDisposition(fold savedViewLineageFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := savedViewStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// selectSavedViewIdentity narrows a scope-token listing to one identity and
// drops any stored copy of the incoming revision, so the freshly canonicalized
// record is the one folded.
func selectSavedViewIdentity(revisions []indexstore.SavedViewRecord, key indexstore.SavedViewKey, incoming indexstore.SavedViewRecord) []indexstore.SavedViewRecord {
	out := make([]indexstore.SavedViewRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.Key != key || revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

// processViewUserIntent projects one signed favorite/subscription intent.
func (i *Indexer) processViewUserIntent(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.ViewUserIntentV1, attempt uint64) (IngestResult, error) {
	decision := i.decideViewUserIntent(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key := indexstore.ViewUserIntentKey{
		Repository: payload.Repository, Owner: payload.Owner, IntentID: payload.IntentID,
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntityViewUserIntent {
		return IngestResult{}, errIntegrity("view intent identity disagrees with its entity")
	}
	if entity.Scope != key.Repository || entity.ID != key.IntentID {
		return IngestResult{}, errIntegrity("view intent entity identity disagrees with its payload")
	}
	owner := i.viewUserIntentOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalViewUserIntentRecord(indexstore.ViewUserIntentRecord{
		Key: key, ProjectionGeneration: generation, Intent: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.ViewUserIntentRecord
	var existing indexstore.ViewUserIntentRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListViewUserIntentRevisions(ctx, generation, indexstore.ViewUserIntentQuery{
			Repository: key.Repository, Owner: key.Owner, IntentID: key.IntentID,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.ViewUserIntent(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldViewUserIntentLineage(dropViewIntentRevision(revisions, candidate.EventID), candidate)
	class, err := i.classifyIngest(ctx, generation, event, viewUserIntentStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutViewUserIntentRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceViewUserIntentProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	if fold.hasWinner {
		projectionDigest = fold.winner.ProjectionDigest
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

type viewUserIntentLineageFold struct {
	winner    indexstore.ViewUserIntentRecord
	hasWinner bool
	retained  []indexstore.ViewUserIntentRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldViewUserIntentLineage reduces the retained revisions of one owner's
// intent about one view.
//
// The canonical root prefers the owner's own signature over a delegate's,
// because the owner signing for themselves is the most direct evidence there
// is; among delegates the lowest author wins so every reader agrees. Losers are
// retained and marked rather than dropped.
func foldViewUserIntentLineage(revisions []indexstore.ViewUserIntentRecord, incoming indexstore.ViewUserIntentRecord) viewUserIntentLineageFold {
	byEvent := map[string]indexstore.ViewUserIntentRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.ViewUserIntentRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	rootAuthor := ""
	for _, revision := range ordered {
		if revision.PreviousEventID != "" {
			continue
		}
		switch {
		case rootAuthor == "":
			rootAuthor = revision.Author
		case revision.Author == revision.Key.Owner && rootAuthor != revision.Key.Owner:
			rootAuthor = revision.Author
		case rootAuthor != revision.Key.Owner && revision.Author < rootAuthor:
			rootAuthor = revision.Author
		}
	}

	fold := viewUserIntentLineageFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := viewUserIntentEligibility(revision, byEvent, eligible, rootAuthor)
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
		canonical, err := indexstore.CanonicalViewUserIntentRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = revision.RowRevision
		fold.retained = append(fold.retained, canonical)
		if reason != "" {
			continue
		}
		if !fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, canonical.CreatedAt, canonical.EventID) {
			fold.winner, fold.hasWinner = canonical, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
		if requalified, err := indexstore.CanonicalViewUserIntentRecord(fold.winner); err == nil {
			requalified.RowRevision = fold.winner.RowRevision
			fold.winner = requalified
		}
	}
	sort.Slice(fold.retained, func(a, b int) bool {
		if fold.retained[a].CreatedAt != fold.retained[b].CreatedAt {
			return fold.retained[a].CreatedAt < fold.retained[b].CreatedAt
		}
		return fold.retained[a].EventID < fold.retained[b].EventID
	})
	return fold
}

func viewUserIntentEligibility(revision indexstore.ViewUserIntentRecord, all map[string]indexstore.ViewUserIntentRecord, eligible map[string]bool, rootAuthor string) indexstore.ReasonCode {
	if rootAuthor != "" && revision.Author != rootAuthor {
		return indexstore.ReasonViewIntentIdentityConflict
	}
	if revision.PreviousEventID == "" {
		return ""
	}
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		return indexstore.ReasonViewIntentSuccessionInvalid
	}
	if err := protocol.ValidateViewUserIntentSuccession(predecessor.Intent, revision.Intent); err != nil {
		return indexstore.ReasonViewIntentSuccessionInvalid
	}
	return ""
}

// viewUserIntentStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func viewUserIntentStanding(fold viewUserIntentLineageFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func viewUserIntentDisposition(fold viewUserIntentLineageFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := viewUserIntentStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

func dropViewIntentRevision(revisions []indexstore.ViewUserIntentRecord, eventID string) []indexstore.ViewUserIntentRecord {
	out := make([]indexstore.ViewUserIntentRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == eventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}
