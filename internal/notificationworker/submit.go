package notificationworker

import (
	"context"
	"fmt"
	"time"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// WrapPublisher hands one gift wrap to the durable publication path.
//
// It is an interface because durability is somebody else's machinery: the
// outbox already knows how to retry a publication across restarts, and a worker
// that reimplemented that would be a second answer to a settled question.
// Publication retries indefinitely by design -- the canonical delivery is the
// promise, and there is no bounded number of attempts after which it becomes
// acceptable not to have told somebody.
type WrapPublisher interface {
	PublishGiftWrap(ctx context.Context, wrap *gonostr.Event) error
}

// DeliverySigner signs the inner rumor and seals the wrap.
type DeliverySigner interface {
	nostrig.NotificationDeliveryEncryptor
}

// SigningSubmitter turns a derived candidate into a published gift wrap.
//
// It is the in-process path: a worker running beside the index signs, wraps,
// and publishes directly. The registered notification/deliver method is the
// same operation for a worker that is not in this process, and both use the
// same wrapper, so there is one implementation of what a delivery looks like on
// the wire.
type SigningSubmitter struct {
	Signer         DeliverySigner
	Wrapper        *nostrig.NotificationDeliveryWrapper
	Publisher      WrapPublisher
	Policy         string
	WorkerIdentity string
	GrantEventID   string
	// Now is the explicit signing instant, so a replayed submission produces
	// the same bytes rather than a new event with a new ID.
	Now func() time.Time
}

var _ CommandSubmitter = (*SigningSubmitter)(nil)

// SubmitNotificationDelivery renders, wraps, and publishes one candidate.
//
// Only the wrap goes to a relay. The rumor exists so the recipient has a typed
// payload to verify once they have opened it, and it is deliberately unsigned:
// the seal carries the sender's signature, and a signed rumor would be
// publishable on its own.
func (s *SigningSubmitter) SubmitNotificationDelivery(ctx context.Context, candidate notification.Candidate) (SubmitResult, error) {
	if s == nil || s.Signer == nil || s.Wrapper == nil || s.Publisher == nil {
		return SubmitResult{}, fmt.Errorf("notification submission is not configured")
	}
	if s.WorkerIdentity == "" {
		return SubmitResult{}, fmt.Errorf("a delivery must name the worker identity accountable for it")
	}
	delivery, err := candidate.Delivery(s.WorkerIdentity)
	if err != nil {
		return SubmitResult{}, err
	}
	at := time.Now().UTC()
	if s.Now != nil {
		at = s.Now().UTC()
	}
	if at.Unix() < delivery.SourceCreatedAt {
		// A delivery cannot claim to derive from something that has not
		// happened yet, and the protocol refuses one that does. Reporting it
		// here names the clock rather than the payload.
		return SubmitResult{}, fmt.Errorf("delivery instant %d precedes its source %d", at.Unix(), delivery.SourceCreatedAt)
	}
	inner, err := nostrig.BuildNotificationDeliveryEvent(delivery, s.Policy, s.GrantEventID, at)
	if err != nil {
		return SubmitResult{}, err
	}
	// The rumor is not signed. NIP-59 puts the sender's signature on the seal,
	// and a signed rumor would be a publishable artifact this domain must not
	// produce: the whole point is that only the wrap ever reaches a relay.
	signerKey, err := s.Signer.GetPublicKey(ctx)
	if err != nil {
		return SubmitResult{}, err
	}
	inner.PubKey = signerKey
	inner.SetID()
	wrapped, err := s.Wrapper.Wrap(ctx, inner, at)
	if err != nil {
		return SubmitResult{}, err
	}
	if err := s.Publisher.PublishGiftWrap(ctx, wrapped.GiftWrap); err != nil {
		return SubmitResult{}, err
	}
	return SubmitResult{
		InnerEventID: inner.ID.Hex(), WrapEventID: wrapped.GiftWrap.ID.Hex(),
	}, nil
}

// PrivateDeliveryIngestor is the recipient half: what a workspace does with a
// wrap addressed to it.
type PrivateDeliveryIngestor interface {
	IngestUnwrappedDelivery(ctx context.Context, received nostrig.ReceivedNotificationDelivery) error
}

// Receiver unwraps gift wraps addressed to one key and hands the signed inner
// event to the index.
//
// Nothing here decides whether a delivery is trustworthy: the wrap is signed by
// an ephemeral key, so anybody can encrypt anything to anybody. The receiver
// proves only that this key could open it and that the rumor inside names this
// key; the index re-verifies the inner signature, the typed payload, and the
// worker's grant before anything is projected.
type Receiver struct {
	Receiver *nostrig.NotificationDeliveryReceiver
	Ingestor PrivateDeliveryIngestor
}

// ReceiveResult reports one pass over a batch of wraps.
type ReceiveResult struct {
	Wraps    int `json:"wraps"`
	Accepted int `json:"accepted"`
	// Refused counts wraps this key could open but which were not deliveries
	// for it. They are counted rather than raised: a relay serving a `p` filter
	// will occasionally hand over something else, and that is not an error.
	Refused int `json:"refused"`
}

// Receive processes a batch of gift wraps.
func (r *Receiver) Receive(ctx context.Context, wraps []*gonostr.Event) (ReceiveResult, error) {
	result := ReceiveResult{}
	if r == nil || r.Receiver == nil || r.Ingestor == nil {
		return result, fmt.Errorf("notification receiver is not configured")
	}
	for _, wrap := range wraps {
		if wrap == nil || int(wrap.Kind) != protocol.KindGiftWrap {
			continue
		}
		result.Wraps++
		received, err := r.Receiver.Receive(ctx, wrap)
		if err != nil {
			result.Refused++
			continue
		}
		if err := r.Ingestor.IngestUnwrappedDelivery(ctx, received); err != nil {
			return result, err
		}
		result.Accepted++
	}
	return result, nil
}
