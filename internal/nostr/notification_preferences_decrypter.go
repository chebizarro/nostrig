package nostr

import (
	"container/list"
	"context"
	"crypto/sha256"
	"fmt"
	"sync"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
)

// LocalCoordinatorDecrypter adapts a raw coordinator secret to Decrypter.
// Production workers use the NIP-46 BunkerCoordinatorDecrypter instead.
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
