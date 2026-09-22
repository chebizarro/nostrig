package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Ingest verifies and routes one source event in trust-boundary order.
//
// The fold is run behind a per-repository containment barrier: a panic reached
// by this event becomes an error attributed to this repository rather than an
// unwind that takes every other tenant's coordinator down with it. See
// isolation.go for what that does and does not claim.
func (i *Indexer) Ingest(ctx context.Context, source SourceEnvelope) (result IngestResult, err error) {
	if i == nil {
		return IngestResult{}, fmt.Errorf("indexer is nil")
	}
	// The repository is not known until the event has been decoded, and the
	// attribution decode runs only if a panic actually happens: naming the tenant
	// eagerly would decode every event twice for an error case that is never
	// taken.
	err = containFoldAttributed(func() string { return ingestRepository(source) }, func() error {
		var foldErr error
		result, foldErr = i.ingest(ctx, source)
		return foldErr
	})
	return result, err
}

// ingestRepository names the tenant a source envelope belongs to, for
// attribution only. It never authorizes anything and never decides routing: a
// wrong answer here mislabels a contained failure and cannot admit an event.
func ingestRepository(source SourceEnvelope) string {
	if source.Event == nil {
		return "(undecodable)"
	}
	decoded, err := protocol.DecodeEvent(source.Event)
	if err != nil {
		return "(undecodable)"
	}
	switch body := decoded.(type) {
	case *protocol.Operation:
		return body.Repository
	case *protocol.TaskCheckpointV3:
		return body.Repository
	case *protocol.CollaborationEntity:
		return body.Scope
	default:
		return "(unknown)"
	}
}

