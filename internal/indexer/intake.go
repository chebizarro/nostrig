package indexer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
)

// intakeOwner serializes one intake coordinate: its request revisions and its
// triage stream converge together, because a decision's pin resolves against
// those revisions and a new revision can release a pending decision.
type intakeOwner struct{ mu sync.Mutex }

// intakeConfigurationOwner serializes one repository's configuration.
type intakeConfigurationOwner struct{ mu sync.Mutex }

func (i *Indexer) intakeOwner(coordinate string) *intakeOwner {
	value, _ := i.intakes.LoadOrStore(coordinate, &intakeOwner{})
	return value.(*intakeOwner)
}

func (i *Indexer) intakeConfigurationOwner(repository string) *intakeConfigurationOwner {
	value, _ := i.intakeConfigurations.LoadOrStore(repository, &intakeConfigurationOwner{})
	return value.(*intakeConfigurationOwner)
}

// processIntakeRequest projects one submitter-signed intake request.
//
// This is the one family whose author may be a complete outsider, so nothing
// here consults a writer list. What decides whether the request enters ordinary
// triage is the derived admission in the fold, not this function -- and a
// request that fails it is projected as quarantined rather than refused, because
// a quarantine a triager cannot list is just a deletion with better manners.
func (i *Indexer) processIntakeRequest(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.IntakeRequestV1, attempt uint64) (IngestResult, error) {
	decision := i.decideIntakeRequest(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	coordinate, err := protocol.IntakeRequestCoordinate(event.PubKey, payload.Repository, payload.IntakeID)
	if err != nil {
		return IngestResult{}, err
	}
	if payload.Repository != event.Repository || entity.Type != protocol.EntityIntake {
		return IngestResult{}, errIntegrity("intake request identity disagrees with its entity")
	}
	if entity.Scope != payload.Repository || entity.ID != payload.IntakeID {
		return IngestResult{}, errIntegrity("intake request entity identity disagrees with its payload")
	}
	owner := i.intakeOwner(coordinate)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	nonceTargets, err := intakeNonceTargets(source)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
		ProjectionGeneration: generation, Request: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		HasProofOfWork:                  len(nonceTargets) == 1,
		DeclaredDifficultyBits:          firstOrZero(nonceTargets),
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutIntakeRequestRevision(ctx, candidate); err != nil {
			return err
		}
		// Retaining the revision and folding it are two transactions, so the
		// window between them is declared rather than assumed away.
		return tx.OpenGap(ctx, intakeGap(coordinate, "refold", event.Repository, source,
			indexstore.ReasonProjectionUnavailable, "a retained intake revision has not been folded yet"))
	}); err != nil {
		return IngestResult{}, err
	}
	fold, err := i.refoldIntake(ctx, generation, event.Repository, coordinate)
	if err != nil {
		return IngestResult{}, err
	}
	// A revision arriving can release decisions about *other* intakes: one that
	// pinned this exact event, and one that merges into this coordinate. Only
	// refolding this coordinate would leave those pending forever, waiting for
	// evidence that has in fact arrived.
	if err := i.refoldIntakeDependents(ctx, generation, event.Repository, coordinate, event.EventID); err != nil {
		return IngestResult{}, err
	}
	if err := i.refreshRepositoryConversations(ctx, generation, event.Repository); err != nil {
		return IngestResult{}, err
	}
	// Closed only now: the arrival's work includes the dependents it released,
	// and a gap closed before them would report settled a projection that is
	// still missing part of what this revision implies.
	if err := errors.Join(
		i.closeGap(ctx, intakeGapID(coordinate, "refold")),
		i.closeGap(ctx, eventGapID(event.EventID, "authorization")),
	); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: indexstore.DispositionApplied, ProjectionRevision: fold.ProjectionDigest,
	}, nil
}

