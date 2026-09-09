// Package blossom implements a first-party Blossom attachment transport
// wrapping the vendored fiatjaf.com/nostr/nipb0/blossom client with safety
// guards and protocol integration.
package blossom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
	vendored "fiatjaf.com/nostr/nipb0/blossom"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrAttachmentEnvelope is returned when ciphertext cannot be authenticated as
// the attachment named by its reference. Binding mismatches, digest mismatches,
// malformed frames, wrong keys, and MAC failures are deliberately identical.
var ErrAttachmentEnvelope = errors.New("attachment envelope could not be opened")

const schemaSealedAttachmentV1 = "manifest.sealed-attachment.v1"

// Client wraps the vendored Blossom client with first-party guards.
type Client struct {
	inner *vendored.Client
}

// Reference is the first-party ciphertext blob reference. Envelope is the
// public associated-data contract authenticated inside the NIP-44 plaintext.
type Reference struct {
	URL       string                        `json:"url"`
	SHA256    string                        `json:"sha256"`
	SizeBytes uint64                        `json:"size_bytes"`
	Envelope  protocol.AttachmentEnvelopeV1 `json:"envelope"`
	// Name is the clear filename copy bound to Envelope.Name. When the
	// annotation is present it must agree with the sealed copy.
	Name string `json:"name,omitempty"`
	// ExpiresAt is the clear retention copy bound to Envelope.ExpiresAt.
	ExpiresAt *int64 `json:"expires_at,omitempty"`
}

// Descriptor is retained as an alias for callers that used the transport name
// before attachment sealing was introduced.
type Descriptor = Reference

type sealedAttachmentV1 struct {
	Schema    string                        `json:"schema"`
	Envelope  protocol.AttachmentEnvelopeV1 `json:"envelope"`
	Plaintext []byte                        `json:"plaintext"`
}

// NewClient creates a Blossom client, validating the server URL before
// passing it to the vendored constructor so a malformed URL cannot panic
// (defect doy6-1: the vendored NewClient slices into an empty NormalizeURL
// result and panics on an unparseable URL).
func NewClient(serverURL string, signer gonostr.Signer) (*Client, error) {
	if strings.TrimSpace(serverURL) == "" {
		return nil, fmt.Errorf("blossom server URL is required")
	}
	if signer == nil {
		return nil, fmt.Errorf("blossom signer is required")
	}
	normalized := gonostr.NormalizeURL(serverURL)
	if normalized == "" {
		return nil, fmt.Errorf("blossom server URL is not valid: %q", serverURL)
	}
	inner, err := vendored.NewClient(serverURL, signer)
	if err != nil {
		return nil, fmt.Errorf("blossom client: %w", err)
	}
	return &Client{inner: inner}, nil
}

