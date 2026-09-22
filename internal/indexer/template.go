package indexer

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// templateOwner serializes one logical template identity. The repository gate
// remains the outer boundary, so a generation cannot activate while one
// template is mid-fold.
type templateOwner struct{ mu sync.Mutex }

// processTemplate projects one caller-signed template.
//
// The projection is a fold over every retained authorized revision for the
// identity rather than an incremental edit of the previous row -- the same
// shape a workflow configuration uses, and for the same reason: a revision
// whose declared predecessor has not been observed is retained and left
// pending, and the predecessor's later arrival releases it without any special
// replay path.
//
// Every revision is retained, not just the current winner, and here that is
// load-bearing rather than merely tidy. A task's exact provenance and an intake
// request's form pin both name an event ID; if the revision behind one stopped
// resolving, the only remaining answer would be "whatever this template says
// now", which is exactly the retroactive reinterpretation the pin exists to
// prevent.
func (i *Indexer) processTemplate(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.TemplateV1, attempt uint64) (IngestResult, error) {
	decision := i.decideTemplate(ctx, authorizationEvent(event, source), payload)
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
	if scope != entity.Scope || entity.ID != payload.TemplateID {
		return IngestResult{}, fmt.Errorf("%w: template identity disagrees with its entity", indexstore.ErrIntegrityViolation)
	}
	key := indexstore.TemplateKey{Repository: event.Repository, Scope: scope, TemplateID: payload.TemplateID}
	owner := i.templateOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalTemplateRecord(indexstore.TemplateRecord{
		Key: key, ProjectionGeneration: generation, Template: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.TemplateRecord
	var current indexstore.TemplateRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListTemplateRevisions(ctx, generation, indexstore.TemplateQuery{
			Repository: event.Repository, Scope: scope, TemplateID: payload.TemplateID,
		})
		if e != nil {
			return e
		}
		current, found, e = tx.Template(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	fold := foldTemplateRevisions(append(replaceTemplateRevision(revisions, candidate), candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, templateStanding(fold), receivedAt(source))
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
			if err := tx.PutTemplateRevision(ctx, revision); err != nil {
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
		_, err := tx.ReplaceTemplateProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	// An intake request that pinned this exact revision has been sitting on an
	// unprovable form. Now that the definition exists, refold exactly those --
	// by index lookup, never by scanning the repository.
	if err := i.refoldTemplateDependentIntakes(ctx, generation, event.Repository, event.EventID); err != nil {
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

// refoldTemplateDependentIntakes releases the intake requests waiting on one
// exact form-definition revision.
//
// The lookup is by pinned event ID rather than by scanning, and the direction
// matters: anybody may submit a request, so a per-arrival scan on the intake
// side would be a cost an outsider could inflict at will, while only an
// administrative signer can publish a template.
func (i *Indexer) refoldTemplateDependentIntakes(ctx context.Context, generation, repository, templateEventID string) error {
	var pending []indexstore.IntakeRequestRecord
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		pending, e = tx.ListIntakeRequestRevisionsByFormTemplate(ctx, generation, repository, templateEventID)
		return e
	}); err != nil {
		return err
	}
	coordinates := map[string]struct{}{}
	for _, record := range pending {
		coordinates[record.Coordinate] = struct{}{}
	}
	ordered := make([]string, 0, len(coordinates))
	for coordinate := range coordinates {
		ordered = append(ordered, coordinate)
	}
	sort.Strings(ordered)
	for _, coordinate := range ordered {
		owner := i.intakeOwner(coordinate)
		owner.mu.Lock()
		_, err := i.refoldIntake(ctx, generation, repository, coordinate)
		owner.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// templateFold is the deterministic result of reducing one template's retained
// revisions: which revision is current, which are still waiting for a
// predecessor, and which can never apply.
type templateFold struct {
	winner    indexstore.TemplateRecord
	hasWinner bool
	retained  []indexstore.TemplateRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldTemplateRevisions reduces every retained revision of one template.
//
// Eligibility is lineage: a root revision declares no predecessor, and any
// other revision is eligible only if its declared predecessor is itself
// eligible, supersedes it in replaceable order, and permits the succession. Two
// revisions may legitimately extend the same predecessor -- that is ordinary
// concurrent editing -- and the winner is the one a relay would keep.
func foldTemplateRevisions(revisions []indexstore.TemplateRecord, incoming indexstore.TemplateRecord) templateFold {
	unique := map[string]indexstore.TemplateRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.TemplateRecord, 0, len(unique))
	for _, revision := range unique {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	fold := templateFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := templateEligibility(revision, unique, eligible)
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
		canonical, err := indexstore.CanonicalTemplateRecord(qualified)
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
		if canonical, err := indexstore.CanonicalTemplateRecord(fold.winner); err == nil {
			canonical.RowRevision = fold.winner.RowRevision
			fold.winner = canonical
		}
	}
	return fold
}

// templateEligibility reports why a revision cannot be current, or "" when it
// can.
func templateEligibility(revision indexstore.TemplateRecord, all map[string]indexstore.TemplateRecord, eligible map[string]bool) indexstore.ReasonCode {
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
		return indexstore.ReasonTemplateSuccessionInvalid
	}
	if err := protocol.ValidateTemplateRevisionSuccession(predecessor.Template, revision.Template); err != nil {
		return indexstore.ReasonTemplateSuccessionInvalid
	}
	return ""
}

// templateStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func templateStanding(fold templateFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func templateDisposition(fold templateFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := templateStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// replaceTemplateRevision drops any stored copy of the incoming revision so the
// freshly canonicalized record is the one folded.
func replaceTemplateRevision(revisions []indexstore.TemplateRecord, incoming indexstore.TemplateRecord) []indexstore.TemplateRecord {
	out := make([]indexstore.TemplateRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}