// refoldIntakeDependents refolds the intakes whose decisions named an arriving
// revision, by exact reference rather than by scanning the repository.
//
// The two references that matter are the subject pin and the merge survivor.
// Both are indexed, so this costs a lookup rather than a sweep -- which matters
// because anybody may submit, and a per-arrival repository scan would let an
// outsider make every later submission more expensive than the last.
func (i *Indexer) refoldIntakeDependents(ctx context.Context, generation, repository, coordinate, eventID string) error {
	dependents := map[string]struct{}{}
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		all, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
			Repository: repository, MergedInto: coordinate,
		})
		if err != nil {
			return err
		}
		byPin, err := tx.ListIntakeDecisionsByPin(ctx, generation, repository, eventID)
		if err != nil {
			return err
		}
		for _, record := range append(all, byPin...) {
			if record.Intake == coordinate {
				continue
			}
			dependents[record.Intake] = struct{}{}
		}
		return nil
	}); err != nil {
		return err
	}
	ordered := make([]string, 0, len(dependents))
	for dependent := range dependents {
		ordered = append(ordered, dependent)
	}
	sort.Strings(ordered)
	for _, dependent := range ordered {
		owner := i.intakeOwner(dependent)
		owner.mu.Lock()
		_, err := i.refoldIntake(ctx, generation, repository, dependent)
		owner.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// processIntakeConfiguration projects one owner-signed intake configuration.
//
// Every revision is retained, not just the current one: a request pins the exact
// revision it read its window from, so a deadline has to stay answerable after
// the owner has changed it.
func (i *Indexer) processIntakeConfiguration(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.IntakeConfigurationV1, attempt uint64) (IngestResult, error) {
	decision := i.decideIntakeConfiguration(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	if payload.Repository != event.Repository || entity.Type != protocol.EntityIntakeConfiguration {
		return IngestResult{}, errIntegrity("intake configuration identity disagrees with its entity")
	}
	if entity.Scope != payload.Repository || entity.ID != protocol.IntakeConfigurationEntityID {
		return IngestResult{}, errIntegrity("intake configuration entity identity disagrees with its payload")
	}
	owner := i.intakeConfigurationOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalIntakeConfigurationRecord(indexstore.IntakeConfigurationRecord{
		ProjectionGeneration: generation, Configuration: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.IntakeConfigurationRecord
	var existing indexstore.IntakeConfigurationRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListIntakeConfigurationRevisions(ctx, generation, indexstore.IntakeConfigurationQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		existing, found, e = tx.IntakeConfiguration(ctx, event.Repository, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	winner := selectIntakeConfigurationWinner(revisions, candidate)

	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutIntakeConfigurationRevision(ctx, candidate); err != nil {
			return err
		}
		// The configuration is an input to every fold in the repository, so the
		// work this revision implies is repository-wide and is declared as one
		// question until the whole sweep has run.
		if err := tx.OpenGap(ctx, intakeGap(event.Repository, "refresh", event.Repository, source,
			indexstore.ReasonProjectionUnavailable, "a retained intake configuration has not been swept yet")); err != nil {
			return err
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceIntakeConfigurationProjection(ctx, winner, expected)
		return err
	}); err != nil {
		return IngestResult{}, err
	}
	// A configuration arriving can release intakes whose pinned window was
	// unresolved, so every intake in the repository is refolded rather than
	// left holding a deadline nobody could compute.
	if err := i.refreshRepositoryIntakes(ctx, generation, event.Repository); err != nil {
		return IngestResult{}, err
	}
	if err := errors.Join(
		i.closeGap(ctx, intakeGapID(event.Repository, "refresh")),
		i.closeGap(ctx, eventGapID(event.EventID, "authorization")),
	); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest,
	}, nil
}

// processTriageDecision records one signed triage operation and refolds the
// intake it decided.
func (i *Indexer) processTriageDecision(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.IntakeDecisionV1, attempt uint64) (IngestResult, error) {
	decision := i.decideTriageDecision(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	repository, err := protocol.IntakeCoordinateRepository(payload.Intake)
	if err != nil {
		return IngestResult{}, err
	}
	if repository != event.Repository {
		return IngestResult{}, errIntegrity("triage decision repository disagrees with its subject")
	}
	owner := i.intakeOwner(payload.Intake)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalIntakeDecisionRecord(indexstore.IntakeDecisionRecord{
		ProjectionGeneration: generation, EventID: event.EventID, Op: operation.Op,
		Decision: payload, Author: event.PubKey, CreatedAt: event.CreatedAt,
		Parents: operation.Parents, Policy: operation.Policy, PolicyEventID: operation.PolicyEventID,
		Grant:                           operation.Grant,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutIntakeDecision(ctx, candidate); err != nil {
			return err
		}
		return tx.OpenGap(ctx, intakeGap(payload.Intake, "refold", event.Repository, source,
			indexstore.ReasonProjectionUnavailable, "a retained triage decision has not been folded yet"))
	}); err != nil {
		return IngestResult{}, err
	}
	// The decision could only be stored before the fold that judges it ran, so
	// the provisional classification written above is corrected by the refold --
	// for this decision and for every sibling decision this one released or
	// invalidated.
	record, standing, err := i.refoldIntakeWithFold(ctx, generation, repository, payload.Intake)
	if err != nil {
		return IngestResult{}, err
	}
	incoming := standing.of(event.EventID)
	disposition, reason := incoming.disposition, incoming.reason
	status := incoming.status()
	gapErr := i.closeGap(ctx, intakeGapID(payload.Intake, "refold"))
	if incoming.settled() {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(event.EventID, "authorization")))
	}
	if gapErr != nil {
		return IngestResult{}, gapErr
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: record.ProjectionDigest,
	}, nil
}

// refoldIntake reduces one intake coordinate against the retained corpus and
// the policy snapshot this generation resolved.
//
// Refolding the whole retained set rather than editing the previous row is what
// makes the result independent of arrival order: a decision that arrives after
// a descendant is placed causally, and a revision that arrives after a decision
// releases it, with no special replay path for either.
func (i *Indexer) refoldIntake(ctx context.Context, generation, repository, coordinate string) (indexstore.IntakeTriageRecord, error) {
	record, _, err := i.refoldIntakeWithFold(ctx, generation, repository, coordinate)
	return record, err
}

func (i *Indexer) refoldIntakeWithFold(ctx context.Context, generation, repository, coordinate string) (indexstore.IntakeTriageRecord, foldStanding, error) {
	snapshot, snapshotFound, err := i.intakePolicySnapshot(ctx, generation, repository)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	sources, err := i.intakeFoldInput(ctx, generation, repository, coordinate, snapshot, snapshotFound)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	fold := intake.FoldIntake(sources.input)
	conformance, err := i.intakeFormConformance(ctx, generation, repository, sources, fold)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	// The fold sees only the decisions this workspace stored, so a parent it was
	// refused is indistinguishable from one nobody has published. The index does
	// hold that evidence, and applying it here -- on the one path live ingest and
	// rebuild both take -- is what keeps the two producing the same row.
	standing := refineIntakeStanding(intakeDecisionStanding(fold), sources.ancestry)
	record, err := intakeTriageRecord(generation, coordinate, snapshot, snapshotFound, fold, conformance, standing)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := writeIntakeDecisionDispositions(ctx, tx, sources.stored, standing); err != nil {
			return err
		}
		expected := uint64(0)
		if sources.found {
			if sources.existing.ProjectionDigest == record.ProjectionDigest {
				return nil
			}
			expected = sources.existing.RowRevision
		}
		_, err := tx.ReplaceIntakeTriageProjection(ctx, record, expected)
		return err
	})
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	// Every refold reclassifies, not only the ones an arrival triggered: a
	// dependent coordinate released by a revision that named it, or a whole
	// repository re-derived after a policy change, must leave the recorded
	// dispositions agreeing with the rows it just rewrote.
	records, err := i.persistFoldStandings(ctx, generation, standing, i.now())
	if err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	if err := i.closeStandingGaps(ctx, records); err != nil {
		return indexstore.IntakeTriageRecord{}, foldStanding{}, err
	}
	return record, standing, nil
}

// intakeAncestry is what the index knows about decision parents the fold could
// only see as absent.
//
// A triage stream is a DAG of signed operations, and the fold walks it using
// the decisions this workspace retained. A parent that authorization refused is
// never retained, so from inside the fold it looks exactly like a parent that
// has not been published yet -- and the child waits for evidence that will
// never come. The refusal is index-held evidence, so the index is where the
// two cases are told apart.
type intakeAncestry struct {
	// refused names a parent this workspace saw and settled against, with the
	// reason it settled. Nothing further can make such a parent apply.
	refused map[string]indexstore.ReasonCode
	// unsettled names a parent this workspace saw but could not decide. It is
	// still a wait, but a wait on authorization rather than on discovery.
	unsettled map[string]indexstore.ReasonCode
	// parents maps each retained decision onto the parents it declared.
	parents map[string][]string
}

// refineIntakeStanding applies index-held authorization evidence to a fold's
// classification of one intake's decisions.
//
// Only a decision the fold left waiting for a parent is reconsidered: a fold
// that already applied or already refused a decision reached that verdict from
// evidence this step does not have. A parent that was refused makes its whole
// descendancy unreachable, so the refusal propagates to a fixpoint exactly as
// the fold propagates its own.
func refineIntakeStanding(standing foldStanding, ancestry intakeAncestry) foldStanding {
	if len(ancestry.refused) == 0 && len(ancestry.unsettled) == 0 {
		return standing
	}
	refused := map[string]struct{}{}
	for eventID := range ancestry.refused {
		refused[eventID] = struct{}{}
	}
	for changed := true; changed; {
		changed = false
		for _, eventID := range standing.order {
			if _, already := refused[eventID]; already {
				continue
			}
			current := standing.of(eventID)
			if current.disposition != indexstore.DispositionPendingParent {
				continue
			}
			for _, parent := range ancestry.parents[eventID] {
				if _, isRefused := refused[parent]; !isRefused {
					continue
				}
				refused[eventID] = struct{}{}
				standing = standing.withStanding(eventID, eventStanding{
					disposition: indexstore.DispositionRejectedMaterializer,
					reason:      indexstore.ReasonCode(intake.ReasonIntakeInvalidAncestry),
				})
				changed = true
				break
			}
		}
	}
	// A parent whose authorization this workspace could not settle leaves its
	// children waiting, but the wait is reported for what it is. Telling a
	// triager "missing parent" when the parent is in hand and unresolved sends
	// them looking for an event nobody is withholding.
	for _, eventID := range standing.order {
		if standing.of(eventID).disposition != indexstore.DispositionPendingParent {
			continue
		}
		for _, parent := range ancestry.parents[eventID] {
			reason, isUnsettled := ancestry.unsettled[parent]
			if !isUnsettled {
				continue
			}
			standing = standing.withStanding(eventID, eventStanding{
				disposition: indexstore.DispositionPendingParent, reason: reason,
			})
			break
		}
	}
	return standing
}

// intakeFoldInput gathers everything one fold needs from the store, and nothing
// else. The fold itself reaches for nothing.
func (i *Indexer) intakeFoldInput(ctx context.Context, generation, repository, coordinate string, snapshot indexstore.IntakePolicySnapshot, snapshotFound bool) (intakeFoldSources, error) {
	sources := intakeFoldSources{
		input: intake.Input{
			Coordinate:          coordinate,
			Policy:              snapshot.Applied(),
			PolicyResolved:      snapshotFound,
			KnownRevisions:      map[string]intake.KnownRevision{},
			KnownDecisionIntake: map[string]string{},
		},
		stored: map[string]indexstore.IntakeDecisionRecord{},
		ancestry: intakeAncestry{
			refused:   map[string]indexstore.ReasonCode{},
			unsettled: map[string]indexstore.ReasonCode{},
			parents:   map[string][]string{},
		},
	}
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		return intakeFoldSources{}, err
	}
	err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		// Only this coordinate's revisions and decisions are loaded. Scanning
		// the whole repository per event would make an open submission surface
		// quadratic in the number of retained requests -- and since anybody may
		// submit, that is a cost an outsider can inflict on purpose.
		revisions, e := tx.ListIntakeRequestRevisions(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: repository, Coordinate: coordinate, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if e != nil {
			return e
		}
		for _, revision := range revisions {
			sources.input.KnownRevisions[revision.EventID] = intake.KnownRevision{
				Coordinate: revision.Coordinate, CreatedAt: revision.CreatedAt, Request: revision.Request,
			}
			sources.input.Revisions = append(sources.input.Revisions, intake.RequestRevision{
				EventID: revision.EventID, Author: revision.Author, CreatedAt: revision.CreatedAt,
				Coordinate: revision.Coordinate, Request: revision.Request, Evidence: revision.Evidence(),
			})
		}
		decisions, e := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
			Repository: repository, Intake: coordinate,
		})
		if e != nil {
			return e
		}
		referencedRevisions := map[string]struct{}{}
		referencedDecisions := map[string]struct{}{}
		for _, record := range decisions {
			sources.stored[record.EventID] = record
			sources.ancestry.parents[record.EventID] = record.Parents
			sources.input.KnownDecisionIntake[record.EventID] = record.Intake
			sources.input.Decisions = append(sources.input.Decisions, intake.Decision{
				EventID: record.EventID, Author: record.Author, CreatedAt: record.CreatedAt,
				Op: record.Op, Parents: record.Parents, Payload: record.Decision,
			})
			referencedRevisions[record.IntakeEventID] = struct{}{}
			if target := record.Decision.MergeTarget; target != nil && target.Type == protocol.IntakeMergeIntoIntake {
				referencedRevisions[target.IntakeEventID] = struct{}{}
			}
			for _, parent := range record.Parents {
				referencedDecisions[parent] = struct{}{}
			}
		}
		// Only the revisions and parents these decisions actually name are
		// resolved, and only so a pin or a parent that belongs to somebody
		// else's intake can be told apart from one nobody has seen: the first
		// is a refusal, the second is a wait.
		for eventID := range referencedRevisions {
			if eventID == "" {
				continue
			}
			if _, ok := sources.input.KnownRevisions[eventID]; ok {
				continue
			}
			record, found, e := tx.IntakeRequestRevision(ctx, repository, generation, eventID)
			if e != nil {
				return e
			}
			if !found {
				continue
			}
			sources.input.KnownRevisions[eventID] = intake.KnownRevision{
				Coordinate: record.Coordinate, CreatedAt: record.CreatedAt, Request: record.Request,
			}
		}
		for eventID := range referencedDecisions {
			if eventID == "" {
				continue
			}
			if _, ok := sources.input.KnownDecisionIntake[eventID]; ok {
				continue
			}
			parents, e := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
				Repository: repository, EventID: eventID,
			})
			if e != nil {
				return e
			}
			for _, parent := range parents {
				sources.input.KnownDecisionIntake[parent.EventID] = parent.Intake
			}
			if _, resolved := sources.input.KnownDecisionIntake[eventID]; resolved {
				continue
			}
			// The parent is not a retained decision. Either nobody has
			// published it, or this workspace saw it and did not admit it --
			// and only the durable authorization evidence can say which.
			if e := classifyUnretainedParent(ctx, tx, eventID, sources.ancestry); e != nil {
				return e
			}
		}
		sources.existing, sources.found, e = tx.IntakeTriage(ctx, key, generation)
		return e
	})
	if err != nil {
		return intakeFoldSources{}, err
	}
	if err := i.resolveIntakeConfiguration(ctx, generation, repository, &sources.input); err != nil {
		return intakeFoldSources{}, err
	}
	return sources, nil
}

