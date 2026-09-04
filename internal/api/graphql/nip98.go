package graphql

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
)

// NIP-98 HTTP authorization bounds. The freshness window is a ceiling a
// deployment may narrow and nothing may widen: a longer window is a longer
// period during which a captured request is a valid one.
const (
	// KindHTTPAuth is the NIP-98 authorization event kind.
	KindHTTPAuth = 27235
	// MaxAuthEventAge is the oldest an authorization event may be.
	MaxAuthEventAge = 60 * time.Second
	// MaxAuthEventSkew is the furthest into the future one may be dated. It is
	// deliberately much smaller than the age bound: tolerating a fast clock is
	// a courtesy, and every second of it is a second of extra replay window.
	MaxAuthEventSkew = 10 * time.Second
	// MaxAuthHeaderBytes bounds the encoded event, so an oversized header is
	// refused before it is decoded or parsed.
	MaxAuthHeaderBytes = 16 << 10
	// AuthorizationScheme is the only scheme this endpoint accepts for a
	// signed request.
	AuthorizationScheme = "Nostr"
	// GrantTagName is this API's own security tag naming the exact grant a
	// caller pins for the request.
	GrantTagName = "grant"
)

// NIP98Config configures the verifier.
type NIP98Config struct {
	// PublicBaseURL is the scheme, host, and optional path prefix this service
	// is reached at. The verified URL is built only from this value and the
	// canonical request target: a proxy header or a spoofed Host must never be
	// able to change what a signature is checked against.
	PublicBaseURL string
	// MaxAge and MaxSkew may narrow the frozen bounds; they can never widen
	// them.
	MaxAge  time.Duration
	MaxSkew time.Duration
}

func (c NIP98Config) maxAge() time.Duration {
	if c.MaxAge <= 0 || c.MaxAge > MaxAuthEventAge {
		return MaxAuthEventAge
	}
	return c.MaxAge
}

func (c NIP98Config) maxSkew() time.Duration {
	if c.MaxSkew <= 0 || c.MaxSkew > MaxAuthEventSkew {
		return MaxAuthEventSkew
	}
	return c.MaxSkew
}

// NIP98Verifier verifies one `Authorization: Nostr <base64 event>` header.
type NIP98Verifier struct {
	Config NIP98Config
	Replay *ReplayCache
	Now    func() time.Time
}

// VerifiedRequest is the identity one verified authorization event establishes.
type VerifiedRequest struct {
	// PresentedKey is the key that signed the authorization event. It is the
	// only identity this layer establishes; whether it acts for itself or for
	// a principal is the grant chain's answer, never this event's claim.
	PresentedKey string
	EventID      string
	// GrantReference is the optional exact grant the caller pinned.
	GrantReference string
	SignedAt       time.Time
}

// NewNIP98Verifier validates the configuration and builds a verifier.
func NewNIP98Verifier(config NIP98Config, replay *ReplayCache, now func() time.Time) (*NIP98Verifier, error) {
	base := strings.TrimSpace(config.PublicBaseURL)
	if base == "" {
		return nil, fmt.Errorf("a public base URL is required: without one the signed URL cannot be checked against anything a proxy cannot forge")
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("public base URL is not a valid URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("public base URL must be http or https")
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("public base URL must name a host")
	}
	if replay == nil {
		replay = NewReplayCache(MaxReplayCacheEntries)
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	config.PublicBaseURL = strings.TrimRight(base, "/")
	return &NIP98Verifier{Config: config, Replay: replay, Now: now}, nil
}

// Verify checks one request's authorization header against the exact method,
// URL, and body it carries.
//
// Every check below exists because skipping it turns a signature over one
// request into a signature over any request: an unchecked method lets a signed
// GET authorize a POST, an unchecked URL lets a signature for one endpoint
// authorize another, an unchecked payload lets a signed request carry a
// different body, and an unchecked identifier lets any of them be replayed.
func (v *NIP98Verifier) Verify(request *http.Request, body []byte) (VerifiedRequest, error) {
	if v == nil {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "this deployment has no configured request verifier")
	}
	header := strings.TrimSpace(request.Header.Get("Authorization"))
	if header == "" {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "an Authorization header is required")
	}
	scheme, encoded, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(strings.TrimSpace(scheme), AuthorizationScheme) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the Authorization header must use the Nostr scheme")
	}
	encoded = strings.TrimSpace(encoded)
	if len(encoded) > MaxAuthHeaderBytes {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event is too large")
	}
	raw, err := decodeAuthEvent(encoded)
	if err != nil {
		return VerifiedRequest{}, err
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event is not a Nostr event")
	}
	if event.Kind != gonostr.Kind(KindHTTPAuth) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated,
			fmt.Sprintf("the authorization event must be kind %d", KindHTTPAuth))
	}
	if !event.CheckID() {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event identifier does not match its content")
	}
	if !event.VerifySignature() {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event signature is invalid")
	}

	// Exactly one of each security tag. A duplicate is not a formatting
	// nuisance: it is two different claims about one request, and whichever one
	// a verifier happens to read is the one an attacker did not intend it to.
	method, err := singleSecurityTag(event, "method")
	if err != nil {
		return VerifiedRequest{}, err
	}
	target, err := singleSecurityTag(event, "u")
	if err != nil {
		return VerifiedRequest{}, err
	}
	payload, payloadCount, err := optionalSecurityTag(event, "payload")
	if err != nil {
		return VerifiedRequest{}, err
	}
	grant, _, err := optionalSecurityTag(event, GrantTagName)
	if err != nil {
		return VerifiedRequest{}, err
	}

	if strings.ToUpper(strings.TrimSpace(method)) != strings.ToUpper(strings.TrimSpace(request.Method)) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event was signed for a different HTTP method")
	}
	expected := v.canonicalURL(request)
	if !equivalentAuthURL(target, expected) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event was signed for a different URL")
	}
	if len(body) != 0 {
		if payloadCount != 1 {
			return VerifiedRequest{}, apiError(CodeUnauthenticated,
				"a request with a body requires exactly one payload tag")
		}
		digest := sha256.Sum256(body)
		if !strings.EqualFold(strings.TrimSpace(payload), hex.EncodeToString(digest[:])) {
			return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event does not cover this request body")
		}
		if strings.TrimSpace(payload) != strings.ToLower(strings.TrimSpace(payload)) {
			return VerifiedRequest{}, apiError(CodeUnauthenticated, "the payload digest must be lowercase hexadecimal")
		}
	} else if payloadCount != 0 {
		// A payload tag on a bodiless request commits to a body that is not
		// there, which means the signature was produced for a different
		// request.
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "a request with no body must carry no payload tag")
	}

	now := v.Now().UTC()
	signedAt := time.Unix(int64(event.CreatedAt), 0).UTC()
	if signedAt.Before(now.Add(-v.Config.maxAge())) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event is too old")
	}
	if signedAt.After(now.Add(v.Config.maxSkew())) {
		return VerifiedRequest{}, apiError(CodeUnauthenticated, "the authorization event is dated in the future")
	}

	// The identifier is admitted only after every other check has passed, so a
	// malformed or wrongly targeted event never consumes a cache slot.
	if err := v.Replay.Admit(event.ID.Hex(), now, v.Config.maxAge()+v.Config.maxSkew()); err != nil {
		return VerifiedRequest{}, err
	}
	return VerifiedRequest{
		PresentedKey: strings.ToLower(event.PubKey.Hex()), EventID: event.ID.Hex(),
		GrantReference: strings.TrimSpace(grant), SignedAt: signedAt,
	}, nil
}

