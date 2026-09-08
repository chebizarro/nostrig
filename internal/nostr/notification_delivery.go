package nostr

import (
	"context"
	"fmt"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip59"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// A notification delivery is wrapped here and nowhere else.
//
// It gets its own wrapper rather than reusing the key-distribution one because
// the two carry different things and fail differently: an epoch key is secret
// material with an expiry, a delivery is a pointer at something the recipient
// may already be able to read. Overloading one type would make a bug in either
// a bug in both.
//
// The only publishable artifact is the kind-1059 wrap. The inner rumor is
// signed but never published: a plaintext delivery on a relay names a recipient,
// a repository, and a rule to everyone who can read it, which is the leak this
// whole domain exists to avoid.

// NotificationDeliveryEncryptor is the narrow sending capability. Depending on
// a whole signer here would drag key custody into a type whose only job is to
// address one recipient.
type NotificationDeliveryEncryptor interface {
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error)
	SignEvent(ctx context.Context, event *gonostr.Event) error
}

// NotificationDeliveryDecryptor is the receiving half.
type NotificationDeliveryDecryptor interface {
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error)
}

// NotificationDeliveryWrapper seals one signed inner delivery for its recipient.
type NotificationDeliveryWrapper struct {
	signer NotificationDeliveryEncryptor
}

// NewNotificationDeliveryWrapper constructs a wrapper over an encrypting signer.
func NewNotificationDeliveryWrapper(signer NotificationDeliveryEncryptor) (*NotificationDeliveryWrapper, error) {
	if signer == nil {
		return nil, fmt.Errorf("notification delivery requires an encrypting signer")
	}
	return &NotificationDeliveryWrapper{signer: signer}, nil
}

// WrappedNotificationDelivery couples the signed rumor with the only event that
// may be published.
type WrappedNotificationDelivery struct {
	Recipient string
	Delivery  protocol.NotificationDeliveryV1
	// Inner is the kind-1900 rumor. It is retained so a journal can replay the
	// exact bytes that were wrapped, and it is never publishable: an unsigned
	// rumor on a relay is neither verifiable nor private.
	Inner *gonostr.Event
	// GiftWrap is the kind-1059 event. It is the only publishable artifact.
	GiftWrap *gonostr.Event
}

// Wrap seals one inner delivery rumor.
//
// Operates on layer 1 (rumor, kind 1900), produces layer 3 (gift wrap,
// kind 1059). The rumor is unsigned, as NIP-59 requires: what proves who
// sent it is the seal, which the sender signs and which the recipient
// verifies while unwrapping.
//
// The three-layer NIP-59 envelope: layer 1 rumor (unsigned) → layer 2 seal
// (kind 13, signed + encrypted) → layer 3 gift wrap (kind 1059/21059,
// ephemeral key). See docs/designs/web-semantic-certification.md.
func (w *NotificationDeliveryWrapper) Wrap(ctx context.Context, inner *gonostr.Event, at time.Time) (WrappedNotificationDelivery, error) {
	if w == nil || w.signer == nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("notification delivery wrapper is not configured")
	}
	if inner == nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("a signed inner delivery is required")
	}
	operation, err := protocol.ValidateOperationEvent(inner)
	if err != nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("validate inner delivery: %w", err)
	}
	delivery, err := protocol.DecodeNotificationDelivery(*operation, int64(inner.CreatedAt))
	if err != nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("decode inner delivery: %w", err)
	}
	signerKey, err := w.signer.GetPublicKey(ctx)
	if err != nil {
		return WrappedNotificationDelivery{}, err
	}
	if signerKey != inner.PubKey {
		return WrappedNotificationDelivery{}, fmt.Errorf("only the delivery author may wrap it")
	}
	if !inner.CheckID() {
		return WrappedNotificationDelivery{}, fmt.Errorf("inner delivery identity is invalid")
	}
	recipientKey, err := gonostr.PubKeyFromHex(delivery.Recipient)
	if err != nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("recipient %q is not a public key", delivery.Recipient)
	}
	wrap, err := nip59.GiftWrap(*inner, recipientKey,
		func(plaintext string) (string, error) { return w.signer.Encrypt(ctx, plaintext, recipientKey) },
		func(event *gonostr.Event) error { return w.signer.SignEvent(ctx, event) },
		nil)
	if err != nil {
		return WrappedNotificationDelivery{}, fmt.Errorf("gift wrap delivery for %s: %w", delivery.Recipient, err)
	}
	if err := requireRecipientOnlyWrapTags(&wrap, delivery.Recipient); err != nil {
		return WrappedNotificationDelivery{}, err
	}
	sealed := wrap
	return WrappedNotificationDelivery{
		Recipient: delivery.Recipient, Delivery: delivery, Inner: inner, GiftWrap: &sealed,
	}, nil
}