// intakeFoldSources is everything one fold reads, plus the stored decision rows
// it must update rather than rewrite.
type intakeFoldSources struct {
	input    intake.Input
	stored   map[string]indexstore.IntakeDecisionRecord
	ancestry intakeAncestry
	existing indexstore.IntakeTriageRecord
	found    bool
}

// classifyUnretainedParent records what the index knows about a declared parent
// that is not a retained decision.
//
// An event nobody has published is left alone: waiting is the right answer and
// discovery is the repair. An event this workspace verified and then refused is
// recorded as refused, because no amount of further discovery will make it
// apply. An event whose authorization could not be settled is recorded as
// unsettled, because it may yet apply once policy can be reached.
func classifyUnretainedParent(ctx context.Context, tx indexstore.ReadTx, eventID string, ancestry intakeAncestry) error {
	if _, found, err := tx.ValidEvent(ctx, eventID); err != nil || !found {
		return err
	}
	evidence, err := tx.AuthorizationEvidence(ctx, eventID)
	if err != nil {
		return err
	}
	for _, candidate := range evidence {
		if !candidate.Effective {
			continue
		}
		switch candidate.Resolution {
		case indexstore.AuthorizationDenied:
			ancestry.refused[eventID] = indexstore.ReasonAuthorizationDenied
			return nil
		case indexstore.AuthorizationAllowed:
			// Allowed, verified, and still not a retained decision on any
			// intake: the parent is some other kind of event, so it can never
			// take part in this stream.
			ancestry.refused[eventID] = indexstore.ReasonCode(intake.ReasonIntakeForeignParent)
			return nil
		}
	}
	ancestry.unsettled[eventID] = indexstore.ReasonAuthorizationUnresolved
	return nil
}

