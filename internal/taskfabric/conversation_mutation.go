package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type ConversationMutationRequest struct {
	Repository             string
	ExpectedFrontierDigest string
	SignedOperation        gonostr.Event
	CommandID              string
	CommandSigner          string
}

type ConversationOriginsPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type ConversationPreparingLedger interface {
	PrepareConversationLink(context.Context, ConversationMutationRequest) (*MutationBundle, error)
	PrepareConversationUnlink(context.Context, ConversationMutationRequest) (*MutationBundle, error)
	PrepareConversationOriginsSet(context.Context, ConversationOriginsPublishRequest) (*MutationBundle, error)
}

type ConversationStateRepository interface {
	LoadConversation(context.Context, indexstore.ConversationTargetKey) (indexstore.ConversationProjectionRecord, bool, error)
	LoadConversationOrigins(context.Context, string) (indexstore.ConversationOriginsRecord, bool, error)
	LoadConversationOriginsRevision(context.Context, string, string) (indexstore.ConversationOriginsRecord, bool, error)
	LoadConversationCustomer(context.Context, string, string) (indexstore.CustomerRecord, bool, error)
	ConversationTargetExists(context.Context, indexstore.ConversationTargetKey) (bool, error)
}

type IndexstoreConversationStateRepository struct{ Store indexstore.Store }

func (r IndexstoreConversationStateRepository) view(ctx context.Context, repository string, fn func(indexstore.ReadTx, string) error) error {
	if r.Store == nil {
		return fmt.Errorf("conversation indexstore is unavailable")
	}
	return r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		return fn(tx, generation)
	})
}
func (r IndexstoreConversationStateRepository) LoadConversation(ctx context.Context, key indexstore.ConversationTargetKey) (record indexstore.ConversationProjectionRecord, found bool, err error) {
	err = r.view(ctx, key.Repository, func(tx indexstore.ReadTx, g string) error {
		var e error
		record, found, e = tx.ConversationProjection(ctx, key, g)
		return e
	})
	return
}
func (r IndexstoreConversationStateRepository) LoadConversationOrigins(ctx context.Context, repository string) (record indexstore.ConversationOriginsRecord, found bool, err error) {
	err = r.view(ctx, repository, func(tx indexstore.ReadTx, g string) error {
		var e error
		record, found, e = tx.ConversationOrigins(ctx, repository, g)
		return e
	})
	return
}
func (r IndexstoreConversationStateRepository) LoadConversationOriginsRevision(ctx context.Context, repository, eventID string) (record indexstore.ConversationOriginsRecord, found bool, err error) {
	err = r.view(ctx, repository, func(tx indexstore.ReadTx, g string) error {
		var e error
		record, found, e = tx.ConversationOriginsRevision(ctx, repository, g, eventID)
		return e
	})
	return
}
func (r IndexstoreConversationStateRepository) LoadConversationCustomer(ctx context.Context, repository, coordinate string) (record indexstore.CustomerRecord, found bool, err error) {
	key, err := indexstore.CustomerKeyForCoordinate(coordinate)
	if err != nil || key.Repository != repository {
		return record, false, err
	}
	err = r.view(ctx, repository, func(tx indexstore.ReadTx, g string) error {
		var e error
		record, found, e = tx.Customer(ctx, key, g)
		return e
	})
	return
}
func (r IndexstoreConversationStateRepository) ConversationTargetExists(ctx context.Context, key indexstore.ConversationTargetKey) (found bool, err error) {
	err = r.view(ctx, key.Repository, func(tx indexstore.ReadTx, g string) error {
		var e error
		if key.Kind == protocol.ConversationTargetTask {
			_, found, e = tx.Task(ctx, indexstore.TaskKey{Repository: key.Repository, TaskID: key.Target}, g)
		} else {
			intake, parseErr := indexstore.IntakeRequestKeyForCoordinate(key.Target)
			if parseErr != nil {
				return parseErr
			}
			_, found, e = tx.IntakeTriage(ctx, intake, g)
		}
		return e
	})
	return
}

type ConversationMutationPreparer struct{ State ConversationStateRepository }

var _ ConversationPreparingLedger = (*ConversationMutationPreparer)(nil)

func (p *ConversationMutationPreparer) PrepareConversationLink(ctx context.Context, request ConversationMutationRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.OpConversationLink)
}
func (p *ConversationMutationPreparer) PrepareConversationUnlink(ctx context.Context, request ConversationMutationRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.OpConversationUnlink)
}

