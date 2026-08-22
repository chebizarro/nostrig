package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type conformanceInterfaceSigner struct {
	delegate casnostr.Signer
}

var _ casnostr.Signer = (*conformanceInterfaceSigner)(nil)

func (s *conformanceInterfaceSigner) GetPublicKey(ctx context.Context) (gonostr.PubKey, error) {
	return s.delegate.GetPublicKey(ctx)
}

func (s *conformanceInterfaceSigner) SignEvent(ctx context.Context, event *gonostr.Event) error {
	return s.delegate.SignEvent(ctx, event)
}

func (s *conformanceInterfaceSigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	return s.delegate.Encrypt(ctx, plaintext, recipient)
}

func (s *conformanceInterfaceSigner) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	return s.delegate.Decrypt(ctx, ciphertext, sender)
}

func (s *conformanceInterfaceSigner) Nip04Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	return s.delegate.Nip04Encrypt(ctx, plaintext, recipient)
}

func (s *conformanceInterfaceSigner) Nip04Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	return s.delegate.Nip04Decrypt(ctx, ciphertext, sender)
}

func TestNIP59ConformanceStandardUnwrapCorrelationAndSignerInterop(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap func(casnostr.Signer) casnostr.Signer
	}{
		{name: "local", wrap: func(s casnostr.Signer) casnostr.Signer { return s }},
		{name: "interface-only", wrap: func(s casnostr.Signer) casnostr.Signer {
			return &conformanceInterfaceSigner{delegate: s}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sender := tc.wrap(newConformanceSigner(t))
			recipient := tc.wrap(newConformanceSigner(t))
			recipientPubKey, err := recipient.GetPublicKey(ctx)
			if err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{
				"jsonrpc": "2.0",
				"id":      "conformance-correlation-id",
				"method":  "task/get",
				"params":  map[string]any{"task_id": "task-42"},
			}
			wantContent, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}

			outer, returnedRumor, err := WrapContextVMPayload(ctx, sender, recipientPubKey.Hex(), payload)
			if err != nil {
				t.Fatal(err)
			}
			if !casnostr.VerifyEvent((*casnostr.Event)(outer)) {
				t.Fatal("gift wrap id or signature is invalid")
			}

			sealJSON, err := recipient.Decrypt(ctx, outer.Content, outer.PubKey)
			if err != nil {
				t.Fatalf("independent gift-wrap decrypt: %v", err)
			}
			var seal gonostr.Event
			if err := json.Unmarshal([]byte(sealJSON), &seal); err != nil {
				t.Fatalf("decode independent seal: %v", err)
			}
			if seal.Kind != gonostr.KindSeal {
				t.Fatalf("seal kind = %d, want %d", seal.Kind, gonostr.KindSeal)
			}
			if !casnostr.VerifyEvent((*casnostr.Event)(&seal)) {
				t.Fatal("seal id or signature is invalid")
			}

			rumorJSON, err := recipient.Decrypt(ctx, seal.Content, seal.PubKey)
			if err != nil {
				t.Fatalf("independent seal decrypt: %v", err)
			}
			var independentlyUnwrapped gonostr.Event
			if err := json.Unmarshal([]byte(rumorJSON), &independentlyUnwrapped); err != nil {
				t.Fatalf("decode independent rumor: %v", err)
			}
			if independentlyUnwrapped.Kind != gonostr.Kind(cascadia.CAS_INTENT) {
				t.Fatalf("rumor kind = %d, want %d", independentlyUnwrapped.Kind, cascadia.CAS_INTENT)
			}
			if independentlyUnwrapped.Sig != [64]byte{} {
				t.Fatal("rumor is signed")
			}
			if independentlyUnwrapped.ID == gonostr.ZeroID || independentlyUnwrapped.ID != independentlyUnwrapped.GetID() {
				t.Fatal("rumor id is invalid")
			}
			if independentlyUnwrapped.PubKey != seal.PubKey {
				t.Fatal("rumor pubkey does not match seal pubkey")
			}
			if independentlyUnwrapped.Content != string(wantContent) {
				t.Fatalf("payload did not round trip: got %q want %q", independentlyUnwrapped.Content, wantContent)
			}
			if returnedRumor.ID != independentlyUnwrapped.ID {
				t.Fatalf("returned rumor id %s differs from independent unwrap id %s", returnedRumor.ID.Hex(), independentlyUnwrapped.ID.Hex())
			}

			unwrapped, err := UnwrapContextVMEvent(ctx, recipient, outer)
			if err != nil {
				t.Fatal(err)
			}
			if unwrapped.ID != returnedRumor.ID {
				t.Fatalf("unwrap rumor id %s differs from returned correlation id %s", unwrapped.ID.Hex(), returnedRumor.ID.Hex())
			}
			if unwrapped.Content != string(wantContent) {
				t.Fatalf("API unwrap payload did not round trip: got %q want %q", unwrapped.Content, wantContent)
			}
		})
	}
}

