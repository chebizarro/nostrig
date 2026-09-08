package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml/samlfixture"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Daemon flag wiring for SAML (nostrig-upnu).
//
// nostrig-tsq1 landed ResolveSAMLService and AttachSAML, tested them, and said
// plainly that nothing in identity_daemon_cli.go called either -- so SAML was
// production-ready and unreachable at the same time. These tests exist so that
// state cannot recur silently: one asserts the flags are on the real command,
// one proves every validation branch fails closed, and one drives a real
// minted assertion through the real handler that the real flags configure.

// The flags must exist on the command the binary actually builds. A helper
// that is correct and unreferenced is the exact defect this closes.
func TestIdentityDaemonRegistersSAMLFlags(t *testing.T) {
	cmd := newIdentityDaemonCmd()
	for _, name := range []string{
		"saml-enabled", "saml-entity-id", "saml-acs-url", "saml-issuer", "saml-max-assertion-lifetime",
	} {
		flag := cmd.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("--%s is not registered on `manifest identity daemon`", name)
		}
		// Every SAML flag names its environment variable in its usage string,
		// the way the OIDC and signer flags beside it do. An operator
		// configuring a container has no other place to learn the name.
		if !strings.Contains(flag.Usage, "MANIFEST_SAML_") {
			t.Fatalf("--%s does not document its environment variable: %q", name, flag.Usage)
		}
	}
	// SAML is off unless asked for. A bridge that mounted an assertion
	// consumer service by default would be a new unauthenticated surface on
	// every existing deployment.
	if cmd.Flags().Lookup("saml-enabled").DefValue != "false" {
		t.Fatal("SAML is enabled by default")
	}

	// Repeatable flags whose values contain commas must be string ARRAYS.
	//
	// A pflag StringSlice splits on commas, so `--oidc-client
	// issuer,client-id,secret-file` reached the parser as three separate
	// entries and every one of them failed the three-part check with a message
	// quoting the syntax the operator had just typed. --oidc-client is also
	// required, so `manifest identity daemon` could not be started at all --
	// which is the other half of why SAML was unreachable from the real
	// binary, and would have kept it unreachable no matter how the SAML flags
	// were wired.
	for _, name := range []string{"oidc-client", "saml-issuer"} {
		if got := cmd.Flags().Lookup(name).Value.Type(); got != "stringArray" {
			t.Fatalf("--%s is a %s; a comma-bearing value would be split into separate entries", name, got)
		}
	}
}

