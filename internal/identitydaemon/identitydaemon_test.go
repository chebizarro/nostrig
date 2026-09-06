package identitydaemon

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const testSecretKey = "0101010101010101010101010101010101010101010101010101010101010101"

type fakeIDP struct {
	server                            *httptest.Server
	key                               *rsa.PrivateKey
	mu                                sync.Mutex
	nonce, challenge, code, lastToken string
	claims                            map[string]any
	contacts                          []string
}

func newFakeIDP(t *testing.T) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIDP{key: key, code: "one-use-code", claims: map[string]any{}}
	mux := http.NewServeMux()
	f.server = httptest.NewTLSServer(mux)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.contact(r)
		json.NewEncoder(w).Encode(map[string]any{"issuer": f.server.URL, "authorization_endpoint": f.server.URL + "/authorize", "token_endpoint": f.server.URL + "/token", "jwks_uri": f.server.URL + "/jwks", "extra_standard_field": true})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		f.contact(r)
		f.mu.Lock()
		f.nonce = r.URL.Query().Get("nonce")
		f.challenge = r.URL.Query().Get("code_challenge")
		f.mu.Unlock()
		target := r.URL.Query().Get("redirect_uri") + "?state=" + url.QueryEscape(r.URL.Query().Get("state")) + "&code=" + f.code
		http.Redirect(w, r, target, http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		f.contact(r)
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		if PKCEChallenge(r.Form.Get("code_verifier")) != f.challenge || r.Form.Get("code") != f.code {
			http.Error(w, "bad code", 400)
			return
		}
		claims := map[string]any{"iss": f.server.URL, "sub": "employee-42", "aud": "manifest-test", "exp": time.Now().Add(time.Hour).Unix(), "nonce": f.nonce}
		for k, v := range f.claims {
			claims[k] = v
		}
		f.lastToken = signJWT(t, f.key, claims)
		json.NewEncoder(w).Encode(map[string]any{"id_token": f.lastToken, "token_type": "Bearer"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		f.contact(r)
		e := base64.RawURLEncoding.EncodeToString(bigEndian(f.key.PublicKey.E))
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "main", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(f.key.PublicKey.N.Bytes()), "e": e}}})
	})
	return f
}
func (f *fakeIDP) contact(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contacts = append(f.contacts, r.URL.String())
}
func (f *fakeIDP) close() { f.server.Close() }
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
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "main", "typ": "JWT"})
	p, _ := json.Marshal(claims)
	head := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p)
	d := sha256.Sum256([]byte(head))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return head + "." + base64.RawURLEncoding.EncodeToString(sig)
}

type fakePublisher struct {
	prepared     Artifact
	published    []Artifact
	materialized bool
}

func (p *fakePublisher) Prepare(_ context.Context, b protocol.IdentityBindingV1) (Artifact, error) {
	raw, _ := json.Marshal(b)
	p.prepared = Artifact{InnerEventJSON: append([]byte("inner:"), raw...), GiftWrapEventJSON: append([]byte("outer:"), raw...), RequestEventID: strings.Repeat("a", 64), PublishedEventID: strings.Repeat("b", 64), Recipient: strings.Repeat("c", 64), CorrelationID: "correlation"}
	return p.prepared, nil
}
func (p *fakePublisher) Publish(_ context.Context, a Artifact) (PublishResult, error) {
	a.InnerEventJSON = append([]byte(nil), a.InnerEventJSON...)
	a.GiftWrapEventJSON = append([]byte(nil), a.GiftWrapEventJSON...)
	p.published = append(p.published, a)
	return PublishResult{Acknowledged: true, AckEventID: strings.Repeat("d", 64), OperationID: "operation-1"}, nil
}
func (p *fakePublisher) Materialized(context.Context, protocol.IdentityBindingV1, string) (bool, error) {
	return p.materialized, nil
}