func (p *ConversationMutationPreparer) prepare(ctx context.Context, request ConversationMutationRequest, want protocol.OperationName) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("conversation mutation state is unavailable")
	}
	op, payload, err := validateSignedConversationOperation(request.SignedOperation)
	if err != nil {
		return nil, err
	}
	if op.Op != want {
		return nil, fmt.Errorf("conversation operation does not match method")
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || op.Repository != repository {
		return nil, fmt.Errorf("conversation repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedOperation.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal conversation operation signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("conversation command ID is required")
	}
	key := indexstore.ConversationTargetKey{Repository: repository, Kind: payload.TargetKind, Target: payload.Target}
	exists, err := p.State.ConversationTargetExists(ctx, key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_target_absent"}
	}
	current, found, err := p.State.LoadConversation(ctx, key)
	if err != nil {
		return nil, err
	}
	frontier := protocol.FrontierDigest(nil)
	if found {
		if current.Completeness != indexstore.CompletenessComplete {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "unsettled_conversation_frontier"}
		}
		frontier = current.FrontierDigest
	}
	expected := strings.TrimSpace(request.ExpectedFrontierDigest)
	if expected != frontier || payload.PreviousFrontierDigest != frontier {
		return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "stale_conversation_frontier", ExpectedEventID: expected, ActualEventID: frontier}
	}
	present := false
	if found {
		for _, reference := range current.References {
			if reference.ReferenceID == payload.ReferenceID {
				present = true
				break
			}
		}
	}
	if want == protocol.OpConversationLink {
		if present {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_reference_exists"}
		}
		if found && len(current.References) >= protocol.MaxConversationReferences {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_limit"}
		}
		origins, ok, err := p.State.LoadConversationOrigins(ctx, repository)
		if err != nil {
			return nil, err
		}
		if !ok || origins.Completeness != indexstore.CompletenessComplete {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_origins_unavailable"}
		}
		pinned, ok, err := p.State.LoadConversationOriginsRevision(ctx, repository, payload.OriginsEventID)
		if err != nil {
			return nil, err
		}
		if !ok || pinned.EventID != origins.EventID {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "stale_conversation_origins", ActualEventID: origins.EventID}
		}
		if !protocol.ConversationOriginAllowed(pinned.Origins, payload.Reference.URL) {
			return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_origin_denied"}
		}
		if key.Kind == protocol.ConversationTargetTask {
			customer, ok, err := p.State.LoadConversationCustomer(ctx, repository, payload.Customer)
			if err != nil {
				return nil, err
			}
			if !ok || customer.EventID != payload.CustomerEventID || customer.Customer.Archived() {
				return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "stale_customer_revision"}
			}
			linked := false
			for _, link := range customer.Customer.RequestLinks {
				if link.Kind == protocol.CustomerRequestTask && link.Ref == key.Target {
					linked = true
					break
				}
			}
			if !linked {
				return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "customer_link_absent"}
			}
		}
	} else if !present {
		return nil, &ConflictError{Resource: "conversation:" + payload.Target, Reason: "conversation_reference_absent"}
	}
	result, _ := json.Marshal(map[string]any{"repository": repository, "target_kind": payload.TargetKind, "target": payload.Target, "reference_id": payload.ReferenceID, "operation": want, "event_id": request.SignedOperation.ID.Hex()})
	bundle := &MutationBundle{BundleID: stableMutationID("conversation", string(want), request.CommandID, payload.Target, request.SignedOperation.ID.Hex()), Repository: repository, ResourceKind: ResourceKindConversation, ResourceID: payload.Target, Operations: []PreparedOperation{{Event: cloneBundleEvent(request.SignedOperation), Authorization: triageAuthorization()}}, ExpectedFrontier: append([]string(nil), op.Parents...), LegacyResult: result}
	return cloneMutationBundle(bundle), nil
}

func (h *Handler) dispatchConversationQuery(ctx context.Context, params map[string]any) (any, error) {
	if h == nil || h.Conversations == nil {
		return nil, fmt.Errorf("conversation index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	kind := protocol.ConversationTargetKind(stringParam(params, "target_kind"))
	target := stringParam(params, "target")
	if repository == "" || !kind.Valid() || target == "" {
		return nil, fmt.Errorf("conversation target is invalid")
	}
	record, found, err := h.Conversations.LoadConversation(ctx, indexstore.ConversationTargetKey{Repository: repository, Kind: kind, Target: target})
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]any{"repository": repository, "target_kind": kind, "target": target, "references": []indexstore.ConversationReferenceState{}, "frontier_digest": protocol.FrontierDigest(nil)}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("conversation projection is incomplete")
	}
	return record, nil
}

func validateSignedConversationOperation(event gonostr.Event) (protocol.Operation, protocol.ConversationMutationV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return protocol.Operation{}, protocol.ConversationMutationV1{}, fmt.Errorf("conversation operation has an invalid NIP-01 identity or signature")
	}
	op, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return protocol.Operation{}, protocol.ConversationMutationV1{}, err
	}
	payload, err := protocol.DecodeConversationMutation(*op)
	return *op, payload, err
}

func (p *ConversationMutationPreparer) PrepareConversationOriginsSet(ctx context.Context, request ConversationOriginsPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("conversation mutation state is unavailable")
	}
	if request.SignedEntity.ID == gonostr.ZeroID || !request.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedEntity)) {
		return nil, fmt.Errorf("conversation origins have an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if entity.Type != protocol.EntityConversationOrigins {
		return nil, fmt.Errorf("expected conversation origins entity")
	}
	payload, err := protocol.DecodeConversationOrigins(*entity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("conversation origins repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal conversation origins signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("conversation origins command ID is required")
	}
	current, found, err := p.State.LoadConversationOrigins(ctx, repository)
	if err != nil {
		return nil, err
	}
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := found && current.EventID == request.SignedEntity.ID.Hex()
	if !unchanged && ((found && expected != current.EventID) || (!found && expected != "")) {
		actual := ""
		if found {
			actual = current.EventID
		}
		return nil, &ConflictError{Resource: "conversation-origins:" + repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if found && !unchanged && int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
		return nil, &ConflictError{Resource: "conversation-origins:" + repository, Reason: "stale_timestamp"}
	}
	result, _ := json.Marshal(map[string]any{"repository": repository, "origins_event_id": request.SignedEntity.ID.Hex(), "origins": payload.Origins, "unchanged": unchanged})
	bundle := &MutationBundle{BundleID: stableMutationID("conversation-origins", request.CommandID, request.SignedEntity.ID.Hex()), Repository: repository, ResourceKind: ResourceKindConversationOrigins, ResourceID: repository, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data)}
	return cloneMutationBundle(bundle), nil
}