// resolveIntakeConfiguration loads the exact configuration revision the current
// request pinned. It never falls back to the current one: a window resolved
// through a replaceable coordinate would let a later revision change a deadline
// an existing request is judged against.
func (i *Indexer) resolveIntakeConfiguration(ctx context.Context, generation, repository string, input *intake.Input) error {
	pinned := ""
	var latest intake.RequestRevision
	// Deliberately NOT the NIP-01 replaceable tie-break (replaceableEntityWins):
	// these are append-only intake request revisions, not mutually replaceable
	// entity revisions, so equal-created_at ties break on the HIGHEST event id.
	// The rule only has to be self-consistent here; leave it as-is.
	for _, revision := range input.Revisions {
		if latest.EventID == "" || revision.CreatedAt > latest.CreatedAt ||
			(revision.CreatedAt == latest.CreatedAt && revision.EventID > latest.EventID) {
			latest = revision
		}
	}
	if latest.EventID != "" {
		pinned = latest.Request.ConfigurationEventID
	}
	if pinned == "" {
		return nil
	}
	return i.store.View(ctx, func(tx indexstore.ReadTx) error {
		record, found, err := tx.IntakeConfigurationRevision(ctx, repository, generation, pinned)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		input.Configuration = record.Configuration
		input.ConfigurationEventID = record.EventID
		input.ConfigurationResolved = true
		return nil
	})
}

