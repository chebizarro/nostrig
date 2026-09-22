package indexer

import (
	"context"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// dashboardOwner serializes one logical dashboard identity. Like a saved view
// and unlike a cycle, a dashboard has no cross-identity chain: nothing about
// one dashboard's revisions decides another's, so the fold's unit is the
// identity. The repository gate remains the outer boundary.
type dashboardOwner struct{ mu sync.Mutex }

// processDashboard projects one caller-signed dashboard revision.
//
// The projection is a fold over every retained authorized revision of the
// identity, not an incremental edit of one row, so it is independent of
// arrival order: a revision whose declared predecessor has not been observed
// is retained and left pending, and that predecessor's later arrival releases
// it without a special replay path.
func (i *Indexer) processDashboard(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.DashboardV1, attempt uint64) (IngestResult, error) {
	decision := i.decideDashboard(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key, err := indexstore.DashboardKeyForCoordinate(payload.DashboardCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntityDashboard {
		return IngestResult{}, errIntegrity("dashboard identity disagrees with its entity")
	}
	if entity.Scope != key.ScopeToken || entity.ID != key.EntityID {
		return IngestResult{}, errIntegrity("dashboard entity identity disagrees with its coordinate")
	}
	owner := i.dashboardOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalDashboardRecord(indexstore.DashboardRecord{
		Key: key, ProjectionGeneration: generation, Dashboard: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.DashboardRecord
	var existing indexstore.DashboardRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListDashboardRevisions(ctx, generation, indexstore.DashboardQuery{
			Repository: key.Repository, ScopeToken: key.ScopeToken, IncludeDeleted: true,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.Dashboard(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldDashboardLineage(selectDashboardIdentity(revisions, key, candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, dashboardStanding(fold), receivedAt(source))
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
			if err := tx.PutDashboardRevision(ctx, revision); err != nil {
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
		_, err := tx.ReplaceDashboardProjection(ctx, fold.winner, expected)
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

// dashboardLineageFold is the deterministic result of reducing one identity's
// retained revisions.
type dashboardLineageFold struct {
	winner    indexstore.DashboardRecord
	hasWinner bool
	retained  []indexstore.DashboardRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldDashboardLineage reduces the retained revisions of one dashboard
// identity, under exactly the saved-view rules: the canonical root is decided
// by coordinate rather than by arrival, losers are retained and marked, and a
// revision pending its predecessor qualifies the projection rather than
// silently superseding it.
func foldDashboardLineage(revisions []indexstore.DashboardRecord, incoming indexstore.DashboardRecord) dashboardLineageFold {
	byEvent := map[string]indexstore.DashboardRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.DashboardRecord, 0, len(byEvent))
	for _, revision := range byEvent {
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
		if revision.PreviousEventID != "" {
			continue
		}
		if rootCoordinate == "" || revision.Coordinate < rootCoordinate {
			rootCoordinate = revision.Coordinate
		}
	}

	fold := dashboardLineageFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := dashboardRevisionEligibility(revision, byEvent, eligible, rootCoordinate)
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
		canonical, err := indexstore.CanonicalDashboardRecord(qualified)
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
		if requalified, err := indexstore.CanonicalDashboardRecord(fold.winner); err == nil {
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

// dashboardRevisionEligibility reports why a revision cannot be its identity's
// current revision, or "" when it can.
func dashboardRevisionEligibility(revision indexstore.DashboardRecord, all map[string]indexstore.DashboardRecord, eligible map[string]bool, rootCoordinate string) indexstore.ReasonCode {
	if rootCoordinate != "" && revision.Coordinate != rootCoordinate {
		return indexstore.ReasonDashboardIdentityConflict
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
		return indexstore.ReasonDashboardSuccessionInvalid
	}
	if err := protocol.ValidateDashboardRevisionSuccession(predecessor.Dashboard, revision.Dashboard); err != nil {
		// This is also where a successor of a tombstone is refused: deletion is
		// terminal, so an identity cannot be brought back by revising it.
		return indexstore.ReasonDashboardSuccessionInvalid
	}
	return ""
}

// dashboardStanding is the fold reduced to the shared classification every
// entity owner persists.
func dashboardStanding(fold dashboardLineageFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

// selectDashboardIdentity narrows a scope-token listing to one identity and
// drops any stored copy of the incoming revision, so the freshly
// canonicalized record is the one folded.
func selectDashboardIdentity(revisions []indexstore.DashboardRecord, key indexstore.DashboardKey, incoming indexstore.DashboardRecord) []indexstore.DashboardRecord {
	out := make([]indexstore.DashboardRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.Key != key || revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

// rebuildDashboardProjections re-derives every dashboard identity for a
// staging generation from the same retained inputs live ingestion folded, so
// a rebuild reaches the same current revision — including a tombstone —
// rather than copying one.
func (i *Indexer) rebuildDashboardProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.DashboardKey][]indexstore.DashboardRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, payload, err := replayDashboardEntity(input)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		key, err := indexstore.DashboardKeyForCoordinate(payload.DashboardCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalDashboardRecord(indexstore.DashboardRecord{
			Key: key, ProjectionGeneration: generation, Dashboard: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	for _, key := range sortedDashboardKeys(identities) {
		fold := foldDashboardLineage(identities[key], indexstore.DashboardRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutDashboardRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceDashboardProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// replayDashboardEntity decodes one replay input as a dashboard entity, or
// reports that it is not one.
func replayDashboardEntity(input indexstore.ReplayInput) (*protocol.CollaborationEntity, protocol.DashboardV1, error) {
	entity, err := replayCollaborationEntity(input, protocol.EntityDashboard)
	if err != nil || entity == nil {
		return nil, protocol.DashboardV1{}, err
	}
	payload, err := protocol.DecodeDashboard(*entity)
	if err != nil {
		return nil, protocol.DashboardV1{}, err
	}
	return entity, payload, nil
}

func sortedDashboardKeys[T any](values map[indexstore.DashboardKey]T) []indexstore.DashboardKey {
	keys := make([]indexstore.DashboardKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].ScopeToken != keys[b].ScopeToken {
			return keys[a].ScopeToken < keys[b].ScopeToken
		}
		return keys[a].EntityID < keys[b].EntityID
	})
	return keys
}
