package indexer

import (
	"context"
	"encoding/json"
	"fmt"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// resolveAuthorizer folds the optional-authorizer contract into one place. Every
// entity family is authorized by an optional extension interface A that the
// configured authorizer may or may not satisfy; a missing extension fails closed
// to an unresolved (retryable) decision, exactly as a nil authorizer does. This
// helper is the single implementation of that convention. It replaced 32
// hand-written type assertions that each reproduced the fail-closed branch by
// hand -- a pattern that had already diverged once into a fail-open (intake.go).
func resolveAuthorizer[A any](i *Indexer, noun string) (A, AuthorizationResult, bool) {
	authorizer, ok := i.authorizer.(A)
	if !ok {
		return authorizer, FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("%s authorization resolver is unavailable", noun)), false
	}
	return authorizer, AuthorizationResult{}, true
}

func (i *Indexer) decideOperation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation) AuthorizationResult {
	if i.authorizer == nil {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("authorization resolver is unavailable"))
	}
	result, err := i.authorizer.DecideOperation(ctx, event, operation)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideMemoryOperation(ctx context.Context, event AuthorizedEvent, payload protocol.MemoryAppendPayload) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[MemoryAuthorizer](i, "memory")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideMemoryOperation(ctx, event, payload))
}

func (i *Indexer) decideMemorySnapshot(ctx context.Context, event AuthorizedEvent, snapshot protocol.MemorySnapshotV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[MemoryAuthorizer](i, "memory")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideMemorySnapshot(ctx, event, snapshot))
}

func (i *Indexer) decideFormula(ctx context.Context, event AuthorizedEvent, formula protocol.FormulaV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[CollaborationEntityAuthorizer](i, "formula")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideFormula(ctx, event, formula))
}

func (i *Indexer) decideMoleculeRun(ctx context.Context, event AuthorizedEvent, run protocol.MoleculeRunV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[CollaborationEntityAuthorizer](i, "molecule")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideMoleculeRun(ctx, event, run))
}

func (i *Indexer) decideOrganization(ctx context.Context, event AuthorizedEvent, payload protocol.OrganizationTeamV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[OrganizationTeamAuthorizer](i, "organization")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideOrganization(ctx, event, payload))
}

func (i *Indexer) decideTeam(ctx context.Context, event AuthorizedEvent, payload protocol.OrganizationTeamV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[OrganizationTeamAuthorizer](i, "team")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideTeam(ctx, event, payload))
}

func (i *Indexer) decideRoleGrant(ctx context.Context, event AuthorizedEvent, payload protocol.RoleGrantSnapshotV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[RoleGrantAuthorizer](i, "role grant")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideRoleGrant(ctx, event, payload))
}

func (i *Indexer) decideWorkflowConfiguration(ctx context.Context, event AuthorizedEvent, payload protocol.WorkflowConfigurationV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[WorkflowConfigurationAuthorizer](i, "workflow configuration")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideWorkflowConfiguration(ctx, event, payload))
}

func (i *Indexer) decideTemplate(ctx context.Context, event AuthorizedEvent, payload protocol.TemplateV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[TemplateAuthorizer](i, "template")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideTemplate(ctx, event, payload))
}

func (i *Indexer) decideProject(ctx context.Context, event AuthorizedEvent, payload protocol.ProjectV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[ProjectAuthorizer](i, "project")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideProject(ctx, event, payload))
}

func (i *Indexer) decideConversationOrigins(ctx context.Context, event AuthorizedEvent, payload protocol.ConversationOriginsV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[ConversationAuthorizer](i, "conversation")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideConversationOrigins(ctx, event, payload))
}

func (i *Indexer) decideConversationMutation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.ConversationMutationV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[ConversationAuthorizer](i, "conversation")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideConversationMutation(ctx, event, operation, payload))
}

func (i *Indexer) decideSLAPolicy(ctx context.Context, event AuthorizedEvent, payload protocol.SLAPolicyV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[SLAPolicyAuthorizer](i, "sla policy")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideSLAPolicy(ctx, event, payload))
}

