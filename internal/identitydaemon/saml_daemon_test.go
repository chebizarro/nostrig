package identitydaemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/identitydaemon/saml/samlfixture"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	samlEntityID = "https://bridge.example/sp"
	samlACSURL   = "https://bridge.example/saml/acs"
	samlIdPEntry = "https://idp.example.com/saml"
	samlSSOURL   = "https://idp.example.com/saml/sso"
	samlSubject  = "employee-42"
)

type samlHarness struct {
	runtime   *Runtime
	store     *Store
	publisher *fakePublisher
	idp       *samlfixture.IdP
	authority protocol.IdentityAuthorityV1
	repo      string
	pubkey    string
	signer    nip34.Signer
	path      string
}

func newSAMLHarness(t *testing.T) *samlHarness {
	t.Helper()
	signer, err := nip34.NewPrivateKeySigner(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := signer.GetPublicKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	idp, err := samlfixture.NewIdP(samlIdPEntry, samlSSOURL, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner := strings.Repeat("e", 64)
	repo := "30617:" + owner + ":repository"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repo, "current")
	if err != nil {
		t.Fatal(err)
	}
	authority := protocol.IdentityAuthorityV1{Schema: protocol.SchemaIdentityAuthorityV1, Repository: repo, Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("f", 64), AuthorityPubKey: strings.Repeat("1", 64), Salt: strings.Repeat("02", 32), OIDCIssuers: []string{"https://oidc.example.com"}, SAMLIssuers: []protocol.IdentitySAMLIssuerV1{idp.Issuer()}}
	if authority, err = protocol.CanonicalIdentityAuthorityV1(authority); err != nil {
		t.Fatalf("canonical authority: %v", err)
	}
	path := filepath.Join(t.TempDir(), "journal.sqlite")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	publisher := &fakePublisher{}
	factory := func(context.Context, string) (HTTPDoer, error) { return http.DefaultClient, nil }
	runtime, err := NewRuntime(store, AuthoritySnapshot{Authority: authority, EventID: strings.Repeat("3", 64)}, map[string]ResolvedClient{}, "https://bridge.example", factory, publisher)
	if err != nil {
		t.Fatal(err)
	}
	service, err := ResolveSAMLService(SAMLServiceConfig{EntityID: samlEntityID, ACSURL: samlACSURL}, authority)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.AttachSAML(service); err != nil {
		t.Fatal(err)
	}
	return &samlHarness{runtime: runtime, store: store, publisher: publisher, idp: idp, authority: authority, repo: repo, pubkey: pub.Hex(), signer: signer, path: path}
}

func (h *samlHarness) challenge(t *testing.T, subject string) (BindingChallenge, string) {
	t.Helper()
	return h.challengeNonce(t, subject, "binding-nonce")
}

func (h *samlHarness) challengeNonce(t *testing.T, subject, nonce string) (BindingChallenge, string) {
	t.Helper()
	hash, err := protocol.IdentitySubjectHash(h.authority.Salt, samlIdPEntry, subject)
	if err != nil {
		t.Fatal(err)
	}
	return BindingChallenge{RequestID: "request-" + nonce, Repository: h.repo, Issuer: samlIdPEntry, SubjectHash: hash, PubKey: h.pubkey, Nonce: nonce}, hash
}

func (h *samlHarness) begin(t *testing.T, subject string) SAMLRedirect {
	t.Helper()
	return h.beginNonce(t, subject, "binding-nonce")
}

func (h *samlHarness) beginNonce(t *testing.T, subject, nonce string) SAMLRedirect {
	t.Helper()
	value, _ := h.challengeNonce(t, subject, nonce)
	event, err := SignChallenge(context.Background(), h.signer, value, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := h.runtime.BeginSAML(context.Background(), event)
	if err != nil {
		t.Fatalf("begin SAML: %v", err)
	}
	return redirect
}

func (h *samlHarness) assertion(t *testing.T, redirect SAMLRedirect, subject string) []byte {
	t.Helper()
	raw, err := h.idp.Mint(samlfixture.Options{Subject: subject, Audience: samlEntityID, Recipient: samlACSURL, InResponseTo: redirect.RequestID, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A signed assertion from an allowlisted issuer produces exactly the binding
// the OIDC path produces for the same identity.
func TestSAMLProducesTheSameBindingAsOIDC(t *testing.T) {
	harness := newSAMLHarness(t)
	redirect := harness.begin(t, samlSubject)
	binding, err := harness.runtime.CallbackSAML(context.Background(), redirect.State, harness.assertion(t, redirect, samlSubject))
	if err != nil {
		t.Fatalf("SAML callback: %v", err)
	}
	_, expected := harness.challenge(t, samlSubject)
	if binding.SubjectHash != expected {
		t.Fatalf("subject hash %s does not match the challenge %s", binding.SubjectHash, expected)
	}
	if binding.PubKey != harness.pubkey || binding.Action != protocol.IdentityBindingBind || binding.Issuer != samlIdPEntry {
		t.Fatalf("unexpected binding %+v", binding)
	}
	if err = protocol.ValidateIdentityBinding(binding); err != nil {
		t.Fatalf("binding is not canonical: %v", err)
	}
	if len(harness.publisher.published) != 1 {
		t.Fatalf("expected exactly one publication, got %d", len(harness.publisher.published))
	}
}

// The redirect carries a derived request ID, and the derivation is a pure
// function of the state rather than a stored second value.
func TestSAMLRequestIDIsDerivedFromTheFlowState(t *testing.T) {
	harness := newSAMLHarness(t)
	redirect := harness.begin(t, samlSubject)
	derived, err := DeriveSAMLRequestID(redirect.State)
	if err != nil {
		t.Fatal(err)
	}
	if derived != redirect.RequestID {
		t.Fatalf("request ID %s is not derived from state", redirect.RequestID)
	}
	other, err := DeriveSAMLRequestID(redirect.State + "x")
	if err != nil {
		t.Fatal(err)
	}
	if other == derived {
		t.Fatal("distinct states derived the same request ID")
	}
	target, err := url.Parse(redirect.URL)
	if err != nil {
		t.Fatal(err)
	}
	if target.Query().Get("RelayState") != redirect.State || target.Query().Get("SAMLRequest") == "" {
		t.Fatalf("redirect does not carry the AuthnRequest and RelayState: %s", redirect.URL)
	}
	if !strings.HasPrefix(redirect.URL, samlSSOURL) {
		t.Fatalf("redirect does not target the signed SSO URL: %s", redirect.URL)
	}
}

// An assertion answering a different flow's request is refused, and an
// assertion for a different subject than the challenge committed to is refused.
func TestSAMLCrossFlowAndCrossSubjectAreRefused(t *testing.T) {
	harness := newSAMLHarness(t)
	first := harness.begin(t, samlSubject)

	t.Run("assertion-from-another-flow", func(t *testing.T) {
		other := SAMLRedirect{RequestID: "_not-this-flow"}
		_, err := harness.runtime.CallbackSAML(context.Background(), first.State, harness.assertion(t, other, samlSubject))
		if err == nil {
			t.Fatal("an assertion answering another request was accepted")
		}
		if !strings.Contains(err.Error(), "InResponseTo") {
			t.Fatalf("unexpected refusal: %v", err)
		}
	})
	t.Run("assertion-for-another-subject", func(t *testing.T) {
		_, err := harness.runtime.CallbackSAML(context.Background(), first.State, harness.assertion(t, first, "someone-else"))
		if err == nil {
			t.Fatal("an assertion for another subject was accepted")
		}
		if !strings.Contains(err.Error(), "does not match signed binding challenge") {
			t.Fatalf("unexpected refusal: %v", err)
		}
	})
}

// Replay is refused across the durable journal, not merely within one process.
func TestSAMLAssertionReplayIsRefusedAcrossRestart(t *testing.T) {
	harness := newSAMLHarness(t)
	redirect := harness.begin(t, samlSubject)
	assertion := harness.assertion(t, redirect, samlSubject)
	if _, err := harness.runtime.CallbackSAML(context.Background(), redirect.State, assertion); err != nil {
		t.Fatalf("first presentation: %v", err)
	}
	// A second flow from a DISTINCT challenge, so that the refusal is the
	// assertion replay guard rather than either the flow or the challenge
	// having already been spent.
	second := harness.beginNonce(t, samlSubject, "binding-nonce-2")
	reopened, err := OpenStore(harness.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	guard := &storeReplayGuard{ctx: context.Background(), store: reopened, now: time.Now}
	seen, err := guard.Observe(samlIdPEntry, assertionIDOf(t, assertion), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("a reopened journal did not remember the spent assertion")
	}
	if _, err = harness.runtime.CallbackSAML(context.Background(), second.State, assertion); err == nil {
		t.Fatal("a replayed assertion was accepted into a fresh flow")
	}
}

// A signed binding challenge may start exactly one flow, on the SAML entry
// point as on the OIDC one.
func TestSAMLBindingChallengeIsSingleUse(t *testing.T) {
	harness := newSAMLHarness(t)
	value, _ := harness.challenge(t, samlSubject)
	event, err := SignChallenge(context.Background(), harness.signer, value, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = harness.runtime.BeginSAML(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if _, err = harness.runtime.BeginSAML(context.Background(), event); err == nil {
		t.Fatal("a signed binding challenge started a second SAML flow")
	}
}

// The flow itself is single-use.
func TestSAMLFlowIsSingleUse(t *testing.T) {
	harness := newSAMLHarness(t)
	redirect := harness.begin(t, samlSubject)
	if _, err := harness.runtime.CallbackSAML(context.Background(), redirect.State, harness.assertion(t, redirect, samlSubject)); err != nil {
		t.Fatal(err)
	}
	_, err := harness.runtime.CallbackSAML(context.Background(), redirect.State, harness.assertion(t, redirect, samlSubject))
	if err == nil || !strings.Contains(err.Error(), "already consumed") {
		t.Fatalf("expected the flow to be single-use, got %v", err)
	}
}

// Local configuration can narrow the signed allowlist and can never extend it.
func TestSAMLLocalConfigurationCannotAddAnIssuer(t *testing.T) {
	harness := newSAMLHarness(t)
	if _, err := ResolveSAMLService(SAMLServiceConfig{EntityID: samlEntityID, ACSURL: samlACSURL, Issuers: []string{"https://rogue.example.com/saml"}}, harness.authority); err == nil {
		t.Fatal("local configuration added an issuer the owner never signed")
	}
	service, err := ResolveSAMLService(SAMLServiceConfig{EntityID: samlEntityID, ACSURL: samlACSURL, Issuers: []string{samlIdPEntry}}, harness.authority)
	if err != nil || len(service.Issuers) != 1 {
		t.Fatalf("narrowing to a signed issuer failed: %v", err)
	}
}

// The SAML routes exist only when SAML is configured, so an OIDC-only daemon
// serves exactly the surface it served before this landed.
func TestSAMLRoutesAreAbsentWithoutSAMLConfiguration(t *testing.T) {
	harness := newSAMLHarness(t)
	withSAML := httptest.NewServer(harness.runtime.Handler())
	defer withSAML.Close()
	harness.runtime.saml = nil
	withoutSAML := httptest.NewServer(harness.runtime.Handler())
	defer withoutSAML.Close()

	post := func(base string) int {
		response, err := http.Post(base+"/saml/acs", "application/x-www-form-urlencoded", strings.NewReader("SAMLResponse=&RelayState="))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	if code := post(withoutSAML.URL); code != http.StatusNotFound {
		t.Fatalf("an OIDC-only daemon exposed the SAML ACS endpoint: HTTP %d", code)
	}
	if code := post(withSAML.URL); code == http.StatusNotFound {
		t.Fatal("a SAML-configured daemon did not expose the ACS endpoint")
	}
}

// The ACS endpoint accepts the base64 form a browser POST carries.
func TestSAMLAssertionConsumerServiceEndpoint(t *testing.T) {
	harness := newSAMLHarness(t)
	server := httptest.NewServer(harness.runtime.Handler())
	defer server.Close()
	redirect := harness.begin(t, samlSubject)
	encoded, err := harness.idp.MintBase64(samlfixture.Options{Subject: samlSubject, Audience: samlEntityID, Recipient: samlACSURL, InResponseTo: redirect.RequestID, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"SAMLResponse": {encoded}, "RelayState": {redirect.State}}
	response, err := http.PostForm(server.URL+"/saml/acs", form)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("ACS returned HTTP %d", response.StatusCode)
	}
	var body struct {
		SubjectHash string `json:"subject_hash"`
		PubKey      string `json:"pubkey"`
	}
	if err = json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	_, expected := harness.challenge(t, samlSubject)
	if body.SubjectHash != expected || body.PubKey != harness.pubkey {
		t.Fatalf("ACS reported %+v", body)
	}
}

func assertionIDOf(t *testing.T, raw []byte) string {
	t.Helper()
	marker := `<saml:Assertion xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="`
	index := strings.Index(string(raw), marker)
	if index < 0 {
		t.Fatal("assertion ID not found")
	}
	rest := string(raw)[index+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatal("assertion ID not terminated")
	}
	return rest[:end]
}
