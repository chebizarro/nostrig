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

// Stable notification-state conflict reasons. A caller branches on these, never
// on a message.
const (
	NotificationStateConflictStaleProjection = "stale_projection"
	NotificationStateConflictStaleRevision   = "stale_revision"
	NotificationStateConflictStaleTimestamp  = "stale_timestamp"
	// NotificationStateConflictOwnerMismatch means the signed entity belongs to
	// a different principal than the one whose state is being replaced.
	NotificationStateConflictOwnerMismatch = "owner_mismatch"
	// InboxConflictDismissed means a successor names a notification its owner
	// has already dismissed. Dismissal is terminal, so reviving one would put
	// the same notification in one inbox twice with no way to tell which state
	// a reader is looking at.
	InboxConflictDismissed = "inbox_dismissed"
	// InboxConflictActionFieldChanged means a successor moved a field its own
	// action does not name.
	//
	// The entity is complete state rather than a delta, so a snooze that
	// omitted the read mark would clear it. The service will not quietly
	// preserve it -- that would mean authoring bytes the caller did not sign --
	// so it refuses and tells the caller to restate what they meant.
	InboxConflictActionFieldChanged = "inbox_action_field_changed"
)

// NotificationPreferencesPublishRequest carries one owner-signed preference
// document unchanged.
type NotificationPreferencesPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// InboxStatePublishRequest carries one owner-signed inbox revision unchanged.
type InboxStatePublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// NotificationStatePreparingLedger is the optional preparation seam.
type NotificationStatePreparingLedger interface {
	PrepareNotificationPreferences(context.Context, NotificationPreferencesPublishRequest) (*MutationBundle, error)
	PrepareInboxState(context.Context, InboxStatePublishRequest) (*MutationBundle, error)
}

// NotificationStateRepository reads the projected notification state a
// publication CAS is taken against and a read answers from.
type NotificationStateRepository interface {
	LoadNotificationPreferences(ctx context.Context, key indexstore.NotificationPreferencesKey) (indexstore.NotificationPreferencesRecord, bool, error)
	LoadNotificationPreferencesRevision(ctx context.Context, repository, eventID string) (indexstore.NotificationPreferencesRecord, bool, error)
	LoadInboxState(ctx context.Context, key indexstore.InboxStateKey) (indexstore.InboxStateRecord, bool, error)
	LoadNotificationItem(ctx context.Context, key indexstore.NotificationDeliveryKey) (indexstore.NotificationItemRecord, bool, error)
}

// IndexstoreNotificationStateRepository reads projected notification state from
// the same index the indexer writes.
type IndexstoreNotificationStateRepository struct{ Store indexstore.Store }

func (r IndexstoreNotificationStateRepository) LoadNotificationPreferences(ctx context.Context, key indexstore.NotificationPreferencesKey) (indexstore.NotificationPreferencesRecord, bool, error) {
	if r.Store == nil {
		return indexstore.NotificationPreferencesRecord{}, false, fmt.Errorf("notification preferences indexstore is unavailable")
	}
	var record indexstore.NotificationPreferencesRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.NotificationPreferences(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreNotificationStateRepository) LoadNotificationPreferencesRevision(ctx context.Context, repository, eventID string) (indexstore.NotificationPreferencesRecord, bool, error) {
	if r.Store == nil {
		return indexstore.NotificationPreferencesRecord{}, false, fmt.Errorf("notification preferences indexstore is unavailable")
	}
	var record indexstore.NotificationPreferencesRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.NotificationPreferencesRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreNotificationStateRepository) LoadInboxState(ctx context.Context, key indexstore.InboxStateKey) (indexstore.InboxStateRecord, bool, error) {
	if r.Store == nil {
		return indexstore.InboxStateRecord{}, false, fmt.Errorf("inbox indexstore is unavailable")
	}
	var record indexstore.InboxStateRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.InboxState(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreNotificationStateRepository) LoadNotificationItem(ctx context.Context, key indexstore.NotificationDeliveryKey) (indexstore.NotificationItemRecord, bool, error) {
	if r.Store == nil {
		return indexstore.NotificationItemRecord{}, false, fmt.Errorf("inbox indexstore is unavailable")
	}
	var record indexstore.NotificationItemRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.NotificationItem(ctx, key, generation)
		return e
	})
	return record, found, err
}

// NotificationStateMutationPreparer verifies owner-signed notification state and
// assembles an immutable publication plan.
type NotificationStateMutationPreparer struct {
	State NotificationStateRepository
}

