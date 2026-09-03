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

// Stable saved-view conflict reasons. They are constants because a client
// decides whether to retry, refetch, or stop on them, and a reworded string
// would be a silent behaviour change on the far side of the wire.
const (
	// SavedViewConflictStaleProjection means the caller's expected revision is
	// not the projected one.
	SavedViewConflictStaleProjection = "stale_projection"
	// SavedViewConflictStaleRevision means the payload's lineage claim
	// disagrees with the projection.
	SavedViewConflictStaleRevision = "stale_revision"
	// SavedViewConflictStaleTimestamp means the successor is stamped at or
	// before the revision it replaces, so no reader would ever prefer it.
	SavedViewConflictStaleTimestamp = "stale_timestamp"
	// SavedViewConflictUnknownPreviousRevision means the payload cites a
	// predecessor this workspace has never projected.
	SavedViewConflictUnknownPreviousRevision = "unknown_previous_revision"
	// SavedViewConflictAlreadyExists means a root names an identity that is
	// already projected.
	SavedViewConflictAlreadyExists = "view_already_exists"
	// SavedViewConflictAbsent means a successor names an identity that is not
	// projected at all.
	SavedViewConflictAbsent = "view_absent"
	// SavedViewConflictDeleted means the view is a tombstone and terminal.
	SavedViewConflictDeleted = "view_deleted"
	// SavedViewConflictIdentityConflict means the logical identity this view
	// claims is already held by a different author's root.
	SavedViewConflictIdentityConflict = "view_identity_conflict"
)

// SavedViewEntityPublishRequest carries one caller-signed view entity
// unchanged. The service never authors a view: what a person or a team looks at
// is that author's statement, so it is signed by them on the wire and
// republished byte for byte.
type SavedViewEntityPublishRequest struct {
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

// SavedViewPreparingLedger is the optional preparation seam.
type SavedViewPreparingLedger interface {
	PrepareSavedViewCreate(context.Context, SavedViewEntityPublishRequest) (*MutationBundle, error)
	PrepareSavedViewShare(context.Context, SavedViewEntityPublishRequest) (*MutationBundle, error)
	PrepareSavedViewUpdate(context.Context, SavedViewEntityPublishRequest) (*MutationBundle, error)
	PrepareSavedViewDelete(context.Context, SavedViewEntityPublishRequest) (*MutationBundle, error)
}

// SavedViewStateRepository reads the projected view evidence a publication or a
// read needs. The generation-scoped projection that satisfies it is owned by
// the indexer workstream; this package only states what it needs to read.
type SavedViewStateRepository interface {
	LoadSavedView(ctx context.Context, repository, coordinate string) (indexstore.SavedViewRecord, bool, error)
	LoadSavedViewRevision(ctx context.Context, repository, eventID string) (indexstore.SavedViewRecord, bool, error)
	ListSavedViews(ctx context.Context, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error)
}

// IndexstoreSavedViewStateRepository reads projected view state from the same
// index the indexer writes, always from the active generation and always inside
// one transaction snapshot.
type IndexstoreSavedViewStateRepository struct{ Store indexstore.Store }

func (r IndexstoreSavedViewStateRepository) LoadSavedView(ctx context.Context, repository, coordinate string) (indexstore.SavedViewRecord, bool, error) {
	if r.Store == nil {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("saved view indexstore is unavailable")
	}
	key, err := indexstore.SavedViewKeyForCoordinate(coordinate)
	if err != nil {
		return indexstore.SavedViewRecord{}, false, err
	}
	if key.Repository != repository {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("saved view %s is not anchored in repository %s", coordinate, repository)
	}
	var record indexstore.SavedViewRecord
	var found bool
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.SavedView(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreSavedViewStateRepository) LoadSavedViewRevision(ctx context.Context, repository, eventID string) (indexstore.SavedViewRecord, bool, error) {
	if r.Store == nil {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("saved view indexstore is unavailable")
	}
	var record indexstore.SavedViewRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.SavedViewRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreSavedViewStateRepository) ListSavedViews(ctx context.Context, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("saved view indexstore is unavailable")
	}
	var records []indexstore.SavedViewRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListSavedViews(ctx, generation, query)
		return e
	})
	return records, err
}

// SavedViewMutationPreparer verifies caller-signed view entities and assembles
// an immutable publication plan. It never signs, rewrites, or reorders a
// caller's bytes.
type SavedViewMutationPreparer struct {
	State SavedViewStateRepository
}

var _ SavedViewPreparingLedger = (*SavedViewMutationPreparer)(nil)

func (p *SavedViewMutationPreparer) PrepareSavedViewCreate(ctx context.Context, request SavedViewEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, savedViewMutationCreate)
}

func (p *SavedViewMutationPreparer) PrepareSavedViewShare(ctx context.Context, request SavedViewEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, savedViewMutationShare)
}

func (p *SavedViewMutationPreparer) PrepareSavedViewUpdate(ctx context.Context, request SavedViewEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, savedViewMutationUpdate)
}

func (p *SavedViewMutationPreparer) PrepareSavedViewDelete(ctx context.Context, request SavedViewEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, savedViewMutationDelete)
}

