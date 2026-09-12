package nostr

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
)

// LocalCoordinatorDecrypter adapts a raw coordinator secret to Decrypter.
// Production workers should prefer an operator-owned remote implementation.
type LocalCoordinatorDecrypter struct {
	secret gonostr.SecretKey
}

// NewLocalCoordinatorDecrypter keeps the compatibility path explicit while
// preventing the wrapped secret from being serialized as public struct data.
func NewLocalCoordinatorDecrypter(secret gonostr.SecretKey) LocalCoordinatorDecrypter {
	return LocalCoordinatorDecrypter{secret: secret}
}

func (d LocalCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	conversation, err := nip44.GenerateConversationKey(sender, d.secret)
	if err != nil {
		return "", fmt.Errorf("derive notification interest conversation key: %w", err)
	}
	return nip44.Decrypt(ciphertext, conversation)
}

func (d LocalCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	return d.secret.Public(), nil
}

// remoteDecryptRequest is the POST body sent to the remote coordinator
// decrypter's /decrypt endpoint.
type remoteDecryptRequest struct {
	Ciphertext   string `json:"ciphertext"`
	SenderPubkey string `json:"sender_pubkey"`
}

// remoteDecryptResponse is the successful JSON envelope returned by the
// remote coordinator decrypter.
type remoteDecryptResponse struct {
	Plaintext string `json:"plaintext"`
}

// remoteDecryptError is the JSON error envelope the remote decrypter returns
// on any failure.
type remoteDecryptError struct {
	Error string `json:"error"`
}

// RemoteCoordinatorDecrypter forwards NIP-44 decrypt requests to an
// operator-owned service. The transport URL and the coordinator public key
// it is bound to are both pinned at construction time so the worker never
// negotiates an identity at runtime.
type RemoteCoordinatorDecrypter struct {
	transportURL      string
	coordinatorPubkey gonostr.PubKey
	client            *http.Client
}

// NewRemoteCoordinatorDecrypter pins the transport URL and the coordinator
// public key this capability is bound to. The URL must be an absolute
// https:// (or http:// for local development) address.
func NewRemoteCoordinatorDecrypter(transportURL string, coordinatorPubkey string) (*RemoteCoordinatorDecrypter, error) {
	transportURL = strings.TrimSpace(transportURL)
	if transportURL == "" {
		return nil, fmt.Errorf("remote coordinator decrypter requires a transport URL")
	}
	parsed, err := url.Parse(transportURL)
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fmt.Errorf("remote coordinator decrypter requires an absolute http(s) transport URL, got %q", transportURL)
	}
	coordinatorPubkey = strings.TrimSpace(coordinatorPubkey)
	if len(coordinatorPubkey) != 64 || coordinatorPubkey != strings.ToLower(coordinatorPubkey) {
		return nil, fmt.Errorf("remote coordinator decrypter requires a lowercase 64-hex pubkey, got %q", coordinatorPubkey)
	}
	pk, err := gonostr.PubKeyFromHex(coordinatorPubkey)
	if err != nil {
		return nil, fmt.Errorf("remote coordinator decrypter pubkey: %w", err)
	}
	return &RemoteCoordinatorDecrypter{
		transportURL:      transportURL,
		coordinatorPubkey: pk,
		client:            &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func (d *RemoteCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if d == nil {
		return "", fmt.Errorf("remote coordinator decrypter is nil")
	}
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	body := remoteDecryptRequest{
		Ciphertext:   ciphertext,
		SenderPubkey: sender.Hex(),
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("marshal remote decrypt request: %w", err)
	}
	endpoint := strings.TrimRight(d.transportURL, "/") + "/decrypt"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("build remote decrypt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("remote coordinator decrypt: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read remote decrypt response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var errEnvelope remoteDecryptError
		if json.Unmarshal(respBody, &errEnvelope) == nil && errEnvelope.Error != "" {
			return "", fmt.Errorf("remote coordinator refused decrypt (status %d): %s", resp.StatusCode, errEnvelope.Error)
		}
		return "", fmt.Errorf("remote coordinator refused decrypt (status %d)", resp.StatusCode)
	}
	var envelope remoteDecryptResponse
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return "", fmt.Errorf("decode remote decrypt response: %w", err)
	}
	if strings.TrimSpace(envelope.Plaintext) == "" {
		return "", fmt.Errorf("remote coordinator returned empty plaintext")
	}
	return envelope.Plaintext, nil
}

func (d *RemoteCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	if d == nil {
		return gonostr.PubKey{}, fmt.Errorf("remote coordinator decrypter is nil")
	}
	return d.coordinatorPubkey, nil
}

// BunkerDecryptClient is the narrow NIP-46 capability the coordinator
// decrypter needs. *NIP46Signer implements it; tests substitute a fake.
type BunkerDecryptClient interface {
	Decrypt(context.Context, string, gonostr.PubKey) (string, error)
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	SignEvent(context.Context, *gonostr.Event) error
}

// BunkerCoordinatorOptions configures the NIP-46 coordinator transport.
type BunkerCoordinatorOptions struct {
	// CanarySignEventProbe asks the bunker to sign a non-authorizing canary
	// event at construction and refuses if it succeeds. It checks that the
	// operator configured a per-client method policy instead of trusting that
	// they did. It defaults to false because the owner has not decided whether
	// the probe is required in production (correction memo open question Q5,
	// nostrig-bsyh).
	CanarySignEventProbe bool
}

