package indexer

import (
	"context"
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
		return tx.PutIntakeRequestRevision(ctx, candidate)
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
	_ = i.closeGap(ctx, eventGapID(event.EventID, "authorization"))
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
	_ = i.closeGap(ctx, eventGapID(event.EventID, "authorization"))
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
		return tx.PutIntakeDecision(ctx, candidate)
	}); err != nil {
		return IngestResult{}, err
	}
	record, fold, err := i.refoldIntakeWithFold(ctx, generation, repository, payload.Intake)
	if err != nil {
		return IngestResult{}, err
	}
	// The decision could only be stored before the fold that judges it ran, so
	// the provisional classification written above is corrected here -- for this
	// decision and for every sibling decision this one released or invalidated.
	class, err := i.reclassifyIngest(ctx, generation, source, event, intakeDecisionStanding(fold))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()
	i.closeSettledGaps(ctx, event.EventID, class)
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

func (i *Indexer) refoldIntakeWithFold(ctx context.Context, generation, repository, coordinate string) (indexstore.IntakeTriageRecord, intake.Fold, error) {
	snapshot, snapshotFound, err := i.intakePolicySnapshot(ctx, generation, repository)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, intake.Fold{}, err
	}
	sources, err := i.intakeFoldInput(ctx, generation, repository, coordinate, snapshot, snapshotFound)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, intake.Fold{}, err
	}
	fold := intake.FoldIntake(sources.input)
	conformance, err := i.intakeFormConformance(ctx, generation, repository, sources, fold)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, intake.Fold{}, err
	}
	record, err := intakeTriageRecord(generation, coordinate, snapshot, snapshotFound, fold, conformance)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, intake.Fold{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := writeIntakeDecisionDispositions(ctx, tx, sources.stored, fold); err != nil {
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
		return indexstore.IntakeTriageRecord{}, intake.Fold{}, err
	}
	return record, fold, nil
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
	existing indexstore.IntakeTriageRecord
	found    bool
}

// resolveIntakeConfiguration loads the exact configuration revision the current
// request pinned. It never falls back to the current one: a window resolved
// through a replaceable coordinate would let a later revision change a deadline
// an existing request is judged against.
func (i *Indexer) resolveIntakeConfiguration(ctx context.Context, generation, repository string, input *intake.Input) error {
	pinned := ""
	var latest intake.RequestRevision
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
	if err := i.installIntakePolicySnapshot(ctx, generation, repository); err != nil {
		return err
	}
	return i.refreshRepositoryIntakes(ctx, generation, repository)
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
		return nil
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

func intakeTriageRecord(generation, coordinate string, snapshot indexstore.IntakePolicySnapshot, snapshotFound bool, fold intake.Fold, conformance *indexstore.IntakeFormConformance) (indexstore.IntakeTriageRecord, error) {
	record := indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: generation,
		HasRequest: fold.HasRequest, CurrentEventID: fold.CurrentEventID,
		Submitter: fold.Submitter, SubmittedAt: fold.SubmittedAt,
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
		PendingEventIDs:      fold.Pending,
		RejectedEventIDs:     fold.Rejected,
		AppliedFrontier:      fold.AppliedFrontier,
		ObservedFrontier:     fold.ObservedFrontier,
		History:              fold.History,
		SLA:                  fold.SLA,
		EvidenceCompleteness: fold.Completeness,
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

// writeIntakeDecisionDispositions rewrites every decision row with the
// disposition this fold gave it.
//
// A decision whose pin is unseen has to be visible as pending rather than as
// applied-and-quietly-ignored: a triager looking at a decision they signed
// needs to be told it is waiting on evidence, not left to infer it from the
// projection failing to change.
func writeIntakeDecisionDispositions(ctx context.Context, tx indexstore.WriteTx, stored map[string]indexstore.IntakeDecisionRecord, fold intake.Fold) error {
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
		disposition, _, reason := foldDecisionDisposition(fold, eventID)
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
