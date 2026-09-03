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

// Stable view-intent conflict reasons.
const (
	ViewIntentConflictStaleProjection = "stale_projection"
	ViewIntentConflictStaleRevision   = "stale_revision"
	ViewIntentConflictStaleTimestamp  = "stale_timestamp"
	// ViewIntentConflictAbsent means an unfavorite or unsubscribe names an
	// intent that was never stated. Turning off something that was never on is
	// not a statement anybody made.
	ViewIntentConflictAbsent = "view_intent_absent"
	// ViewIntentConflictIdentityConflict means this owner's intent about this
	// view is already held by a different signer's root.
	ViewIntentConflictIdentityConflict = "view_intent_identity_conflict"
	// ViewIntentConflictFavoriteChanged and
	// ViewIntentConflictSubscriptionChanged mean a successor changed the half of
	// the intent its own action is not about.
	//
	// The entity is complete state rather than a delta, so a subscribe that
	// omitted the favorite would clear it. The service will not quietly preserve
	// it -- that would mean authoring bytes the caller did not sign -- so it
	// refuses instead and tells the caller to restate what they meant.
	ViewIntentConflictFavoriteChanged     = "view_intent_favorite_changed"
	ViewIntentConflictSubscriptionChanged = "view_intent_subscription_changed"
)

// ViewUserIntentPublishRequest carries one owner-signed intent unchanged.
type ViewUserIntentPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// ViewUserIntentPreparingLedger is the optional preparation seam.
type ViewUserIntentPreparingLedger interface {
	PrepareViewUserIntent(context.Context, ViewUserIntentPublishRequest) (*MutationBundle, error)
}

// ViewUserIntentStateRepository reads the projected intent a publication CAS is
// taken against.
type ViewUserIntentStateRepository interface {
	LoadViewUserIntent(ctx context.Context, key indexstore.ViewUserIntentKey) (indexstore.ViewUserIntentRecord, bool, error)
	ListViewUserIntents(ctx context.Context, query indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error)
}

// IndexstoreViewUserIntentStateRepository reads projected intent state from the
// same index the indexer writes.
type IndexstoreViewUserIntentStateRepository struct{ Store indexstore.Store }

func (r IndexstoreViewUserIntentStateRepository) LoadViewUserIntent(ctx context.Context, key indexstore.ViewUserIntentKey) (indexstore.ViewUserIntentRecord, bool, error) {
	if r.Store == nil {
		return indexstore.ViewUserIntentRecord{}, false, fmt.Errorf("view intent indexstore is unavailable")
	}
	var record indexstore.ViewUserIntentRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ViewUserIntent(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreViewUserIntentStateRepository) ListViewUserIntents(ctx context.Context, query indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("view intent indexstore is unavailable")
	}
	var records []indexstore.ViewUserIntentRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListViewUserIntents(ctx, generation, query)
		return e
	})
	return records, err
}

// ViewUserIntentMutationPreparer verifies owner-signed intents and assembles an
// immutable publication plan.
type ViewUserIntentMutationPreparer struct {
	State ViewUserIntentStateRepository
}

var _ ViewUserIntentPreparingLedger = (*ViewUserIntentMutationPreparer)(nil)

// PrepareViewUserIntent validates one signed intent revision.
//
// There is one preparation for all four actions because they are all the same
// transition: a complete restatement of one principal's state about one view.
// The action is still checked against the command, because it selects the
// method a grant must admit.
func (p *ViewUserIntentMutationPreparer) PrepareViewUserIntent(ctx context.Context, request ViewUserIntentPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("view intent mutation state is unavailable")
	}
	entity, payload, err := validateViewUserIntentEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("view intent repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal view intent signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("view intent command ID is required")
	}

	key := indexstore.ViewUserIntentKey{
		Repository: repository, Owner: payload.Owner, IntentID: payload.IntentID,
	}
	current, found, err := p.State.LoadViewUserIntent(ctx, key)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false
	resource := viewIntentConflictResource(payload)

	switch {
	case found && current.EventID == submitted:
		unchanged = true
	case !found:
		if !payload.Action.Root() {
			return nil, &ConflictError{Resource: resource, Reason: ViewIntentConflictAbsent, ExpectedEventID: expected}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: resource, Reason: ViewIntentConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: resource, Reason: ViewIntentConflictStaleRevision, ExpectedEventID: payload.PreviousEventID}
		}
	default:
		if current.Author != signer {
			// This owner's intent is already held by another signer's root. Only
			// one of them can be the intent every reader resolves to.
			return nil, &ConflictError{
				Resource: resource, Reason: ViewIntentConflictIdentityConflict, ActualEventID: current.EventID,
			}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: resource, Reason: ViewIntentConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: resource, Reason: ViewIntentConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			return nil, &ConflictError{
				Resource: resource, Reason: ViewIntentConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateViewUserIntentSuccession(current.Intent, payload); err != nil {
			return nil, err
		}
		if reason := viewIntentPreservesOtherHalf(current.Intent, payload); reason != "" {
			return nil, &ConflictError{Resource: resource, Reason: reason, ActualEventID: current.EventID}
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("view-intent", string(payload.Action), request.CommandID, payload.ViewCoordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindViewUserIntent,
		ResourceID:             payload.ViewCoordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           viewUserIntentResult(payload, submitted, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// viewIntentPreservesOtherHalf reports whether a successor changed the half of
// the intent its own action is not about.
//
// A favorite action may set or clear the favorite; it may not touch the
// subscription, and vice versa. Without this rule the commonest possible
// mistake -- subscribing with a client that forgot the favorite field -- would
// silently unfavorite the view, and the caller would be told it succeeded.
func viewIntentPreservesOtherHalf(current, next protocol.ViewUserIntentV1) string {
	switch next.Action {
	case protocol.ViewIntentFavorite, protocol.ViewIntentUnfavorite:
		if !sameViewSubscription(current.Subscription, next.Subscription) {
			return ViewIntentConflictSubscriptionChanged
		}
	case protocol.ViewIntentSubscribe, protocol.ViewIntentUnsubscribe:
		if current.Favorite != next.Favorite {
			return ViewIntentConflictFavoriteChanged
		}
	}
	return ""
}

func sameViewSubscription(current, next *protocol.ViewSubscriptionV1) bool {
	if current == nil || next == nil {
		return current == next
	}
	return *current == *next
}

func validateViewUserIntentEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.ViewUserIntentV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.ViewUserIntentV1{}, fmt.Errorf("view intent has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.ViewUserIntentV1{}, err
	}
	if entity.Type != protocol.EntityViewUserIntent {
		return nil, protocol.ViewUserIntentV1{}, fmt.Errorf("expected a view intent entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeViewUserIntent(*entity)
	if err != nil {
		return nil, protocol.ViewUserIntentV1{}, err
	}
	return entity, payload, nil
}

func viewIntentConflictResource(payload protocol.ViewUserIntentV1) string {
	return "view-intent:" + payload.Owner + ":" + payload.ViewCoordinate
}

func viewUserIntentResult(payload protocol.ViewUserIntentV1, eventID string, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "owner": payload.Owner,
		"view": payload.ViewCoordinate, "intent_id": payload.IntentID,
		"entity_event_id": eventID, "intent_event_id": eventID,
		"action": string(payload.Action), "unchanged": unchanged,
		"favorite": payload.Favorite,
	}
	if payload.Subscription != nil {
		result["subscribed"] = payload.Subscription.Enabled
		result["subscription_target"] = string(payload.Subscription.Target.Type)
		result["subscription_view_event_id"] = payload.Subscription.ViewEventID
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