// Upload seals plaintext under key and uploads only the resulting NIP-44
// ciphertext. The caller supplies the envelope, including the digest of the
// plaintext it intends to publish; Upload refuses a digest that does not name
// plaintext before contacting Blossom.
//
// NIP-44 v2 does not expose associated data, so the envelope is serialized
// inside the authenticated plaintext. Download compares that sealed copy with
// the public copy in Reference, binding repository, attachment id, team, epoch,
// plaintext digest, and retention expiry without changing the NIP-44 construction.
func (c *Client) Upload(ctx context.Context, envelope protocol.AttachmentEnvelopeV1, plaintext []byte, key manifestnostr.TeamEpochKey) (*Reference, error) {
	if err := protocol.ValidateAttachmentEnvelopeV1(&envelope); err != nil {
		return nil, fmt.Errorf("blossom upload: %w", err)
	}
	// Own the expiry stored in the sealed frame; retaining the caller's pointer
	// would let later caller mutation change the public copy without changing
	// the ciphertext it is meant to describe.
	envelope.ExpiresAt = copyOptionalInt64(envelope.ExpiresAt)
	plaintextHash := sha256.Sum256(plaintext)
	actualPlaintextDigest := hex.EncodeToString(plaintextHash[:])
	if envelope.PlaintextDigest != actualPlaintextDigest {
		return nil, fmt.Errorf("blossom upload: plaintext digest mismatch (expected %s, got %s)", envelope.PlaintextDigest, actualPlaintextDigest)
	}
	material := key.Bytes()
	if material == ([32]byte{}) {
		return nil, fmt.Errorf("blossom upload: epoch key material is required")
	}

	frame, err := json.Marshal(sealedAttachmentV1{
		Schema: schemaSealedAttachmentV1, Envelope: envelope, Plaintext: plaintext,
	})
	if err != nil {
		return nil, fmt.Errorf("blossom upload: encode attachment frame: %w", err)
	}
	ciphertext, err := nip44.Encrypt(string(frame), material)
	if err != nil {
		return nil, fmt.Errorf("blossom upload: seal attachment: %w", err)
	}
	stored := []byte(ciphertext)
	ciphertextHash := sha256.Sum256(stored)
	expectedSHA := hex.EncodeToString(ciphertextHash[:])

	bd, err := c.inner.UploadBlob(ctx, bytes.NewReader(stored), "application/octet-stream")
	if err != nil {
		return nil, fmt.Errorf("blossom upload: %w", err)
	}
	if bd.SHA256 != expectedSHA {
		return nil, fmt.Errorf("blossom upload: sha256 mismatch (expected %s, got %s)", expectedSHA, bd.SHA256)
	}

	referenceURL := protocol.StripBlossomExtension(bd.URL)
	parsedURL, err := url.Parse(strings.TrimSpace(referenceURL))
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" || path.Base(parsedURL.Path) != expectedSHA {
		return nil, fmt.Errorf("blossom upload: server URL %q is not a content-addressed URL ending in %s", bd.URL, expectedSHA)
	}

	return &Reference{
		URL:       strings.TrimSpace(referenceURL),
		SHA256:    bd.SHA256,
		SizeBytes: protocol.PadmeBucket(uint64(len(stored))),
		Envelope:  envelope,
		ExpiresAt: copyOptionalInt64(envelope.ExpiresAt),
		Name:      envelope.Name,
	}, nil
}

func copyOptionalInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// Download fetches the ciphertext named by reference, verifies its Blossom
// digest, authenticates and opens the NIP-44 frame, and returns plaintext only
// when all envelope binding fields and the plaintext digest agree.
func (c *Client) Download(ctx context.Context, reference *Reference, key manifestnostr.TeamEpochKey) ([]byte, error) {
	if reference == nil {
		return nil, ErrAttachmentEnvelope
	}
	if err := protocol.ValidateAttachmentEnvelopeV1Binding(&reference.Envelope, reference.ExpiresAt, reference.Name); err != nil {
		return nil, ErrAttachmentEnvelope
	}
	decoded, err := hex.DecodeString(reference.SHA256)
	if err != nil || len(decoded) != 32 || reference.SHA256 != strings.ToLower(reference.SHA256) {
		return nil, ErrAttachmentEnvelope
	}
	var hash [32]byte
	copy(hash[:], decoded)

	stored, err := c.inner.Download(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("blossom download: %w", err)
	}
	actualCiphertextHash := sha256.Sum256(stored)
	if actualCiphertextHash != hash {
		return nil, ErrAttachmentEnvelope
	}
	material := key.Bytes()
	if material == ([32]byte{}) {
		return nil, ErrAttachmentEnvelope
	}
	opened, err := nip44.Decrypt(string(stored), material)
	if err != nil {
		return nil, ErrAttachmentEnvelope
	}
	var frame sealedAttachmentV1
	if err := json.Unmarshal([]byte(opened), &frame); err != nil {
		return nil, ErrAttachmentEnvelope
	}
	// ExpiresAt is a pointer, so compare envelope members by value rather than
	// comparing the pointer identities produced by JSON decoding.
	if frame.Schema != schemaSealedAttachmentV1 || !frame.Envelope.Equal(reference.Envelope) {
		return nil, ErrAttachmentEnvelope
	}
	plaintextHash := sha256.Sum256(frame.Plaintext)
	if hex.EncodeToString(plaintextHash[:]) != reference.Envelope.PlaintextDigest {
		return nil, ErrAttachmentEnvelope
	}
	return append([]byte(nil), frame.Plaintext...), nil
}
