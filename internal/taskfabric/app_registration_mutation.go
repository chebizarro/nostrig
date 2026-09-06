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

// Stable app-registration conflict reasons. They are constants for the same
// reason every other family's are: a client decides whether to retry, refetch,
// or stop on them.
const (
	AppRegistrationConflictStaleProjection         = "stale_projection"
	AppRegistrationConflictStaleRevision           = "stale_revision"
	AppRegistrationConflictStaleTimestamp          = "stale_timestamp"
	AppRegistrationConflictUnknownPreviousRevision = "unknown_previous_revision"
	AppRegistrationConflictAlreadyExists           = "app_already_registered"
	AppRegistrationConflictAbsent                  = "app_absent"
	AppRegistrationConflictRevoked                 = "app_revoked"
	AppRegistrationConflictIdentityConflict        = "app_identity_conflict"
	AppRegistrationConflictOriginsUnavailable      = "app_origins_unavailable"
	AppRegistrationConflictStaleOrigins            = "stale_app_origins"
	AppRegistrationConflictOriginDenied            = "app_origin_denied"
)

// AppRegistrationPublishRequest carries one caller-signed app registration
// unchanged. The service never authors a registration: which third parties may
// integrate is the repository owner's statement, republished byte for byte.
type AppRegistrationPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// AppRegistrationPreparingLedger is the optional preparation seam.
type AppRegistrationPreparingLedger interface {
	PrepareAppRegister(context.Context, AppRegistrationPublishRequest) (*MutationBundle, error)
	PrepareAppUpdate(context.Context, AppRegistrationPublishRequest) (*MutationBundle, error)
	PrepareAppRevoke(context.Context, AppRegistrationPublishRequest) (*MutationBundle, error)
}

// AppRegistrationStateRepository reads the projected evidence a publication or
// a read needs: the app lineage itself, and the signed HTTPS-origin allowlist
// every registration is measured against.
type AppRegistrationStateRepository interface {
	LoadAppRegistration(ctx context.Context, repository, coordinate string) (indexstore.AppRegistrationRecord, bool, error)
	LoadAppRegistrationRevision(ctx context.Context, repository, eventID string) (indexstore.AppRegistrationRecord, bool, error)
	ListAppRegistrations(ctx context.Context, query indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error)
	LoadAppOrigins(ctx context.Context, repository string) (indexstore.ConversationOriginsRecord, bool, error)
	LoadAppOriginsRevision(ctx context.Context, repository, eventID string) (indexstore.ConversationOriginsRecord, bool, error)
}

// IndexstoreAppRegistrationStateRepository reads projected app state from the
// same index the indexer writes, always from the active generation and inside
// one transaction snapshot.
type IndexstoreAppRegistrationStateRepository struct{ Store indexstore.Store }

func (r IndexstoreAppRegistrationStateRepository) LoadAppRegistration(ctx context.Context, repository, coordinate string) (indexstore.AppRegistrationRecord, bool, error) {
	if r.Store == nil {
		return indexstore.AppRegistrationRecord{}, false, fmt.Errorf("app registration indexstore is unavailable")
	}
	key, err := indexstore.AppRegistrationKeyForCoordinate(coordinate)
	if err != nil {
		return indexstore.AppRegistrationRecord{}, false, err
	}
	if key.Repository != repository {
		return indexstore.AppRegistrationRecord{}, false, fmt.Errorf("app %s is not anchored in repository %s", coordinate, repository)
	}
	var record indexstore.AppRegistrationRecord
	var found bool
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.AppRegistration(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreAppRegistrationStateRepository) LoadAppRegistrationRevision(ctx context.Context, repository, eventID string) (indexstore.AppRegistrationRecord, bool, error) {
	if r.Store == nil {
		return indexstore.AppRegistrationRecord{}, false, fmt.Errorf("app registration indexstore is unavailable")
	}
	var record indexstore.AppRegistrationRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.AppRegistrationRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreAppRegistrationStateRepository) ListAppRegistrations(ctx context.Context, query indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("app registration indexstore is unavailable")
	}
	var records []indexstore.AppRegistrationRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListAppRegistrations(ctx, generation, query)
		return e
	})
	return records, err
}

func (r IndexstoreAppRegistrationStateRepository) LoadAppOrigins(ctx context.Context, repository string) (record indexstore.ConversationOriginsRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("app registration indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ConversationOrigins(ctx, repository, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreAppRegistrationStateRepository) LoadAppOriginsRevision(ctx context.Context, repository, eventID string) (record indexstore.ConversationOriginsRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("app registration indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ConversationOriginsRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

// AppRegistrationMutationPreparer verifies caller-signed app registrations and
// assembles an immutable publication plan. It never signs, rewrites, or
// reorders a caller's bytes.
type AppRegistrationMutationPreparer struct {
	State AppRegistrationStateRepository
}

var _ AppRegistrationPreparingLedger = (*AppRegistrationMutationPreparer)(nil)

func (p *AppRegistrationMutationPreparer) PrepareAppRegister(ctx context.Context, request AppRegistrationPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.AppRegistrationRegister)
}

func (p *AppRegistrationMutationPreparer) PrepareAppUpdate(ctx context.Context, request AppRegistrationPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.AppRegistrationUpdate)
}

func (p *AppRegistrationMutationPreparer) PrepareAppRevoke(ctx context.Context, request AppRegistrationPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, protocol.AppRegistrationRevoke)
}