// refreshRepositoryIntakes refolds every intake in one repository.
//
// It runs when the policy snapshot or the configuration changes, because both
// are inputs to every fold in the repository. It refolds rather than patching
// the disposition column: an applied `triage/admission-set` overrides the
// baseline, accepting implies admission, and a read-modify-write of one column
// would lose a concurrent decision and silently disagree with a rebuild.
func (i *Indexer) refreshRepositoryIntakes(ctx context.Context, generation, repository string) error {
	var coordinates []string
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		revisions, err := tx.ListIntakeRequestRevisions(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if err != nil {
			return err
		}
		seen := map[string]struct{}{}
		for _, revision := range revisions {
			if _, ok := seen[revision.Coordinate]; ok {
				continue
			}
			seen[revision.Coordinate] = struct{}{}
			coordinates = append(coordinates, revision.Coordinate)
		}
		decisions, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range decisions {
			if _, ok := seen[record.Intake]; ok {
				continue
			}
			seen[record.Intake] = struct{}{}
			coordinates = append(coordinates, record.Intake)
		}
		return nil
	}); err != nil {
		return err
	}
	sort.Strings(coordinates)
	for _, coordinate := range coordinates {
		owner := i.intakeOwner(coordinate)
		owner.mu.Lock()
		_, err := i.refoldIntake(ctx, generation, repository, coordinate)
		owner.mu.Unlock()
		if err != nil {
			return err
		}
		// A sweep is also the repair: a coordinate whose fold never ran, because
		// a process stopped between retaining its input and deriving from it,
		// has just been derived, so its declared gap is answered.
		if err := i.closeGap(ctx, intakeGapID(coordinate, "refold")); err != nil {
			return err
		}
	}
	return nil
}

// RefreshIntakeAdmission installs the policy revision now in force for a
// repository and re-derives every intake against it.
//
// Admission is a conclusion about current policy rather than a mark burned into
// a submission, so closing intake re-quarantines existing requests and
// reopening it re-admits them. The snapshot is installed once and then held
// immutable for the whole pass, so a policy change halfway through cannot leave
// one repository holding two answers.
func (i *Indexer) RefreshIntakeAdmission(ctx context.Context, repository string) error {
	generation, release, err := i.beginExclusiveRepositoryRound(ctx, repository)
	if err != nil {
		return err
	}
	defer release()
	// The snapshot moves in one transaction and the rows that were derived
	// against the old one move in many, so a process that stops partway leaves
	// a repository whose intakes were judged under two policy revisions. The
	// mixed epoch is attributable -- every row records the exact policy it was
	// derived against -- but attributable is not the same as reported, so the
	// window is declared for as long as it is open.
	if err := i.openIntakeEpochGap(ctx, repository); err != nil {
		return err
	}
	if err := i.installIntakePolicySnapshot(ctx, generation, repository); err != nil {
		// Nothing moved, so nothing is in flight and the declaration is
		// withdrawn. The refresh still failed, and its caller is told so.
		return errors.Join(err, i.closeGap(ctx, intakeGapID(repository, "policy-epoch")))
	}
	if err := i.refreshRepositoryIntakes(ctx, generation, repository); err != nil {
		return err
	}
	return i.closeGap(ctx, intakeGapID(repository, "policy-epoch"))
}