// canonicalURL builds the URL a signature is checked against from configuration
// and the request target only.
//
// The request's own Host header and any proxy-supplied forwarding header are
// deliberately ignored. If they were consulted, anybody able to set a header
// could choose the string the signature is compared with, and a signature for
// one deployment would verify against another.
func (v *NIP98Verifier) canonicalURL(request *http.Request) string {
	target := request.URL.EscapedPath()
	if target == "" {
		target = "/"
	}
	if query := request.URL.RawQuery; query != "" {
		target += "?" + query
	}
	return v.Config.PublicBaseURL + target
}

// equivalentAuthURL compares the signed URL with the expected one after the
// normalization every URL comparison needs, and no more: scheme and host are
// case-insensitive, a default port is redundant, and nothing else may differ.
func equivalentAuthURL(signed, expected string) bool {
	left, err := url.Parse(strings.TrimSpace(signed))
	if err != nil {
		return false
	}
	right, err := url.Parse(expected)
	if err != nil {
		return false
	}
	normalize := func(u *url.URL) string {
		scheme := strings.ToLower(u.Scheme)
		host := strings.ToLower(u.Host)
		switch {
		case scheme == "http" && strings.HasSuffix(host, ":80"):
			host = strings.TrimSuffix(host, ":80")
		case scheme == "https" && strings.HasSuffix(host, ":443"):
			host = strings.TrimSuffix(host, ":443")
		}
		path := u.EscapedPath()
		if path == "" {
			path = "/"
		}
		out := scheme + "://" + host + path
		if u.RawQuery != "" {
			out += "?" + u.RawQuery
		}
		return out
	}
	return normalize(left) == normalize(right)
}

func decodeAuthEvent(encoded string) ([]byte, error) {
	for _, decoder := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		if raw, err := decoder.DecodeString(encoded); err == nil {
			return raw, nil
		}
	}
	return nil, apiError(CodeUnauthenticated, "the authorization event is not valid base64")
}

// singleSecurityTag requires exactly one occurrence of a mandatory tag.
func singleSecurityTag(event gonostr.Event, name string) (string, error) {
	value, count, err := optionalSecurityTag(event, name)
	if err != nil {
		return "", err
	}
	if count != 1 {
		return "", apiError(CodeUnauthenticated,
			fmt.Sprintf("the authorization event must carry exactly one %q tag", name))
	}
	return value, nil
}

func optionalSecurityTag(event gonostr.Event, name string) (string, int, error) {
	value := ""
	count := 0
	for _, tag := range event.Tags {
		if len(tag) < 2 || tag[0] != name {
			continue
		}
		count++
		if count > 1 {
			return "", count, apiError(CodeUnauthenticated,
				fmt.Sprintf("the authorization event carries more than one %q tag", name))
		}
		value = tag[1]
	}
	return value, count, nil
}
