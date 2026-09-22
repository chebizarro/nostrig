package indexer

import (
	"context"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type customerOwner struct{ mu sync.Mutex }

func (i *Indexer) processCustomer(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.CustomerV1, attempt uint64) (IngestResult, error) {
	decision := i.decideCustomer(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key, err := indexstore.CustomerKeyForCoordinate(payload.CustomerCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntityCustomer {
		return IngestResult{}, errIntegrity("customer identity disagrees with its entity")
	}
	owner := i.customerOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalCustomerRecord(indexstore.CustomerRecord{
		Key: key, ProjectionGeneration: generation, Customer: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.CustomerRecord
	var current indexstore.CustomerRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListCustomerRevisions(ctx, generation, indexstore.CustomerQuery{Repository: key.Repository, Coordinate: payload.CustomerCoordinate, IncludeArchived: true})
		if e != nil {
			return e
		}
		current, found, e = tx.Customer(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	fold := foldCustomerRevisions(append(replaceCustomerRevision(revisions, candidate), candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, customerStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutCustomerRevision(ctx, revision); err != nil {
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
		_, err := tx.ReplaceCustomerProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.refreshRepositoryConversations(ctx, generation, event.Repository); err != nil {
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

type customerFold struct {
	winner    indexstore.CustomerRecord
	hasWinner bool
	retained  []indexstore.CustomerRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

func foldCustomerRevisions(revisions []indexstore.CustomerRecord, incoming indexstore.CustomerRecord) customerFold {
	unique := map[string]indexstore.CustomerRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.CustomerRecord, 0, len(unique))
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
	fold := customerFold{pending: map[string]struct{}{}, rejected: map[string]indexstore.ReasonCode{}}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := customerEligibility(revision, unique, eligible, rootCoordinate)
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
		canonical, err := indexstore.CanonicalCustomerRecord(qualified)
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
		canonical, _ := indexstore.CanonicalCustomerRecord(fold.winner)
		canonical.RowRevision = fold.winner.RowRevision
		fold.winner = canonical
	}
	return fold
}

func customerEligibility(revision indexstore.CustomerRecord, all map[string]indexstore.CustomerRecord, eligible map[string]bool, root string) indexstore.ReasonCode {
	if root != "" && revision.Coordinate != root {
		return indexstore.ReasonCustomerIdentityConflict
	}
	if revision.PreviousEventID == "" {
		return ""
	}
	previous, ok := all[revision.PreviousEventID]
	if !ok || !eligible[previous.EventID] {
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(previous.CreatedAt, previous.EventID, revision.CreatedAt, revision.EventID) {
		return indexstore.ReasonCustomerSuccessionInvalid
	}
	if err := protocol.ValidateCustomerRevisionSuccession(previous.Customer, revision.Customer); err != nil {
		return indexstore.ReasonCustomerSuccessionInvalid
	}
	return ""
}

func replaceCustomerRevision(records []indexstore.CustomerRecord, candidate indexstore.CustomerRecord) []indexstore.CustomerRecord {
	out := make([]indexstore.CustomerRecord, 0, len(records)+1)
	for _, record := range records {
		if record.EventID != candidate.EventID {
			out = append(out, record)
		}
	}
	return out
}

func customerStanding(fold customerFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}