// Every configuration mutation that could weaken the bridge is refused.
//
// The specific fail-open shape worth naming: this design has no
// --saml-trust-anchor flag at all, because trust anchors live only in
// owner-signed state. There is therefore no path where a missing or unreadable
// anchor file could be read as "no anchors configured, accept everything" --
// the closest analogue, signed state carrying no SAML issuer, is asserted
// below to refuse rather than admit.
func TestResolveIdentityDaemonSAMLIsFailClosed(t *testing.T) {
	f := newSAMLCLIFixture(t)
	base := samlCLIPublicBase()
	good := identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL()}

	// The baseline must actually work, or every refusal below proves nothing.
	service, err := resolveIdentityDaemonSAML(good, base, f.authority)
	if err != nil || service == nil {
		t.Fatalf("baseline configuration was refused: service=%v err=%v", service, err)
	}
	if service.EntityID != samlCLIEntityID() || service.ACSURL != samlCLIACSURL() || len(service.Issuers) != 1 {
		t.Fatalf("service=%#v", service)
	}
	if service.Issuers[0].EntityID != samlCLIIdPEntity() {
		t.Fatalf("the resolved issuer is not the signed-allowlisted one: %#v", service.Issuers[0])
	}

	// Not enabled and not configured is the only silent outcome, and it is the
	// pre-existing behaviour: no service, no routes, no change.
	off, err := resolveIdentityDaemonSAML(identityDaemonSAMLOptions{}, base, f.authority)
	if err != nil || off != nil {
		t.Fatalf("an unconfigured daemon resolved a SAML service: service=%v err=%v", off, err)
	}

	empty := f.authority
	empty.SAMLIssuers = nil

	for _, refusal := range []struct {
		name      string
		options   identityDaemonSAMLOptions
		authority protocol.IdentityAuthorityV1
		reason    string
	}{
		// Configuration without the switch is a refusal to start, not a
		// silently-disabled bridge that 404s at the ACS and gets blamed on
		// the IdP.
		{name: "entity-id-without-enable", options: identityDaemonSAMLOptions{entityID: samlCLIEntityID()}, reason: "without --saml-enabled"},
		{name: "acs-url-without-enable", options: identityDaemonSAMLOptions{acsURL: samlCLIACSURL()}, reason: "without --saml-enabled"},
		{name: "issuer-without-enable", options: identityDaemonSAMLOptions{issuers: []string{samlCLIIdPEntity()}}, reason: "without --saml-enabled"},
		{name: "lifetime-without-enable", options: identityDaemonSAMLOptions{maxAssertionLifetime: time.Minute}, reason: "without --saml-enabled"},

		{name: "enabled-without-entity-id", options: identityDaemonSAMLOptions{enabled: true}, reason: "requires --saml-entity-id"},
		{name: "blank-entity-id", options: identityDaemonSAMLOptions{enabled: true, entityID: "   "}, reason: "requires --saml-entity-id"},

		// The audience and the recipient must be canonical HTTPS. A plain-HTTP
		// entity ID would be an audience an assertion could be replayed to
		// over a network that can read it.
		{name: "http-entity-id", options: identityDaemonSAMLOptions{enabled: true, entityID: "http:/" + "/bridge.example/sp", acsURL: samlCLIACSURL()}, reason: "canonical HTTPS"},

		// The ACS URL is not free-form: this daemon serves exactly one, and an
		// assertion checked against a URL nothing listens on is a check that
		// passes for the wrong reason.
		{name: "acs-url-the-daemon-does-not-serve", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: httpsURL("bridge.example/somewhere-else")}, reason: "assertion consumer service this daemon serves"},
		{name: "acs-url-on-another-host", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: httpsURL("attacker.example/saml/acs")}, reason: "assertion consumer service this daemon serves"},

		// Local configuration may narrow the signed allowlist. It may never
		// add to it: an issuer named here that signed state does not carry is
		// an issuer nobody with the owner key ever approved.
		{name: "issuer-not-in-signed-state", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL(), issuers: []string{samlCLIOtherIdP()}}, reason: "not allowed by signed identity-authority state"},
		{name: "empty-issuer", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL(), issuers: []string{" "}}, reason: "must not be empty"},
		{name: "repeated-issuer", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL(), issuers: []string{samlCLIIdPEntity(), samlCLIIdPEntity()}}, reason: "repeated"},

		// THE fail-open case. Signed state allowlisting no SAML issuer also
		// means no pinned trust anchors, so a daemon that started anyway would
		// have nothing to refuse an assertion with.
		{name: "signed-state-allowlists-no-issuer", options: good, authority: empty, reason: "allowlists no SAML issuers"},

		// Clock discipline is a knob that can only be turned toward safety.
		{name: "negative-lifetime", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL(), maxAssertionLifetime: -time.Second}, reason: "must not be negative"},
		{name: "lifetime-past-the-ceiling", options: identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID(), acsURL: samlCLIACSURL(), maxAssertionLifetime: identitydaemon.MaxSAMLAssertionLifetime + time.Second}, reason: "must not exceed 24h"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			authority := refusal.authority
			if authority.Repository == "" {
				authority = f.authority
			}
			service, err := resolveIdentityDaemonSAML(refusal.options, base, authority)
			if err == nil {
				t.Fatalf("the configuration was accepted: %#v", service)
			}
			if service != nil {
				t.Fatalf("a refusal still returned a service: %#v", service)
			}
			if !strings.Contains(err.Error(), refusal.reason) {
				t.Fatalf("refusal %q does not name %q", err.Error(), refusal.reason)
			}
		})
	}

	// Narrowing to a signed-allowlisted issuer is the one thing local
	// configuration may legitimately do.
	narrowed := good
	narrowed.issuers = []string{samlCLIIdPEntity()}
	if service, err := resolveIdentityDaemonSAML(narrowed, base, f.authority); err != nil || len(service.Issuers) != 1 {
		t.Fatalf("narrowing to an allowlisted issuer was refused: service=%v err=%v", service, err)
	}
	// An omitted ACS URL is derived, never guessed at verification time.
	derived := identityDaemonSAMLOptions{enabled: true, entityID: samlCLIEntityID()}
	service, err = resolveIdentityDaemonSAML(derived, base, f.authority)
	if err != nil || service.ACSURL != samlCLIACSURL() {
		t.Fatalf("the derived ACS URL is %v (err=%v), want %s", service, err, samlCLIACSURL())
	}
}

