package notificationworker

import (
	"context"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const giftWrapBundlePrefix = "notification-gift-wrap:"

// OutboxWrapPublisher hands completed NIP-59 gift wraps to the durable outbox.
// Relay delivery is intentionally not part of this call: once the bundle is
// spooled, the outbox owns retry until the configured relays acknowledge it.
type OutboxWrapPublisher struct {
	Store  *nostrig.OutboxStore
	Relays []string
}

var _ WrapPublisher = (*OutboxWrapPublisher)(nil)

// PublishGiftWrap durably enqueues one independent gift wrap and returns without
// attempting relay delivery.
func (p *OutboxWrapPublisher) PublishGiftWrap(ctx context.Context, wrap *gonostr.Event) error {
	if p == nil || p.Store == nil {
		return fmt.Errorf("notification gift-wrap outbox is not configured")
	}
	if ctx == nil {
		return fmt.Errorf("context is nil")
	}
	if wrap == nil {
		return fmt.Errorf("gift wrap is nil")
	}
	if int(wrap.Kind) != protocol.KindGiftWrap {
		return fmt.Errorf("gift wrap kind is %d, want %d", wrap.Kind, protocol.KindGiftWrap)
	}
	if wrap.ID == gonostr.ZeroID || !wrap.CheckID() {
		return fmt.Errorf("gift wrap identifier does not match its content")
	}
	if wrap.Sig == [64]byte{} || !wrap.VerifySignature() {
		return fmt.Errorf("gift wrap signature is invalid")
	}
	if len(wrap.Tags) != 1 || len(wrap.Tags[0]) != 2 || wrap.Tags[0][0] != protocol.TagPubKey || strings.TrimSpace(wrap.Tags[0][1]) == "" {
		return fmt.Errorf("gift wrap must carry exactly one recipient p tag")
	}
	if _, err := gonostr.PubKeyFromHexCheap(wrap.Tags[0][1]); err != nil {
		return fmt.Errorf("gift wrap recipient p tag is invalid: %w", err)
	}

	bundleID := giftWrapBundlePrefix + wrap.ID.Hex()
	_, err := p.Store.SpoolSignedBundle(ctx, nostrig.SignedPublicationBundle{
		BundleID: bundleID,
		Events: []nostrig.SignedPublication{{
			Stage:   nostrig.PublicationStageAuxiliary,
			Ordinal: 0,
			Event:   *wrap,
		}},
	}, p.Relays)
	if err != nil {
		return fmt.Errorf("spool gift wrap %s: %w", wrap.ID.Hex(), err)
	}
	return nil
}
