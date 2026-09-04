package graphql

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

const authTestBase = "https://api.manifest.example"

var authTestNow = time.Unix(1_772_962_200, 0).UTC()

func newAuthVerifier(t *testing.T) *NIP98Verifier {
	t.Helper()
	verifier, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: authTestBase},
		NewReplayCache(MaxReplayCacheEntries), func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

// authEvent builds one authorization event from an explicit tag set, so a test
// can produce the malformed shapes a well-behaved client never would.
func authEvent(t *testing.T, key gonostr.SecretKey, createdAt time.Time, tags gonostr.Tags) gonostr.Event {
	t.Helper()
	event := gonostr.Event{
		Kind: gonostr.Kind(KindHTTPAuth), CreatedAt: gonostr.Timestamp(createdAt.Unix()), Tags: tags,
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func authHeader(t *testing.T, event gonostr.Event) string {
	t.Helper()
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return AuthorizationScheme + " " + base64.StdEncoding.EncodeToString(encoded)
}

func authRequest(method, target string, body []byte, header string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(string(body)))
	if header != "" {
		request.Header.Set("Authorization", header)
	}
	return request
}

func payloadTag(body []byte) gonostr.Tag {
	digest := sha256.Sum256(body)
	return gonostr.Tag{"payload", hex.EncodeToString(digest[:])}
}

// The happy path establishes the presented key and nothing else. It does not
// establish a principal, a role, or a scope: those are the grant chain's
// answer, and conflating them is how a signature over one request becomes
// standing authority.
func TestNIP98VerifiesASignedRequest(t *testing.T) {
	verifier := newAuthVerifier(t)
	key := fixtureSecretKey(21)
	body := []byte(`{"query":"{ __typename }"}`)
	event := authEvent(t, key, authTestNow, gonostr.Tags{
		{"u", authTestBase + "/graphql"}, {"method", "POST"}, payloadTag(body),
	})
	verified, err := verifier.Verify(authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body)
	if err != nil {
		t.Fatalf("a correctly signed request was refused: %v", err)
	}
	if verified.PresentedKey != strings.ToLower(key.Public().Hex()) {
		t.Fatalf("presented key = %q", verified.PresentedKey)
	}
	if verified.GrantReference != "" {
		t.Fatalf("an unpinned request reported grant %q", verified.GrantReference)
	}
	// The same event a second time is a replay, whatever its other merits.
	if _, err := verifier.Verify(authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body); err == nil {
		t.Fatal("a replayed authorization event was accepted")
	}
}

// An optional grant pin travels, so a caller may narrow itself to one grant.
func TestNIP98CarriesAnOptionalGrantPin(t *testing.T) {
	verifier := newAuthVerifier(t)
	event := authEvent(t, fixtureSecretKey(22), authTestNow, gonostr.Tags{
		{"u", authTestBase + "/graphql"}, {"method", "GET"}, {GrantTagName, "30918:abc:grant"},
	})
	verified, err := verifier.Verify(authRequest(http.MethodGet, "/graphql", nil, authHeader(t, event)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if verified.GrantReference != "30918:abc:grant" {
		t.Fatalf("grant pin = %q", verified.GrantReference)
	}
}

// Every hostile shape below turns a signature over one request into a signature
// over a different one. Each is refused, and none of them consumes a replay
// cache slot, so a flood of malformed events cannot exhaust the cache and lock
// out legitimate callers.
func TestNIP98RefusesEveryHostileShape(t *testing.T) {
	key := fixtureSecretKey(23)
	body := []byte(`{"query":"{ __typename }"}`)
	valid := gonostr.Tags{{"u", authTestBase + "/graphql"}, {"method", "POST"}, payloadTag(body)}

	cases := map[string]struct {
		mutate func(t *testing.T) (*http.Request, []byte)
	}{
		"wrong method": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "GET"}, payloadTag(body)})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"wrong path": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/other"}, {"method", "POST"}, payloadTag(body)})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"wrong origin": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", "https://evil.example/graphql"}, {"method", "POST"}, payloadTag(body)})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"wrong payload": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "POST"}, payloadTag([]byte("other"))})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"absent payload": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "POST"}})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"payload without body": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "GET"}, payloadTag(body)})
			return authRequest(http.MethodGet, "/graphql", nil, authHeader(t, event)), nil
		}},
		"duplicate url tag": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"u", "https://evil.example/graphql"},
				{"method", "POST"}, payloadTag(body)})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"duplicate method tag": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "POST"}, {"method", "DELETE"}, payloadTag(body)})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"duplicate payload tag": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "POST"},
				payloadTag(body), payloadTag([]byte("other"))})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"duplicate grant tag": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, gonostr.Tags{
				{"u", authTestBase + "/graphql"}, {"method", "POST"}, payloadTag(body),
				{GrantTagName, "a"}, {GrantTagName, "b"}})
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"stale": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow.Add(-2*MaxAuthEventAge), valid)
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"future": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow.Add(2*MaxAuthEventSkew), valid)
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"wrong kind": {func(t *testing.T) (*http.Request, []byte) {
			event := gonostr.Event{Kind: 1, CreatedAt: gonostr.Timestamp(authTestNow.Unix()), Tags: valid}
			if err := event.Sign(key); err != nil {
				t.Fatal(err)
			}
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"tampered content": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, valid)
			event.Content = "tampered"
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"forged signature": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, valid)
			event.Sig[0] ^= 0xff
			return authRequest(http.MethodPost, "/graphql", body, authHeader(t, event)), body
		}},
		"wrong scheme": {func(t *testing.T) (*http.Request, []byte) {
			event := authEvent(t, key, authTestNow, valid)
			header := authHeader(t, event)
			return authRequest(http.MethodPost, "/graphql", body, "Bearer "+strings.TrimPrefix(header, AuthorizationScheme+" ")), body
		}},
		"absent header": {func(t *testing.T) (*http.Request, []byte) {
			return authRequest(http.MethodPost, "/graphql", body, ""), body
		}},
		"not base64": {func(t *testing.T) (*http.Request, []byte) {
			return authRequest(http.MethodPost, "/graphql", body, AuthorizationScheme+" !!!!"), body
		}},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			verifier := newAuthVerifier(t)
			request, requestBody := testCase.mutate(t)
			if _, err := verifier.Verify(request, requestBody); err == nil {
				t.Fatal("a hostile authorization event was accepted")
			}
			if verifier.Replay.Len() != 0 {
				t.Fatal("a refused event consumed a replay cache slot")
			}
		})
	}
}