func (i *Indexer) ingest(ctx context.Context, source SourceEnvelope) (IngestResult, error) {
	if i == nil {
		return IngestResult{}, fmt.Errorf("indexer is nil")
	}
	raw, encoding, err := sourceBytes(source)
	if err != nil {
		return IngestResult{}, err
	}
	digest := indexstore.DigestBytes(raw)
	if int64(len(raw)) > i.options.MaxRawBytes {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageRawBounds, indexstore.ReasonRawTooLarge)
	}
	if source.Event == nil {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageNIP01ID, indexstore.ReasonInvalidEventID)
	}
	if !source.Event.CheckID() {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageNIP01ID, indexstore.ReasonInvalidEventID)
	}
	// This is the repository's required NIP-01 ID/signature verification seam.
	if !casnostr.VerifyEvent((*casnostr.Event)(source.Event)) {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageNIP01Signature, indexstore.ReasonInvalidSignature)
	}
	decoded, err := protocol.DecodeEvent(source.Event)
	if err != nil {
		stage := indexstore.RejectStageProtocolStructure
		reason := indexstore.ReasonMalformedProtocol
		if errors.Is(err, protocol.ErrUnsupportedKind) {
			reason = indexstore.ReasonUnsupportedKind
		}
		if errors.Is(err, protocol.ErrUnsupportedSchema) {
			stage = indexstore.RejectStageProtocolVersion
			reason = indexstore.ReasonVersionIncompatible
		}
		return i.rejectRaw(ctx, source, raw, encoding, digest, stage, reason)
	}
	if int(source.Event.Kind) == protocol.KindPresence {
		return IngestResult{Status: IngestIgnoredEphemeral, EventID: source.Event.ID.Hex(), RawDigest: digest}, nil
	}
	// The bounded future-instant guard (nostrig-ia4u). It sits here on purpose:
	// late enough that the event is a structurally understood replaceable
	// revision rather than a guess about its kind, and early enough that nothing
	// about it has been retained, so a poisoned instant never reaches the store
	// and never becomes a ReplayInput a later rebuild would have to re-decide.
	// See refuseFarFutureInstant for why this is the layer, and why a rebuild
	// does not re-run it.
	if i.refuseFarFutureInstant(int(source.Event.Kind), int64(source.Event.CreatedAt)) {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageAdmissionInstant, indexstore.ReasonFutureAdmissionInstant)
	}

	var repository, taskID, memoryID string
	var organizationCoordinate, teamCoordinate, grantPrincipal string
	var domain protocol.OperationDomain
	var selector protocol.OperationName
	var importMetadata *protocol.ImportMetadata
	var entityType protocol.EntityType
	// dispatch routes this event to exactly one processing call, chosen while
	// its payload is decoded once below. The second pass that used to re-decode
	// every entity -- discarding the decode error, so a family present only in
	// that pass fed a zero-value payload into processing -- is gone.
	var dispatch func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error)
	switch body := decoded.(type) {
	case *protocol.Operation:
		if body.Domain == protocol.DomainNotification {
			// A notification delivery exists only inside a NIP-59 gift wrap. One
			// arriving through the public door is not a notification that got
			// here early -- it is a delivery somebody published in plaintext,
			// naming a recipient and a rule to every relay that stores it. It is
			// refused rather than indexed, and only
			// IngestPrivateNotificationDelivery may admit one.
			return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonNotificationDeliveryNotPrivate)
		}
		repository, taskID, domain, selector = body.Repository, body.TaskID, body.Domain, body.Op
		if body.Import != nil {
			copy := *body.Import
			importMetadata = &copy
		}
		if body.Domain == protocol.DomainSecurity {
			payload, payloadErr := protocol.DecodeSecurityOperation(*body, int64(source.Event.CreatedAt))
			if payloadErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			teamCoordinate = payload.TeamCoordinate()
			if organization, _, coordErr := protocol.ParseTeamCoordinate(teamCoordinate); coordErr == nil {
				organizationCoordinate = organization
			}
		}
		if body.Domain == protocol.DomainMemory && body.Op == protocol.OpMemoryAppend {
			payload, _, payloadErr := protocol.CanonicalMemoryAppendPayload(body, source.Event.PubKey.Hex())
			if payloadErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			memoryID = payload.MemoryID
		}
		operation := *body
		dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
			return i.processOperation(ctx, source, record, operation, attempt)
		}
	case *protocol.TaskCheckpointV3:
		repository, taskID = body.Repository, body.Task.ID
		checkpoint := *body
		dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
			return i.processCheckpoint(ctx, source, record, checkpoint, attempt)
		}
	case *protocol.CollaborationEntity:
		entityType = body.Type
		entity := *body
		switch body.Type {
		case protocol.EntityMemorySnapshot:
			snapshot, decodeErr := protocol.DecodeMemorySnapshot(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository, memoryID = snapshot.Repository, snapshot.MemoryID
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processMemorySnapshot(ctx, source, record, snapshot, attempt)
			}
		case protocol.EntityFormula:
			formula, decodeErr := protocol.DecodeFormula(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = body.Scope
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processFormula(ctx, source, record, formula, attempt)
			}
		case protocol.EntityMoleculeRun:
			run, decodeErr := protocol.DecodeMoleculeRun(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = run.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processMoleculeRun(ctx, source, record, run, attempt)
			}
		case protocol.EntityOrganization, protocol.EntityTeam:
			payload, decodeErr := protocol.DecodeOrganizationTeam(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.AuthorityRepository
			coordinate, coordErr := protocol.EntityCoordinate(body.Type, source.Event.PubKey.Hex(), body.Scope, body.ID)
			if coordErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonCoordinateMismatch)
			}
			if body.Type == protocol.EntityOrganization {
				organizationCoordinate = coordinate
			} else {
				organizationCoordinate, teamCoordinate = payload.Organization, coordinate
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processOrganizationTeam(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityWorkflowConfiguration:
			payload, decodeErr := protocol.DecodeWorkflowConfiguration(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			// A team-scoped configuration is team evidence, so it is indexed
			// under that team the way every other team-scoped input is.
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processWorkflowConfiguration(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityTemplate:
			payload, decodeErr := protocol.DecodeTemplate(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// A template is anchored at its own scope token, exactly as a
			// workflow configuration is, so a team-scoped template is team
			// evidence and is indexed under that team like every other
			// team-scoped input.
			repository = payload.Repository
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processTemplate(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityProject, protocol.EntityInitiative:
			payload, decodeErr := protocol.DecodeProject(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// A project is repository-anchored, so the entity scope is already the
			// repository; the team is recorded because a team-scoped project's
			// evidence belongs to that team like every other team-scoped input.
			repository = payload.Repository
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processProject(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityCustomer:
			payload, decodeErr := protocol.DecodeCustomer(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processCustomer(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityConversationOrigins:
			payload, decodeErr := protocol.DecodeConversationOrigins(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processConversationOrigins(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntitySLAPolicy:
			payload, decodeErr := protocol.DecodeSLAPolicy(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processSLAPolicy(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityAbuseBudget:
			payload, decodeErr := protocol.DecodeAbuseBudget(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processAbuseBudget(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityRetentionPolicy:
			payload, decodeErr := protocol.DecodeRetentionPolicy(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processRetentionPolicy(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityRoutingRules:
			payload, decodeErr := protocol.DecodeRoutingRules(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processRoutingRules(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntitySavedView:
			payload, decodeErr := protocol.DecodeSavedView(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// A saved view is anchored at its own scope token, so a team view's
			// evidence belongs to that team like every other team-scoped input,
			// while the repository stays the generation boundary. A personal
			// view is repository-anchored and carries no team.
			repository = payload.Repository
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processSavedView(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityDashboard:
			payload, decodeErr := protocol.DecodeDashboard(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// A dashboard is anchored at its own scope token, exactly as a saved
			// view is: a team dashboard's evidence belongs to that team while the
			// repository stays the generation boundary.
			repository = payload.Repository
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processDashboard(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityAppRegistration:
			payload, decodeErr := protocol.DecodeAppRegistration(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processAppRegistration(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityViewUserIntent:
			payload, decodeErr := protocol.DecodeViewUserIntent(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// An intent is always repository-anchored and owner-scoped: it says
			// nothing about a team even when the view it names is a team view.
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processViewUserIntent(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityIntake:
			payload, decodeErr := protocol.DecodeIntakeRequest(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// An intake request is repository-anchored and carries no team: the
			// requester is asking which team should own it, so making them name
			// one would be asking for the answer.
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processIntakeRequest(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityIntakeConfiguration:
			payload, decodeErr := protocol.DecodeIntakeConfiguration(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processIntakeConfiguration(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityNotificationPreferences:
			payload, decodeErr := protocol.DecodeNotificationPreferences(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// Preferences and inbox state are repository-anchored and
			// owner-scoped, exactly as a view intent is. They belong to a
			// principal, never to a team, even when what they mute is a team's.
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processNotificationPreferences(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityInboxState:
			payload, decodeErr := protocol.DecodeInboxState(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = payload.Repository
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processInboxState(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityCycle:
			payload, decodeErr := protocol.DecodeCycle(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			// A cycle is anchored at whichever scope it is planned in, so a team
			// cycle's evidence belongs to that team like every other team-scoped
			// input, while the repository stays the generation boundary.
			repository = payload.Repository
			teamCoordinate = payload.Team
			if payload.Team != "" {
				if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
					organizationCoordinate = organization
				}
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processCycle(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityRoleGrantSnapshot:
			payload, decodeErr := protocol.DecodeRoleGrantSnapshot(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			anchor, anchorErr := protocol.TeamAnchorRepository(payload.Team)
			if anchorErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonCoordinateMismatch)
			}
			repository, teamCoordinate, grantPrincipal = anchor, payload.Team, payload.Principal
			if organization, _, coordErr := protocol.ParseTeamCoordinate(payload.Team); coordErr == nil {
				organizationCoordinate = organization
			}
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processRoleGrantSnapshot(ctx, source, record, payload, attempt)
			}
		case protocol.EntityPolicy:
			payload, decodeErr := protocol.DecodeRepositoryPolicy(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = body.Scope
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processPolicy(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityIdentityAuthority:
			payload, decodeErr := protocol.DecodeIdentityAuthority(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = body.Scope
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processIdentityAuthority(ctx, source, record, entity, payload, attempt)
			}
		case protocol.EntityIdentityBinding:
			payload, decodeErr := protocol.DecodeIdentityBinding(*body)
			if decodeErr != nil {
				return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
			}
			repository = body.Scope
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.processIdentityBinding(ctx, source, record, entity, payload, attempt)
			}
		default:
			repository = body.Scope
			dispatch = func(record indexstore.ValidEventRecord, attempt uint64) (IngestResult, error) {
				return i.persistNonMaterialized(ctx, source, record, unresolvedAuthorization("unsupported typed entity"), 1, false)
			}
		}
	default:
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonUnsupportedKind)
	}
	record := indexstore.ValidEventRecord{
		EventID: source.Event.ID.Hex(), Kind: int(source.Event.Kind), PubKey: source.Event.PubKey.Hex(),
		CreatedAt: int64(source.Event.CreatedAt), Repository: repository, TaskID: taskID,
		MemoryID: memoryID, OrganizationCoordinate: organizationCoordinate, TeamCoordinate: teamCoordinate,
		GrantPrincipal: grantPrincipal,
		EntityType:     entityType, OperationDomain: domain, OperationSelector: selector, Import: importMetadata,
		Raw: append([]byte(nil), raw...), RawDigest: digest,
		Encoding: encoding, InputSequence: i.nextInputSequence(), FirstSeenAt: receivedAt(source),
	}

	effective, quarantine, err := i.existingAuthorization(ctx, record.EventID)
	if err != nil {
		return IngestResult{}, err
	}
	if effective {
		if err := i.observeExisting(ctx, record, source); err != nil {
			return IngestResult{}, err
		}
		return IngestResult{
			Status: IngestDuplicate, EventID: record.EventID, RawDigest: record.RawDigest,
			Task:   indexstore.TaskKey{Repository: repository, TaskID: taskID},
			Memory: indexstore.MemoryKey{Repository: repository, MemoryID: memoryID},
		}, nil
	}
	// A quarantined event is deliberately *not* short-circuited. Quarantine
	// means "this workspace could not settle it yet", and seeing the event again
	// is the cheapest occasion to try: policy may now be reachable, or -- the
	// case this cost was paid for -- the binary may now understand an entity an
	// older one retained as unsupported and left waiting for a rebuild that
	// re-decides nothing. The retained row is keyed by event ID and inserted
	// once, so re-driving it re-decides the event without re-ordering it.
	attempt := uint64(1)
	if quarantine.found {
		if err := i.observeExisting(ctx, record, source); err != nil {
			return IngestResult{}, err
		}
		attempt = quarantine.attempts + 1
	}

	return dispatch(record, attempt)
}

func sourceBytes(source SourceEnvelope) ([]byte, indexstore.RawEncoding, error) {
	encoding := source.Encoding
	if len(source.Raw) != 0 {
		if encoding == "" {
			encoding = indexstore.RawEncodingExactRelayWire
		}
		return append([]byte(nil), source.Raw...), encoding, nil
	}
	if source.Event == nil {
		if encoding == "" {
			encoding = indexstore.RawEncodingCanonicalNostrJSON
		}
		return []byte("null"), encoding, nil
	}
	raw, err := json.Marshal(source.Event)
	if err != nil {
		return nil, "", fmt.Errorf("canonicalize Nostr event: %w", err)
	}
	return raw, indexstore.RawEncodingCanonicalNostrJSON, nil
}

func receivedAt(source SourceEnvelope) time.Time {
	if !source.ReceivedAt.IsZero() {
		return source.ReceivedAt.UTC()
	}
	return time.Now().UTC()
}

func sourceStream(source SourceEnvelope) indexstore.RelayStream {
	switch source.Stream {
	case indexstore.RelayStreamCheckpoints, indexstore.RelayStreamEntities:
		return source.Stream
	default:
		return indexstore.RelayStreamOperations
	}
}

func (i *Indexer) rejectRaw(ctx context.Context, source SourceEnvelope, raw []byte, encoding indexstore.RawEncoding, digest string, stage indexstore.RejectStage, reason indexstore.ReasonCode) (IngestResult, error) {
	record := indexstore.RejectedInputRecord{
		RawDigest: digest, RawLength: int64(len(raw)), Stage: stage, Reason: reason,
		Encoding: encoding, FirstSeen: receivedAt(source),
	}
	if source.Event != nil {
		record.ClaimedID = source.Event.ID.Hex()
	}
	if int64(len(raw)) > i.options.MaxRejectedAuditBytes {
		record.Truncated = true
		prefixLength := i.options.MaxRejectedAuditBytes
		if prefixLength < 0 {
			prefixLength = 0
		}
		record.RawPrefix = append([]byte(nil), raw[:prefixLength]...)
	} else {
		record.Raw = append([]byte(nil), raw...)
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutRejectedInput(ctx, record); err != nil {
			return err
		}
		if source.Relay == "" {
			return nil
		}
		return tx.ObserveRejectedInput(ctx, indexstore.RejectedInputObservation{
			RawDigest: digest, Relay: source.Relay, Stream: sourceStream(source),
			FilterDigest: source.FilterDigest, ScanGeneration: source.ScanGeneration,
			FirstSeenAt: receivedAt(source), LastSeenAt: receivedAt(source), ObservationCount: 1,
		})
	})
	return IngestResult{Status: IngestRejected, RawDigest: digest, Reason: reason}, err
}

// existingQuarantine is what the index already knows about an event it has
// verified but not settled: that it is quarantined, and how many attempts have
// been spent on it, so a re-drive continues the count rather than restarting it.
type existingQuarantine struct {
	found    bool
	attempts uint64
}

func (i *Indexer) existingAuthorization(ctx context.Context, eventID string) (effective bool, quarantine existingQuarantine, err error) {
	err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		_, found, readErr := tx.ValidEvent(ctx, eventID)
		if readErr != nil || !found {
			return readErr
		}
		evidence, readErr := tx.AuthorizationEvidence(ctx, eventID)
		if readErr != nil {
			return readErr
		}
		for _, candidate := range evidence {
			if candidate.Effective {
				effective = true
				break
			}
		}
		record, quarantined, readErr := tx.Quarantine(ctx, eventID)
		if readErr != nil {
			return readErr
		}
		quarantine = existingQuarantine{found: quarantined, attempts: record.AttemptCount}
		return nil
	})
	return
}

func (i *Indexer) observeExisting(ctx context.Context, record indexstore.ValidEventRecord, source SourceEnvelope) error {
	if source.Relay == "" {
		return nil
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.ObserveValidEvent(ctx, validObservation(record, source))
	})
}

func validObservation(record indexstore.ValidEventRecord, source SourceEnvelope) indexstore.ValidEventObservation {
	seen := receivedAt(source)
	return indexstore.ValidEventObservation{
		EventID: record.EventID, Relay: source.Relay, RawDigest: record.RawDigest,
		Stream: sourceStream(source), FilterDigest: source.FilterDigest,
		ScanGeneration: source.ScanGeneration, FirstSeenAt: seen, LastSeenAt: seen, ObservationCount: 1,
	}
}