func (i *Indexer) decideAbuseBudget(ctx context.Context, event AuthorizedEvent, payload protocol.AbuseBudgetV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[AbuseBudgetAuthorizer](i, "abuse budget")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideAbuseBudget(ctx, event, payload))
}

func (i *Indexer) decideRetentionPolicy(ctx context.Context, event AuthorizedEvent, payload protocol.RetentionPolicyV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[RetentionPolicyAuthorizer](i, "retention policy")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideRetentionPolicy(ctx, event, payload))
}

func (i *Indexer) decidePolicy(ctx context.Context, event AuthorizedEvent, payload protocol.RepositoryPolicy) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[PolicyAuthorizer](i, "policy")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecidePolicy(ctx, event, payload))
}

func (i *Indexer) decideCompactionRecord(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.CompactionRecordV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[CompactionRecordAuthorizer](i, "compaction record")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideCompactionRecord(ctx, event, operation, payload))
}

func (i *Indexer) decideIdentityAuthority(ctx context.Context, event AuthorizedEvent, payload protocol.IdentityAuthorityV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[IdentityAuthorizer](i, "identity")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideIdentityAuthority(ctx, event, payload))
}

func (i *Indexer) decideIdentityBinding(ctx context.Context, event AuthorizedEvent, payload protocol.IdentityBindingV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[IdentityAuthorizer](i, "identity")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideIdentityBinding(ctx, event, payload))
}

func (i *Indexer) decideRoutingRules(ctx context.Context, event AuthorizedEvent, payload protocol.RoutingRulesV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[RoutingRulesAuthorizer](i, "routing rules")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideRoutingRules(ctx, event, payload))
}

func (i *Indexer) decideCustomer(ctx context.Context, event AuthorizedEvent, payload protocol.CustomerV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[CustomerAuthorizer](i, "customer")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideCustomer(ctx, event, payload))
}

func (i *Indexer) decideCycle(ctx context.Context, event AuthorizedEvent, payload protocol.CycleV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[CycleAuthorizer](i, "cycle")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideCycle(ctx, event, payload))
}

func (i *Indexer) decideSavedView(ctx context.Context, event AuthorizedEvent, payload protocol.SavedViewV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[SavedViewAuthorizer](i, "saved view")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideSavedView(ctx, event, payload))
}

func (i *Indexer) decideDashboard(ctx context.Context, event AuthorizedEvent, payload protocol.DashboardV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[DashboardAuthorizer](i, "dashboard")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideDashboard(ctx, event, payload))
}

func (i *Indexer) decideAppRegistration(ctx context.Context, event AuthorizedEvent, payload protocol.AppRegistrationV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[AppRegistrationAuthorizer](i, "app registration")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideAppRegistration(ctx, event, payload))
}

func (i *Indexer) decideViewUserIntent(ctx context.Context, event AuthorizedEvent, payload protocol.ViewUserIntentV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[ViewUserIntentAuthorizer](i, "view intent")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideViewUserIntent(ctx, event, payload))
}

func (i *Indexer) decideNotificationPreferences(ctx context.Context, event AuthorizedEvent, payload protocol.NotificationPreferencesV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[NotificationPreferencesAuthorizer](i, "notification preferences")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideNotificationPreferences(ctx, event, payload))
}

func (i *Indexer) decideInboxState(ctx context.Context, event AuthorizedEvent, payload protocol.InboxStateV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[InboxStateAuthorizer](i, "inbox state")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideInboxState(ctx, event, payload))
}

func (i *Indexer) decideNotificationDelivery(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.NotificationDeliveryV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[NotificationDeliveryAuthorizer](i, "notification delivery")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideNotificationDelivery(ctx, event, operation, payload))
}

func (i *Indexer) decideProjectHealth(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.ProjectHealthAppendV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[ProjectHealthAuthorizer](i, "project health")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideProjectHealth(ctx, event, operation, payload))
}

func (i *Indexer) decideSecurityOperation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.SecurityOperationPayload) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[SecurityOperationAuthorizer](i, "security")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideSecurityOperation(ctx, event, operation, payload))
}

