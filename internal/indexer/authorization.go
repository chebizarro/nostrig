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

func (i *Indexer) decideOperation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation) AuthorizationResult {
	if i.authorizer == nil {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("authorization resolver is unavailable"))
	}
	result, err := i.authorizer.DecideOperation(ctx, event, operation)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideMemoryOperation(ctx context.Context, event AuthorizedEvent, payload protocol.MemoryAppendPayload) AuthorizationResult {
	authorizer, ok := i.authorizer.(MemoryAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("memory authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideMemoryOperation(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideMemorySnapshot(ctx context.Context, event AuthorizedEvent, snapshot protocol.MemorySnapshotV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(MemoryAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("memory authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideMemorySnapshot(ctx, event, snapshot)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideFormula(ctx context.Context, event AuthorizedEvent, formula protocol.FormulaV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(CollaborationEntityAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("formula authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideFormula(ctx, event, formula)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideMoleculeRun(ctx context.Context, event AuthorizedEvent, run protocol.MoleculeRunV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(CollaborationEntityAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("molecule authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideMoleculeRun(ctx, event, run)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideOrganization(ctx context.Context, event AuthorizedEvent, payload protocol.OrganizationTeamV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(OrganizationTeamAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("organization authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideOrganization(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideTeam(ctx context.Context, event AuthorizedEvent, payload protocol.OrganizationTeamV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(OrganizationTeamAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("team authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideTeam(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideRoleGrant(ctx context.Context, event AuthorizedEvent, payload protocol.RoleGrantSnapshotV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(RoleGrantAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("role grant authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideRoleGrant(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideWorkflowConfiguration(ctx context.Context, event AuthorizedEvent, payload protocol.WorkflowConfigurationV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(WorkflowConfigurationAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("workflow configuration authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideWorkflowConfiguration(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideTemplate(ctx context.Context, event AuthorizedEvent, payload protocol.TemplateV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(TemplateAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("template authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideTemplate(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideProject(ctx context.Context, event AuthorizedEvent, payload protocol.ProjectV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(ProjectAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("project authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideProject(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideConversationOrigins(ctx context.Context, event AuthorizedEvent, payload protocol.ConversationOriginsV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(ConversationAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("conversation authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideConversationOrigins(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideConversationMutation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.ConversationMutationV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(ConversationAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("conversation authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideConversationMutation(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideSLAPolicy(ctx context.Context, event AuthorizedEvent, payload protocol.SLAPolicyV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(SLAPolicyAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("sla policy authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideSLAPolicy(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideAbuseBudget(ctx context.Context, event AuthorizedEvent, payload protocol.AbuseBudgetV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(AbuseBudgetAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("abuse budget authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideAbuseBudget(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideRetentionPolicy(ctx context.Context, event AuthorizedEvent, payload protocol.RetentionPolicyV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(RetentionPolicyAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("retention policy authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideRetentionPolicy(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decidePolicy(ctx context.Context, event AuthorizedEvent, payload protocol.RepositoryPolicy) AuthorizationResult {
	authorizer, ok := i.authorizer.(PolicyAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("policy authorization resolver is unavailable"))
	}
	result, err := authorizer.DecidePolicy(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideCompactionRecord(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.CompactionRecordV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(CompactionRecordAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("compaction record authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideCompactionRecord(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideIdentityAuthority(ctx context.Context, event AuthorizedEvent, payload protocol.IdentityAuthorityV1) AuthorizationResult {
	a, ok := i.authorizer.(IdentityAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("identity authorization resolver is unavailable"))
	}
	result, err := a.DecideIdentityAuthority(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}
func (i *Indexer) decideIdentityBinding(ctx context.Context, event AuthorizedEvent, payload protocol.IdentityBindingV1) AuthorizationResult {
	a, ok := i.authorizer.(IdentityAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("identity authorization resolver is unavailable"))
	}
	result, err := a.DecideIdentityBinding(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideRoutingRules(ctx context.Context, event AuthorizedEvent, payload protocol.RoutingRulesV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(RoutingRulesAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("routing rules authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideRoutingRules(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideCustomer(ctx context.Context, event AuthorizedEvent, payload protocol.CustomerV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(CustomerAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("customer authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideCustomer(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideCycle(ctx context.Context, event AuthorizedEvent, payload protocol.CycleV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(CycleAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("cycle authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideCycle(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideSavedView(ctx context.Context, event AuthorizedEvent, payload protocol.SavedViewV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(SavedViewAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("saved view authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideSavedView(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideDashboard(ctx context.Context, event AuthorizedEvent, payload protocol.DashboardV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(DashboardAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("dashboard authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideDashboard(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideAppRegistration(ctx context.Context, event AuthorizedEvent, payload protocol.AppRegistrationV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(AppRegistrationAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("app registration authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideAppRegistration(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideViewUserIntent(ctx context.Context, event AuthorizedEvent, payload protocol.ViewUserIntentV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(ViewUserIntentAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("view intent authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideViewUserIntent(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideNotificationPreferences(ctx context.Context, event AuthorizedEvent, payload protocol.NotificationPreferencesV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(NotificationPreferencesAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("notification preferences authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideNotificationPreferences(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideInboxState(ctx context.Context, event AuthorizedEvent, payload protocol.InboxStateV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(InboxStateAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("inbox state authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideInboxState(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideNotificationDelivery(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.NotificationDeliveryV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(NotificationDeliveryAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("notification delivery authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideNotificationDelivery(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideProjectHealth(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.ProjectHealthAppendV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(ProjectHealthAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("project health authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideProjectHealth(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideSecurityOperation(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.SecurityOperationPayload) AuthorizationResult {
	authorizer, ok := i.authorizer.(SecurityOperationAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("security authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideSecurityOperation(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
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
	authorizer, ok := i.authorizer.(IntakeAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{},
			fmt.Errorf("intake authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideIntakeRequest(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideIntakeConfiguration(ctx context.Context, event AuthorizedEvent, payload protocol.IntakeConfigurationV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(IntakeAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{},
			fmt.Errorf("intake authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideIntakeConfiguration(ctx, event, payload)
	return FailClosedAuthorization(result, err)
}

func (i *Indexer) decideTriageDecision(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.IntakeDecisionV1) AuthorizationResult {
	authorizer, ok := i.authorizer.(IntakeAuthorizer)
	if !ok {
		return FailClosedAuthorization(AuthorizationResult{},
			fmt.Errorf("intake authorization resolver is unavailable"))
	}
	result, err := authorizer.DecideTriageDecision(ctx, event, operation, payload)
	return FailClosedAuthorization(result, err)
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
