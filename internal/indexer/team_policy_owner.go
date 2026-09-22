package indexer

import (
	"context"
	"encoding/json"
	"fmt"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// processOrganizationTeam projects one owner-signed organization or team entity.
// Hierarchy is resolved against the already projected state, so a team whose
// parent has not been observed is retained as incomplete rather than being
// treated as a root.
func (i *Indexer) processOrganizationTeam(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.OrganizationTeamV1, attempt uint64) (IngestResult, error) {
	authorized := authorizationEvent(event, source)
	var decision AuthorizationResult
	if entity.Type == protocol.EntityOrganization {
		decision = i.decideOrganization(ctx, authorized, payload)
	} else {
		decision = i.decideTeam(ctx, authorized, payload)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	coordinate, err := protocol.EntityCoordinate(entity.Type, event.PubKey, entity.Scope, entity.ID)
	if err != nil {
		return IngestResult{}, err
	}
	owner := i.teamPolicyOwner(event.Repository, coordinate)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}

	var digest string
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}

	if entity.Type == protocol.EntityOrganization {
		digest, err = i.replaceOrganization(ctx, generation, event, payload, coordinate, evidenceCoordinate(evidence))
	} else {
		digest, err = i.replaceTeam(ctx, generation, event, payload, coordinate, evidenceCoordinate(evidence))
	}
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.refreshTeamHierarchy(ctx, event.Repository, generation); err != nil {
		return IngestResult{}, err
	}
	if err := i.closeGap(ctx, eventGapID(event.EventID, "authorization")); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: digest}, nil
}