type savedViewMutationMode string

const (
	savedViewMutationCreate savedViewMutationMode = "create"
	savedViewMutationShare  savedViewMutationMode = "share"
	savedViewMutationUpdate savedViewMutationMode = "update"
	savedViewMutationDelete savedViewMutationMode = "delete"
)

// savedViewModeActions is the exact signed action each command accepts. The
// command and the payload must agree about which transition is happening,
// because the action is what a signed grant's method scope is checked against:
// without this, a share could be published with create authority.
var savedViewModeActions = map[savedViewMutationMode]protocol.SavedViewRevisionAction{
	savedViewMutationCreate: protocol.SavedViewActionCreate,
	savedViewMutationShare:  protocol.SavedViewActionShare,
	savedViewMutationUpdate: protocol.SavedViewActionUpdate,
	savedViewMutationDelete: protocol.SavedViewActionDelete,
}

func (p *SavedViewMutationPreparer) prepare(ctx context.Context, request SavedViewEntityPublishRequest, mode savedViewMutationMode) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("saved view mutation state is unavailable")
	}
	entity, payload, err := validateSavedViewEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("saved view repository mismatch")
	}
	want, ok := savedViewModeActions[mode]
	if !ok {
		return nil, fmt.Errorf("saved view mode %q has no registered action", mode)
	}
	if payload.Action != want {
		return nil, fmt.Errorf("saved view %s requires a %q revision, got %q", mode, want, payload.Action)
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal saved view signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("saved view command ID is required")
	}

	coordinate := payload.ViewCoordinate
	current, found, err := p.State.LoadSavedView(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false

	if found && current.Coordinate != coordinate {
		// The identity exists under another author's root. Publishing here would
		// produce an event at a `d` value that root already owns, so a relay
		// would keep only one of them and this workspace would report a view no
		// reader could resolve.
		return nil, &ConflictError{
			Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictIdentityConflict,
			ActualEventID: current.EventID,
		}
	}
	switch {
	case found && current.EventID == submitted:
		// An exact resubmission is the same statement, so a retried command is
		// idempotent rather than a conflict. It is checked before succession so
		// a retried revision is not refused for replacing itself.
		unchanged = true
	case want.Root():
		if found {
			return nil, &ConflictError{
				Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictAlreadyExists,
				ActualEventID: current.EventID,
			}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictUnknownPreviousRevision, ExpectedEventID: payload.PreviousEventID}
		}
		// A root fixes the coordinate, so this signer must be the owner it
		// names: opening an identity in somebody else's name is a claim rather
		// than a fact, and every intent and subscription would then resolve to a
		// view its supposed owner never wrote.
		rootCoordinate, coordinateErr := protocol.SavedViewCoordinate(signer, payload.Scope, payload.ScopeToken, payload.ID)
		if coordinateErr != nil {
			return nil, coordinateErr
		}
		if rootCoordinate != coordinate {
			return nil, fmt.Errorf("a saved view %s must claim its own signer's root coordinate", mode)
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictAbsent, ExpectedEventID: expected}
		}
		if current.Deleted() {
			// Deletion is terminal: a successor would resurrect an identity
			// every reader has been told is spent.
			return nil, &ConflictError{Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictDeleted, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			// Replaceable events resolve by created_at. A revision stamped at or
			// before the one it replaces would never win, so publishing it would
			// report success for a change no reader will ever see.
			return nil, &ConflictError{
				Resource: savedViewConflictResource(coordinate), Reason: SavedViewConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateSavedViewRevisionSuccession(current.View, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("saved-view", string(mode), request.CommandID, coordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindSavedView,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           savedViewResult(payload, coordinate, submitted, mode, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateSavedViewEntity proves a submitted event is a structurally valid,
// correctly identified, caller-signed saved-view entity before any state is
// consulted.
func validateSavedViewEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.SavedViewV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.SavedViewV1{}, fmt.Errorf("saved view has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.SavedViewV1{}, err
	}
	if entity.Type != protocol.EntitySavedView {
		return nil, protocol.SavedViewV1{}, fmt.Errorf("expected a saved view entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeSavedView(*entity)
	if err != nil {
		return nil, protocol.SavedViewV1{}, err
	}
	return entity, payload, nil
}

func savedViewConflictResource(coordinate string) string { return "view:" + coordinate }

func savedViewResult(payload protocol.SavedViewV1, coordinate, eventID string, mode savedViewMutationMode, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "coordinate": coordinate, "id": payload.ID,
		"entity_event_id": eventID, "view_event_id": eventID,
		"operation": string(mode), "unchanged": unchanged,
		"action": string(payload.Action), "name": payload.Name,
		"scope": string(payload.Scope), "scope_token": payload.ScopeToken,
		"owner": payload.Owner, "visibility": string(payload.Visibility),
		"time_zone": payload.TimeZone, "deleted": payload.Deleted(),
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	if payload.SourceView != "" {
		result["source_view"] = payload.SourceView
		result["source_view_event_id"] = payload.SourceViewEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
