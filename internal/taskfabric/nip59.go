package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip59"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// WrapContextVMEvent applies the standard NIP-59 rumor -> signed seal -> gift
// wrap construction to a ContextVM event. The returned inner event is the
// unsigned, ID-bearing rumor used for request/response correlation.
func WrapContextVMEvent(ctx context.Context, signer casnostr.Signer, recipientPubkey string, inner *gonostr.Event) (*gonostr.Event, *gonostr.Event, error) {
	return wrapContextVMEventKind(ctx, signer, recipientPubkey, inner, gonostr.Kind(cascadia.NIP59_GIFT_WRAP))
}

func wrapContextVMEventKind(ctx context.Context, signer casnostr.Signer, recipientPubkey string, inner *gonostr.Event, wrapKind gonostr.Kind) (*gonostr.Event, *gonostr.Event, error) {
	if signer == nil {
		return nil, nil, fmt.Errorf("ContextVM signer is nil")
	}
	if inner == nil {
		return nil, nil, fmt.Errorf("ContextVM rumor is nil")
	}
	if inner.Kind != gonostr.Kind(cascadia.CAS_INTENT) {
		return nil, nil, fmt.Errorf("ContextVM rumor has unexpected kind %d", inner.Kind)
	}
	if wrapKind != gonostr.Kind(cascadia.NIP59_GIFT_WRAP) && wrapKind != gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP) {
		return nil, nil, fmt.Errorf("unsupported ContextVM gift wrap kind %d", wrapKind)
	}
	recipientPubkey = strings.TrimSpace(recipientPubkey)
	recipient, err := gonostr.PubKeyFromHex(recipientPubkey)
	if err != nil {
		return nil, nil, fmt.Errorf("parse ContextVM recipient pubkey: %w", err)
	}
	recipients := nip34.TagAll(inner, "p")
	if len(recipients) != 1 || recipients[0] != recipient.Hex() {
		return nil, nil, fmt.Errorf("ContextVM rumor recipient mismatch")
	}
	sender, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("get ContextVM signer pubkey: %w", err)
	}
	rumor := cloneNostrEvent(*inner)
	rumor.PubKey = sender
	rumor.Sig = [64]byte{}
	rumor.ID = rumor.GetID()
	outer, err := nip59.GiftWrap(
		rumor,
		recipient,
		func(plaintext string) (string, error) { return signer.Encrypt(ctx, plaintext, recipient) },
		func(seal *gonostr.Event) error { return signer.SignEvent(ctx, seal) },
		func(giftWrap *gonostr.Event) { giftWrap.Kind = wrapKind },
	)
	if err != nil {
		return nil, nil, fmt.Errorf("build ContextVM NIP-59 envelope: %w", err)
	}
	return &outer, &rumor, nil
}

// WrapContextVMPayload builds a kind-25910 rumor from a JSON-RPC payload and
// then applies the standard NIP-59 envelope.
func WrapContextVMPayload(ctx context.Context, signer casnostr.Signer, recipientPubkey string, payload any) (*gonostr.Event, *gonostr.Event, error) {
	content, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal ContextVM payload: %w", err)
	}
	inner := &gonostr.Event{
		Kind:      gonostr.Kind(cascadia.CAS_INTENT),
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Tags:      gonostr.Tags{{"p", strings.TrimSpace(recipientPubkey)}},
		Content:   string(content),
	}
	return WrapContextVMEvent(ctx, signer, recipientPubkey, inner)
}

// UnwrapContextVMEvent validates and decrypts every NIP-59 layer. Diagnostics
// identify only the failed structural stage and never include decrypted data.
func UnwrapContextVMEvent(ctx context.Context, signer casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error) {
	if signer == nil {
		return nil, fmt.Errorf("ContextVM signer is nil")
	}
	if outer == nil {
		return nil, fmt.Errorf("ContextVM gift wrap is nil")
	}
	if !isContextVMGiftWrap(outer.Kind) {
		return nil, fmt.Errorf("ContextVM envelope: unexpected gift wrap kind %d", outer.Kind)
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(outer)) {
		return nil, fmt.Errorf("ContextVM envelope: invalid gift wrap id or signature")
	}
	recipient, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("ContextVM envelope: get recipient pubkey: %w", err)
	}
	recipients := nip34.TagAll(outer, "p")
	if len(recipients) != 1 || recipients[0] != recipient.Hex() {
		return nil, fmt.Errorf("ContextVM envelope: gift wrap recipient mismatch")
	}
	sealJSON, err := signer.Decrypt(ctx, outer.Content, outer.PubKey)
	if err != nil {
		return nil, fmt.Errorf("ContextVM envelope: decrypt gift wrap: %w", err)
	}
	var seal gonostr.Event
	if err := json.Unmarshal([]byte(sealJSON), &seal); err != nil {
		return nil, fmt.Errorf("ContextVM envelope: invalid seal JSON")
	}
	if seal.Kind != gonostr.KindSeal {
		return nil, fmt.Errorf("ContextVM envelope: expected signed kind-13 seal")
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(&seal)) {
		return nil, fmt.Errorf("ContextVM envelope: invalid seal id or signature")
	}
	rumorJSON, err := signer.Decrypt(ctx, seal.Content, seal.PubKey)
	if err != nil {
		return nil, fmt.Errorf("ContextVM envelope: decrypt rumor: %w", err)
	}
	var rumor gonostr.Event
	if err := json.Unmarshal([]byte(rumorJSON), &rumor); err != nil {
		return nil, fmt.Errorf("ContextVM envelope: invalid rumor JSON")
	}
	if rumor.Kind != gonostr.Kind(cascadia.CAS_INTENT) {
		return nil, fmt.Errorf("ContextVM envelope: unexpected rumor kind %d", rumor.Kind)
	}
	if rumor.Sig != [64]byte{} {
		return nil, fmt.Errorf("ContextVM envelope: rumor must be unsigned")
	}
	if rumor.PubKey != seal.PubKey {
		return nil, fmt.Errorf("ContextVM envelope: rumor author does not match seal")
	}
	if rumor.ID == gonostr.ZeroID || rumor.ID != rumor.GetID() {
		return nil, fmt.Errorf("ContextVM envelope: invalid rumor id")
	}
	return &rumor, nil
}

func isContextVMGiftWrap(kind gonostr.Kind) bool {
	return kind == gonostr.Kind(cascadia.NIP59_GIFT_WRAP) || kind == gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP)
}
