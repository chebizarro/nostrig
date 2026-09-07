package protocol

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A browser-initiated installation needs one thing the CLI flow never did:
// something that ties the browser that left to the browser that came back.
// That is what an OAuth `state` parameter is for, and this is that value.
//
// It is DERIVED, never minted. The alternative -- a coordinator endpoint that
// issues and burns single-use state tokens -- would be a second credential with
// its own lifetime, its own storage, and its own way of outliving the grant it
// was minted from, which is the exact thing the installation design already
// refuses for refresh tokens (see internal/taskfabric/app_install.go). It would
// also be a new backend endpoint on a path whose whole point is that it has
// none.
//
// Deriving costs nothing, because the consent challenge already carries every
// property a state token needs:
//
//   - single use, from the challenge's 32-byte nonce;
//   - a bounded lifetime, from issued_at/expires_at;
//   - a fixed subject, from installer_pubkey, which the coordinator refuses to
//     accept a challenge from any other signer for;
//   - a fixed installation, from app_coordinate, app_event_id, scope_profiles,
//     repository, and team.
//
// So the token is a digest over the whole canonical challenge plus the exact
// validated redirect URI. It CONFERS NOTHING. Holding one authorizes no
// installation: the authority is the signed grant and only ever the signed
// grant. A state token is a correlation binding, and this comment is the
// boundary of what it claims.
const (
	// AppInstallStateFramingV1 is the frozen domain separator of a derived
	// install state token, so a digest computed here can never collide with one
	// computed for a notification, an occurrence, or any other framed identity.
	AppInstallStateFramingV1 = "manifest.app-install-state.v1"

	// AppInstallChallengeDigestFramingV1 separates the challenge digest that
	// feeds a state token from any other digest over the same bytes.
	AppInstallChallengeDigestFramingV1 = "manifest.app-install-challenge-digest.v1"

	// MaxAppInstallRedirectTTLSeconds narrows the consent TTL for the redirect
	// flow to five minutes, from the protocol ceiling of ten.
	//
	// This is the "a deployment may only narrow" pattern the NIP-98 freshness
	// ceilings use, applied for a reason specific to this flow: a CLI consent
	// challenge is signed and submitted by one process in one step, while a
	// redirect challenge is parked in a URL across a hand-off to a third-party
	// service and back. That is a strictly larger exposure window with strictly
	// more places for the value to be logged, so it gets a strictly smaller
	// one. It narrows and never widens: a redirect challenge is always a valid
	// challenge, and MaxAppInstallChallengeTTLSeconds remains the only ceiling
	// the wire format itself enforces.
	MaxAppInstallRedirectTTLSeconds = int64(300)

	// MaxAppInstallRedirectURIBytes bounds a concrete return URL, matching the
	// bound on the patterns that admit it.
	MaxAppInstallRedirectURIBytes = MaxAppRedirectURIPatternBytes
)

// AppInstallState is one derived correlation binding for a redirect handshake.
type AppInstallState struct {
	// StateToken is the opaque value the browser round-trips.
	StateToken string `json:"state_token"`
	// RedirectURI is the canonical return target the token is bound to.
	RedirectURI string `json:"redirect_uri"`
	// ChallengeDigest identifies the consent this state belongs to.
	ChallengeDigest string `json:"challenge_digest"`
	// ExpiresAt is the challenge's own expiry, restated so a caller does not
	// have to reach back into the challenge to know when the token is dead.
	ExpiresAt int64 `json:"expires_at"`
}