func TestHermeticCodePKCEBindingAndJournalRestart(t *testing.T) {
	idp := newFakeIDP(t)
	defer idp.close()
	signer, err := nip34.NewPrivateKeySigner(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := signer.GetPublicKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	owner := strings.Repeat("e", 64)
	repo := "30617:" + owner + ":repository"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repo, "current")
	if err != nil {
		t.Fatal(err)
	}
	authority := protocol.IdentityAuthorityV1{Schema: protocol.SchemaIdentityAuthorityV1, Repository: repo, Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("f", 64), AuthorityPubKey: strings.Repeat("1", 64), Salt: strings.Repeat("02", 32), OIDCIssuers: []string{idp.server.URL}}
	hash, err := protocol.IdentitySubjectHash(authority.Salt, idp.server.URL, "employee-42")
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := SignChallenge(context.Background(), signer, BindingChallenge{RequestID: "request-1", Repository: repo, Issuer: idp.server.URL, SubjectHash: hash, PubKey: pub.Hex(), Nonce: "binding-nonce"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.sqlite")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	publisher := &fakePublisher{}
	factory := func(context.Context, string) (HTTPDoer, error) { return idp.server.Client(), nil }
	runtime, err := NewRuntime(store, AuthoritySnapshot{Authority: authority, EventID: strings.Repeat("3", 64)}, map[string]ResolvedClient{idp.server.URL: {Issuer: idp.server.URL, ClientID: "manifest-test", ClientSecret: "not-logged"}}, "https://bridge.example", factory, publisher)
	if err != nil {
		t.Fatal(err)
	}
	begin, err := runtime.Begin(context.Background(), challenge)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Begin(context.Background(), challenge); err == nil {
		t.Fatal("signed binding challenge replay was accepted")
	}
	noRedirect := *idp.server.Client()
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := noRedirect.Get(begin.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	location, err := url.Parse(response.Header.Get("Location"))
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	binding, err := runtime.Callback(context.Background(), location.Query().Get("state"), location.Query().Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	if binding.PubKey != pub.Hex() || binding.SubjectHash != hash || len(publisher.published) != 1 {
		t.Fatalf("binding journey failed: %#v publishes=%d", binding, len(publisher.published))
	}
	first := publisher.published[0]
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	retryPublisher := &fakePublisher{}
	retry, err := NewRuntime(reopened, AuthoritySnapshot{Authority: authority, EventID: strings.Repeat("3", 64)}, map[string]ResolvedClient{idp.server.URL: {Issuer: idp.server.URL, ClientID: "manifest-test", ClientSecret: "not-logged"}}, "https://bridge.example", factory, retryPublisher)
	if err != nil {
		t.Fatal(err)
	}
	if err = retry.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(retryPublisher.published) != 1 || string(retryPublisher.published[0].InnerEventJSON) != string(first.InnerEventJSON) || string(retryPublisher.published[0].GiftWrapEventJSON) != string(first.GiftWrapEventJSON) {
		t.Fatal("restart did not republish byte-identical signed artifacts")
	}
	if _, err = runtime.Callback(context.Background(), begin.State, location.Query().Get("code")); err == nil {
		t.Fatal("consumed OIDC flow was replayed")
	}
}

func TestIDTokenVerificationMatrix(t *testing.T) {
	idp := newFakeIDP(t)
	defer idp.close()
	metadata := ProviderMetadata{Issuer: idp.server.URL, AuthorizationEndpoint: idp.server.URL + "/authorize", TokenEndpoint: idp.server.URL + "/token", JWKSURI: idp.server.URL + "/jwks"}
	now := time.Now().UTC()
	client := OIDCClient{Issuer: idp.server.URL, ClientID: "manifest-test", HTTP: idp.server.Client(), Now: func() time.Time { return now }}
	base := map[string]any{"iss": idp.server.URL, "sub": "employee-42", "aud": "manifest-test", "exp": now.Add(time.Hour).Unix(), "nonce": "expected"}
	cases := []struct {
		name   string
		mutate func(map[string]any)
		client OIDCClient
		nonce  string
		badKey bool
	}{{"valid", func(map[string]any) {}, client, "expected", false}, {"wrong issuer", func(v map[string]any) { v["iss"] = "https://wrong.example" }, client, "expected", false}, {"wrong audience", func(v map[string]any) { v["aud"] = "other" }, client, "expected", false}, {"expired", func(v map[string]any) { v["exp"] = now.Add(-time.Second).Unix() }, client, "expected", false}, {"bad nonce", func(map[string]any) {}, client, "different", false}, {"bad signature", func(map[string]any) {}, client, "expected", true}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{}
			for k, v := range base {
				claims[k] = v
			}
			tc.mutate(claims)
			key := idp.key
			if tc.badKey {
				key, _ = rsa.GenerateKey(rand.Reader, 2048)
			}
			raw := signJWT(t, key, claims)
			_, err := tc.client.VerifyIDToken(context.Background(), metadata, raw, tc.nonce)
			if (tc.name == "valid") != (err == nil) {
				t.Fatalf("err=%v", err)
			}
		})
	}
	unallowed := client
	unallowed.Issuer = "https://unallowed.example"
	if _, err := unallowed.VerifyIDToken(context.Background(), metadata, signJWT(t, idp.key, base), "expected"); err == nil {
		t.Fatal("unallowlisted issuer was accepted")
	}
}

func TestChallengeBindsEveryReplayDimension(t *testing.T) {
	signer, _ := nip34.NewPrivateKeySigner(testSecretKey)
	pub, _ := signer.GetPublicKey(context.Background())
	v := BindingChallenge{RequestID: "r", Repository: "repo", Issuer: "https://idp.example", SubjectHash: strings.Repeat("a", 64), PubKey: pub.Hex(), Nonce: "n"}
	event, err := SignChallenge(context.Background(), signer, v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"repository", "issuer", "subject_hash", "pubkey", "nonce"} {
		copy := *event
		copy.Tags = append(copy.Tags[:0:0], copy.Tags...)
		for i := range copy.Tags {
			if copy.Tags[i][0] == tag {
				copy.Tags[i] = append([]string(nil), copy.Tags[i]...)
				copy.Tags[i][1] += "x"
			}
		}
		if _, err = VerifyChallenge(&copy, time.Now()); err == nil {
			t.Fatalf("modified %s survived signature verification", tag)
		}
	}
}

func TestSecretFileIsOwnerOnlyAndRedacted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(path, []byte("super-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	secret, err := ReadOwnerOnlySecret(path)
	if err != nil || secret != "super-secret" {
		t.Fatalf("secret load err=%v", err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	_, err = ReadOwnerOnlySecret(path)
	if err == nil || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("unsafe secret error: %v", err)
	}
}

func TestSameOriginNetworkBoundary(t *testing.T) {
	issuer := "https://idp.example"
	for _, endpoint := range []string{"https://evil.example/jwks", "http://idp.example/jwks", "https://idp.example.evil/jwks"} {
		if requireSameOrigin(issuer, endpoint) == nil {
			t.Fatalf("accepted endpoint %s", endpoint)
		}
	}
	if err := requireSameOrigin(issuer, issuer+"/jwks"); err != nil {
		t.Fatal(err)
	}
}