var _ NotificationStatePreparingLedger = (*NotificationStateMutationPreparer)(nil)

// PrepareNotificationPreferences validates one signed preference revision.
//
// There is one preparation because there is one action: a preference document
// is always a complete restatement of what its owner wants. A partial "add a
// mute" would leave the meaning of every field it omitted undefined.
func (p *NotificationStateMutationPreparer) PrepareNotificationPreferences(ctx context.Context, request NotificationPreferencesPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("notification preferences mutation state is unavailable")
	}
	entity, payload, err := validateNotificationPreferencesEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository, signer, err := notificationCommandIdentity(request.Repository, request.CommandSigner, request.CommandID, payload.Repository, request.SignedEntity, "notification preferences")
	if err != nil {
		return nil, err
	}

	key := indexstore.NotificationPreferencesKey{Repository: repository, Owner: payload.Owner}
	current, found, err := p.State.LoadNotificationPreferences(ctx, key)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	resource := "notification-preferences:" + payload.Owner + ":" + repository
	unchanged := false

	switch {
	case found && current.EventID == submitted:
		// The exact same signed bytes again. Republishing one event is not a
		// second revision, so it is reported unchanged rather than refused.
		unchanged = true
	case !found:
		if expected != "" {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictStaleRevision, ExpectedEventID: payload.PreviousEventID}
		}
	default:
		if err := notificationSuccessionCAS(resource, expected, payload.PreviousEventID,
			current.EventID, current.CreatedAt, int64(request.SignedEntity.CreatedAt)); err != nil {
			return nil, err
		}
		if current.Preferences.Owner != payload.Owner {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictOwnerMismatch, ActualEventID: current.EventID}
		}
		if err := protocol.ValidateNotificationPreferencesSuccession(current.Preferences, payload); err != nil {
			return nil, err
		}
	}
	_ = signer

	bundle := &MutationBundle{
		BundleID:               stableMutationID("notification-preferences", string(payload.Action), request.CommandID, payload.Owner, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindNotificationPreferences,
		ResourceID:             payload.Owner,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           notificationPreferencesResult(payload, submitted, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// PrepareInboxState validates one signed inbox revision.
//
// All four actions share one preparation because they are one transition over
// one bucket: a complete restatement of what this principal has done about one
// notification, or of how far they have read. The action is still checked
// against the command, because it selects the method a grant must admit.
func (p *NotificationStateMutationPreparer) PrepareInboxState(ctx context.Context, request InboxStatePublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("inbox mutation state is unavailable")
	}
	entity, payload, err := validateInboxStateEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository, _, err := notificationCommandIdentity(request.Repository, request.CommandSigner, request.CommandID, payload.Repository, request.SignedEntity, "inbox state")
	if err != nil {
		return nil, err
	}

	key := indexstore.InboxStateKey{Repository: repository, Owner: payload.Owner, Bucket: payload.Bucket}
	current, found, err := p.State.LoadInboxState(ctx, key)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	resource := "inbox:" + payload.Owner + ":" + payload.Bucket
	unchanged := false

	switch {
	case found && current.EventID == submitted:
		unchanged = true
	case !found:
		if expected != "" {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictStaleRevision, ExpectedEventID: payload.PreviousEventID}
		}
		if err := protocol.ValidateInboxStateRoot(payload); err != nil {
			return nil, &ConflictError{Resource: resource, Reason: InboxConflictActionFieldChanged}
		}
	default:
		if current.State.DismissedAt != nil {
			return nil, &ConflictError{Resource: resource, Reason: InboxConflictDismissed, ActualEventID: current.EventID}
		}
		if err := notificationSuccessionCAS(resource, expected, payload.PreviousEventID,
			current.EventID, current.CreatedAt, int64(request.SignedEntity.CreatedAt)); err != nil {
			return nil, err
		}
		if current.State.Owner != payload.Owner {
			return nil, &ConflictError{Resource: resource, Reason: NotificationStateConflictOwnerMismatch, ActualEventID: current.EventID}
		}
		if err := protocol.ValidateInboxStateSuccession(current.State, payload); err != nil {
			// The succession rules already refuse a revision that moved a field
			// its action does not name; reporting that as a stable conflict
			// tells the caller to restate rather than to retry.
			return nil, &ConflictError{Resource: resource, Reason: InboxConflictActionFieldChanged, ActualEventID: current.EventID}
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("inbox-state", string(payload.Action), request.CommandID, payload.Bucket, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindInboxState,
		ResourceID:             payload.Bucket,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           inboxStateResult(payload, submitted, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// notificationSuccessionCAS applies the shared exact-predecessor rule.
//
// The signer of the current revision is deliberately not compared with the
// signer of the successor. One principal writes from several devices, each with
// its own delegated key, and a laptop that could not extend a lineage its phone
// opened would make multi-device use impossible. Authorization has already
// proved this signer resolves to the owner's root; what CAS adds is that the
// caller was looking at the revision they claim to replace.
func notificationSuccessionCAS(resource, expected, previous, currentEventID string, currentCreatedAt, submittedCreatedAt int64) error {
	if expected == "" || expected != currentEventID {
		return &ConflictError{
			Resource: resource, Reason: NotificationStateConflictStaleProjection,
			ExpectedEventID: expected, ActualEventID: currentEventID,
		}
	}
	if previous != currentEventID {
		return &ConflictError{
			Resource: resource, Reason: NotificationStateConflictStaleRevision,
			ExpectedEventID: previous, ActualEventID: currentEventID,
		}
	}
	if submittedCreatedAt <= currentCreatedAt {
		// A revision that loses replaceable resolution to the one it replaces
		// could never be observed as current, so accepting it would report a
		// success no reader would ever see.
		return &ConflictError{
			Resource: resource, Reason: NotificationStateConflictStaleTimestamp,
			ExpectedEventID: fmt.Sprintf("created_at > %d", currentCreatedAt),
			ActualEventID:   fmt.Sprintf("created_at %d", submittedCreatedAt),
		}
	}
	return nil
}

func notificationCommandIdentity(requestRepository, commandSigner, commandID, payloadRepository string, event gonostr.Event, subject string) (string, string, error) {
	repository := strings.TrimSpace(requestRepository)
	if repository == "" || payloadRepository != repository {
		return "", "", fmt.Errorf("%s repository mismatch", subject)
	}
	signer := strings.ToLower(strings.TrimSpace(commandSigner))
	if signer == "" || signer != event.PubKey.Hex() {
		return "", "", fmt.Errorf("command signer must equal %s signer", subject)
	}
	if strings.TrimSpace(commandID) == "" {
		return "", "", fmt.Errorf("%s command ID is required", subject)
	}
	return repository, signer, nil
}

func validateNotificationPreferencesEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.NotificationPreferencesV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.NotificationPreferencesV1{}, fmt.Errorf("notification preferences have an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.NotificationPreferencesV1{}, err
	}
	if entity.Type != protocol.EntityNotificationPreferences {
		return nil, protocol.NotificationPreferencesV1{}, fmt.Errorf("expected a notification preferences entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeNotificationPreferences(*entity)
	if err != nil {
		return nil, protocol.NotificationPreferencesV1{}, err
	}
	return entity, payload, nil
}

func validateInboxStateEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.InboxStateV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.InboxStateV1{}, fmt.Errorf("inbox state has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.InboxStateV1{}, err
	}
	if entity.Type != protocol.EntityInboxState {
		return nil, protocol.InboxStateV1{}, fmt.Errorf("expected an inbox state entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeInboxState(*entity)
	if err != nil {
		return nil, protocol.InboxStateV1{}, err
	}
	return entity, payload, nil
}

func notificationPreferencesResult(payload protocol.NotificationPreferencesV1, eventID string, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "owner": payload.Owner,
		"entity_event_id": eventID, "preferences_event_id": eventID,
		"action": string(payload.Action), "unchanged": unchanged,
		"enabled": payload.Enabled, "routes": len(payload.Routes), "mutes": len(payload.Mutes),
		"task_subscriptions": len(payload.TaskSubscriptions), "project_follows": len(payload.ProjectFollows),
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

func inboxStateResult(payload protocol.InboxStateV1, eventID string, unchanged bool) json.RawMessage {
	kind, idempotencyKey, _ := protocol.ParseInboxBucket(payload.Bucket)
	result := map[string]any{
		"repository": payload.Repository, "owner": payload.Owner, "bucket": payload.Bucket,
		"bucket_kind": string(kind), "entity_event_id": eventID, "inbox_event_id": eventID,
		"action": string(payload.Action), "unchanged": unchanged,
	}
	if idempotencyKey != "" {
		result["idempotency_key"] = idempotencyKey
	}
	if payload.ReadAt != nil {
		result["read_at"] = *payload.ReadAt
	}
	if payload.SnoozedUntil != nil {
		result["snoozed_until"] = *payload.SnoozedUntil
	}
	if payload.DismissedAt != nil {
		result["dismissed_at"] = *payload.DismissedAt
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