// processRoleGrantSnapshot records a coordination-authority attestation of one
// principal's grant. The snapshot is only ever an attestation: it is accepted
// when it agrees with the reduced security DAG and refused when it does not, so
// a snapshot can never introduce capability the operations did not grant.
func (i *Indexer) processRoleGrantSnapshot(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, payload protocol.RoleGrantSnapshotV1, attempt uint64) (IngestResult, error) {
	decision := i.decideRoleGrant(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	owner := i.teamPolicyOwner(event.Repository, payload.Team)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	var current indexstore.RoleGrantRecord
	var found bool
	key := indexstore.RoleGrantKey{Repository: event.Repository, Team: payload.Team, Principal: payload.Principal}
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.RoleGrant(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	disposition := indexstore.DispositionApplied
	reason := indexstore.ReasonCode("")
	agrees := found && current.GrantID == payload.GrantID && current.State == payload.State &&
		current.ScopeDigest == protocol.GrantScopeDigest(payload.Roles, payload.RepositoryScopes, payload.ProjectScopes, payload.TaskScopes, payload.MethodScopes, payload.WorkerIdentity, payload.ReviewerIdentity) &&
		protocol.GrantOperationFrontierDigest(current.SecurityFrontier) == protocol.GrantOperationFrontierDigest(payload.GrantOperationFrontier)
	if !agrees {
		disposition = indexstore.DispositionRejectedMaterializer
		reason = indexstore.ReasonSnapshotDisagreement
	}
	// A snapshot attestation folds nothing: it is one event judged against the
	// grant row it claims to describe, so its classification has no siblings.
	class := singleEventClassification(disposition)
	class.incoming.reason = reason
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		if !agrees {
			return nil
		}
		attested := current
		attested.SnapshotEventID = event.EventID
		_, e := tx.ReplaceRoleGrantProjection(ctx, attested, current.RowRevision)
		return e
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeGap(ctx, eventGapID(event.EventID, "authorization")); err != nil {
		return IngestResult{}, err
	}
	status := IngestApplied
	if !agrees {
		status = IngestRejected
	}
	return IngestResult{Status: status, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: disposition, Reason: reason}, nil
}

// processSecurityOperation folds one team's whole security DAG after recording
// the new operation. Re-folding the retained input set rather than mutating
// state incrementally is what makes the projection independent of arrival order.
func (i *Indexer) processSecurityOperation(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.SecurityOperationPayload, attempt uint64) (IngestResult, error) {
	decision := i.decideSecurityOperation(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	team := payload.TeamCoordinate()
	owner := i.teamPolicyOwner(event.Repository, team)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	// The fold runs before anything is written, so the disposition this event
	// receives is the fold's own verdict rather than an optimistic guess that a
	// later refold would silently contradict.
	incoming := teampolicy.SecurityInput{
		EventID: event.EventID, Signer: event.PubKey, CreatedAt: event.CreatedAt,
		Parents: operation.Parents, Policy: operation.Policy, PolicyEventID: operation.PolicyEventID,
		Payload: payload,
	}
	projection, err := i.foldTeamSecurity(ctx, event.Repository, team, &incoming)
	if err != nil {
		return IngestResult{}, err
	}
	class, err := i.classifyIngest(ctx, generation, event, securityStanding(projection), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()
	digest, err := i.writeTeamSecurity(ctx, source, event, operation, evidence, generation, team, projection, class)
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: digest,
	}, nil
}

// securityStanding is the team's whole security DAG reduced to the shared
// classification, because a security operation waiting on an unobserved parent
// is released by the parent's arrival exactly like a replaceable revision is.
func securityStanding(projection teampolicy.Projection) foldStanding {
	pending := make(map[string]struct{}, len(projection.Pending))
	for _, eventID := range projection.Pending {
		pending[eventID] = struct{}{}
	}
	rejected := make(map[string]indexstore.ReasonCode, len(projection.Rejected))
	for _, node := range projection.Rejected {
		rejected[node.EventID] = node.Reason
	}
	retained := make([]string, 0, len(projection.Applied)+len(pending)+len(rejected))
	retained = append(retained, projection.Applied...)
	return lineageFoldStanding(retained, pending, rejected)
}

// securityDisposition reads one event's verdict out of the fold it took part in.
func securityDisposition(projection teampolicy.Projection, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := securityStanding(projection).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// persistVerifiedInput retains one verified input with the classification the
// owner's pass gave it.
//
// It takes a whole classification rather than a single disposition because a
// fold reclassifies more than the event that triggered it: the same pass that
// releases a revision from waiting on its predecessor must record that release
// against the released event, not only against the arrival that caused it.
// Making the classification the parameter is what stops a new owner family from
// persisting the arrival and silently leaving its siblings misstated.
func (i *Indexer) persistVerifiedInput(ctx context.Context, tx indexstore.WriteTx, source SourceEnvelope, event indexstore.ValidEventRecord, evidence indexstore.AuthorizationEvidence, generation string, class ingestClassification) error {
	if _, err := tx.PutValidEvent(ctx, event); err != nil {
		return err
	}
	if source.Relay != "" {
		if err := tx.ObserveValidEvent(ctx, validObservation(event, source)); err != nil {
			return err
		}
	}
	if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
		return err
	}
	if err := tx.ClearQuarantine(ctx, event.EventID); err != nil {
		return err
	}
	return writeClassification(ctx, tx, event, generation, receivedAt(source), class)
}

func (i *Indexer) replaceOrganization(ctx context.Context, generation string, event indexstore.ValidEventRecord, payload protocol.OrganizationTeamV1, coordinate, evidence string) (string, error) {
	key := indexstore.OrganizationKey{Repository: event.Repository, Coordinate: coordinate}
	var current indexstore.OrganizationRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.Organization(ctx, key, generation)
		return e
	}); err != nil {
		return "", err
	}
	candidate, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
		Key: key, ProjectionGeneration: generation, Organization: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		return "", err
	}
	if found && !replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
		return current.ProjectionDigest, nil
	}
	expected := uint64(0)
	if found {
		expected = current.RowRevision
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceOrganizationProjection(ctx, candidate, expected)
		return e
	})
	return candidate.ProjectionDigest, err
}