// openIntakeEpochGap declares that a repository's derived admission is midway
// between two policy revisions. Running RefreshIntakeAdmission again is the
// repair, and it is idempotent by construction: it re-derives every intake from
// the retained corpus rather than patching the rows it believes it missed.
func (i *Indexer) openIntakeEpochGap(ctx context.Context, repository string) error {
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, intakeGap(repository, "policy-epoch", repository, SourceEnvelope{},
			indexstore.ReasonProjectionUnavailable,
			"intake admission is being re-derived against a new policy revision"))
	})
}

// installIntakePolicySnapshot resolves the policy in force once and records it.
//
// A resolver that cannot answer leaves the previous snapshot in place and
// reports the failure. Erasing it would turn a transient relay problem into a
// repository-wide "admission unresolved", which reads to a triager exactly like
// a repository that has closed intake.
func (i *Indexer) installIntakePolicySnapshot(ctx context.Context, generation, repository string) error {
	return i.putIntakePolicySnapshot(ctx, generation, repository, true)
}

// putIntakePolicySnapshot resolves the policy in force and records it.
//
// replace is false on the first-use path, where two concurrent ingests holding
// only a read lock could otherwise resolve two different revisions and each
// overwrite the other -- leaving one generation whose requests were judged
// under two policies with nothing to show for it. Insert-if-absent makes the
// first resolution win and both folds agree.
func (i *Indexer) putIntakePolicySnapshot(ctx context.Context, generation, repository string, replace bool) error {
	resolver, ok := i.authorizer.(IntakePolicyResolver)
	if !ok {
		// The fail-closed doctrine (interfaces.go IntakePolicyResolver): a
		// resolver that cannot answer leaves admission unresolved and never
		// falls back to a permissive default. Returning nil here would record
		// no snapshot yet report success, which reads downstream as a resolved
		// empty admission rather than an unresolved one.
		return fmt.Errorf("intake policy resolver is unavailable")
	}
	applied, err := resolver.ResolveIntakePolicy(ctx, repository)
	if err != nil {
		return err
	}
	snapshot, err := indexstore.CanonicalIntakePolicySnapshot(indexstore.IntakePolicySnapshot{
		Repository: repository, ProjectionGeneration: generation,
		Policy: applied.Policy, PolicyEventID: applied.PolicyEventID,
		Settings: applied.Settings, ResolvedAt: i.now().Unix(),
	})
	if err != nil {
		return err
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if replace {
			return tx.PutIntakePolicySnapshot(ctx, snapshot)
		}
		return tx.PutIntakePolicySnapshotIfAbsent(ctx, snapshot)
	})
}

// intakePolicySnapshot reads the snapshot, installing one on first use so a
// repository that has never refreshed still derives admission rather than
// reporting every request unresolved.
func (i *Indexer) intakePolicySnapshot(ctx context.Context, generation, repository string) (indexstore.IntakePolicySnapshot, bool, error) {
	var snapshot indexstore.IntakePolicySnapshot
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		snapshot, found, err = tx.IntakePolicySnapshot(ctx, repository, generation)
		return err
	}); err != nil {
		return indexstore.IntakePolicySnapshot{}, false, err
	}
	if found {
		return snapshot, true, nil
	}
	if err := i.putIntakePolicySnapshot(ctx, generation, repository, false); err != nil {
		// Unresolvable policy is not a quarantine and not an ingest failure: the
		// request is retained and its admission stays unresolved until a later
		// pass can answer.
		return indexstore.IntakePolicySnapshot{}, false, nil
	}
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		snapshot, found, err = tx.IntakePolicySnapshot(ctx, repository, generation)
		return err
	}); err != nil {
		return indexstore.IntakePolicySnapshot{}, false, err
	}
	return snapshot, found, nil
}

