package indexer

import (
	"context"
	"fmt"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// projectHealthOwner serializes one project's health stream.
type projectHealthOwner struct{ mu sync.Mutex }

// processProjectHealth records one signed health update and refolds the
// project's whole stream.
//
// Refolding the retained set rather than editing the previous winner is what
// makes the result independent of arrival order: an update that arrives after a
// descendant is placed causally, not appended.
func (i *Indexer) processProjectHealth(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.ProjectHealthAppendV1, attempt uint64) (IngestResult, error) {
	decision := i.decideProjectHealth(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	owner := i.projectHealthOwner(event.Repository, payload.Project)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalProjectHealthRecord(indexstore.ProjectHealthRecord{
		Repository: event.Repository, ProjectionGeneration: generation, EventID: event.EventID,
		Project: payload.Project, ProjectEventID: payload.ProjectEventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt, Health: payload.Health,
		Narrative: payload.Narrative, Parents: operation.Parents,
		PreviousFrontierDigest:          payload.PreviousFrontierDigest,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var retained []indexstore.ProjectHealthRecord
	var current indexstore.ProjectHealthProjectionRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		retained, e = tx.ListProjectHealthUpdates(ctx, generation, indexstore.ProjectHealthQuery{
			Repository: event.Repository, Project: payload.Project,
		})
		if e != nil {
			return e
		}
		current, found, e = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{
			Repository: event.Repository, Project: payload.Project,
		}, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	seed, err := i.projectHealthSeed(ctx, generation, payload.Project)
	if err != nil {
		return IngestResult{}, err
	}
	fold := project.FoldHealth(healthUpdates(replaceHealthRecord(retained, candidate), candidate), seed)
	// The arriving event is classified explicitly rather than left to the
	// fold's retained set, because this family reports an update it never saw
	// as rejected and a missing entry must not read as applied.
	standing := projectHealthStanding(fold).withStanding(event.EventID, healthEventStanding(fold, event.EventID))
	class, err := i.classifyIngest(ctx, generation, event, standing, receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		if err := writeProjectHealthFold(ctx, tx, event.Repository, generation, payload.Project,
			replaceHealthRecord(retained, candidate), candidate, fold, current, found); err != nil {
			return err
		}
		if disposition == indexstore.DispositionApplied {
			return recordNotificationSource(ctx, tx, generation, event, operation)
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason,
	}, nil
}

// refreshProjectHealth re-derives one project's folded health against a new
// seed. It runs after a project revision wins, because the seed lives in the
// entity and the effective health falls back to it while no update applies.
func (i *Indexer) refreshProjectHealth(ctx context.Context, generation, coordinate string, seed protocol.ProjectHealth) error {
	repository, err := protocol.ProjectCoordinateRepository(coordinate)
	if err != nil {
		return err
	}
	owner := i.projectHealthOwner(repository, coordinate)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	var retained []indexstore.ProjectHealthRecord
	var current indexstore.ProjectHealthProjectionRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		retained, e = tx.ListProjectHealthUpdates(ctx, generation, indexstore.ProjectHealthQuery{
			Repository: repository, Project: coordinate,
		})
		if e != nil {
			return e
		}
		current, found, e = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		return e
	}); err != nil {
		return err
	}
	if len(retained) == 0 && !found {
		// Nothing to fold and nothing recorded. Writing a row here would claim
		// a health history for a project that has none.
		return nil
	}
	fold := project.FoldHealth(healthUpdates(retained, indexstore.ProjectHealthRecord{}), seed)
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return writeProjectHealthFold(ctx, tx, repository, generation, coordinate, retained, indexstore.ProjectHealthRecord{}, fold, current, found)
	})
}

// writeProjectHealthFold commits one fold: every retained update with the
// disposition this fold gave it, and the folded projection row.
func writeProjectHealthFold(ctx context.Context, tx indexstore.WriteTx, repository, generation, coordinate string,
	retained []indexstore.ProjectHealthRecord, incoming indexstore.ProjectHealthRecord, fold project.HealthFold,
	current indexstore.ProjectHealthProjectionRecord, found bool) error {
	all := append([]indexstore.ProjectHealthRecord(nil), retained...)
	if incoming.EventID != "" {
		all = append(all, incoming)
	}
	for _, record := range all {
		qualified := record
		switch fold.Disposition(record.EventID) {
		case project.HealthApplied:
			qualified.Disposition = indexstore.DispositionApplied
			qualified.Completeness = indexstore.CompletenessComplete
			qualified.Reason = ""
		case project.HealthPending:
			qualified.Disposition = indexstore.DispositionPendingParent
			qualified.Completeness = indexstore.CompletenessPendingParents
			qualified.Reason = indexstore.ReasonMissingParent
		default:
			qualified.Disposition = indexstore.DispositionRejectedMaterializer
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = fold.Reasons[record.EventID]
		}
		canonical, err := indexstore.CanonicalProjectHealthRecord(qualified)
		if err != nil {
			return err
		}
		if err := tx.PutProjectHealthUpdate(ctx, canonical); err != nil {
			return err
		}
	}

	projection := indexstore.ProjectHealthProjectionRecord{
		Key:                  indexstore.ProjectHealthKey{Repository: repository, Project: coordinate},
		ProjectionGeneration: generation,
		Seed:                 fold.Projection.Seed, Health: fold.Projection.Health,
		CurrentEventID: fold.Projection.CurrentEventID,
		Frontier:       fold.Projection.Frontier, History: fold.Projection.History,
		Completeness: indexstore.CompletenessComplete,
	}
	for eventID, disposition := range fold.Dispositions {
		switch disposition {
		case project.HealthApplied:
			projection.AppliedEventIDs = append(projection.AppliedEventIDs, eventID)
		case project.HealthPending:
			projection.PendingEventIDs = append(projection.PendingEventIDs, eventID)
		default:
			projection.RejectedEventIDs = append(projection.RejectedEventIDs, eventID)
		}
	}
	if !fold.Projection.Complete {
		projection.Completeness = indexstore.CompletenessPendingParents
		projection.Reason = fold.Projection.Reason
	}
	canonical, err := indexstore.CanonicalProjectHealthProjectionRecord(projection)
	if err != nil {
		return err
	}
	expected := uint64(0)
	if found {
		if current.ProjectionDigest == canonical.ProjectionDigest {
			return nil
		}
		expected = current.RowRevision
	}
	_, err = tx.ReplaceProjectHealthProjection(ctx, canonical, expected)
	return err
}

// projectHealthSeed reads the immutable initial health of the current project
// revision. A project this workspace has not projected yet has no seed, and the
// fold falls back to on-track only after the entity arrives; until then the row
// is written with whatever seed the entity later supplies.
func (i *Indexer) projectHealthSeed(ctx context.Context, generation, coordinate string) (protocol.ProjectHealth, error) {
	key, err := indexstore.ProjectKeyForCoordinate(coordinate)
	if err != nil {
		return "", err
	}
	var record indexstore.ProjectRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.Project(ctx, key, generation)
		return e
	}); err != nil {
		return "", err
	}
	if !found || record.Coordinate != coordinate {
		// The entity has not been observed, so there is no signed seed. Health
		// updates still reduce among themselves; the seed only decides the
		// effective value when no update has applied, and that case is
		// unreachable here because at least this update exists.
		return protocol.ProjectHealthOnTrack, nil
	}
	return record.Project.Health, nil
}