func (i *Indexer) decideCheckpoint(ctx context.Context, event AuthorizedEvent, checkpoint protocol.TaskCheckpointV3) AuthorizationResult {
	if i.authorizer == nil {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("authorization resolver is unavailable"))
	}
	result, err := i.authorizer.DecideCheckpoint(ctx, event, checkpoint)
	return FailClosedAuthorization(result, err)
}

func authorizationEvent(record indexstore.ValidEventRecord, source SourceEnvelope) AuthorizedEvent {
	return AuthorizedEvent{
		EventID: record.EventID, PubKey: record.PubKey, CreatedAt: record.CreatedAt, Kind: record.Kind,
		Repository: record.Repository, TaskID: record.TaskID, MemoryID: record.MemoryID, RawDigest: record.RawDigest, Relay: source.Relay,
	}
}

func (i *Indexer) decideIntakeRequest(ctx context.Context, event AuthorizedEvent, payload protocol.IntakeRequestV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[IntakeAuthorizer](i, "intake")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideIntakeRequest(ctx, event, payload))
}

func (i *Indexer) decideIntakeConfiguration(ctx context.Context, event AuthorizedEvent, payload protocol.IntakeConfigurationV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[IntakeAuthorizer](i, "intake")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideIntakeConfiguration(ctx, event, payload))
}

func (i *Indexer) decideTriageDecision(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.IntakeDecisionV1) AuthorizationResult {
	authorizer, unavailable, ok := resolveAuthorizer[IntakeAuthorizer](i, "intake")
	if !ok {
		return unavailable
	}
	return FailClosedAuthorization(authorizer.DecideTriageDecision(ctx, event, operation, payload))
}

func authorizationEvidence(record indexstore.ValidEventRecord, attempt uint64, result AuthorizationResult) (indexstore.AuthorizationEvidence, error) {
	_, digest, err := indexstore.CanonicalAuthorizationDecision(result.Decision)
	if err != nil {
		return indexstore.AuthorizationEvidence{}, err
	}
	return indexstore.AuthorizationEvidence{
		EventID: record.EventID, AttemptSequence: attempt, Resolution: result.Resolution,
		Decision: result.Decision, DecisionDigest: digest,
		CapabilityReference: result.CapabilityReference, PolicyRevision: result.PolicyRevision,
		Reason: result.Reason, Effective: result.Resolution != indexstore.AuthorizationUnresolved,
		DecidedAt: record.FirstSeenAt,
	}, nil
}

func (i *Indexer) persistNonMaterialized(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, decision AuthorizationResult, attempt uint64, checkpoint bool) (IngestResult, error) {
	// The round is taken here for the same reason every owner takes one: the
	// disposition this writes names a generation, and a generation read outside
	// the gate can be replaced before the write lands. Callers reach this before
	// entering their own round, never inside one, so the read hold cannot nest.
	generation, release, err := i.beginRepositoryRound(ctx, record.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	disposition := indexstore.DispositionCheckpointRetained
	status := IngestCheckpointRetained
	reason := indexstore.ReasonCode("")
	if decision.Resolution == indexstore.AuthorizationUnresolved {
		disposition = indexstore.DispositionAuthorizationPending
		status = IngestQuarantined
		reason = indexstore.ReasonAuthorizationUnresolved
	} else if decision.Resolution == indexstore.AuthorizationDenied {
		disposition = indexstore.DispositionRejectedAuthorization
		status = IngestRejected
		reason = indexstore.ReasonAuthorizationDenied
	} else if !checkpoint {
		disposition = indexstore.DispositionRejectedMaterializer
		status = IngestRejected
		reason = indexstore.ReasonMaterializerRejected
	}
	key := indexstore.TaskKey{Repository: record.Repository, TaskID: record.TaskID}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutValidEvent(ctx, record); err != nil {
			return err
		}
		if source.Relay != "" {
			if err := tx.ObserveValidEvent(ctx, validObservation(record, source)); err != nil {
				return err
			}
		}
		if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
			return err
		}
		if decision.Resolution == indexstore.AuthorizationUnresolved {
			if err := tx.SetQuarantine(ctx, indexstore.QuarantineRecord{
				EventID: record.EventID, Reason: reason, AttemptCount: attempt,
				UpdatedAt: record.FirstSeenAt, LastError: decision.Reason,
			}); err != nil {
				return err
			}
			if err := tx.OpenGap(ctx, eventGap(record.EventID, "authorization", record.Repository, source, reason, decision.Reason)); err != nil {
				return err
			}
		} else {
			if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
				return err
			}
		}
		return tx.SetDisposition(ctx, indexstore.DispositionRecord{
			Repository: record.Repository, GenerationID: generation, EventID: record.EventID,
			Task: key, Disposition: disposition, Reason: reason, AppliedAt: record.FirstSeenAt,
		})
	})
	if err != nil {
		return IngestResult{}, err
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved {
		if err := i.closeGap(ctx, eventGapID(record.EventID, "authorization")); err != nil {
			return IngestResult{}, err
		}
	}
	return IngestResult{
		Status: status, EventID: record.EventID, RawDigest: record.RawDigest,
		Task: key, Disposition: disposition, Reason: reason,
	}, nil
}

