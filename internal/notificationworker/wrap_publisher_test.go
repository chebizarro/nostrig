package notificationworker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestOutboxWrapPublisherSpoolsSingleGiftWrapBundle(t *testing.T) {
	store, err := nostrig.OpenOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	wrap, recipient := signedGiftWrap(t)
	publisher := &OutboxWrapPublisher{Store: store, Relays: []string{"wss://relay-1", "wss://relay-2"}}

	if err := publisher.PublishGiftWrap(context.Background(), wrap); err != nil {
		t.Fatalf("publish gift wrap: %v", err)
	}

	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("spooled entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.ID != wrap.ID.Hex() || entry.BundleID != giftWrapBundlePrefix+wrap.ID.Hex() {
		t.Fatalf("spooled identity = event %q bundle %q", entry.ID, entry.BundleID)
	}
	if entry.Stage != nostrig.PublicationStageAuxiliary || entry.Ordinal != 0 || entry.DependsOnStage != "" {
		t.Fatalf("spooled slot = %s/%d depends on %s", entry.Stage, entry.Ordinal, entry.DependsOnStage)
	}
	if int(entry.Event.Kind) != protocol.KindGiftWrap {
		t.Fatalf("spooled kind = %d, want %d", entry.Event.Kind, protocol.KindGiftWrap)
	}
	if len(entry.Event.Tags) != 1 || len(entry.Event.Tags[0]) != 2 || entry.Event.Tags[0][0] != protocol.TagPubKey || entry.Event.Tags[0][1] != recipient {
		t.Fatalf("spooled tags = %#v, want one p tag for %s", entry.Event.Tags, recipient)
	}
	if len(entry.Deliveries) != 2 || !entry.Deliveries[0].Required || !entry.Deliveries[1].Required {
		t.Fatalf("spooled relay deliveries = %#v", entry.Deliveries)
	}

	bundles, err := store.ListBundles()
	if err != nil {
		t.Fatal(err)
	}
	if len(bundles) != 1 || len(bundles[0].Slots) != 1 {
		t.Fatalf("spooled bundles = %#v", bundles)
	}
	slot := bundles[0].Slots[0]
	if slot.Stage != nostrig.PublicationStageAuxiliary || slot.Ordinal != 0 || slot.EventID != wrap.ID.Hex() {
		t.Fatalf("spooled bundle slot = %#v", slot)
	}
}

func TestOutboxWrapPublisherIsIdempotentForSameWrap(t *testing.T) {
	store, err := nostrig.OpenOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	wrap, _ := signedGiftWrap(t)
	publisher := &OutboxWrapPublisher{Store: store, Relays: []string{"wss://relay"}}

	for attempt := 0; attempt < 2; attempt++ {
		if err := publisher.PublishGiftWrap(context.Background(), wrap); err != nil {
			t.Fatalf("publish attempt %d: %v", attempt+1, err)
		}
	}
	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	bundles, err := store.ListBundles()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || len(bundles) != 1 || bundles[0].BundleID != giftWrapBundlePrefix+wrap.ID.Hex() {
		t.Fatalf("duplicate wrap changed durable identity: entries=%d bundles=%#v", len(entries), bundles)
	}
}

func TestOutboxWrapPublisherStorageFailureCanRetrySameWrap(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	store, err := nostrig.OpenOutbox(filepath.Join(stateDir, "outbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	wrap, _ := signedGiftWrap(t)
	publisher := &OutboxWrapPublisher{Store: store, Relays: []string{"wss://relay"}}

	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateDir, []byte("blocks the outbox directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publisher.PublishGiftWrap(context.Background(), wrap); err == nil || !strings.Contains(err.Error(), "spool gift wrap") {
		t.Fatalf("storage failure = %v", err)
	}

	if err := os.Remove(stateDir); err != nil {
		t.Fatal(err)
	}
	if err := publisher.PublishGiftWrap(context.Background(), wrap); err != nil {
		t.Fatalf("retry same wrap: %v", err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 || entries[0].ID != wrap.ID.Hex() {
		t.Fatalf("retried wrap was not durable: entries=%#v err=%v", entries, err)
	}
}

func TestOutboxWrapPublisherRejectsInvalidInput(t *testing.T) {
	store, err := nostrig.OpenOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	publisher := &OutboxWrapPublisher{Store: store, Relays: []string{"wss://relay"}}
	if err := publisher.PublishGiftWrap(context.Background(), nil); err == nil {
		t.Fatal("nil gift wrap was accepted")
	}
	wrap, _ := signedGiftWrap(t)
	wrap.Kind = 1
	if err := publisher.PublishGiftWrap(context.Background(), wrap); err == nil {
		t.Fatal("non-gift-wrap event was accepted")
	}
}

func signedGiftWrap(t *testing.T) (*gonostr.Event, string) {
	t.Helper()
	ctx := context.Background()
	recipientSigner, err := nostrig.NewPrivateKeySigner(strings.Repeat("2", 64))
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := recipientSigner.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wrap := &gonostr.Event{
		Kind:      protocol.KindGiftWrap,
		CreatedAt: 1_700_000_000,
		Tags:      gonostr.Tags{{protocol.TagPubKey, recipient}},
		Content:   "encrypted notification delivery",
	}
	signer, err := nostrig.NewPrivateKeySigner(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.SignEvent(ctx, wrap); err != nil {
		t.Fatal(err)
	}
	return wrap, recipient
}