// Environment configuration is a fallback that can be refused, never one that
// is silently ignored.
func TestIdentityDaemonSAMLEnvironmentIsParsedOrRefused(t *testing.T) {
	t.Run("values-are-read-from-the-environment", func(t *testing.T) {
		t.Setenv("MANIFEST_SAML_ENABLED", "true")
		t.Setenv("MANIFEST_SAML_ENTITY_ID", samlCLIEntityID())
		t.Setenv("MANIFEST_SAML_ACS_URL", samlCLIACSURL())
		t.Setenv("MANIFEST_SAML_ISSUERS", samlCLIIdPEntity()+","+samlCLIOtherIdP())
		t.Setenv("MANIFEST_SAML_MAX_ASSERTION_LIFETIME", "15m")
		resolved, err := identityDaemonSAMLEnv(newIdentityDaemonCmd(), identityDaemonSAMLOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !resolved.enabled || resolved.entityID != samlCLIEntityID() || resolved.acsURL != samlCLIACSURL() {
			t.Fatalf("resolved=%#v", resolved)
		}
		if len(resolved.issuers) != 2 || resolved.maxAssertionLifetime != 15*time.Minute {
			t.Fatalf("resolved=%#v", resolved)
		}
	})

	t.Run("a-typed-flag-beats-the-environment", func(t *testing.T) {
		t.Setenv("MANIFEST_SAML_ENTITY_ID", httpsURL("environment.example/sp"))
		cmd := newIdentityDaemonCmd()
		if err := cmd.Flags().Set("saml-entity-id", samlCLIEntityID()); err != nil {
			t.Fatal(err)
		}
		resolved, err := identityDaemonSAMLEnv(cmd, identityDaemonSAMLOptions{entityID: samlCLIEntityID()})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.entityID != samlCLIEntityID() {
			t.Fatalf("the environment overrode an explicit flag: %#v", resolved)
		}
	})

	for _, bad := range []struct{ key, value, reason string }{
		{"MANIFEST_SAML_ENABLED", "yes-please", "must be a boolean"},
		{"MANIFEST_SAML_MAX_ASSERTION_LIFETIME", "1 hour", "must be a Go duration"},
	} {
		t.Run("refuses-"+bad.key, func(t *testing.T) {
			t.Setenv(bad.key, bad.value)
			// Ignoring this would hand the operator the DEFAULT window while
			// they believe they narrowed it -- a weakening they cannot see.
			if _, err := identityDaemonSAMLEnv(newIdentityDaemonCmd(), identityDaemonSAMLOptions{}); err == nil || !strings.Contains(err.Error(), bad.reason) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

// The daemon command itself must CALL the resolver, not merely register the
// flags beside it.
//
// This is the mutation proof for the whole workstream: delete the
// resolveIdentityDaemonSAML call from RunE and the flags still exist, the
// helper is still tested, and SAML is still unreachable -- which is precisely
// the state nostrig-tsq1 shipped. Only a test that drives the real command
// can tell the two apart.
func TestIdentityDaemonRunEResolvesSAMLBeforeConnectingASigner(t *testing.T) {
	f := newSAMLCLIFixture(t)
	secret := filepath.Join(t.TempDir(), "oidc-client-secret")
	if err := os.WriteFile(secret, []byte("owner-only-client-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(t.TempDir(), "identity-daemon.sqlite")
	baseArgs := []string{"identity", "daemon",
		"--public-base-url", samlCLIPublicBase(),
		"--oidc-client", f.authority.OIDCIssuers[0] + ",client-id," + secret,
		"--journal", journal,
	}

	// Control: with no SAML configuration the command runs past the SAML
	// segment and stops at the signer it genuinely requires. This is what
	// pins the refusal below to SAML rather than to "the daemon cannot start
	// in a test".
	output, err := runTeamPolicyCLI(baseArgs...)
	if err == nil {
		t.Fatalf("the daemon started without a signer: %s", output)
	}
	if !strings.Contains(err.Error(), "NIP-46 signer") {
		t.Fatalf("the control run stopped somewhere unexpected: %v", err)
	}

	// An ACS URL this daemon does not serve is refused, and refused EARLIER
	// than the signer -- so the refusal can only have come from the SAML
	// resolution the RunE closure performs.
	output, err = runTeamPolicyCLI(append(append([]string{}, baseArgs...),
		"--saml-enabled", "--saml-entity-id", samlCLIEntityID(),
		"--saml-acs-url", httpsURL("attacker.example/saml/acs"))...)
	if err == nil {
		t.Fatalf("the daemon started with a foreign assertion consumer service: %s", output)
	}
	if !strings.Contains(err.Error(), "assertion consumer service this daemon serves") {
		t.Fatalf("unexpected refusal: %v", err)
	}

	// An issuer signed state does not allowlist is refused the same way.
	output, err = runTeamPolicyCLI(append(append([]string{}, baseArgs...),
		"--saml-enabled", "--saml-entity-id", samlCLIEntityID(),
		"--saml-issuer", samlCLIOtherIdP())...)
	if err == nil {
		t.Fatalf("the daemon started with an unsigned issuer: %s", output)
	}
	if !strings.Contains(err.Error(), "not allowed by signed identity-authority state") {
		t.Fatalf("unexpected refusal: %v", err)
	}

	// And a correct SAML configuration passes the SAML segment, reaching the
	// same signer requirement the control reached. If the resolver were not
	// called at all this case would be indistinguishable from the control --
	// which is why the two refusals above carry the proof and this one only
	// confirms valid configuration is not itself rejected.
	output, err = runTeamPolicyCLI(append(append([]string{}, baseArgs...),
		"--saml-enabled", "--saml-entity-id", samlCLIEntityID())...)
	if err == nil {
		t.Fatalf("the daemon started without a signer: %s", output)
	}
	if !strings.Contains(err.Error(), "NIP-46 signer") {
		t.Fatalf("valid SAML configuration was refused: %v", err)
	}
}

// The daemon command must ATTACH the resolved service to the runtime it
// serves, not merely resolve it.
//
// Resolving without attaching is silent: every flag validates, the daemon
// starts, and the assertion consumer service answers 404 -- which is exactly
// the state before this commit, with ResolveSAMLService correct and unused.
// The two are only distinguishable by driving the real RunE closure and
// asking the served handler whether the route exists.
func TestIdentityDaemonRunEServesTheAssertionConsumerService(t *testing.T) {
	f := newSAMLCLIFixture(t)
	secret := filepath.Join(t.TempDir(), "oidc-client-secret")
	if err := os.WriteFile(secret, []byte("owner-only-client-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The authority pubkey in signed state is the fixture owner, so a local
	// signer over the owner key satisfies the daemon's identity check. Only
	// the transport is stubbed; the check itself still runs.
	signer, err := nip34.NewPrivateKeySigner(f.ownerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	oldSigner, oldServe := identityDaemonSigner, serveIdentityDaemon
	t.Cleanup(func() { identityDaemonSigner, serveIdentityDaemon = oldSigner, oldServe })
	identityDaemonSigner = func(context.Context, string, string) (nip34.Signer, error) { return signer, nil }

	// Assertions run INSIDE the serve seam, while the journal and index the
	// handler depends on are still open.
	var probed bool
	serveIdentityDaemon = func(server *http.Server) error {
		probed = true
		probe := httptest.NewServer(server.Handler)
		defer probe.Close()

		for _, route := range []struct {
			name, path string
			form       url.Values
		}{
			{name: "assertion consumer service", path: identitydaemon.SAMLACSPath, form: url.Values{"SAMLResponse": {"not-an-assertion"}}},
			{name: "flow start", path: identitydaemon.SAMLStartPath, form: url.Values{}},
		} {
			response, postErr := http.PostForm(probe.URL+route.path, route.form)
			if postErr != nil {
				t.Errorf("%s: %v", route.name, postErr)
				continue
			}
			response.Body.Close()
			// 404 is the failure that matters: it means the route was never
			// mounted, which means AttachSAML was never called. Any other
			// status means the request reached SAML code and was judged on
			// its merits -- here, refused for being nonsense.
			if response.StatusCode == http.StatusNotFound {
				t.Errorf("the %s route is not mounted: the resolved SAML service was never attached", route.name)
			}
		}
		return http.ErrServerClosed
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd()
	cmd.SetArgs([]string{"identity", "daemon",
		"--listen", "127.0.0.1:0",
		"--public-base-url", samlCLIPublicBase(),
		"--oidc-client", f.authority.OIDCIssuers[0] + ",client-id," + secret,
		"--journal", filepath.Join(t.TempDir(), "identity-daemon.sqlite"),
		"--saml-enabled", "--saml-entity-id", samlCLIEntityID(),
	})
	var output strings.Builder
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("err=%v output=%s", err, output.String())
	}
	if !probed {
		t.Fatalf("the daemon never reached its serve step: %s", output.String())
	}
	// The operator is told the surface exists, and told what it is not.
	if !strings.Contains(output.String(), "assertion consumer service at "+samlCLIACSURL()) {
		t.Fatalf("the daemon did not announce its assertion consumer service: %s", output.String())
	}
	if !strings.Contains(output.String(), "identify subjects only") {
		t.Fatalf("the daemon did not restate the identity boundary: %s", output.String())
	}
}

type samlDaemonFakePublisher struct {
	published    []identitydaemon.Artifact
	bindings     []protocol.IdentityBindingV1
	materialized bool
}

func (p *samlDaemonFakePublisher) Prepare(_ context.Context, b protocol.IdentityBindingV1) (identitydaemon.Artifact, error) {
	raw, _ := json.Marshal(b)
	return identitydaemon.Artifact{
		Operation: "identity-bind", InnerEventJSON: append([]byte("inner:"), raw...),
		GiftWrapEventJSON: append([]byte("outer:"), raw...), RequestEventID: strings.Repeat("a", 64),
		PublishedEventID: strings.Repeat("b", 64), Recipient: strings.Repeat("c", 64), CorrelationID: "correlation",
	}, nil
}
func (p *samlDaemonFakePublisher) Publish(_ context.Context, a identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	p.published = append(p.published, a)
	return identitydaemon.PublishResult{Acknowledged: true, AckEventID: strings.Repeat("d", 64), OperationID: "operation-1"}, nil
}
func (p *samlDaemonFakePublisher) Materialized(_ context.Context, b protocol.IdentityBindingV1, _ string) (bool, error) {
	p.bindings = append(p.bindings, b)
	return p.materialized, nil
}

// End to end: the flags a daemon operator types produce an assertion consumer
// service that admits a real signed assertion and journals the same signed
// identity binding the OIDC path journals.
//
// This composes the real flag resolution, the real runtime, and the real HTTP
// handler, and asserts the binding that comes out the other end. The two
// tests above it cover the rest of the chain: that RunE resolves the flags,
// and that RunE attaches what it resolved. Between the three, every link from
// a typed flag to a materialized binding has a test that fails if the link is
// removed.
func TestIdentityDaemonSAMLFlagsReachTheBindingJournal(t *testing.T) {
	f := newSAMLCLIFixture(t)
	ctx := context.Background()

	service, err := resolveIdentityDaemonSAML(identityDaemonSAMLOptions{
		enabled: true, entityID: samlCLIEntityID(), maxAssertionLifetime: 30 * time.Minute,
	}, samlCLIPublicBase(), f.authority)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	journal, err := identitydaemon.OpenStore(filepath.Join(t.TempDir(), "identity-daemon.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	publisher := &samlDaemonFakePublisher{materialized: true}
	runtime, err := identitydaemon.NewRuntime(journal,
		identitydaemon.AuthoritySnapshot{Authority: f.authority, EventID: f.eventID},
		map[string]identitydaemon.ResolvedClient{}, samlCLIPublicBase(),
		func(context.Context, string) (identitydaemon.HTTPDoer, error) { return http.DefaultClient, nil },
		publisher)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.AttachSAML(service); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if runtime.SAML() == nil {
		t.Fatal("the runtime reports no attached SAML service")
	}

	server := httptest.NewServer(runtime.Handler())
	defer server.Close()

	// The pubkey half of the dual proof: the member signs a challenge naming
	// the salted subject hash of the identity the IdP will assert.
	signer, err := nip34.NewPrivateKeySigner(f.memberKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	subjectHash, err := protocol.IdentitySubjectHash(f.authority.Salt, samlCLIIdPEntity(), samlCLISubject)
	if err != nil {
		t.Fatal(err)
	}
	event, err := identitydaemon.SignChallenge(ctx, signer, identitydaemon.BindingChallenge{
		RequestID: "saml-daemon-request", Repository: f.repository, Issuer: samlCLIIdPEntity(),
		SubjectHash: subjectHash, PubKey: f.member, Nonce: "saml-daemon-nonce",
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"challenge_event": event})
	if err != nil {
		t.Fatal(err)
	}

	// The SAML routes exist only because the flags resolved a service. Before
	// this commit both of these were 404 on every real daemon.
	response, err := http.Post(server.URL+identitydaemon.SAMLStartPath, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("start returned %d", response.StatusCode)
	}
	var redirect identitydaemon.SAMLRedirect
	if err := json.NewDecoder(response.Body).Decode(&redirect); err != nil {
		t.Fatal(err)
	}
	// The AuthnRequest is aimed at the SSO URL carried by SIGNED state, not at
	// anything local configuration supplied.
	if !strings.HasPrefix(redirect.URL, samlCLIIdPSSOURL()) {
		t.Fatalf("the redirect does not target the signed SSO URL: %s", redirect.URL)
	}

	assertion, err := f.idp.MintBase64(samlfixture.Options{
		Subject: samlCLISubject, Audience: samlCLIEntityID(), Recipient: samlCLIACSURL(),
		InResponseTo: redirect.RequestID, Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"SAMLResponse": {assertion}, "RelayState": {redirect.State}}
	accepted, err := http.PostForm(server.URL+identitydaemon.SAMLACSPath, form)
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Body.Close()
	if accepted.StatusCode != http.StatusAccepted {
		t.Fatalf("the assertion consumer service returned %d", accepted.StatusCode)
	}
	var result struct {
		Status      string `json:"status"`
		SubjectHash string `json:"subject_hash"`
		PubKey      string `json:"pubkey"`
	}
	if err := json.NewDecoder(accepted.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "binding-submitted" || result.SubjectHash != subjectHash || result.PubKey != f.member {
		t.Fatalf("result=%#v", result)
	}

	// The binding went through the same publisher seam OIDC uses, carrying the
	// identity-bind operation and the proven pubkey.
	if len(publisher.published) != 1 || publisher.published[0].Operation != "identity-bind" {
		t.Fatalf("published=%#v", publisher.published)
	}
	if len(publisher.bindings) != 1 {
		t.Fatalf("bindings=%#v", publisher.bindings)
	}
	binding := publisher.bindings[0]
	if binding.Action != protocol.IdentityBindingBind || binding.PubKey != f.member || binding.SubjectHash != subjectHash {
		t.Fatalf("binding=%#v", binding)
	}
	if binding.Issuer != samlCLIIdPEntity() || binding.IdentityAuthorityEventID != f.eventID {
		t.Fatalf("binding=%#v", binding)
	}
	if err := protocol.ValidateIdentityBinding(binding); err != nil {
		t.Fatalf("the journaled binding is not canonical: %v", err)
	}

	// The flow row is spent. Replaying the same assertion against the same
	// state is refused rather than binding twice.
	replay, err := http.PostForm(server.URL+identitydaemon.SAMLACSPath, form)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Body.Close()
	if replay.StatusCode == http.StatusAccepted {
		t.Fatal("a replayed assertion was accepted")
	}
	if len(publisher.published) != 1 {
		t.Fatalf("the replay published again: %#v", publisher.published)
	}

	// Nothing is left pending: the journal recorded materialization, so a
	// restart would not republish.
	if err := runtime.Resume(ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(publisher.published) != 1 {
		t.Fatalf("resume republished a materialized binding: %#v", publisher.published)
	}
}

// A daemon that is not configured for SAML serves no SAML routes, so enabling
// the bridge is the only thing that can create that surface.
func TestIdentityDaemonWithoutSAMLServesNoAssertionConsumerService(t *testing.T) {
	f := newSAMLCLIFixture(t)
	journal, err := identitydaemon.OpenStore(filepath.Join(t.TempDir(), "identity-daemon.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	runtime, err := identitydaemon.NewRuntime(journal,
		identitydaemon.AuthoritySnapshot{Authority: f.authority, EventID: f.eventID},
		map[string]identitydaemon.ResolvedClient{}, samlCLIPublicBase(),
		func(context.Context, string) (identitydaemon.HTTPDoer, error) { return http.DefaultClient, nil },
		&samlDaemonFakePublisher{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(runtime.Handler())
	defer server.Close()
	response, err := http.PostForm(server.URL+identitydaemon.SAMLACSPath, url.Values{"SAMLResponse": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("an unconfigured daemon answered the ACS with %d", response.StatusCode)
	}
}
