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

// TemplateEntityPublishRequest carries one caller-signed template entity
// unchanged. The service never authors a template: what a task starts as, and
// what an outsider is allowed to say on a form, are statements by an identified
// authority, so they are signed by that authority on the wire.
type TemplateEntityPublishRequest struct {
	Repository string
	// ExpectedEventID is the current projected revision the caller believes it
	// is replacing. It is the optimistic-concurrency token; the payload's own
	// previous_event_id is the lineage claim, and both must agree with the
	// projection.
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// TemplatePreparingLedger is the optional preparation seam.
type TemplatePreparingLedger interface {
	PrepareTemplatePublish(context.Context, TemplateEntityPublishRequest) (*MutationBundle, error)
}

// TemplateStateRepository reads the projected template evidence a publication,
// a query, or an instantiation needs.
//
// LoadTemplateRevision is the only read an exact pin may use. It is a separate
// method from LoadTemplate rather than an option on it, so that no caller can
// reach "the current one" by leaving a field empty: a pinned reference that
// silently degraded to the current revision is the single failure this whole
// family is shaped to prevent.
type TemplateStateRepository interface {
	LoadTemplate(ctx context.Context, key indexstore.TemplateKey) (indexstore.TemplateRecord, bool, error)
	LoadTemplateRevision(ctx context.Context, repository, eventID string) (indexstore.TemplateRecord, bool, error)
	ListTemplates(ctx context.Context, query indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error)
}

// IndexstoreTemplateStateRepository reads projected templates from the same
// index the indexer writes, always from the active generation and always inside
// one transaction snapshot.
type IndexstoreTemplateStateRepository struct{ Store indexstore.Store }

func (r IndexstoreTemplateStateRepository) LoadTemplate(ctx context.Context, key indexstore.TemplateKey) (indexstore.TemplateRecord, bool, error) {
	if r.Store == nil {
		return indexstore.TemplateRecord{}, false, fmt.Errorf("template indexstore is unavailable")
	}
	var record indexstore.TemplateRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Template(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreTemplateStateRepository) LoadTemplateRevision(ctx context.Context, repository, eventID string) (indexstore.TemplateRecord, bool, error) {
	if r.Store == nil {
		return indexstore.TemplateRecord{}, false, fmt.Errorf("template indexstore is unavailable")
	}
	var record indexstore.TemplateRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.TemplateRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreTemplateStateRepository) ListTemplates(ctx context.Context, query indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("template indexstore is unavailable")
	}
	records := []indexstore.TemplateRecord{}
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListTemplates(ctx, generation, query)
		return e
	})
	return records, err
}

// TemplateMutationPreparer verifies caller-signed templates and assembles an
// immutable publication plan. It never signs, rewrites, or reorders a caller's
// bytes.
type TemplateMutationPreparer struct {
	State TemplateStateRepository
}

var _ TemplatePreparingLedger = (*TemplateMutationPreparer)(nil)

// PrepareTemplatePublish validates one signed template against the current
// projection and returns the bundle that publishes it byte-for-byte.
//
// Three separate claims are checked, and all three must hold: the caller's
// expected revision must be the projected one (optimistic concurrency), the
// payload's previous_event_id must name the same revision (lineage), and the
// new revision must preserve the identity earlier revisions already gave
// meaning to (succession). Re-submitting the identical event is Unchanged, so a
// retried command is idempotent rather than a conflict.
func (p *TemplateMutationPreparer) PrepareTemplatePublish(ctx context.Context, request TemplateEntityPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("template mutation state is unavailable")
	}
	entity, payload, coordinate, scope, err := validateTemplateEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("template repository mismatch")
	}
	if signer := strings.ToLower(strings.TrimSpace(request.CommandSigner)); signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal template signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("template command ID is required")
	}

	key := indexstore.TemplateKey{Repository: repository, Scope: scope, TemplateID: payload.TemplateID}
	current, found, err := p.State.LoadTemplate(ctx, key)
	if err != nil {
		return nil, err
	}
	expected := strings.TrimSpace(request.ExpectedEventID)
	submitted := request.SignedEntity.ID.Hex()
	unchanged := false
	resource := templateConflictResource(scope, payload.TemplateID)
	switch {
	case !found:
		if expected != "" {
			return nil, &ConflictError{Resource: resource, Reason: "stale_projection", ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			// A predecessor the projection has never seen cannot be verified,
			// and admitting it would let an unverifiable lineage claim through.
			return nil, &ConflictError{Resource: resource, Reason: "unknown_previous_revision", ExpectedEventID: payload.PreviousEventID}
		}
	case current.EventID == submitted:
		unchanged = true
	default:
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{Resource: resource, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: current.EventID}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{Resource: resource, Reason: "stale_revision", ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			// Replaceable events resolve by created_at. A revision stamped at or
			// before the one it replaces would never win, so publishing it would
			// report success for a change no reader will ever see.
			return nil, &ConflictError{Resource: resource, Reason: "stale_timestamp",
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt), ActualEventID: fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt))}
		}
		if err := protocol.ValidateTemplateRevisionSuccession(current.Template, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("template", request.CommandID, scope+"\x00"+payload.TemplateID, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindTemplate,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           templatePublishResult(payload, scope, coordinate, submitted, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateTemplateEntity proves a submitted event is a structurally valid,
// correctly identified, caller-signed template before any state is consulted.
func validateTemplateEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.TemplateV1, string, string, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.TemplateV1{}, "", "", fmt.Errorf("template has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.TemplateV1{}, "", "", err
	}
	if entity.Type != protocol.EntityTemplate {
		return nil, protocol.TemplateV1{}, "", "", fmt.Errorf("expected a template entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeTemplate(*entity)
	if err != nil {
		return nil, protocol.TemplateV1{}, "", "", err
	}
	scope, err := payload.Scope()
	if err != nil {
		return nil, protocol.TemplateV1{}, "", "", err
	}
	coordinate, err := protocol.TemplateCoordinate(event.PubKey.Hex(), scope, payload.TemplateID)
	if err != nil {
		return nil, protocol.TemplateV1{}, "", "", err
	}
	return entity, payload, coordinate, scope, nil
}

func templateConflictResource(scope, templateID string) string {
	return "template:" + scope + ":" + templateID
}

func templatePublishResult(payload protocol.TemplateV1, scope, coordinate, eventID string, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "scope": scope, "coordinate": coordinate,
		"template_id": payload.TemplateID, "variant": string(payload.Variant),
		"entity_event_id": eventID, "template_event_id": eventID, "unchanged": unchanged,
		"name": payload.Name,
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	if payload.Recurring() {
		result["recurring"] = true
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