// CanonicalAppInstallRedirectURI validates one CONCRETE return URL.
//
// The rule is the pattern grammar without the wildcard: bounded canonical
// absolute HTTPS, literal lowercase host, no credentials, no default port, no
// relative segments, and -- deliberately -- no query and no fragment.
//
// Refusing a query is the decision worth naming. AppRedirectURIAllowed ignores
// query and fragment when matching, so `…/cb?a=1` and `…/cb?a=2` are the same
// URL to the matcher and two different preimages to a digest. Binding a state
// token to a value the matcher treats as equivalent to others would mean a
// token that verifies for one return URL and not another that is, as far as
// admission is concerned, the same place. Per-installation correlation data
// belongs in the state token, which is exactly what it is for.
func CanonicalAppInstallRedirectURI(raw string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > MaxAppInstallRedirectURIBytes ||
		!utf8.ValidString(raw) || strings.ContainsAny(raw, "\x00\r\n\t \\") {
		return "", fmt.Errorf("redirect_uri must be bounded canonical text")
	}
	if strings.Contains(raw, "*") {
		return "", fmt.Errorf("redirect_uri is a concrete URL and must not contain a wildcard")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Opaque != "" || parsed.Host == "" {
		return "", fmt.Errorf("redirect_uri must be an absolute HTTPS URL")
	}
	if parsed.Scheme != "https" {
		return "", fmt.Errorf("redirect_uri must use HTTPS")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("redirect_uri must not contain credentials")
	}
	if parsed.Fragment != "" || parsed.RawQuery != "" || strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("redirect_uri must not contain a query or fragment")
	}
	if parsed.Host != strings.ToLower(parsed.Host) || strings.HasSuffix(parsed.Hostname(), ".") {
		return "", fmt.Errorf("redirect_uri host is not canonical")
	}
	if port := parsed.Port(); port != "" {
		value, convErr := strconv.Atoi(port)
		if convErr != nil || value < 1 || value > 65535 {
			return "", fmt.Errorf("redirect_uri port is invalid")
		}
		if port == "443" {
			return "", fmt.Errorf("redirect_uri must omit the default HTTPS port")
		}
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") {
		return "", fmt.Errorf("redirect_uri path is not canonical")
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("redirect_uri path must not contain relative segments")
		}
	}
	canonical := "https://" + parsed.Host + path
	if canonical != raw {
		return "", fmt.Errorf("redirect_uri is not in canonical form")
	}
	return canonical, nil
}

// ValidateAppInstallRedirectURI admits a concrete return URL against the
// registration's own canonical pattern list, and is the REFUSE-BEFORE-MINT
// step: a caller runs this before anything about a state token exists.
//
// The patterns are re-validated here rather than trusted. They arrive from
// signed state and are canonical there, but a caller that hand-assembled a list
// would otherwise get a matcher run against a grammar nobody checked, and
// AppRedirectURIAllowed's wildcard rule is only safe on canonical input.
func ValidateAppInstallRedirectURI(patterns []string, raw string) (string, error) {
	if len(patterns) == 0 {
		return "", fmt.Errorf("app registration declares no redirect_uri_patterns")
	}
	canonicalPatterns := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		canonical, err := CanonicalAppRedirectURIPattern(pattern)
		if err != nil {
			return "", fmt.Errorf("app registration redirect pattern is not canonical: %w", err)
		}
		canonicalPatterns = append(canonicalPatterns, canonical)
	}
	canonical, err := CanonicalAppInstallRedirectURI(raw)
	if err != nil {
		return "", err
	}
	if !AppRedirectURIAllowed(canonicalPatterns, canonical) {
		// The refusal names the target and not the patterns: the patterns are
		// public signed state an operator can read, and echoing them into every
		// refusal turns a mismatch into a probe for what would match.
		return "", fmt.Errorf("redirect_uri %q is not admitted by the app registration's redirect patterns", canonical)
	}
	return canonical, nil
}

// AppInstallChallengeDigest is the frozen identity of one canonical consent
// challenge. Every binding property a state token needs is inside it, so the
// token digests this rather than re-listing fields that could drift.
func AppInstallChallengeDigest(payload AppInstallChallengeV1) (string, error) {
	canonical, err := CanonicalAppInstallChallengeV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	framed := append([]byte(AppInstallChallengeDigestFramingV1+"\n"), body...)
	digest := sha256.Sum256(framed)
	return hex.EncodeToString(digest[:]), nil
}

