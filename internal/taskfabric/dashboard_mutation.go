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

// Stable dashboard conflict reasons, constants for the same reason the
// saved-view ones are: a client decides whether to retry, refetch, or stop on
// them.
const (
	DashboardConflictStaleProjection         = "stale_projection"
	DashboardConflictStaleRevision           = "stale_revision"
	DashboardConflictStaleTimestamp          = "stale_timestamp"
	DashboardConflictUnknownPreviousRevision = "unknown_previous_revision"
	DashboardConflictAlreadyExists           = "dashboard_already_exists"
	DashboardConflictAbsent                  = "dashboard_absent"
	DashboardConflictDeleted                 = "dashboard_deleted"
	DashboardConflictIdentityConflict        = "dashboard_identity_conflict"
)

// DashboardEntityPublishRequest carries one caller-signed dashboard entity
// unchanged. The service never authors a dashboard: what a person or a team
// renders is that author's statement, republished byte for byte.
type DashboardEntityPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// DashboardPreparingLedger is the optional preparation seam.
type DashboardPreparingLedger interface {
	PrepareDashboardCreate(context.Context, DashboardEntityPublishRequest) (*MutationBundle, error)
	PrepareDashboardUpdate(context.Context, DashboardEntityPublishRequest) (*MutationBundle, error)
	PrepareDashboardDelete(context.Context, DashboardEntityPublishRequest) (*MutationBundle, error)
}

// DashboardStateRepository reads the projected dashboard evidence a
// publication or a read needs.
type DashboardStateRepository interface {
	LoadDashboard(ctx context.Context, repository, coordinate string) (indexstore.DashboardRecord, bool, error)
	LoadDashboardRevision(ctx context.Context, repository, eventID string) (indexstore.DashboardRecord, bool, error)
	ListDashboards(ctx context.Context, query indexstore.DashboardQuery) ([]indexstore.DashboardRecord, error)
}

// IndexstoreDashboardStateRepository reads projected dashboard state from the
// same index the indexer writes, always from the active generation and inside
// one transaction snapshot.
type IndexstoreDashboardStateRepository struct{ Store indexstore.Store }

func (r IndexstoreDashboardStateRepository) LoadDashboard(ctx context.Context, repository, coordinate string) (indexstore.DashboardRecord, bool, error) {
	if r.Store == nil {
		return indexstore.DashboardRecord{}, false, fmt.Errorf("dashboard indexstore is unavailable")
	}
	key, err := indexstore.DashboardKeyForCoordinate(coordinate)
	if err != nil {
		return indexstore.DashboardRecord{}, false, err
	}
	if key.Repository != repository {
		return indexstore.DashboardRecord{}, false, fmt.Errorf("dashboard %s is not anchored in repository %s", coordinate, repository)
	}
	var record indexstore.DashboardRecord
	var found bool
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Dashboard(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreDashboardStateRepository) LoadDashboardRevision(ctx context.Context, repository, eventID string) (indexstore.DashboardRecord, bool, error) {
	if r.Store == nil {
		return indexstore.DashboardRecord{}, false, fmt.Errorf("dashboard indexstore is unavailable")
	}
	var record indexstore.DashboardRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.DashboardRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreDashboardStateRepository) ListDashboards(ctx context.Context, query indexstore.DashboardQuery) ([]indexstore.DashboardRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("dashboard indexstore is unavailable")
	}
	var records []indexstore.DashboardRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListDashboards(ctx, generation, query)
		return e
	})
	return records, err
}

// DashboardMutationPreparer verifies caller-signed dashboard entities and
// assembles an immutable publication plan. It never signs, rewrites, or
// reorders a caller's bytes.
type DashboardMutationPreparer struct {
	State DashboardStateRepository
}

var _ DashboardPreparingLedger = (*DashboardMutationPreparer)(nil)

func (p *DashboardMutationPreparer) PrepareDashboardCreate(ctx context.Context, request DashboardEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.DashboardActionCreate)
}

func (p *DashboardMutationPreparer) PrepareDashboardUpdate(ctx context.Context, request DashboardEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.DashboardActionUpdate)
}

func (p *DashboardMutationPreparer) PrepareDashboardDelete(ctx context.Context, request DashboardEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.DashboardActionDelete)
}

func (p *DashboardMutationPreparer) prepare(ctx context.Context, request DashboardEntityPublishRequest, want protocol.DashboardRevisionAction) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("dashboard mutation state is unavailable")
	}
	entity, payload, err := validateDashboardEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("dashboard repository mismatch")
	}
	if payload.Action != want {
		return nil, fmt.Errorf("dashboard %s requires a %q revision, got %q", want, want, payload.Action)
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal dashboard signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("dashboard command ID is required")
	}

	coordinate := payload.DashboardCoordinate
	current, found, err := p.State.LoadDashboard(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false

	if found && current.Coordinate != coordinate {
		// The identity exists under another author's root; publishing here
		// would produce an event at a `d` value that root already owns.
		return nil, &ConflictError{
			Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictIdentityConflict,
			ActualEventID: current.EventID,
		}
	}
	switch {
	case found && current.EventID == submitted:
		// An exact resubmission is the same statement, so a retried command is
		// idempotent rather than a conflict.
		unchanged = true
	case want.Root():
		if found {
			return nil, &ConflictError{
				Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictAlreadyExists,
				ActualEventID: current.EventID,
			}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictUnknownPreviousRevision, ExpectedEventID: payload.PreviousEventID}
		}
		// A root fixes the coordinate, so this signer must be the owner it
		// names: opening an identity in somebody else's name is a claim.
		rootCoordinate, coordinateErr := protocol.DashboardCoordinate(signer, payload.Scope, payload.ScopeToken, payload.ID)
		if coordinateErr != nil {
			return nil, coordinateErr
		}
		if rootCoordinate != coordinate {
			return nil, fmt.Errorf("a dashboard create must claim its own signer's root coordinate")
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictAbsent, ExpectedEventID: expected}
		}
		if current.Deleted() {
			return nil, &ConflictError{Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictDeleted, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			return nil, &ConflictError{
				Resource: dashboardConflictResource(coordinate), Reason: DashboardConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateDashboardRevisionSuccession(current.Dashboard, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("dashboard", string(want), request.CommandID, coordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindDashboard,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           dashboardResult(payload, coordinate, submitted, want, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateDashboardEntity proves a submitted event is a structurally valid,
// correctly identified, caller-signed dashboard entity before any state is
// consulted.
func validateDashboardEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.DashboardV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.DashboardV1{}, fmt.Errorf("dashboard has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.DashboardV1{}, err
	}
	if entity.Type != protocol.EntityDashboard {
		return nil, protocol.DashboardV1{}, fmt.Errorf("expected a dashboard entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeDashboard(*entity)
	if err != nil {
		return nil, protocol.DashboardV1{}, err
	}
	return entity, payload, nil
}

func dashboardConflictResource(coordinate string) string { return "dashboard:" + coordinate }

func dashboardResult(payload protocol.DashboardV1, coordinate, eventID string, action protocol.DashboardRevisionAction, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "coordinate": coordinate, "id": payload.ID,
		"entity_event_id": eventID, "dashboard_event_id": eventID,
		"operation": string(action), "unchanged": unchanged,
		"action": string(payload.Action), "name": payload.Name,
		"scope": string(payload.Scope), "scope_token": payload.ScopeToken,
		"owner": payload.Owner, "visibility": string(payload.Visibility),
		"widgets": len(payload.Widgets), "deleted": payload.Deleted(),
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