// RetryAuthorization retries a quarantined, already verified event by stored ID.
func (i *Indexer) RetryAuthorization(ctx context.Context, eventID string) (IngestResult, error) {
	var record indexstore.ValidEventRecord
	var evidence []indexstore.AuthorizationEvidence
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		record, found, err = tx.ValidEvent(ctx, eventID)
		if err != nil || !found {
			return err
		}
		evidence, err = tx.AuthorizationEvidence(ctx, eventID)
		return err
	}); err != nil {
		return IngestResult{}, err
	}
	if !found {
		return IngestResult{}, fmt.Errorf("verified event %s not found", eventID)
	}
	for _, candidate := range evidence {
		if candidate.Effective {
			return IngestResult{Status: IngestDuplicate, EventID: eventID, RawDigest: record.RawDigest}, nil
		}
	}
	var event gonostr.Event
	if err := json.Unmarshal(record.Raw, &event); err != nil {
		return IngestResult{}, fmt.Errorf("%w: decode verified event %s: %v", indexstore.ErrCorruptCanonicalJSON, eventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return IngestResult{}, fmt.Errorf("%w: revalidate stored event %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
	}
	source := SourceEnvelope{Event: &event, Raw: record.Raw, Encoding: record.Encoding, ReceivedAt: record.FirstSeenAt}
	attempt := uint64(len(evidence) + 1)
	switch body := decoded.(type) {
	case *protocol.Operation:
		if body.Domain == protocol.DomainNotification {
			// A retained delivery came in through the private door and must be
			// retried through it. The wrap it arrived in is provenance the
			// generic retry path does not hold, so re-deriving it here would
			// quietly lose that evidence.
			payload, err := protocol.DecodeNotificationDelivery(*body, record.CreatedAt)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored notification delivery %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			wrapEventID := ""
			if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
				generation, ok, e := tx.ActiveGeneration(ctx, record.Repository)
				if e != nil || !ok {
					return e
				}
				stored, found, e := tx.NotificationDeliveryRevision(ctx, record.Repository, generation, eventID)
				if e == nil && found {
					wrapEventID = stored.WrapEventID
				}
				return e
			}); err != nil {
				return IngestResult{}, err
			}
			return i.processNotificationDelivery(ctx, source, record, *body, payload, wrapEventID, attempt)
		}
		return i.processOperation(ctx, source, record, *body, attempt)
	case *protocol.TaskCheckpointV3:
		return i.processCheckpoint(ctx, source, record, *body, attempt)
	case *protocol.CollaborationEntity:
		switch body.Type {
		case protocol.EntityMemorySnapshot:
			snapshot, err := protocol.DecodeMemorySnapshot(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored memory snapshot %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processMemorySnapshot(ctx, source, record, snapshot, attempt)
		case protocol.EntityFormula:
			formula, err := protocol.DecodeFormula(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored formula %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processFormula(ctx, source, record, formula, attempt)
		case protocol.EntityMoleculeRun:
			run, err := protocol.DecodeMoleculeRun(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored molecule run %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processMoleculeRun(ctx, source, record, run, attempt)
		case protocol.EntityOrganization, protocol.EntityTeam:
			payload, err := protocol.DecodeOrganizationTeam(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored %s %s: %v", indexstore.ErrIntegrityViolation, body.Type, eventID, err)
			}
			return i.processOrganizationTeam(ctx, source, record, *body, payload, attempt)
		case protocol.EntityRoleGrantSnapshot:
			payload, err := protocol.DecodeRoleGrantSnapshot(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored role grant snapshot %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processRoleGrantSnapshot(ctx, source, record, payload, attempt)
		case protocol.EntityWorkflowConfiguration:
			payload, err := protocol.DecodeWorkflowConfiguration(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored workflow configuration %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processWorkflowConfiguration(ctx, source, record, *body, payload, attempt)
		case protocol.EntityTemplate:
			payload, err := protocol.DecodeTemplate(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored template %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processTemplate(ctx, source, record, *body, payload, attempt)
		case protocol.EntityProject, protocol.EntityInitiative:
			payload, err := protocol.DecodeProject(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored %s %s: %v", indexstore.ErrIntegrityViolation, body.Type, eventID, err)
			}
			return i.processProject(ctx, source, record, *body, payload, attempt)
		case protocol.EntityCustomer:
			payload, err := protocol.DecodeCustomer(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored customer %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processCustomer(ctx, source, record, *body, payload, attempt)
		case protocol.EntityConversationOrigins:
			payload, err := protocol.DecodeConversationOrigins(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored conversation origins %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processConversationOrigins(ctx, source, record, *body, payload, attempt)
		case protocol.EntitySLAPolicy:
			payload, err := protocol.DecodeSLAPolicy(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored sla policy %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processSLAPolicy(ctx, source, record, *body, payload, attempt)
		case protocol.EntityIdentityAuthority:
			payload, err := protocol.DecodeIdentityAuthority(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored identity authority %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processIdentityAuthority(ctx, source, record, *body, payload, attempt)
		case protocol.EntityIdentityBinding:
			payload, err := protocol.DecodeIdentityBinding(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored identity binding %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processIdentityBinding(ctx, source, record, *body, payload, attempt)
		case protocol.EntityRoutingRules:
			payload, err := protocol.DecodeRoutingRules(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored routing rules %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processRoutingRules(ctx, source, record, *body, payload, attempt)
		case protocol.EntityCycle:
			payload, err := protocol.DecodeCycle(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored cycle %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processCycle(ctx, source, record, *body, payload, attempt)
		case protocol.EntitySavedView:
			payload, err := protocol.DecodeSavedView(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored saved view %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processSavedView(ctx, source, record, *body, payload, attempt)
		case protocol.EntityDashboard:
			payload, err := protocol.DecodeDashboard(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored dashboard %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processDashboard(ctx, source, record, *body, payload, attempt)
		case protocol.EntityAppRegistration:
			payload, err := protocol.DecodeAppRegistration(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored app registration %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processAppRegistration(ctx, source, record, *body, payload, attempt)
		case protocol.EntityViewUserIntent:
			payload, err := protocol.DecodeViewUserIntent(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored view intent %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processViewUserIntent(ctx, source, record, *body, payload, attempt)
		case protocol.EntityNotificationPreferences:
			payload, err := protocol.DecodeNotificationPreferences(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored notification preferences %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processNotificationPreferences(ctx, source, record, *body, payload, attempt)
		case protocol.EntityInboxState:
			payload, err := protocol.DecodeInboxState(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored inbox state %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processInboxState(ctx, source, record, *body, payload, attempt)
		case protocol.EntityPolicy:
			payload, err := protocol.DecodeRepositoryPolicy(*body)
			if err != nil {
				return IngestResult{}, fmt.Errorf("%w: revalidate stored repository policy %s: %v", indexstore.ErrIntegrityViolation, eventID, err)
			}
			return i.processPolicy(ctx, source, record, *body, payload, attempt)
		}
	default:
		return IngestResult{}, fmt.Errorf("stored event %s has unsupported type %T", eventID, decoded)
	}
	return IngestResult{}, fmt.Errorf("stored event %s has unsupported collaboration entity", eventID)
}

func allowMutationDecision() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
}
