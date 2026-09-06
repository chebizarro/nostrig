package manifest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// NIP-98 authorization for the Manifest API.
//
// The header commits to the exact method, URL, and body of one request. Every
// element below is there because omitting it turns a signature over one request
// into a signature over any request: an unbound method lets a signed GET
// authorize a POST, an unbound URL lets a signature for one endpoint authorize
// another, and an unbound body lets a signed request carry different bytes.

const (
	// AuthorizationScheme is the only scheme this API accepts.
	AuthorizationScheme = "Nostr"
	// KindHTTPAuth is the NIP-98 authorization event kind.
	KindHTTPAuth = 27235
	// GrantTagName pins the exact grant a request claims. For an installation
	// credential this is the installation grant's event ID, and pinning it is
	// what makes revoking that grant revoke this credential: the coordinator
	// requires the resolved chain to contain exactly it.
	GrantTagName = "grant"
	// MaxAuthEventAge is the service's freshness ceiling. The SDK signs at the
	// moment of sending, so this is documentation rather than a knob: a client
	// that pre-signed headers would be minting replayable credentials.
	MaxAuthEventAge = 60 * time.Second
)

// UnsignedEvent is the NIP-98 authorization event before a signature.
//
// It is a plain struct rather than a dependency on any Nostr library, because
// the whole point of the Signer seam is that this package does not choose one.
type UnsignedEvent struct {
	Kind      int        `json:"kind"`
	CreatedAt int64      `json:"created_at"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
}

// SignedEvent is a complete Nostr event, as the signer returns it.
type SignedEvent struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	Kind      int        `json:"kind"`
	CreatedAt int64      `json:"created_at"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// Signer produces a signed Nostr event from an unsigned one.
//
// It is a function type on purpose. This SDK must not choose a keystore for its
// users: a signature may come from a local secret key, a NIP-46 bunker, a
// hardware device, or an operator's own broker, and every one of those is a
// different dependency with different failure modes. Plugging one in is the
// caller's decision, and this package never sees key material either way.
type Signer func(ctx context.Context, event UnsignedEvent) (SignedEvent, error)

// Credential is what a client presents: a signer, and the installation grant
// the resulting requests claim.
type Credential struct {
	// Signer signs each request's authorization event.
	Signer Signer
	// InstallationGrantEventID is the installation grant this credential acts
	// under. It travels in the `grant` tag, so the coordinator resolves exactly
	// this grant -- and revoking it revokes this credential on the next request,
	// with nothing cached in between.
	InstallationGrantEventID string
	// Installation is the scope the caller believes it holds, used for
	// client-side fast-fail only. It is never sent and never trusted.
	Installation Installation
}

// Validate refuses a credential that cannot produce a usable request.
func (c Credential) Validate() error {
	if c.Signer == nil {
		return fmt.Errorf("a credential requires a signer; this SDK holds no key material and signs nothing itself")
	}
	if !lowerHex64(c.InstallationGrantEventID) {
		return fmt.Errorf("installation_grant_event_id must be a lowercase 32-byte hex event ID")
	}
	return c.Installation.Validate()
}

// AuthorizationHeader builds the `Authorization: Nostr <base64 event>` header
// for one exact request.
//
// The URL is taken from the caller's endpoint rather than reconstructed from
// anything a proxy could influence, and it must be the same absolute URL the
// request is actually sent to -- the service rebuilds it from its own configured
// base and compares.
func (c Credential) AuthorizationHeader(ctx context.Context, method, endpoint string, body []byte, now time.Time) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	target, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || !target.IsAbs() || target.Host == "" {
		return "", fmt.Errorf("endpoint must be an absolute URL")
	}
	tags := [][]string{
		{"u", target.String()},
		{"method", strings.ToUpper(strings.TrimSpace(method))},
		{GrantTagName, strings.ToLower(strings.TrimSpace(c.InstallationGrantEventID))},
	}
	if len(body) != 0 {
		digest := sha256.Sum256(body)
		tags = append(tags, []string{"payload", hex.EncodeToString(digest[:])})
	}
	unsigned := UnsignedEvent{
		Kind: KindHTTPAuth, CreatedAt: now.UTC().Unix(), Tags: tags, Content: "",
	}
	signed, err := c.Signer(ctx, unsigned)
	if err != nil {
		return "", fmt.Errorf("sign authorization event: %w", err)
	}
	if err := validateSignedShape(signed, unsigned); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(signed)
	if err != nil {
		return "", err
	}
	return AuthorizationScheme + " " + base64.StdEncoding.EncodeToString(encoded), nil
}

// validateSignedShape refuses a signer that returned something other than the
// event it was asked to sign.
//
// A signer is a caller-supplied function, so it is the one part of this flow
// this package cannot verify by construction. Checking that the returned event
// still commits to the same request is cheap, and skipping it would let a
// buggy signer produce a header that authorizes a request nobody made.
func validateSignedShape(signed SignedEvent, unsigned UnsignedEvent) error {
	if signed.Kind != unsigned.Kind {
		return fmt.Errorf("the signer returned kind %d, not the requested %d", signed.Kind, unsigned.Kind)
	}
	if signed.CreatedAt != unsigned.CreatedAt {
		return fmt.Errorf("the signer changed created_at, so the signature covers a different instant")
	}
	if len(signed.Tags) != len(unsigned.Tags) {
		return fmt.Errorf("the signer changed the tag set, so the signature covers a different request")
	}
	for index, tag := range unsigned.Tags {
		got := signed.Tags[index]
		if len(got) != len(tag) {
			return fmt.Errorf("the signer changed tag %d, so the signature covers a different request", index)
		}
		for position := range tag {
			if got[position] != tag[position] {
				return fmt.Errorf("the signer changed tag %q, so the signature covers a different request", tag[0])
			}
		}
	}
	if !lowerHex64(signed.ID) || !lowerHex64(signed.PubKey) {
		return fmt.Errorf("the signer returned a malformed event id or public key")
	}
	if len(signed.Sig) != 128 || !isHex(signed.Sig) {
		return fmt.Errorf("the signer returned a malformed signature")
	}
	return nil
}

func lowerHex64(value string) bool {
	return len(value) == 64 && value == strings.ToLower(value) && isHex(value)
}

func isHex(value string) bool {
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return len(value) > 0
}
