package nostr

import (
	"context"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	"fiatjaf.com/nostr/nip46"
)

// PrivateKeySigner signs events with a raw Nostr private key. It is intended as
// an explicit local-development fallback; production deployments should use
// Signet/NIP-46 signing.
type PrivateKeySigner struct {
	PrivateKey string
}

func NewPrivateKeySigner(privateKey string) (*PrivateKeySigner, error) {
	privateKey = strings.TrimSpace(privateKey)
	if privateKey == "" {
		return nil, fmt.Errorf("private key is required")
	}
	return &PrivateKeySigner{PrivateKey: privateKey}, nil
}

func (s *PrivateKeySigner) SignEvent(ctx context.Context, ev *gonostr.Event) error {
	if ctx == nil {
		return fmt.Errorf("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || strings.TrimSpace(s.PrivateKey) == "" {
		return fmt.Errorf("private key signer is not configured")
	}
	if ev == nil {
		return fmt.Errorf("event is nil")
	}
	sk, err := gonostr.SecretKeyFromHex(s.PrivateKey)
	if err != nil {
		return fmt.Errorf("parse private key: %w", err)
	}
	return ev.Sign(sk)
}

func (s *PrivateKeySigner) keyer() (keyer.KeySigner, error) {
	if s == nil || strings.TrimSpace(s.PrivateKey) == "" {
		return keyer.KeySigner{}, fmt.Errorf("private key signer is not configured")
	}
	sk, err := gonostr.SecretKeyFromHex(s.PrivateKey)
	if err != nil {
		return keyer.KeySigner{}, fmt.Errorf("parse private key: %w", err)
	}
	return keyer.NewPlainKeySigner(sk), nil
}

func (s *PrivateKeySigner) GetPublicKey(ctx context.Context) (gonostr.PubKey, error) {
	ks, err := s.keyer()
	if err != nil {
		return gonostr.ZeroPK, err
	}
	return ks.GetPublicKey(ctx)
}

func (s *PrivateKeySigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	ks, err := s.keyer()
	if err != nil {
		return "", err
	}
	return ks.Encrypt(ctx, plaintext, recipient)
}

func (s *PrivateKeySigner) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	ks, err := s.keyer()
	if err != nil {
		return "", err
	}
	return ks.Decrypt(ctx, ciphertext, sender)
}

func (s *PrivateKeySigner) Nip04Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	ks, err := s.keyer()
	if err != nil {
		return "", err
	}
	return ks.Nip04Encrypt(ctx, plaintext, recipient)
}

func (s *PrivateKeySigner) Nip04Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	ks, err := s.keyer()
	if err != nil {
		return "", err
	}
	return ks.Nip04Decrypt(ctx, ciphertext, sender)
}

func (s *PrivateKeySigner) PublicKey(ctx context.Context) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s == nil || strings.TrimSpace(s.PrivateKey) == "" {
		return "", fmt.Errorf("private key signer is not configured")
	}
	sk, err := gonostr.SecretKeyFromHex(s.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("parse private key: %w", err)
	}
	return sk.Public().Hex(), nil
}

// PublicKeyProvider is implemented by signers that can report the Nostr public
// key that will ultimately sign events.
type PublicKeyProvider interface {
	PublicKey(ctx context.Context) (string, error)
}

// NIP46Signer wraps a NIP-46/Signet bunker client behind the local Signer
// interface used by publishers and ContextVM command dispatchers.
type NIP46Signer struct {
	client  *nip46.BunkerClient
	timeout time.Duration
}

func NewNIP46Signer(client *nip46.BunkerClient) (*NIP46Signer, error) {
	if client == nil {
		return nil, fmt.Errorf("nip46 bunker client is required")
	}
	return &NIP46Signer{client: client}, nil
}

func ConnectNIP46Signer(ctx context.Context, bunkerURL, clientSecretKey string) (*NIP46Signer, error) {
	return ConnectNIP46SignerWithTimeout(ctx, bunkerURL, clientSecretKey, 0)
}

