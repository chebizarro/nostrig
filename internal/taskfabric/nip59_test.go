package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	"fiatjaf.com/nostr/nip59"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type nip46FixtureSigner struct {
	next      casnostr.Signer
	signed    int
	encrypted int
}

func (s *nip46FixtureSigner) GetPublicKey(ctx context.Context) (gonostr.PubKey, error) {
	return s.next.GetPublicKey(ctx)
}

func (s *nip46FixtureSigner) SignEvent(ctx context.Context, event *gonostr.Event) error {
	s.signed++
	return s.next.SignEvent(ctx, event)
}

func (s *nip46FixtureSigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	s.encrypted++
	return s.next.Encrypt(ctx, plaintext, recipient)
}

func (s *nip46FixtureSigner) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	return s.next.Decrypt(ctx, ciphertext, sender)
}

func (s *nip46FixtureSigner) Nip04Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	return s.next.Nip04Encrypt(ctx, plaintext, recipient)
}

func (s *nip46FixtureSigner) Nip04Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	return s.next.Nip04Decrypt(ctx, ciphertext, sender)
}

func TestContextVMNIP59InteropFixtures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remote bool
	}{
		{name: "local"},
		{name: "nip46", remote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := keyer.NewPlainKeySigner(gonostr.Generate())
			serverLocal := keyer.NewPlainKeySigner(gonostr.Generate())
			var server casnostr.Signer = serverLocal
			var remote *nip46FixtureSigner
			if tc.remote {
				remote = &nip46FixtureSigner{next: serverLocal}
				server = remote
			}
			clientPubkey, err := client.GetPublicKey(ctx)
			if err != nil {
				t.Fatal(err)
			}
			serverPubkey, err := server.GetPublicKey(ctx)
			if err != nil {
				t.Fatal(err)
			}
			request := cascontextvm.Request{
				JSONRPC: cascontextvm.JSONRPCVersion,
				ID:      json.RawMessage(`"fixture-42"`),
				Method:  "task/update",
				Params:  json.RawMessage(`{"task_id":"fixture"}`),
			}
			command, err := nip34.BuildContextVMCommand(request.Method, serverPubkey.Hex(), request.Params, time.Unix(1_800_000_000, 0))
			if err != nil {
				t.Fatal(err)
			}
			command.Content = mustJSON(t, request)
			_, commandRumor, err := WrapContextVMEvent(ctx, client, serverPubkey.Hex(), command)
			if err != nil {
				t.Fatal(err)
			}
			response, err := newContextVMResponseEvent(commandRumor, request, cascontextvm.NewResponse(request.ID, map[string]any{"ok": true}), time.Unix(1_800_000_000, 0))
			if err != nil {
				t.Fatal(err)
			}
			outer, responseRumor, err := WrapContextVMEvent(ctx, server, clientPubkey.Hex(), response)
			if err != nil {
				t.Fatal(err)
			}
			if outer.Kind != gonostr.Kind(cascadia.NIP59_GIFT_WRAP) {
				t.Fatalf("outer kind = %d", outer.Kind)
			}
			if outer.PubKey == serverPubkey {
				t.Fatal("gift wrap exposed the server pubkey instead of using a randomized signer")
			}

			sealJSON, err := client.Decrypt(ctx, outer.Content, outer.PubKey)
			if err != nil {
				t.Fatal(err)
			}
			var seal gonostr.Event
			if err := json.Unmarshal([]byte(sealJSON), &seal); err != nil {
				t.Fatal(err)
			}
			if seal.Kind != gonostr.KindSeal || !casnostr.VerifyEvent((*casnostr.Event)(&seal)) || seal.PubKey != serverPubkey {
				t.Fatalf("invalid signed seal: kind=%d author=%s", seal.Kind, seal.PubKey.Hex())
			}

			standardRumor, err := nip59.GiftUnwrap(*outer, func(sender gonostr.PubKey, ciphertext string) (string, error) {
				return client.Decrypt(ctx, ciphertext, sender)
			})
			if err != nil {
				t.Fatalf("standard NIP-59 unwrap: %v", err)
			}
			if standardRumor.Kind != gonostr.Kind(cascadia.CAS_INTENT) || standardRumor.ID != responseRumor.ID {
				t.Fatalf("unwrapped rumor mismatch: kind=%d id=%s", standardRumor.Kind, standardRumor.ID.Hex())
			}
			matched, ok := MatchContextVMResponse(commandRumor, &standardRumor)
			if !ok || matched.ID != "fixture-42" {
				t.Fatalf("request/reply correlation lost: ok=%v response=%+v", ok, matched)
			}
			if _, err := UnwrapContextVMEvent(ctx, client, outer); err != nil {
				t.Fatalf("strict unwrap: %v", err)
			}
			if remote != nil && (remote.signed == 0 || remote.encrypted == 0) {
				t.Fatalf("NIP-46 fixture did not exercise remote signing/encryption: %+v", remote)
			}
		})
	}
}

func TestUnwrapContextVMEventRejectsDirectEncryptedRumorWithoutPlaintext(t *testing.T) {
	ctx := context.Background()
	sender := keyer.NewPlainKeySigner(gonostr.Generate())
	recipient := keyer.NewPlainKeySigner(gonostr.Generate())
	recipientPubkey, err := recipient.GetPublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := casnostr.BuildEvent(ctx, sender, cascadia.CAS_INTENT, gonostr.Tags{{"p", recipientPubkey.Hex()}}, `{"secret":"must-not-leak"}`)
	if err != nil {
		t.Fatal(err)
	}
	rumorJSON, err := json.Marshal(rumor)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := sender.Encrypt(ctx, string(rumorJSON), recipientPubkey)
	if err != nil {
		t.Fatal(err)
	}
	outer, err := casnostr.BuildEvent(ctx, sender, cascadia.NIP59_GIFT_WRAP, gonostr.Tags{{"p", recipientPubkey.Hex()}}, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	_, err = UnwrapContextVMEvent(ctx, recipient, (*gonostr.Event)(outer))
	if err == nil || !strings.Contains(err.Error(), "kind-13 seal") {
		t.Fatalf("expected structural seal diagnostic, got %v", err)
	}
	if strings.Contains(err.Error(), "must-not-leak") {
		t.Fatalf("diagnostic exposed plaintext: %v", err)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	content, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