// projectHealthStanding is the health fold reduced to the shared classification.
//
// The health family speaks its own outcome vocabulary because the fold is
// runnable by a client with no index at all, so each outcome is translated
// rather than shared -- but the result is the same shape every other owner
// persists, which is what makes an update released by a late parent get its
// recorded disposition corrected here too.
func projectHealthStanding(fold project.HealthFold) foldStanding {
	standing := foldStanding{}
	for eventID := range fold.Dispositions {
		standing = standing.withStanding(eventID, healthEventStanding(fold, eventID))
	}
	return standing
}

func healthEventStanding(fold project.HealthFold, eventID string) eventStanding {
	switch fold.Disposition(eventID) {
	case project.HealthApplied:
		return eventStanding{disposition: indexstore.DispositionApplied}
	case project.HealthPending:
		return eventStanding{disposition: indexstore.DispositionPendingParent, reason: indexstore.ReasonMissingParent}
	default:
		return eventStanding{disposition: indexstore.DispositionRejectedMaterializer, reason: fold.Reasons[eventID]}
	}
}

func projectHealthDisposition(fold project.HealthFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := healthEventStanding(fold, eventID)
	return standing.disposition, standing.status(), standing.reason
}

// healthUpdates converts retained rows into fold inputs.
func healthUpdates(retained []indexstore.ProjectHealthRecord, incoming indexstore.ProjectHealthRecord) []project.HealthUpdate {
	all := append([]indexstore.ProjectHealthRecord(nil), retained...)
	if incoming.EventID != "" {
		all = append(all, incoming)
	}
	out := make([]project.HealthUpdate, 0, len(all))
	for _, record := range all {
		out = append(out, project.HealthUpdate{
			EventID: record.EventID, Author: record.Author, CreatedAt: record.CreatedAt,
			Health: record.Health, Narrative: record.Narrative,
			Parents: append([]string(nil), record.Parents...), ProjectEventID: record.ProjectEventID,
		})
	}
	return out
}

// replaceHealthRecord drops any stored copy of the incoming update so the
// freshly canonicalized record is the one folded.
func replaceHealthRecord(retained []indexstore.ProjectHealthRecord, incoming indexstore.ProjectHealthRecord) []indexstore.ProjectHealthRecord {
	out := make([]indexstore.ProjectHealthRecord, 0, len(retained))
	for _, record := range retained {
		if record.EventID == incoming.EventID {
			continue
		}
		out = append(out, record)
	}
	return out
}

func errIntegrity(message string) error {
	return fmt.Errorf("%w: %s", indexstore.ErrIntegrityViolation, message)
}