func (i *Indexer) replaceTeam(ctx context.Context, generation string, event indexstore.ValidEventRecord, payload protocol.OrganizationTeamV1, coordinate, evidence string) (string, error) {
	key := indexstore.TeamKey{Repository: event.Repository, Coordinate: coordinate}
	var current indexstore.TeamRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.Team(ctx, key, generation)
		return e
	}); err != nil {
		return "", err
	}
	candidate, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key: key, ProjectionGeneration: generation, Team: payload, HierarchyDepth: 1, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessPendingParents,
		Reason: indexstore.ReasonTeamHierarchyUnresolved,
	})
	if err != nil {
		return "", err
	}
	if found && !replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
		return current.ProjectionDigest, nil
	}
	expected := uint64(0)
	if found {
		expected = current.RowRevision
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceTeamProjection(ctx, candidate, expected)
		return e
	})
	return candidate.ProjectionDigest, err
}

// refreshTeamHierarchy recomputes every team's depth and completeness after any
// organization or team change. A team whose ancestry is unresolved keeps a
// pending-parents projection so a reader cannot mistake it for a settled root.
func (i *Indexer) refreshTeamHierarchy(ctx context.Context, repository, generation string) error {
	// Every team's depth can change when any one team or organization changes,
	// so the refresh touches rows other owners hold. Serializing it on one
	// repository-wide latch keeps two concurrent team ingests from racing each
	// other's compare-and-swap. Callers always take their coordinate latch
	// first, so the order is consistent and cannot deadlock.
	latch := i.teamPolicyOwner(repository, "")
	latch.mu.Lock()
	defer latch.mu.Unlock()
	var snapshot indexstore.TeamPolicySnapshot
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		snapshot, e = tx.TeamPolicySnapshot(ctx, repository, generation, indexstore.PermissionEvidenceQuery{})
		return e
	}); err != nil {
		return err
	}
	view := teampolicy.NewHierarchyView(snapshot)
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, record := range snapshot.Teams {
			result := view.Resolve(record.Key.Coordinate)
			updated := record
			if result.Reason != "" {
				updated.HierarchyDepth = 1
				updated.Completeness = indexstore.CompletenessPendingParents
				updated.Reason = result.Reason
			} else {
				updated.HierarchyDepth = result.Depth
				updated.Completeness = indexstore.CompletenessComplete
				updated.Reason = ""
			}
			canonical, err := indexstore.CanonicalTeamRecord(updated)
			if err != nil {
				return err
			}
			if canonical.ProjectionDigest == record.ProjectionDigest {
				continue
			}
			if _, err := tx.ReplaceTeamProjection(ctx, canonical, record.RowRevision); err != nil {
				return err
			}
		}
		return nil
	})
}

// foldTeamSecurity reduces every retained authorized security operation for one
// team, plus an optional not-yet-persisted incoming operation.
func (i *Indexer) foldTeamSecurity(ctx context.Context, repository, team string, incoming *teampolicy.SecurityInput) (teampolicy.Projection, error) {
	var inputs []indexstore.ReplayInput
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		inputs, e = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository, TeamCoordinate: team})
		return e
	}); err != nil {
		return teampolicy.Projection{}, err
	}
	return foldSecurityInputs(team, inputs, incoming)
}