// bunkerCanaryKind is a kind no Manifest verifier accepts: if the bunker signs
// it, the client is not restricted to nip44_decrypt/get_public_key. The event
// is never published and carries only fixed, non-authorizing content.
const bunkerCanaryKind gonostr.Kind = 1

const bunkerDecryptMemoEntries = 256

// BunkerCoordinatorDecrypter opens coordinator-addressed notification
// interests through a NIP-46 bunker. The worker holds no coordinator secret:
// every request is signed by a stable client key, the bunker applies its
// per-client method policy, and construction requires the bunker's advertised
// public key to equal the policy-pinned coordinator.
type BunkerCoordinatorDecrypter struct {
	client BunkerDecryptClient
	pinned gonostr.PubKey
	memo   *bunkerDecryptMemo
}

// NewBunkerCoordinatorDecrypter performs the split-key self-pin check: it asks
// the bunker for its public key and refuses unless it equals the
// policy-pinned coordinator. With CanarySignEventProbe it additionally refuses
// a bunker willing to sign an event.
func NewBunkerCoordinatorDecrypter(ctx context.Context, client BunkerDecryptClient, coordinatorPubkey string, options BunkerCoordinatorOptions) (*BunkerCoordinatorDecrypter, error) {
	if ctx == nil {
		return nil, fmt.Errorf("bunker coordinator decrypter: context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, fmt.Errorf("bunker coordinator decrypter: client is required")
	}
	pinned, err := notificationCoordinatorKey(coordinatorPubkey)
	if err != nil {
		return nil, fmt.Errorf("bunker coordinator decrypter: %w", err)
	}
	advertised, err := client.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("bunker coordinator get_public_key: %w", err)
	}
	if advertised != pinned {
		return nil, fmt.Errorf("bunker coordinator get_public_key %s does not match policy-pinned coordinator %s", advertised.Hex(), pinned.Hex())
	}
	if options.CanarySignEventProbe {
		canary := &gonostr.Event{
			Kind:      bunkerCanaryKind,
			CreatedAt: gonostr.Now(),
			Content:   "manifest notification coordinator canary; never published",
		}
		if err := client.SignEvent(ctx, canary); err == nil {
			return nil, fmt.Errorf("bunker signed a canary sign_event: the coordinator client must be restricted to nip44_decrypt and get_public_key")
		}
	}
	return &BunkerCoordinatorDecrypter{client: client, pinned: pinned, memo: newBunkerDecryptMemo(bunkerDecryptMemoEntries)}, nil
}

func (d *BunkerCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if d == nil || d.client == nil {
		return "", fmt.Errorf("bunker coordinator decrypter is not configured")
	}
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key := bunkerMemoKey(sender, ciphertext)
	if plaintext, ok := d.memo.get(key); ok {
		return plaintext, nil
	}
	plaintext, err := d.client.Decrypt(ctx, ciphertext, sender)
	if err != nil {
		return "", fmt.Errorf("bunker coordinator decrypt: %w", err)
	}
	d.memo.put(key, plaintext)
	return plaintext, nil
}

func (d *BunkerCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	if d == nil {
		return gonostr.PubKey{}, fmt.Errorf("bunker coordinator decrypter is nil")
	}
	return d.pinned, nil
}

// bunkerDecryptMemo is a bounded, concurrency-safe memo of opened plaintext
// keyed by (sender, ciphertext). A preference revision's ciphertext is
// immutable, so a per-process memo removes the relay round trip on every
// source event while holding plaintext only in memory.
type bunkerDecryptMemo struct {
	mu      sync.Mutex
	max     int
	order   *list.List
	entries map[[32]byte]*list.Element
}

type bunkerDecryptMemoEntry struct {
	key   [32]byte
	value string
}

func newBunkerDecryptMemo(max int) *bunkerDecryptMemo {
	if max <= 0 {
		max = 1
	}
	return &bunkerDecryptMemo{max: max, order: list.New(), entries: make(map[[32]byte]*list.Element)}
}

func bunkerMemoKey(sender gonostr.PubKey, ciphertext string) [32]byte {
	hash := sha256.New()
	hash.Write([]byte(sender.Hex()))
	hash.Write([]byte{0})
	hash.Write([]byte(ciphertext))
	var key [32]byte
	copy(key[:], hash.Sum(nil))
	return key
}

func (m *bunkerDecryptMemo) get(key [32]byte) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.entries[key]
	if !ok {
		return "", false
	}
	m.order.MoveToFront(element)
	return element.Value.(*bunkerDecryptMemoEntry).value, true
}

func (m *bunkerDecryptMemo) put(key [32]byte, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, ok := m.entries[key]; ok {
		element.Value.(*bunkerDecryptMemoEntry).value = value
		m.order.MoveToFront(element)
		return
	}
	element := m.order.PushFront(&bunkerDecryptMemoEntry{key: key, value: value})
	m.entries[key] = element
	for m.order.Len() > m.max {
		oldest := m.order.Back()
		if oldest == nil {
			break
		}
		m.order.Remove(oldest)
		delete(m.entries, oldest.Value.(*bunkerDecryptMemoEntry).key)
	}
}