// intakeTriageRecord converts one fold into the row that stores it.
// intakeFormConformance validates the current revision's answers against the
// exact form definition it pinned.
//
// This is the boundary the intake workstream deliberately left open: its
// canonicalizer can prove the pin is structurally a repository-scoped template
// coordinate with an exact event ID, but it has no way to fetch the definition.
// Here the definition is fetched -- by exact event ID, through
// TemplateRevision, which never resolves anything else.
//
// Every path that cannot reach the pinned revision returns `incomplete`. There
// is deliberately no branch that reads the current template instead: doing so
// would let an administrator edit a form and thereby change whether a request
// somebody signed last week was well formed, which is the one thing the pin
// exists to prevent.
func (i *Indexer) intakeFormConformance(ctx context.Context, generation, repository string, sources intakeFoldSources, fold intake.Fold) (*indexstore.IntakeFormConformance, error) {
	if !fold.HasRequest || fold.CurrentEventID == "" {
		return nil, nil
	}
	current, ok := sources.input.KnownRevisions[fold.CurrentEventID]
	if !ok {
		return nil, nil
	}
	request := current.Request
	if request.Form.TemplateRef == "" {
		// No definition was named, so no definition can be violated. The
		// projection stays byte-identical to one built before templates
		// existed, which is what keeps the landed intake corpus meaningful.
		return nil, nil
	}

	revision := tasktemplate.TemplateRevisionResult{
		Status: tasktemplate.RevisionUnresolved,
		Reason: string(indexstore.ReasonTemplateUnresolved),
	}
	var record indexstore.TemplateRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.TemplateRevision(ctx, repository, generation, request.Form.TemplateEventID)
		return e
	}); err != nil {
		return nil, err
	}
	switch {
	case !found:
	case record.Completeness != indexstore.CompletenessComplete:
		// The revision exists but its own projection is qualified -- a
		// predecessor is still pending -- so what it means could still change.
		revision = tasktemplate.TemplateRevisionResult{
			Status: tasktemplate.RevisionIncomplete, Reason: string(record.Reason),
		}
	default:
		revision = tasktemplate.TemplateRevisionResult{
			Status: tasktemplate.RevisionResolved,
			Revision: &tasktemplate.TemplateRevision{
				Coordinate: record.Coordinate, EventID: record.EventID,
				CreatedAt: record.CreatedAt, Template: record.Template,
			},
		}
	}

	validation := tasktemplate.ValidateIntakeForm(revision, request)
	return &indexstore.IntakeFormConformance{
		Outcome:            validation.Outcome,
		Reason:             validation.Reason,
		FieldKey:           validation.FieldKey,
		TemplateCoordinate: request.Form.TemplateRef,
		TemplateEventID:    request.Form.TemplateEventID,
		TemplateDigest:     validation.TemplateDigest,
		AnswersDigest:      validation.AnswersDigest,
	}, nil
}

func intakeTriageRecord(generation, coordinate string, snapshot indexstore.IntakePolicySnapshot, snapshotFound bool, fold intake.Fold, conformance *indexstore.IntakeFormConformance, standing foldStanding) (indexstore.IntakeTriageRecord, error) {
	// The row reports the standing the index actually persisted for each
	// decision, so a decision refused for an ancestry the fold could not see is
	// listed as refused here too rather than left in the pending column that
	// nothing will ever clear.
	pending, rejected := partitionIntakeStanding(fold, standing)
	completeness := fold.Completeness
	completeness.DecisionsSettled = len(pending) == 0
	record := indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: generation,
		HasRequest: fold.HasRequest, CurrentEventID: fold.CurrentEventID,
		Submitter: fold.Submitter, SubmittedAt: fold.SubmittedAt,
		Title: fold.Title, Source: fold.Source,
		RetainedRevisions:    fold.RetainedRevisions,
		Disposition:          fold.Disposition,
		DispositionEventID:   fold.DispositionEventID,
		State:                fold.State,
		StateEventID:         fold.StateEventID,
		LinkedTask:           fold.LinkedTask,
		MergeTarget:          fold.MergeTarget,
		SnoozeUntil:          fold.SnoozeUntil,
		RouteTarget:          fold.RouteTarget,
		AppliedEventIDs:      fold.Applied,
		PendingEventIDs:      pending,
		RejectedEventIDs:     rejected,
		AppliedFrontier:      fold.AppliedFrontier,
		ObservedFrontier:     fold.ObservedFrontier,
		History:              fold.History,
		SLA:                  fold.SLA,
		EvidenceCompleteness: completeness,
	}
	if fold.BaselineResolved {
		record.BaselineDisposition = fold.Baseline.Disposition
		record.BaselineReasons = fold.Baseline.Reasons
	}
	if snapshotFound {
		record.AppliedPolicyEventID = snapshot.PolicyEventID
	}
	record.FormConformance = conformance
	// Unproven conformance qualifies the projection rather than settling it: a
	// reader is told the answer could still change when the pinned definition
	// arrives, instead of being shown an outcome that will silently flip.
	//
	// An *invalid* form deliberately does not qualify anything and does not
	// touch admission or disposition. A request whose answers contradict its
	// definition is still a signed request from somebody who may be outside the
	// writer list, and intake's central promise -- quarantine, never drop --
	// only means something if a badly filled form cannot make a submission
	// disappear. What conformance governs is what a triager is told and what
	// the conversion path will agree to do.
	if conformance != nil && !conformance.Proven() && record.Completeness == "" {
		record.Completeness = indexstore.CompletenessPendingParents
		record.Reason = indexstore.ReasonTemplateUnresolved
	}
	return indexstore.CanonicalIntakeTriageRecord(record)
}

