package identity

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
)

// fakeIDP is a real OpenID Provider in every respect this journey depends on:
// real discovery, a real JWKS, real RS256 ID tokens, and real PKCE enforcement.
//
// It is a fake only in that it authenticates nobody -- there is no password and
// no consent screen. Everything the daemon actually verifies is genuine, which
// is the part that matters: the daemon's own OIDCClient does the discovery, the
// JWKS fetch, the signature check, and the nonce check, and this server would
// fail all of them if it cut a corner.
type fakeIDP struct {
	server                            *httptest.Server
	key                               *rsa.PrivateKey
	mu                                sync.Mutex
	nonce, challenge, code, lastToken string
	subject                           string
}

func newFakeIDP(t *testing.T) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIDP{key: key, code: "one-use-code", subject: "employee-42"}
	mux := http.NewServeMux()
	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.server.URL, "authorization_endpoint": f.server.URL + "/authorize",
			"token_endpoint": f.server.URL + "/token", "jwks_uri": f.server.URL + "/jwks",
		})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.nonce = r.URL.Query().Get("nonce")
		f.challenge = r.URL.Query().Get("code_challenge")
		f.mu.Unlock()
		target := r.URL.Query().Get("redirect_uri") +
			"?state=" + url.QueryEscape(r.URL.Query().Get("state")) + "&code=" + f.code
		http.Redirect(w, r, target, http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		// PKCE is enforced for real: a verifier that does not hash to the
		// challenge the authorization request carried is refused here, which is
		// what makes the daemon's use of PKCE a proven property.
		if identitydaemon.PKCEChallenge(r.Form.Get("code_verifier")) != f.challenge || r.Form.Get("code") != f.code {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		f.lastToken = signJWT(t, f.key, map[string]any{
			"iss": f.server.URL, "sub": f.subject, "aud": "manifest-acceptance",
			"exp": time.Now().Add(time.Hour).Unix(), "nonce": f.nonce,
		})
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": f.lastToken, "token_type": "Bearer"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "kid": "main", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(f.key.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(bigEndian(f.key.PublicKey.E)),
		}}})
	})
	return f
}

// login walks the authorization endpoint exactly as a browser would and returns
// the state and code the redirect carried.
func (f *fakeIDP) login(t *testing.T, authorizationURL string) (string, string) {
	t.Helper()
	client := *f.server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Get(authorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	redirect, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return redirect.Query().Get("state"), redirect.Query().Get("code")
}

func (f *fakeIDP) token() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastToken
}

func bigEndian(v int) []byte {
	var b [4]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte(v)
		v >>= 8
	}
	return b[i:]
}

func signJWT(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "main", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	head := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(head))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return head + "." + base64.RawURLEncoding.EncodeToString(signature)
}