func TestNIP59ConformanceMalformedEnvelopeDiagnostics(t *testing.T) {
	ctx := context.Background()
	sender := newConformanceSigner(t)
	recipient := newConformanceSigner(t)
	recipientPubKey, err := recipient.GetPublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const plaintext = "nip59-conformance-secret-plaintext"
	payload := map[string]any{"secret": plaintext}

	validOuter, validRumor, err := WrapContextVMPayload(ctx, sender, recipientPubKey.Hex(), payload)
	if err != nil {
		t.Fatal(err)
	}
	validSealJSON, err := recipient.Decrypt(ctx, validOuter.Content, validOuter.PubKey)
	if err != nil {
		t.Fatal(err)
	}

	wrongKind := cloneNostrEvent(*validOuter)
	wrongKind.Kind = 1

	badSignature := cloneNostrEvent(*validOuter)
	badSignature.Sig[0] ^= 0xff

	recipientMismatch := conformanceOuter(t, recipientPubKey, testPubKey(77).Hex(), validSealJSON)

	directRumorJSON := conformanceEventJSON(t, validRumor)
	directRumor := conformanceOuter(t, recipientPubKey, recipientPubKey.Hex(), directRumorJSON)

	unsignedSeal := gonostr.Event{
		Kind:      gonostr.KindSeal,
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Content:   conformanceEncrypt(t, sender, directRumorJSON, recipientPubKey),
	}
	unsignedSeal.ID = unsignedSeal.GetID()
	unsignedSealOuter := conformanceOuter(t, recipientPubKey, recipientPubKey.Hex(), conformanceEventJSON(t, &unsignedSeal))

	signedRumor := cloneNostrEvent(*validRumor)
	if err := sender.SignEvent(ctx, &signedRumor); err != nil {
		t.Fatal(err)
	}
	signedRumorOuter := conformanceEnvelope(t, sender, recipientPubKey, &signedRumor, true)

	wrongKindRumor := cloneNostrEvent(*validRumor)
	wrongKindRumor.Kind = 1
	wrongKindRumor.Sig = [64]byte{}
	wrongKindRumor.ID = wrongKindRumor.GetID()
	wrongKindRumorOuter := conformanceEnvelope(t, sender, recipientPubKey, &wrongKindRumor, true)

	wrongAuthorRumor := cloneNostrEvent(*validRumor)
	wrongAuthorRumor.PubKey = testPubKey(88)
	wrongAuthorRumor.Sig = [64]byte{}
	wrongAuthorRumor.ID = wrongAuthorRumor.GetID()
	wrongAuthorRumorOuter := conformanceEnvelope(t, sender, recipientPubKey, &wrongAuthorRumor, true)

	tests := []struct {
		name  string
		event *gonostr.Event
		want  string
	}{
		{name: "wrong outer kind", event: &wrongKind, want: "unexpected gift wrap kind"},
		{name: "bad outer signature", event: &badSignature, want: "invalid gift wrap id or signature"},
		{name: "recipient mismatch", event: recipientMismatch, want: "gift wrap recipient mismatch"},
		{name: "direct encrypted rumor", event: directRumor, want: "expected signed kind-13 seal"},
		{name: "unsigned seal", event: unsignedSealOuter, want: "invalid seal id or signature"},
		{name: "signed rumor", event: signedRumorOuter, want: "rumor must be unsigned"},
		{name: "wrong rumor kind", event: wrongKindRumorOuter, want: "unexpected rumor kind"},
		{name: "rumor and seal author mismatch", event: wrongAuthorRumorOuter, want: "rumor author does not match seal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := UnwrapContextVMEvent(ctx, recipient, tc.event)
			if err == nil {
				t.Fatal("expected malformed envelope rejection")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not identify structural failure %q", err, tc.want)
			}
			if strings.Contains(err.Error(), plaintext) {
				t.Fatalf("diagnostic leaked plaintext payload: %q", err)
			}
		})
	}
}

func newConformanceSigner(t *testing.T) casnostr.Signer {
	t.Helper()
	signer, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func conformanceEncrypt(t *testing.T, signer casnostr.Signer, plaintext string, recipient gonostr.PubKey) string {
	t.Helper()
	ciphertext, err := signer.Encrypt(context.Background(), plaintext, recipient)
	if err != nil {
		t.Fatal(err)
	}
	return ciphertext
}

func conformanceEventJSON(t *testing.T, event *gonostr.Event) string {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func conformanceEnvelope(t *testing.T, sender casnostr.Signer, recipient gonostr.PubKey, rumor *gonostr.Event, signSeal bool) *gonostr.Event {
	t.Helper()
	seal := &gonostr.Event{
		Kind:      gonostr.KindSeal,
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Content:   conformanceEncrypt(t, sender, conformanceEventJSON(t, rumor), recipient),
	}
	if signSeal {
		if err := sender.SignEvent(context.Background(), seal); err != nil {
			t.Fatal(err)
		}
	} else {
		seal.ID = seal.GetID()
	}
	return conformanceOuter(t, recipient, recipient.Hex(), conformanceEventJSON(t, seal))
}

func conformanceOuter(t *testing.T, recipient gonostr.PubKey, recipientTag, plaintext string) *gonostr.Event {
	t.Helper()
	ephemeral := newConformanceSigner(t)
	outer := &gonostr.Event{
		Kind:      gonostr.Kind(cascadia.NIP59_GIFT_WRAP),
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Tags:      gonostr.Tags{{"p", recipientTag}},
		Content:   conformanceEncrypt(t, ephemeral, plaintext, recipient),
	}
	if err := ephemeral.SignEvent(context.Background(), outer); err != nil {
		t.Fatal(err)
	}
	return outer
}