// partitionIntakeStanding re-derives the pending and refused decision lists
// from the standing the index persisted.
//
// The fold's own lists are the starting point rather than the answer: they are
// what a client with no index would compute, and they cannot account for a
// parent whose refusal only the index has evidence of. Order is preserved from
// the fold so a row that changed for no reason does not change its digest.
func partitionIntakeStanding(fold intake.Fold, standing foldStanding) ([]string, []string) {
	var pending, rejected []string
	for _, eventID := range fold.Pending {
		if standing.of(eventID).disposition == indexstore.DispositionRejectedMaterializer {
			continue
		}
		pending = append(pending, eventID)
	}
	refused := map[string]struct{}{}
	for _, eventID := range fold.Rejected {
		refused[eventID] = struct{}{}
		rejected = append(rejected, eventID)
	}
	for _, eventID := range fold.Pending {
		if _, already := refused[eventID]; already {
			continue
		}
		if standing.of(eventID).disposition == indexstore.DispositionRejectedMaterializer {
			rejected = append(rejected, eventID)
		}
	}
	sort.Strings(rejected)
	return pending, rejected
}

// writeIntakeDecisionDispositions rewrites every decision row with the
// disposition this fold gave it.
//
// A decision whose pin is unseen has to be visible as pending rather than as
// applied-and-quietly-ignored: a triager looking at a decision they signed
// needs to be told it is waiting on evidence, not left to infer it from the
// projection failing to change.
func writeIntakeDecisionDispositions(ctx context.Context, tx indexstore.WriteTx, stored map[string]indexstore.IntakeDecisionRecord, standing foldStanding) error {
	eventIDs := make([]string, 0, len(stored))
	for eventID := range stored {
		eventIDs = append(eventIDs, eventID)
	}
	sort.Strings(eventIDs)
	for _, eventID := range eventIDs {
		// The stored row is updated, never rebuilt from the fold's reduced view
		// of it. Reconstructing it would drop the policy, grant, and
		// authorization evidence of a signed operation -- which is the audit
		// trail this whole family exists to keep.
		record := stored[eventID]
		classification := standing.of(eventID)
		disposition, reason := classification.disposition, classification.reason
		record.Disposition, record.Reason = disposition, reason
		switch disposition {
		case indexstore.DispositionPendingParent:
			record.Completeness = indexstore.CompletenessPendingParents
		case indexstore.DispositionRejectedMaterializer:
			record.Completeness = indexstore.CompletenessBoundedIncomplete
		default:
			record.Completeness = indexstore.CompletenessComplete
		}
		canonical, err := indexstore.CanonicalIntakeDecisionRecord(record)
		if err != nil {
			return err
		}
		if err := tx.PutIntakeDecision(ctx, canonical); err != nil {
			return err
		}
	}
	return nil
}

// intakeDecisionStanding is the intake fold reduced to the shared
// classification every owner persists: what the fold now says about every
// decision it judged, not only about the one that arrived.
func intakeDecisionStanding(fold intake.Fold) foldStanding {
	standing := foldStanding{}
	for eventID := range fold.Dispositions {
		disposition, _, reason := foldDecisionDisposition(fold, eventID)
		standing = standing.withStanding(eventID, eventStanding{disposition: disposition, reason: reason})
	}
	return standing
}

// foldDecisionDisposition maps a fold outcome onto the index's own disposition
// vocabulary. The fold's reason codes are converted rather than shared: the
// fold must stay runnable by a client that has no index at all.
func foldDecisionDisposition(fold intake.Fold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	switch fold.DecisionOutcome(eventID) {
	case intake.DecisionApplied:
		return indexstore.DispositionApplied, IngestApplied, ""
	case intake.DecisionPending:
		return indexstore.DispositionPendingParent, IngestQuarantined, indexstore.ReasonCode(fold.Reason(eventID))
	default:
		return indexstore.DispositionRejectedMaterializer, IngestRejected, indexstore.ReasonCode(fold.Reason(eventID))
	}
}

// selectIntakeConfigurationWinner picks the revision a relay would serve.
func selectIntakeConfigurationWinner(revisions []indexstore.IntakeConfigurationRecord, incoming indexstore.IntakeConfigurationRecord) indexstore.IntakeConfigurationRecord {
	winner := incoming
	for _, revision := range revisions {
		if revision.EventID == incoming.EventID {
			continue
		}
		if replaceableEntityWins(winner.CreatedAt, winner.EventID, revision.CreatedAt, revision.EventID) {
			winner = revision
		}
	}
	return winner
}

// intakeNonceTargets recovers the NIP-13 commitment from the source event.
//
// A missing or malformed source is an integrity error, never "no proof
// supplied". Silently recording the absence would quarantine a submission that
// did the work, under a policy requiring it -- charging somebody for
// electricity this workspace then failed to read.
func intakeNonceTargets(source SourceEnvelope) ([]int, error) {
	if source.Event == nil {
		return nil, errIntegrity("intake request has no source event to read its proof of work from")
	}
	evidence, err := protocol.IntakeEventEvidence(source.Event)
	if err != nil {
		return nil, errIntegrity("intake request proof-of-work evidence is unreadable: " + err.Error())
	}
	return evidence.NonceTargets, nil
}

func firstOrZero(values []int) int {
	if len(values) == 0 {
		return 0
	}
	return values[0]
}

func (i *Indexer) now() time.Time {
	if i.options.Now != nil {
		return i.options.Now().UTC()
	}
	return time.Now().UTC()
}
