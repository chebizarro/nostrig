// Package blossom implements a first-party Blossom attachment transport
// wrapping the vendored fiatjaf.com/nostr/nipb0/blossom client with safety
// guards and protocol integration.
package blossom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	vendored "fiatjaf.com/nostr/nipb0/blossom"
	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Client wraps the vendored Blossom client with first-party guards.
type Client struct {
	inner *vendored.Client
}

// Descriptor is the first-party blob reference with safety guards applied.
type Descriptor struct {
	URL       string
	SHA256    string
	SizeBytes uint64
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
	inner := vendored.NewClient(serverURL, signer)
	return &Client{inner: inner}, nil
}

// Upload uploads a blob, signing the request with the caller's workspace
// signer via a kind-24242 auth event. Returns a first-party descriptor with
// the URL extension stripped (so validators see a bare-digest URL) and the
// size padme-bucketed (so an observer learns only an order of magnitude).
//
// The client-side x-tag guard verifies that the returned sha256 matches the
// pre-computed digest, so the transport never sends a mismatched x-tag even
// when the vendored server would accept it (defect doy6-3 / sxf8).
func (c *Client) Upload(ctx context.Context, body []byte, contentType string) (*Descriptor, error) {
	dig := sha256.Sum256(body)
	expectedSHA := hex.EncodeToString(dig[:])

	bd, err := c.inner.UploadBlob(ctx, bytes.NewReader(body), contentType)
	if err != nil {
		return nil, fmt.Errorf("blossom upload: %w", err)
	}

	if bd.SHA256 != expectedSHA {
		return nil, fmt.Errorf("blossom upload: sha256 mismatch (expected %s, got %s)", expectedSHA, bd.SHA256)
	}

	url := protocol.StripBlossomExtension(bd.URL)
	return &Descriptor{
		URL:       url,
		SHA256:    bd.SHA256,
		SizeBytes: protocol.PadmeBucket(uint64(len(body))),
	}, nil
}

// Download fetches a blob by its SHA256 hex hash. Returns ciphertext bytes
// and a descriptor. No decryption is performed — that is the caller's
// responsibility. Verifies the downloaded bytes match the expected hash.
func (c *Client) Download(ctx context.Context, sha256Hex string) ([]byte, *Descriptor, error) {
	decoded, err := hex.DecodeString(sha256Hex)
	if err != nil || len(decoded) != 32 {
		return nil, nil, fmt.Errorf("blossom download: invalid sha256 hex %q", sha256Hex)
	}
	var hash [32]byte
	copy(hash[:], decoded)

	data, err := c.inner.Download(ctx, hash)
	if err != nil {
		return nil, nil, fmt.Errorf("blossom download: %w", err)
	}

	actual := sha256.Sum256(data)
	if actual != hash {
		return nil, nil, fmt.Errorf("blossom download: sha256 mismatch for %s", sha256Hex)
	}

	return data, &Descriptor{
		URL:       c.inner.GetMediaServer() + sha256Hex,
		SHA256:    sha256Hex,
		SizeBytes: protocol.PadmeBucket(uint64(len(data))),
	}, nil
}