// writeTeamSecurity commits one fold: the verified input, its disposition, every
// changed grant, and the team's security row, in a single transaction.
func (i *Indexer) writeTeamSecurity(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, evidence indexstore.AuthorizationEvidence, generation, team string, projection teampolicy.Projection, class ingestClassification) (string, error) {
	disposition := class.incoming.disposition
	var existing []indexstore.RoleGrantRecord
	var currentSecurity indexstore.TeamSecurityRecord
	var securityFound bool
	securityKey := indexstore.TeamSecurityKey{Repository: event.Repository, Team: team}
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		existing, e = tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{Repository: event.Repository, Team: team})
		if e != nil {
			return e
		}
		currentSecurity, securityFound, e = tx.TeamSecurity(ctx, securityKey, generation)
		return e
	}); err != nil {
		return "", err
	}
	security, grants := teamPolicyRecords(event.Repository, generation, team, projection)
	previous := make(map[indexstore.RoleGrantKey]indexstore.RoleGrantRecord, len(existing))
	for _, record := range existing {
		previous[record.Key] = record
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		if disposition == indexstore.DispositionApplied {
			if err := recordNotificationSource(ctx, tx, generation, event, operation); err != nil {
				return err
			}
		}
		for _, candidate := range grants {
			prior, found := previous[candidate.Key]
			expected := uint64(0)
			if found {
				expected = prior.RowRevision
				// A snapshot attestation is evidence about this grant, so it
				// survives a refold that did not change the grant itself.
				candidate.SnapshotEventID = prior.SnapshotEventID
				canonical, err := indexstore.CanonicalRoleGrantRecord(candidate)
				if err != nil {
					return err
				}
				candidate = canonical
				if candidate.ProjectionDigest == prior.ProjectionDigest {
					continue
				}
			}
			if _, err := tx.ReplaceRoleGrantProjection(ctx, candidate, expected); err != nil {
				return err
			}
		}
		// A fold can release an operation that was pending a parent, so every
		// participant's disposition is refreshed. Leaving a stale pending row
		// behind would report a gap that has already closed.
		if err := i.refreshSecurityDispositions(ctx, tx, event, generation, team, projection, source); err != nil {
			return err
		}
		expected := uint64(0)
		if securityFound {
			if currentSecurity.ProjectionDigest == security.ProjectionDigest {
				return nil
			}
			expected = currentSecurity.RowRevision
		}
		_, err := tx.ReplaceTeamSecurityProjection(ctx, security, expected)
		return err
	})
	if err != nil {
		return "", err
	}
	return security.ProjectionDigest, nil
}

func (i *Indexer) refreshSecurityDispositions(ctx context.Context, tx indexstore.WriteTx, event indexstore.ValidEventRecord, generation, team string, projection teampolicy.Projection, source SourceEnvelope) error {
	appliedAt := receivedAt(source)
	write := func(eventID string, disposition indexstore.EventDisposition, reason indexstore.ReasonCode) error {
		if eventID == event.EventID {
			return nil
		}
		return tx.SetDisposition(ctx, indexstore.DispositionRecord{
			Repository: event.Repository, GenerationID: generation, EventID: eventID, Team: team,
			Disposition: disposition, Reason: reason, AppliedAt: appliedAt,
		})
	}
	for _, id := range projection.Applied {
		if err := write(id, indexstore.DispositionApplied, ""); err != nil {
			return err
		}
	}
	for _, id := range projection.Pending {
		if err := write(id, indexstore.DispositionPendingParent, indexstore.ReasonMissingParent); err != nil {
			return err
		}
	}
	for _, node := range projection.Rejected {
		if err := write(node.EventID, indexstore.DispositionRejectedMaterializer, node.Reason); err != nil {
			return err
		}
	}
	return nil
}