func ConnectNIP46SignerWithTimeout(ctx context.Context, bunkerURL, clientSecretKey string, timeout time.Duration) (*NIP46Signer, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	bunkerURL = strings.TrimSpace(bunkerURL)
	if bunkerURL == "" {
		return nil, fmt.Errorf("signer bunker url is required")
	}
	clientSecretKey = strings.TrimSpace(clientSecretKey)
	if clientSecretKey == "" {
		clientSecretKey = gonostr.Generate().Hex()
	}
	clientSK, err := gonostr.SecretKeyFromHex(clientSecretKey)
	if err != nil {
		return nil, fmt.Errorf("parse nip46 client secret key: %w", err)
	}
	startup := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		startup, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	client, err := nip46.ConnectBunkerWithStartupContext(ctx, startup, clientSK, bunkerURL, nil, func(string) {})
	if err != nil {
		return nil, fmt.Errorf("connect nip46 signer: %w", err)
	}
	return &NIP46Signer{client: client, timeout: timeout}, nil
}

// ConnectNIP46SignerStable is ConnectNIP46Signer for capabilities that bind
// policy to the client pubkey, such as the notification coordinator decrypter.
// Signet and like bunkers authorize per client identity, so a freshly generated
// ephemeral key would silently establish a session no operator configured. The
// raw-key path in ConnectNIP46Signer keeps its generate-on-empty fallback for
// interactive callers; this entry point refuses it.
func ConnectNIP46SignerStable(ctx context.Context, bunkerURL, clientSecretKey string) (*NIP46Signer, error) {
	if strings.TrimSpace(clientSecretKey) == "" {
		return nil, fmt.Errorf("a stable nip46 client secret key is required; refusing to generate an ephemeral key")
	}
	return ConnectNIP46Signer(ctx, bunkerURL, clientSecretKey)
}

// WithOperationTimeout returns a signer bound to the same bunker session.
func (s *NIP46Signer) WithOperationTimeout(timeout time.Duration) *NIP46Signer {
	return &NIP46Signer{client: s.client, timeout: timeout}
}

// operation bounds an RPC and preserves its context error for retry decisions.
func (s *NIP46Signer) operation(ctx context.Context) (context.Context, func(*error)) {
	if s.timeout <= 0 {
		return ctx, func(*error) {}
	}
	bounded, cancel := context.WithTimeout(ctx, s.timeout)
	return bounded, func(err *error) {
		if *err != nil && bounded.Err() != nil {
			*err = bounded.Err()
		}
		cancel()
	}
}

func (s *NIP46Signer) SignEvent(ctx context.Context, ev *gonostr.Event) (err error) {
	if ctx == nil {
		return fmt.Errorf("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.client == nil {
		return fmt.Errorf("nip46 signer is not configured")
	}
	if ev == nil {
		return fmt.Errorf("event is nil")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.SignEvent(ctx, ev)
}

func (s *NIP46Signer) GetPublicKey(ctx context.Context) (_ gonostr.PubKey, err error) {
	if s == nil || s.client == nil {
		return gonostr.ZeroPK, fmt.Errorf("nip46 signer is not configured")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.GetPublicKey(ctx)
}

func (s *NIP46Signer) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (_ string, err error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("nip46 signer is not configured")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.NIP44Encrypt(ctx, recipient, plaintext)
}

func (s *NIP46Signer) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (_ string, err error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("nip46 signer is not configured")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.NIP44Decrypt(ctx, sender, ciphertext)
}

func (s *NIP46Signer) Nip04Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (_ string, err error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("nip46 signer is not configured")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.NIP04Encrypt(ctx, recipient, plaintext)
}

func (s *NIP46Signer) Nip04Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (_ string, err error) {
	if s == nil || s.client == nil {
		return "", fmt.Errorf("nip46 signer is not configured")
	}
	ctx, finish := s.operation(ctx)
	defer finish(&err)
	return s.client.NIP04Decrypt(ctx, sender, ciphertext)
}

// AuthHandlerFromSigner returns a go-nostr AuthRequiredHandler that signs a
// kind-22242 auth event with the given signer. A nil signer returns nil,
// which is the vendored pool's signal for "no auth handler available" — the
// pool will not hang; it will close the subscription with the original
// auth-required reason instead.
func AuthHandlerFromSigner(signer Signer) func(ctx context.Context, ev *gonostr.Event) error {
	if signer == nil {
		return nil
	}
	return func(ctx context.Context, ev *gonostr.Event) error {
		return signer.SignEvent(ctx, ev)
	}
}

func (s *NIP46Signer) PublicKey(ctx context.Context) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s == nil || s.client == nil {
		return "", fmt.Errorf("nip46 signer is not configured")
	}
	pub, err := s.GetPublicKey(ctx)
	if err != nil {
		return "", err
	}
	return pub.Hex(), nil
}
