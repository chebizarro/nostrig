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

// Stable delivery conflict reasons.
const (
	// NotificationDeliveryConflictWorkerMismatch means the command signer is
	// not the worker that signed the inner delivery.
	NotificationDeliveryConflictWorkerMismatch = "notification_worker_mismatch"
	// NotificationDeliveryConflictKeyReused means an existing item under this
	// idempotency key is a different notification.
	NotificationDeliveryConflictKeyReused = "notification_idempotency_conflict"
)

// NotificationDeliveryPublishRequest carries one worker-signed delivery and the
// wrap that will actually be published.
//
// Both travel because they answer different questions. The inner rumor is what
// the recipient verifies and what the journal must be able to replay byte for
// byte; the wrap is the only thing that may ever reach a relay.
type NotificationDeliveryPublishRequest struct {
	Repository    string
	SignedInner   gonostr.Event
	GiftWrap      gonostr.Event
	CommandID     string
	CommandSigner string
}

// NotificationDeliveryPreparingLedger is the optional preparation seam.
type NotificationDeliveryPreparingLedger interface {
	PrepareNotificationDelivery(context.Context, NotificationDeliveryPublishRequest) (*MutationBundle, error)
}

// NotificationDeliveryPreparer verifies a worker-signed delivery and assembles
// a publication plan whose only publishable content is the gift wrap.
type NotificationDeliveryPreparer struct {
	State NotificationStateRepository
}

var _ NotificationDeliveryPreparingLedger = (*NotificationDeliveryPreparer)(nil)

// PrepareNotificationDelivery validates one delivery before it is published.
//
// The identity checks here are the ones a recipient cannot make for themselves
// until the wrap has already been published: whether this worker is the one
// that signed the rumor, and whether the idempotency key it claims is already
// being used for a different notification. Everything else -- the rule
// revision, the key itself, the evidence -- recomputes from the payload, so the
// preparer proves rather than trusts.
func (p *NotificationDeliveryPreparer) PrepareNotificationDelivery(ctx context.Context, request NotificationDeliveryPublishRequest) (*MutationBundle, error) {
	if p == nil {
		return nil, fmt.Errorf("notification delivery preparation is unavailable")
	}
	// The rumor is unsigned by construction -- NIP-59 puts the sender's
	// signature on the seal -- so what is checked here is that its ID is intact
	// and that the author it names is the worker submitting it.
	inner := request.SignedInner
	if inner.ID == gonostr.ZeroID || !inner.CheckID() {
		return nil, fmt.Errorf("notification delivery has an invalid NIP-01 identity")
	}
	operation, err := protocol.ValidateOperationEvent(&inner)
	if err != nil {
		return nil, err
	}
	payload, err := protocol.DecodeNotificationDelivery(*operation, int64(inner.CreatedAt))
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("notification delivery repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != inner.PubKey.Hex() {
		return nil, &ConflictError{
			Resource: notificationDeliveryResource(payload),
			Reason:   NotificationDeliveryConflictWorkerMismatch,
		}
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("notification delivery command ID is required")
	}

	wrap := request.GiftWrap
	if int(wrap.Kind) != protocol.KindGiftWrap {
		// The publishable artifact is the wrap and only the wrap. A delivery
		// staged without one would put a recipient, a repository, and a rule on
		// a relay in plaintext.
		return nil, fmt.Errorf("a notification delivery must be published as a kind-%d gift wrap", protocol.KindGiftWrap)
	}
	if wrap.ID == gonostr.ZeroID || !wrap.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&wrap)) {
		return nil, fmt.Errorf("notification gift wrap has an invalid NIP-01 identity or signature")
	}
	if err := requireWrapAddressesRecipient(wrap, payload.Recipient); err != nil {
		return nil, err
	}

	unchanged := false
	if p.State != nil {
		key := indexstore.NotificationDeliveryKey{
			Repository: repository, Recipient: payload.Recipient, IdempotencyKey: payload.IdempotencyKey,
		}
		existing, found, err := p.State.LoadNotificationItem(ctx, key)
		if err != nil {
			return nil, err
		}
		if found {
			if !indexstore.SameNotification(existing.Delivery, payload) {
				// The key is being reused for a different notification. The
				// recipient has already been told the first one, and has no way
				// to learn it changed.
				return nil, &ConflictError{
					Resource: notificationDeliveryResource(payload),
					Reason:   NotificationDeliveryConflictKeyReused,
				}
			}
			// At-least-once delivery makes a repeat ordinary. It is reported
			// rather than refused, and it still publishes: the recipient may
			// never have received the first wrap.
			unchanged = true
		}
	}

	bundle := &MutationBundle{
		BundleID:     stableMutationID("notification-delivery", string(payload.Rule), request.CommandID, payload.Recipient, payload.IdempotencyKey),
		Repository:   repository,
		ResourceKind: ResourceKindNotificationDelivery,
		ResourceID:   payload.IdempotencyKey,
		Unchanged:    unchanged,
		// Only the wrap is publishable. The inner event is carried nowhere near
		// the relay list.
		EntityEvent:            cloneBundleEventPointer(&wrap),
		LegacyResult:           notificationDeliveryResult(payload, inner.ID.Hex(), wrap.ID.Hex(), unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes([]byte(payload.IdempotencyKey)),
	}
	return cloneMutationBundle(bundle), nil
}

// requireWrapAddressesRecipient proves the outer event discloses nothing but
// who it is for.
func requireWrapAddressesRecipient(wrap gonostr.Event, recipient string) error {
	recipients := 0
	for _, tag := range wrap.Tags {
		if len(tag) < 2 {
			continue
		}
		if tag[0] != protocol.TagPubKey {
			return fmt.Errorf("a notification gift wrap must carry no %q tag", tag[0])
		}
		if tag[1] != recipient {
			return fmt.Errorf("a notification gift wrap must address only its recipient")
		}
		recipients++
	}
	if recipients != 1 {
		return fmt.Errorf("a notification gift wrap must carry exactly one recipient tag, found %d", recipients)
	}
	return nil
}

func notificationDeliveryResource(payload protocol.NotificationDeliveryV1) string {
	return "notification-delivery:" + payload.Recipient + ":" + payload.IdempotencyKey
}

func notificationDeliveryResult(payload protocol.NotificationDeliveryV1, innerEventID, wrapEventID string, unchanged bool) json.RawMessage {
	// The result names identifiers only. A delivery's subject is inside the
	// encrypted payload precisely so a service response cannot become the place
	// it leaks from.
	result := map[string]any{
		"repository": payload.Repository, "recipient": payload.Recipient,
		"idempotency_key": payload.IdempotencyKey, "rule": string(payload.Rule),
		"rule_revision": payload.RuleRevision, "channel": string(payload.Channel),
		"worker_identity": payload.WorkerIdentity, "source_event_id": payload.SourceEventID,
		"inner_event_id": innerEventID, "wrap_event_id": wrapEventID, "unchanged": unchanged,
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
