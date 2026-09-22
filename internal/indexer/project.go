package indexer

import (
	"context"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// projectOwner serializes one logical project identity. The repository gate
// remains the outer boundary, so a generation cannot activate while one project
// is mid-fold.
type projectOwner struct{ mu sync.Mutex }

// processProject projects one caller-signed project, initiative, or milestone.
//
// The projection is a fold over every retained authorized revision for the
// identity rather than an incremental edit of the previous row. That is what
// makes it independent of arrival order: a revision whose declared predecessor
// has not been observed is retained and left pending, and the predecessor's
// later arrival releases it without any special replay path.
func (i *Indexer) processProject(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.ProjectV1, attempt uint64) (IngestResult, error) {
	decision := i.decideProject(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key, err := indexstore.ProjectKeyForCoordinate(payload.ProjectCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != key.EntityType {
		return IngestResult{}, errIntegrity("project identity disagrees with its entity")
	}
	owner := i.projectOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
		Key: key, ProjectionGeneration: generation, Project: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.ProjectRecord
	var current indexstore.ProjectRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListProjectRevisions(ctx, generation, indexstore.ProjectQuery{
			Repository: key.Repository, IncludeArchived: true,
		})
		if e != nil {
			return e
		}
		current, found, e = tx.Project(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	revisions = projectRevisionsForKey(revisions, key)
	fold := foldProjectRevisions(append(replaceProjectRevision(revisions, candidate), candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, projectStanding(fold), receivedAt(source))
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
			if err := tx.PutProjectRevision(ctx, revision); err != nil {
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
		_, err := tx.ReplaceProjectProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	// The entity carries the immutable health seed, so the health fold's
	// effective value can change when the winning revision changes even though
	// no update arrived. Refreshing it here keeps the two rows agreeing.
	if fold.hasWinner {
		if err := i.refreshProjectHealth(ctx, generation, fold.winner.Coordinate, fold.winner.Project.Health); err != nil {
			return IngestResult{}, err
		}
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

// projectFold is the deterministic result of reducing one identity's retained
// revisions: which revision is current, which are waiting for a predecessor,
// and which can never apply.
type projectFold struct {
	winner    indexstore.ProjectRecord
	hasWinner bool
	retained  []indexstore.ProjectRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldProjectRevisions reduces every retained revision of one project identity.
//
// Eligibility is lineage: a root revision declares no predecessor, and any
// other revision is eligible only if its declared predecessor is itself
// eligible, supersedes it in replaceable order, and permits the succession.
// Two revisions may legitimately extend the same predecessor -- that is
// ordinary concurrent editing -- and the winner is the one a relay would keep.
//
// Two roots are different: they are two authors claiming one identity, and only
// one of them can be the project every reference resolves to. The loser is
// retained and marked rather than dropped, because a caller holding the loser's
// coordinate needs to be told its project is not canonical, not told it does
// not exist.
func foldProjectRevisions(revisions []indexstore.ProjectRecord, incoming indexstore.ProjectRecord) projectFold {
	unique := map[string]indexstore.ProjectRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.ProjectRecord, 0, len(unique))
	for _, revision := range unique {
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
	// missing parent it does have.
	rootCoordinate := ""
	for _, revision := range ordered {
		if revision.PreviousEventID != "" {
			continue
		}
		if rootCoordinate == "" || revision.Coordinate < rootCoordinate {
			// Roots are compared by coordinate, not by time: the coordinate is
			// what every task and dependency names, so which root wins must not
			// depend on which one a workspace happened to see first.
			rootCoordinate = revision.Coordinate
		}
	}

	fold := projectFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := projectEligibility(revision, unique, eligible, rootCoordinate)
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
		canonical, err := indexstore.CanonicalProjectRecord(qualified)
		if err != nil {
			// A revision that no longer canonicalizes cannot be projected; it is
			// recorded as rejected rather than silently dropped.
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
		if canonical, err := indexstore.CanonicalProjectRecord(fold.winner); err == nil {
			canonical.RowRevision = fold.winner.RowRevision
			fold.winner = canonical
		}
	}
	return fold
}

// projectEligibility reports why a revision cannot be current, or "" when it
// can.
func projectEligibility(revision indexstore.ProjectRecord, all map[string]indexstore.ProjectRecord, eligible map[string]bool, rootCoordinate string) indexstore.ReasonCode {
	if rootCoordinate != "" && revision.Coordinate != rootCoordinate {
		return indexstore.ReasonProjectIdentityConflict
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
		// A revision that loses replaceable resolution to the revision it
		// claims to replace could never be observed as current.
		return indexstore.ReasonProjectSuccessionInvalid
	}
	if err := protocol.ValidateProjectRevisionSuccession(predecessor.Project, revision.Project); err != nil {
		return indexstore.ReasonProjectSuccessionInvalid
	}
	return ""
}

// projectStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func projectStanding(fold projectFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func projectDisposition(fold projectFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := projectStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// replaceProjectRevision drops any stored copy of the incoming revision so the
// freshly canonicalized record is the one folded.
func replaceProjectRevision(revisions []indexstore.ProjectRecord, incoming indexstore.ProjectRecord) []indexstore.ProjectRecord {
	out := make([]indexstore.ProjectRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

// projectRevisionsForKey narrows a repository-wide revision listing to one
// identity. The store lists by repository because a project's revisions are not
// indexed by a caller-supplied key, and filtering here keeps the fold's input
// exactly the identity it is reducing.
func projectRevisionsForKey(revisions []indexstore.ProjectRecord, key indexstore.ProjectKey) []indexstore.ProjectRecord {
	out := make([]indexstore.ProjectRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.Key == key {
			out = append(out, revision)
		}
	}
	return out
}
