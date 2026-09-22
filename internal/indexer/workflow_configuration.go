package indexer

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// workflowConfigurationOwner serializes one logical workflow scope. The
// repository gate remains the outer boundary, so a generation cannot activate
// while one scope is mid-fold.
type workflowConfigurationOwner struct{ mu sync.Mutex }

// processWorkflowConfiguration projects one caller-signed workflow
// configuration.
//
// The projection is a fold over every retained authorized revision for the
// scope rather than an incremental edit of the previous row. That is what makes
// it independent of arrival order: a revision whose declared predecessor has
// not been observed is retained and left pending, and the predecessor's later
// arrival releases it without any special replay path.
func (i *Indexer) processWorkflowConfiguration(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.WorkflowConfigurationV1, attempt uint64) (IngestResult, error) {
	decision := i.decideWorkflowConfiguration(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	scope, err := payload.Scope()
	if err != nil {
		return IngestResult{}, err
	}
	if scope != entity.Scope {
		return IngestResult{}, fmt.Errorf("%w: workflow configuration scope disagrees with its entity", indexstore.ErrIntegrityViolation)
	}
	owner := i.workflowConfigurationOwner(event.Repository, scope)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	key := indexstore.WorkflowConfigurationKey{Repository: event.Repository, Scope: scope}
	candidate, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key: key, ProjectionGeneration: generation, Configuration: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.WorkflowConfigurationRecord
	var current indexstore.WorkflowConfigurationRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListWorkflowConfigurationRevisions(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: event.Repository, Scope: scope})
		if e != nil {
			return e
		}
		current, found, e = tx.WorkflowConfiguration(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	fold := foldWorkflowRevisions(append(replaceWorkflowRevision(revisions, candidate), candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, workflowStanding(fold), receivedAt(source))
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
			if err := tx.PutWorkflowConfigurationRevision(ctx, revision); err != nil {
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
		_, err := tx.ReplaceWorkflowConfigurationProjection(ctx, fold.winner, expected)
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

// workflowFold is the deterministic result of reducing one scope's retained
// revisions: which revision governs now, which are still waiting for a
// predecessor, and which can never apply.
type workflowFold struct {
	winner    indexstore.WorkflowConfigurationRecord
	hasWinner bool
	retained  []indexstore.WorkflowConfigurationRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldWorkflowRevisions reduces every retained revision of one scope.
//
// Eligibility is lineage: a root revision declares no predecessor, and any
// other revision is eligible only if its declared predecessor is itself
// eligible, supersedes it in replaceable order, and permits the succession.
// Two revisions may legitimately extend the same predecessor — that is ordinary
// concurrent editing — and the winner is the one a relay would keep.
func foldWorkflowRevisions(revisions []indexstore.WorkflowConfigurationRecord, incoming indexstore.WorkflowConfigurationRecord) workflowFold {
	unique := map[string]indexstore.WorkflowConfigurationRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.WorkflowConfigurationRecord, 0, len(unique))
	for _, revision := range unique {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	fold := workflowFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := workflowEligibility(revision, unique, eligible)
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
		canonical, err := indexstore.CanonicalWorkflowConfigurationRecord(qualified)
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
		if canonical, err := indexstore.CanonicalWorkflowConfigurationRecord(fold.winner); err == nil {
			canonical.RowRevision = fold.winner.RowRevision
			fold.winner = canonical
		}
	}
	return fold
}

// workflowEligibility reports why a revision cannot govern, or "" when it can.
func workflowEligibility(revision indexstore.WorkflowConfigurationRecord, all map[string]indexstore.WorkflowConfigurationRecord, eligible map[string]bool) indexstore.ReasonCode {
	if revision.PreviousEventID == "" {
		return ""
	}
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		// The predecessor itself is pending or rejected; a successor cannot be
		// more settled than the revision it claims to replace.
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		// A revision that loses replaceable resolution to the revision it
		// claims to replace could never be observed as current.
		return indexstore.ReasonWorkflowSuccessionInvalid
	}
	if err := protocol.ValidateWorkflowRevisionSuccession(predecessor.Configuration, revision.Configuration); err != nil {
		return indexstore.ReasonWorkflowSuccessionInvalid
	}
	return ""
}

// workflowStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func workflowStanding(fold workflowFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func workflowDisposition(fold workflowFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := workflowStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// replaceWorkflowRevision drops any stored copy of the incoming revision so the
// freshly canonicalized record is the one folded.
func replaceWorkflowRevision(revisions []indexstore.WorkflowConfigurationRecord, incoming indexstore.WorkflowConfigurationRecord) []indexstore.WorkflowConfigurationRecord {
	out := make([]indexstore.WorkflowConfigurationRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}