func (p *AppRegistrationMutationPreparer) prepare(ctx context.Context, request AppRegistrationPublishRequest, want protocol.AppRegistrationAction) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("app registration mutation state is unavailable")
	}
	entity, payload, err := validateAppRegistrationEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("app registration repository mismatch")
	}
	if payload.Action != want {
		return nil, fmt.Errorf("app %s requires a %q revision, got %q", want, want, payload.Action)
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal app registration signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("app registration command ID is required")
	}
	// Owner-only, checked here as well as in the indexer authorizer: refusing
	// at submission tells the caller why, and refusing at ingest keeps the
	// projection honest about an event that reached a relay another way.
	if err := protocol.ValidateAppRegistrationSigner(payload, signer); err != nil {
		return nil, err
	}

	coordinate := payload.AppCoordinate
	current, found, err := p.State.LoadAppRegistration(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false

	if found && current.Coordinate != coordinate {
		return nil, &ConflictError{
			Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictIdentityConflict,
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
				Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictAlreadyExists,
				ActualEventID: current.EventID,
			}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictUnknownPreviousRevision, ExpectedEventID: payload.PreviousEventID}
		}
		rootCoordinate, coordinateErr := protocol.AppRegistrationCoordinate(signer, payload.Repository, payload.ID)
		if coordinateErr != nil {
			return nil, coordinateErr
		}
		if rootCoordinate != coordinate {
			return nil, fmt.Errorf("an app registration must claim its own signer's root coordinate")
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictAbsent, ExpectedEventID: expected}
		}
		if current.Revoked() {
			return nil, &ConflictError{Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictRevoked, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			return nil, &ConflictError{
				Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateAppRegistrationSuccession(current.App, payload); err != nil {
			return nil, err
		}
	}

	if !unchanged {
		if err := p.admitOrigins(ctx, repository, coordinate, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("app-registration", string(want), request.CommandID, coordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindAppRegistration,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           appRegistrationResult(payload, coordinate, submitted, want, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// admitOrigins enforces the signed HTTPS-origin allowlist at submission.
//
// The registration pins the exact allowlist revision it was authored against
// and the pin must be the CURRENT one, exactly as a conversation link's is: a
// submission measured against a superseded allowlist is stale evidence, and
// telling the caller so is more honest than admitting it and letting the
// indexer decide the question a second time.
//
// A revocation is exempt. Its predecessor already passed this check, its
// tombstone may change nothing but revoked_at, and an app whose origin has
// since left the allowlist is precisely the app an owner most needs to be able
// to revoke.
func (p *AppRegistrationMutationPreparer) admitOrigins(ctx context.Context, repository, coordinate string, payload protocol.AppRegistrationV1) error {
	if payload.Action.Terminal() {
		return nil
	}
	current, found, err := p.State.LoadAppOrigins(ctx, repository)
	if err != nil {
		return err
	}
	if !found || current.Completeness != indexstore.CompletenessComplete {
		return &ConflictError{Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictOriginsUnavailable}
	}
	pinned, found, err := p.State.LoadAppOriginsRevision(ctx, repository, payload.OriginsEventID)
	if err != nil {
		return err
	}
	if !found || pinned.EventID != current.EventID {
		return &ConflictError{
			Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictStaleOrigins,
			ExpectedEventID: payload.OriginsEventID, ActualEventID: current.EventID,
		}
	}
	if origin, ok := protocol.AppRegistrationOriginsAllowed(pinned.Origins, payload); !ok {
		return &ConflictError{
			Resource: appConflictResource(coordinate), Reason: AppRegistrationConflictOriginDenied,
			ActualEventID: origin,
		}
	}
	return nil
}

// validateAppRegistrationEntity proves a submitted event is a structurally
// valid, correctly identified, caller-signed app registration before any state
// is consulted.
func validateAppRegistrationEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.AppRegistrationV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.AppRegistrationV1{}, fmt.Errorf("app registration has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.AppRegistrationV1{}, err
	}
	if entity.Type != protocol.EntityAppRegistration {
		return nil, protocol.AppRegistrationV1{}, fmt.Errorf("expected an app registration entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeAppRegistration(*entity)
	if err != nil {
		return nil, protocol.AppRegistrationV1{}, err
	}
	return entity, payload, nil
}

func appConflictResource(coordinate string) string { return "app:" + coordinate }

func appRegistrationResult(payload protocol.AppRegistrationV1, coordinate, eventID string, action protocol.AppRegistrationAction, unchanged bool) json.RawMessage {
	profiles := make([]string, 0, len(payload.ScopeProfiles))
	for _, profile := range payload.ScopeProfiles {
		profiles = append(profiles, string(profile))
	}
	result := map[string]any{
		"repository": payload.Repository, "coordinate": coordinate, "id": payload.ID,
		"entity_event_id": eventID, "app_event_id": eventID,
		"operation": string(action), "unchanged": unchanged,
		"action": string(payload.Action), "name": payload.Name,
		"homepage_url": payload.HomepageURL, "contact_pubkey": payload.ContactPubKey,
		"redirect_uri_patterns": payload.RedirectURIPatterns, "scope_profiles": profiles,
		"origins_event_id": payload.OriginsEventID, "revoked": payload.Revoked(),
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

// appRegistrationMethodActions is the exact signed action each command
// accepts, the wire-level half of the rule the preparer enforces.
var appRegistrationMethodActions = map[string]protocol.AppRegistrationAction{
	"app/register": protocol.AppRegistrationRegister,
	"app/update":   protocol.AppRegistrationUpdate,
	"app/revoke":   protocol.AppRegistrationRevoke,
}

func requireAppRegistrationMethodScope(method string, payload protocol.AppRegistrationV1) error {
	want, ok := appRegistrationMethodActions[method]
	if !ok {
		return fmt.Errorf("method %s has no app registration action", method)
	}
	if payload.Action != want {
		return fmt.Errorf("%s requires a %q revision, got %q", method, want, payload.Action)
	}
	return nil
}
