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

// FormulaPublishRequest carries a caller-signed formula entity unchanged.
type FormulaPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type FormulaPreparingLedger interface {
	PrepareFormulaPublish(context.Context, FormulaPublishRequest) (*MutationBundle, error)
}

type FormulaStateRepository interface {
	LoadFormula(context.Context, indexstore.FormulaKey) (*indexstore.FormulaRecord, error)
}

type IndexstoreFormulaStateRepository struct{ Store indexstore.Store }

func (r IndexstoreFormulaStateRepository) LoadFormula(ctx context.Context, key indexstore.FormulaKey) (*indexstore.FormulaRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("formula indexstore is unavailable")
	}
	var out *indexstore.FormulaRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !found {
			return e
		}
		record, present, e := tx.Formula(ctx, key, generation)
		if e != nil || !present {
			return e
		}
		copy := record
		out = &copy
		return nil
	})
	return out, err
}

type FormulaMutationPreparer struct{ State FormulaStateRepository }

func (p *FormulaMutationPreparer) PrepareFormulaPublish(ctx context.Context, request FormulaPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("formula mutation state is unavailable")
	}
	entity, formula, err := validateFormulaPublishRequest(request)
	if err != nil {
		return nil, err
	}
	current, err := p.State.LoadFormula(ctx, indexstore.FormulaKey{Repository: request.Repository, FormulaID: formula.FormulaID})
	if err != nil {
		return nil, err
	}
	if current == nil {
		if request.ExpectedEventID != "" {
			return nil, &ConflictError{Resource: "formula", Reason: "stale_projection", ExpectedEventID: request.ExpectedEventID}
		}
	} else if request.ExpectedEventID == "" || request.ExpectedEventID != current.EventID {
		return nil, &ConflictError{Resource: "formula", Reason: "stale_projection", ExpectedEventID: request.ExpectedEventID, ActualEventID: current.EventID}
	}
	bundle := &MutationBundle{BundleID: stableMutationID("formula-bundle", request.CommandID, formula.FormulaID, formula.Revision, request.SignedEntity.ID.Hex()), Repository: request.Repository, ResourceKind: ResourceKindFormula, ResourceID: formula.FormulaID, EntityEvent: cloneBundleEventPointer(&request.SignedEntity), ResultFormula: &formula, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data)}
	if current != nil && current.EventID == request.SignedEntity.ID.Hex() {
		bundle.Unchanged = true
	}
	return cloneMutationBundle(bundle), nil
}

func decodeFormulaEntityParam(params map[string]any) (*gonostr.Event, *protocol.CollaborationEntity, protocol.FormulaV1, error) {
	raw, present := params["formula_event"]
	if !present || raw == nil {
		return nil, nil, protocol.FormulaV1{}, fmt.Errorf("formula_event is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, protocol.FormulaV1{}, err
	}
	var event gonostr.Event
	if err = json.Unmarshal(encoded, &event); err != nil {
		return nil, nil, protocol.FormulaV1{}, fmt.Errorf("decode formula_event: %w", err)
	}
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, nil, protocol.FormulaV1{}, fmt.Errorf("formula_event has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, nil, protocol.FormulaV1{}, err
	}
	formula, err := protocol.DecodeFormula(*entity)
	if err != nil {
		return nil, nil, protocol.FormulaV1{}, err
	}
	return &event, entity, formula, nil
}

func validateFormulaPublishRequest(request FormulaPublishRequest) (*protocol.CollaborationEntity, protocol.FormulaV1, error) {
	event := request.SignedEntity
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.FormulaV1{}, fmt.Errorf("formula entity has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.FormulaV1{}, err
	}
	formula, err := protocol.DecodeFormula(*entity)
	if err != nil {
		return nil, protocol.FormulaV1{}, err
	}
	if strings.TrimSpace(request.Repository) == "" || entity.Scope != request.Repository {
		return nil, protocol.FormulaV1{}, fmt.Errorf("formula entity repository mismatch")
	}
	if signer := strings.ToLower(strings.TrimSpace(request.CommandSigner)); signer == "" || signer != event.PubKey.Hex() {
		return nil, protocol.FormulaV1{}, fmt.Errorf("command signer must equal formula entity signer")
	}
	if request.CommandID == "" {
		return nil, protocol.FormulaV1{}, fmt.Errorf("formula command ID is required")
	}
	return entity, formula, nil
}