// foldSecurityInputs decodes retained security events and reduces them.
func foldSecurityInputs(team string, inputs []indexstore.ReplayInput, incoming *teampolicy.SecurityInput) (teampolicy.Projection, error) {
	reducer := teampolicy.NewReducer(team, teampolicy.ReducerConfig{})
	if incoming != nil {
		reducer.Apply(*incoming)
	}
	for _, input := range inputs {
		if input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != protocol.DomainSecurity {
			continue
		}
		if !effectiveAllow(input.Authorization) {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return teampolicy.Projection{}, fmt.Errorf("%w: decode security event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		operation, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			return teampolicy.Projection{}, fmt.Errorf("%w: revalidate security event %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		payload, err := protocol.DecodeSecurityOperation(*operation, input.Event.CreatedAt)
		if err != nil {
			return teampolicy.Projection{}, fmt.Errorf("%w: decode security payload %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		reducer.Apply(teampolicy.SecurityInput{
			EventID: input.Event.EventID, Signer: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			Parents: operation.Parents, Policy: operation.Policy, PolicyEventID: operation.PolicyEventID,
			Payload: payload,
		})
	}
	return reducer.Snapshot(), nil
}

// teamPolicyRecords converts a fold into the store rows it projects to.
func teamPolicyRecords(repository, generation, team string, projection teampolicy.Projection) (indexstore.TeamSecurityRecord, []indexstore.RoleGrantRecord) {
	rejected := make([]string, 0, len(projection.Rejected))
	reason := projection.Reason
	for _, node := range projection.Rejected {
		rejected = append(rejected, node.EventID)
		if reason == "" {
			reason = node.Reason
		}
	}
	completeness := indexstore.CompletenessComplete
	if !projection.Complete {
		completeness = indexstore.CompletenessBoundedIncomplete
	}
	security, _ := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
		Key: indexstore.TeamSecurityKey{Repository: repository, Team: team}, ProjectionGeneration: generation,
		Frontier: projection.Frontier, AppliedEventIDs: projection.Applied, PendingEventIDs: projection.Pending,
		RejectedEventIDs: rejected, Epoch: projection.Epoch, EpochRotationEventID: projection.EpochRotationEventID,
		EpochForkHeads: projection.EpochForkHeads, EpochRecipientDigest: projection.EpochRecipientDigest,
		EpochRecipientCount: projection.EpochRecipientCount, PendingRecipientCount: uint32(len(projection.PendingRecipients)),
		RotationRequired: projection.RotationRequired, Completeness: completeness, Reason: reason,
	})
	grants := make([]indexstore.RoleGrantRecord, 0, len(projection.Effective))
	for _, grant := range projection.Effective {
		record, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
			Key:                  indexstore.RoleGrantKey{Repository: repository, Team: team, Principal: grant.Principal},
			ProjectionGeneration: generation, GrantID: grant.GrantID, ParentGrantID: grant.ParentGrantID,
			State: grant.State, Roles: grant.Roles, RepositoryScopes: grant.RepositoryScopes,
			ProjectScopes: grant.ProjectScopes, TaskScopes: grant.TaskScopes, MethodScopes: grant.MethodScopes,
			WorkerIdentity: grant.WorkerIdentity, ReviewerIdentity: grant.ReviewerIdentity,
			DelegatedKey: grant.DelegatedKey, ExpiresAt: grant.ExpiresAt, DelegationDepth: grant.Depth,
			IssuedAt: grant.IssuedAt, IssuedByEventID: grant.IssuedByEventID, RevokedByEventID: grant.RevokedByEventID,
			SecurityFrontier: projection.Frontier, Policy: grant.Policy, PolicyEventID: grant.PolicyEventID,
			App: grant.App, Completeness: completeness, Reason: reason,
		})
		if err != nil {
			continue
		}
		grants = append(grants, record)
	}
	return security, grants
}

// effectiveAllow reports whether a retained input was actually authorized. Both
// halves must agree; a resolution without a matching decision outcome is not an
// allow.
func effectiveAllow(evidence indexstore.AuthorizationEvidence) bool {
	return evidence.Resolution == indexstore.AuthorizationAllowed &&
		evidence.Decision.Outcome == materializer.AuthorizationAllow
}

// replaceableEntityWins reports whether the candidate revision supersedes the
// current one under the NIP-01 replaceable-event rule: the later created_at
// wins, and on an equal created_at the LOWEST event ID is retained.
//
// It is the package-local delegator to indexstore.ReplaceableEntityWins, the
// single canonical statement of the rule (itself the Go mirror of
// web/src/domain/protocol/validate.ts supersedes()). Every winner selection in
// this package -- live fold, rebuild and compaction alike -- routes through this
// one predicate so two same-second revisions can never resolve one way live and
// another in a rebuild. The tie-break must not drift back to "highest ID wins"
// (see TestReplaceableEntityWinsNIP01TieBreak).
func replaceableEntityWins(currentCreatedAt int64, currentEventID string, candidateCreatedAt int64, candidateEventID string) bool {
	return indexstore.ReplaceableEntityWins(currentCreatedAt, currentEventID, candidateCreatedAt, candidateEventID)
}