// A proxy-supplied Host cannot change what a signature is checked against. If
// it could, anybody able to set a header could choose the string the signature
// is compared with, and a signature for one deployment would verify against
// another.
func TestNIP98IgnoresProxySuppliedOrigins(t *testing.T) {
	verifier := newAuthVerifier(t)
	key := fixtureSecretKey(24)
	event := authEvent(t, key, authTestNow, gonostr.Tags{
		{"u", "https://evil.example/graphql"}, {"method", "GET"}})
	request := authRequest(http.MethodGet, "/graphql", nil, authHeader(t, event))
	request.Host = "evil.example"
	request.Header.Set("X-Forwarded-Host", "evil.example")
	request.Header.Set("X-Forwarded-Proto", "https")
	if _, err := verifier.Verify(request, nil); err == nil {
		t.Fatal("a forwarded host changed the URL a signature was checked against")
	}
}

// Configuration may narrow the freshness window and may never widen it.
func TestNIP98FreshnessBoundsCannotBeWidened(t *testing.T) {
	verifier, err := NewNIP98Verifier(NIP98Config{
		PublicBaseURL: authTestBase, MaxAge: time.Hour, MaxSkew: time.Hour,
	}, NewReplayCache(16), func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	if verifier.Config.maxAge() != MaxAuthEventAge || verifier.Config.maxSkew() != MaxAuthEventSkew {
		t.Fatalf("bounds were widened to %v/%v", verifier.Config.maxAge(), verifier.Config.maxSkew())
	}
	narrowed, err := NewNIP98Verifier(NIP98Config{
		PublicBaseURL: authTestBase, MaxAge: 5 * time.Second,
	}, NewReplayCache(16), func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.Config.maxAge() != 5*time.Second {
		t.Fatalf("a narrowed bound was ignored: %v", narrowed.Config.maxAge())
	}
}

// A verifier with no public origin cannot check a URL against anything a proxy
// cannot forge, so it refuses to exist rather than verifying weakly.
func TestNIP98RequiresAPublicOrigin(t *testing.T) {
	for _, base := range []string{"", "   ", "not a url", "ftp://api.example", "https://"} {
		if _, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: base}, nil, nil); err == nil {
			t.Errorf("a verifier was built with public base URL %q", base)
		}
	}
}