// requireRecipientOnlyWrapTags proves the outer event discloses nothing but who
// it is for.
//
// This is checked on the way out rather than assumed, because the wrap is the
// one artifact a relay keeps forever: a repository tag would say which project
// this person works on, a topic would say notifications are what they receive.
func requireRecipientOnlyWrapTags(wrap *gonostr.Event, recipient string) error {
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

// NotificationDeliveryReceiver unwraps deliveries addressed to one key.
//
// It is stateless. Durable duplicate detection belongs to the index, which
// coalesces by idempotency key across restarts; a receiver that remembered what
// it had seen would forget on every restart and call the same delivery new.
type NotificationDeliveryReceiver struct {
	signer NotificationDeliveryDecryptor
}

// NewNotificationDeliveryReceiver constructs a receiver over a decrypting
// signer.
func NewNotificationDeliveryReceiver(signer NotificationDeliveryDecryptor) (*NotificationDeliveryReceiver, error) {
	if signer == nil {
		return nil, fmt.Errorf("notification reception requires a decrypting signer")
	}
	return &NotificationDeliveryReceiver{signer: signer}, nil
}

// ReceivedNotificationDelivery is one accepted delivery and the wrap it came in.
type ReceivedNotificationDelivery struct {
	Recipient   string
	Delivery    protocol.NotificationDeliveryV1
	Inner       *gonostr.Event
	WrapEventID string
}

// Receive unwraps one gift wrap and returns the delivery it carries.
//
// Operates on layer 3 (gift wrap, kind 1059), returns layer 1 (rumor,
// kind 1900). The outer wrap proves nothing: it is signed by an ephemeral
// key, so anybody can encrypt anything to anybody. What proves the sender
// is the seal inside it, which NIP-59 unwrapping verifies; what this adds
// is that the rumor's own ID is intact, that it is a well formed typed
// delivery, and that it names this key as its recipient.
func (r *NotificationDeliveryReceiver) Receive(ctx context.Context, outer *gonostr.Event) (ReceivedNotificationDelivery, error) {
	if r == nil || r.signer == nil {
		return ReceivedNotificationDelivery{}, fmt.Errorf("notification receiver is not configured")
	}
	if outer == nil {
		return ReceivedNotificationDelivery{}, fmt.Errorf("gift wrap is required")
	}
	if int(outer.Kind) != protocol.KindGiftWrap {
		return ReceivedNotificationDelivery{}, fmt.Errorf("event %d is not a gift wrap", outer.Kind)
	}
	self, err := r.signer.GetPublicKey(ctx)
	if err != nil {
		return ReceivedNotificationDelivery{}, err
	}
	rumor, err := nip59.GiftUnwrap(*outer, func(sender gonostr.PubKey, ciphertext string) (string, error) {
		return r.signer.Decrypt(ctx, ciphertext, sender)
	})
	if err != nil {
		return ReceivedNotificationDelivery{}, fmt.Errorf("unwrap notification delivery: %w", err)
	}
	if !rumor.CheckID() {
		return ReceivedNotificationDelivery{}, fmt.Errorf("inner delivery identity is invalid")
	}
	operation, err := protocol.ValidateOperationEvent(&rumor)
	if err != nil {
		return ReceivedNotificationDelivery{}, fmt.Errorf("validate notification delivery: %w", err)
	}
	delivery, err := protocol.DecodeNotificationDelivery(*operation, int64(rumor.CreatedAt))
	if err != nil {
		return ReceivedNotificationDelivery{}, fmt.Errorf("decode notification delivery: %w", err)
	}
	if delivery.Recipient != self.Hex() {
		// A wrap this key could decrypt but which names somebody else is a
		// misdirected delivery, not a notification. Accepting it would put
		// another person's notification in this inbox.
		return ReceivedNotificationDelivery{}, fmt.Errorf("notification delivery is addressed to another recipient")
	}
	inner := rumor
	return ReceivedNotificationDelivery{
		Recipient: delivery.Recipient, Delivery: delivery, Inner: &inner, WrapEventID: outer.ID.Hex(),
	}, nil
}