// DeriveInstallStateToken returns the state token for one challenge and one
// already-validated canonical redirect URI.
//
// It is pure and total: same challenge and same redirect URI, same token,
// forever, in any process and any language. That is what makes it safe to
// recompute in a browser and compare in Go.
//
// It does NOT consult the registration's patterns. Admission is
// ValidateAppInstallRedirectURI's question and must already have been answered;
// this function refuses a non-canonical URI but would happily derive a token
// for a canonical one no app declared. MintAppInstallState is the entry point
// that orders the two correctly.
func DeriveInstallStateToken(challenge AppInstallChallengeV1, redirectURI string) (string, error) {
	if err := ValidateAppInstallChallenge(challenge); err != nil {
		return "", err
	}
	if err := AppInstallRedirectTTLAdmitted(challenge); err != nil {
		return "", err
	}
	canonical, err := CanonicalAppInstallRedirectURI(redirectURI)
	if err != nil {
		return "", err
	}
	challengeDigest, err := AppInstallChallengeDigest(challenge)
	if err != nil {
		return "", err
	}
	// Length-prefixed framing, for the reason the occurrence key and the
	// notification idempotency key use it: no two different component tuples
	// may concatenate into one preimage.
	var builder strings.Builder
	builder.WriteString(AppInstallStateFramingV1)
	builder.WriteByte('\n')
	for _, field := range []struct{ name, value string }{
		{"challenge_digest", challengeDigest},
		{"redirect_uri", canonical},
	} {
		fmt.Fprintf(&builder, "%s=%d:%s\n", field.name, len(field.value), field.value)
	}
	digest := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(digest[:]), nil
}

// AppInstallRedirectTTLAdmitted enforces the narrowed redirect-flow lifetime.
//
// It is separate from AppInstallChallengeFresh because the two answer different
// questions: freshness asks whether a challenge is live NOW, this asks whether
// its declared lifetime was short enough to be parked in a URL at all. A
// challenge can be perfectly fresh and still refused here.
func AppInstallRedirectTTLAdmitted(challenge AppInstallChallengeV1) error {
	if challenge.IssuedAt <= 0 || challenge.ExpiresAt <= challenge.IssuedAt {
		return fmt.Errorf("expires_at must be after a positive issued_at")
	}
	if ttl := challenge.ExpiresAt - challenge.IssuedAt; ttl > MaxAppInstallRedirectTTLSeconds {
		return fmt.Errorf("a redirect-flow consent challenge ttl must not exceed %d seconds, got %d", MaxAppInstallRedirectTTLSeconds, ttl)
	}
	return nil
}

// MintAppInstallState is the ordered entry point: the redirect URI is admitted
// against the registration FIRST, and only then does a state token exist.
//
// The ordering is the security property. A caller that derived first and
// checked afterwards would have produced a token bound to an unvalidated return
// target, and a token that exists is a token that can leak, be logged, or be
// handed to the wrong service before the check that would have refused it ever
// ran.
func MintAppInstallState(patterns []string, challenge AppInstallChallengeV1, redirectURI string) (AppInstallState, error) {
	canonical, err := ValidateAppInstallRedirectURI(patterns, redirectURI)
	if err != nil {
		return AppInstallState{}, err
	}
	token, err := DeriveInstallStateToken(challenge, canonical)
	if err != nil {
		return AppInstallState{}, err
	}
	challengeDigest, err := AppInstallChallengeDigest(challenge)
	if err != nil {
		return AppInstallState{}, err
	}
	return AppInstallState{
		StateToken: token, RedirectURI: canonical,
		ChallengeDigest: challengeDigest, ExpiresAt: challenge.ExpiresAt,
	}, nil
}

// VerifyAppInstallState checks a returning state token against the challenge
// and redirect URI it claims to belong to.
//
// What this proves and what it does not, exactly:
//
//   - A token presented for a different installer pubkey, app, app revision,
//     scope profile set, team, repository, nonce, or redirect URI does not
//     match, because every one of those is inside the preimage. Those are
//     REFUSALS.
//   - An IDENTICAL token presented twice matches twice. This is not a replay
//     barrier and does not pretend to be one: nothing here burns a nonce, and
//     an identical replay is at-least-once delivery of the same consent, which
//     CONVERGES on the one grant the installer approved rather than creating a
//     second installation. The same property recurrence and the offline queue
//     claim, claimed here in the same words and no stronger ones.
//
// A replay barrier would need issued-token storage, which is the minted-token
// design this deliberately does not have.
func VerifyAppInstallState(patterns []string, challenge AppInstallChallengeV1, redirectURI, presented string) error {
	presented = strings.TrimSpace(presented)
	if len(presented) != sha256.Size*2 || !lowerHexID(presented) {
		return fmt.Errorf("state token must be a lowercase SHA-256 digest")
	}
	expected, err := MintAppInstallState(patterns, challenge, redirectURI)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(expected.StateToken), []byte(presented)) != 1 {
		return fmt.Errorf("state token does not match this consent challenge and redirect_uri")
	}
	return nil
}
