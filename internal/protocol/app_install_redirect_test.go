package protocol

import (
	"strings"
	"testing"
)

const redirectTestURI = "https://apps.example.com/manifest/callback"

func redirectPatterns() []string {
	return []string{"https://apps.example.com/manifest/*", "https://staging.example.com/cb"}
}

// The grammar for a concrete return URL is the pattern grammar without the
// wildcard, plus the deliberate refusal of a query and fragment.
func TestAppInstallRedirectURIGrammarIsCanonicalHTTPSWithoutQuery(t *testing.T) {
	admitted := []string{
		"https://apps.example.com/manifest/callback",
		"https://apps.example.com/",
		"https://apps.example.com:8443/cb",
	}
	for _, raw := range admitted {
		canonical, err := CanonicalAppInstallRedirectURI(raw)
		if err != nil {
			t.Fatalf("canonical redirect %q was refused: %v", raw, err)
		}
		if canonical != raw {
			t.Fatalf("canonical redirect %q normalized to %q", raw, canonical)
		}
	}
	refused := map[string]string{
		"http scheme":        "http://apps.example.com/cb",
		"wildcard":           "https://apps.example.com/*",
		"query":              "https://apps.example.com/cb?state=x",
		"fragment":           "https://apps.example.com/cb#done",
		"credentials":        "https://user:pw@apps.example.com/cb",
		"uppercase host":     "https://Apps.Example.com/cb",
		"default port":       "https://apps.example.com:443/cb",
		"relative segment":   "https://apps.example.com/a/../cb",
		"double separator":   "https://apps.example.com//cb",
		"trailing dot host":  "https://apps.example.com./cb",
		"whitespace":         "https://apps.example.com/c b",
		"relative":           "/cb",
		"empty":              "",
		"trailing space":     "https://apps.example.com/cb ",
		"embedded newline":   "https://apps.example.com/c\nb",
		"non-https absolute": "ftp://apps.example.com/cb",
	}
	for name, raw := range refused {
		if _, err := CanonicalAppInstallRedirectURI(raw); err == nil {
			t.Fatalf("%s: redirect %q was admitted", name, raw)
		}
	}
}

// Admission is the registration's own patterns, matched by the landed matcher.
func TestAppInstallRedirectURIIsAdmittedOnlyByTheRegistrationPatterns(t *testing.T) {
	patterns := redirectPatterns()
	if _, err := ValidateAppInstallRedirectURI(patterns, redirectTestURI); err != nil {
		t.Fatalf("a declared redirect target was refused: %v", err)
	}
	// The wildcard pattern admits a deeper path under it.
	if _, err := ValidateAppInstallRedirectURI(patterns, "https://apps.example.com/manifest/deep/cb"); err != nil {
		t.Fatalf("a path under the wildcard pattern was refused: %v", err)
	}
	// The literal pattern admits only itself.
	if _, err := ValidateAppInstallRedirectURI(patterns, "https://staging.example.com/cb/deeper"); err == nil {
		t.Fatal("a path below a literal (non-wildcard) pattern was admitted")
	}
	refused := map[string]string{
		"foreign host":         "https://attacker.example.com/manifest/callback",
		"host suffix attack":   "https://apps.example.com.attacker.test/manifest/callback",
		"sibling path":         "https://apps.example.com/other/callback",
		"prefix without slash": "https://apps.example.com/manifestcallback",
	}
	for name, raw := range refused {
		if _, err := ValidateAppInstallRedirectURI(patterns, raw); err == nil {
			t.Fatalf("%s: %q was admitted by patterns %v", name, raw, patterns)
		}
	}
	if _, err := ValidateAppInstallRedirectURI(nil, redirectTestURI); err == nil {
		t.Fatal("a registration with no redirect patterns admitted a redirect")
	}
	// A non-canonical pattern is refused rather than matched against.
	if _, err := ValidateAppInstallRedirectURI([]string{"https://Apps.Example.com/cb"}, "https://apps.example.com/cb"); err == nil {
		t.Fatal("a non-canonical pattern was used as a matcher")
	}
}

// The ordering property: nothing about a token exists until the redirect target
// has been admitted. Proven with a request that is wrong in BOTH ways -- the
// challenge is malformed AND the redirect is foreign -- because only the
// redirect-first ordering reports the redirect.
func TestAppInstallStateRefusesTheRedirectBeforeMintingAnything(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	broken := challenge
	broken.Nonce = "not-a-nonce"

	state, err := MintAppInstallState(redirectPatterns(), broken, "https://attacker.example.com/cb")
	if err == nil {
		t.Fatal("a foreign redirect with a malformed challenge minted a state token")
	}
	if !strings.Contains(err.Error(), "redirect_uri") {
		t.Fatalf("refusal did not come from the redirect check, so minting ran first: %v", err)
	}
	if state.StateToken != "" || state.RedirectURI != "" || state.ChallengeDigest != "" {
		t.Fatalf("a refused mint returned state material: %+v", state)
	}
}

// Same corpus, same answer: the token is a pure function of the challenge and
// the redirect URI, which is what makes it safe to recompute in a browser.
func TestAppInstallStateTokenIsDeterministic(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	first, err := DeriveInstallStateToken(challenge, redirectTestURI)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		again, err := DeriveInstallStateToken(challenge, redirectTestURI)
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("derivation %d produced %q, want %q", i, again, first)
		}
	}
	if len(first) != 64 || strings.ToLower(first) != first {
		t.Fatalf("state token %q is not a lowercase sha-256 digest", first)
	}
	// Field order in the caller's struct must not matter: canonicalization runs
	// before the digest, so an unsorted profile set derives the same token.
	unsorted := challenge
	unsorted.ScopeProfiles = []AppScopeProfile{AppScopeTaskRead}
	if token, err := DeriveInstallStateToken(unsorted, redirectTestURI); err != nil || token != first {
		t.Fatalf("canonicalization did not precede the digest: token=%q err=%v", token, err)
	}
}

// Every binding property of the consent is inside the preimage. Changing any
// one of them is a different installation and must not verify.
func TestAppInstallStateTokenRefusesEveryChangedBinding(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	patterns := redirectPatterns()
	issued, err := MintAppInstallState(patterns, challenge, redirectTestURI)
	if err != nil {
		t.Fatal(err)
	}

	other := strings.Repeat("f", 64)
	altered := map[string]func(c AppInstallChallengeV1) AppInstallChallengeV1{
		"a different installer pubkey": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.InstallerPubKey = other
			return c
		},
		"a different target pubkey": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.TargetPubKey = other
			return c
		},
		"a different app revision": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.AppEventID = other
			return c
		},
		"a wider scope profile set": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.ScopeProfiles = []AppScopeProfile{AppScopeTaskRead, AppScopeTaskWrite}
			return c
		},
		"a different nonce": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.Nonce = strings.Repeat("9", 64)
			return c
		},
		"a different validity window": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.IssuedAt += 1
			return c
		},
	}
	for name, mutate := range altered {
		changed := mutate(challenge)
		token, err := DeriveInstallStateToken(changed, redirectTestURI)
		if err != nil {
			t.Fatalf("%s: derivation failed: %v", name, err)
		}
		if token == issued.StateToken {
			t.Fatalf("%s: derived the same state token", name)
		}
		if err := VerifyAppInstallState(patterns, changed, redirectTestURI, issued.StateToken); err == nil {
			t.Fatalf("%s: the original token verified against a changed consent", name)
		}
	}

	// A token minted for one declared return target must not verify at another
	// declared return target.
	if err := VerifyAppInstallState(patterns, challenge, "https://staging.example.com/cb", issued.StateToken); err == nil {
		t.Fatal("a state token verified at a different admitted redirect target")
	}
	// And a malformed token is refused by shape before anything is compared.
	for _, bogus := range []string{"", "zz", strings.Repeat("A", 64), strings.Repeat("a", 63)} {
		if err := VerifyAppInstallState(patterns, challenge, redirectTestURI, bogus); err == nil {
			t.Fatalf("a malformed state token %q verified", bogus)
		}
	}
}

// The other direction, stated as narrowly as it is true: an identical replay
// CONVERGES. This is at-least-once delivery of one consent, not a replay
// barrier, and the test exists so nobody later reads the refusal test above and
// concludes a second presentation is rejected.
func TestAppInstallStateTokenReplayConvergesRatherThanRefusing(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	patterns := redirectPatterns()
	first, err := MintAppInstallState(patterns, challenge, redirectTestURI)
	if err != nil {
		t.Fatal(err)
	}
	second, err := MintAppInstallState(patterns, challenge, redirectTestURI)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("two mints of one consent diverged:\n%+v\n%+v", first, second)
	}
	// Presented twice, admitted twice, naming the same consent both times.
	for attempt := 0; attempt < 3; attempt++ {
		if err := VerifyAppInstallState(patterns, challenge, redirectTestURI, first.StateToken); err != nil {
			t.Fatalf("attempt %d of an identical state token was refused: %v", attempt, err)
		}
	}
	// Convergence is on the CONSENT, so the digest is stable too: a coordinator
	// that saw this twice would be looking at one installation, not two.
	digest, err := AppInstallChallengeDigest(challenge)
	if err != nil {
		t.Fatal(err)
	}
	if first.ChallengeDigest != digest || first.ExpiresAt != challenge.ExpiresAt {
		t.Fatalf("state does not name its own consent: %+v", first)
	}
}

// The redirect flow narrows the consent lifetime and may only ever narrow it.
func TestAppInstallRedirectTTLNarrowsTheProtocolCeiling(t *testing.T) {
	if MaxAppInstallRedirectTTLSeconds >= MaxAppInstallChallengeTTLSeconds {
		t.Fatalf("the redirect ttl %d does not narrow the protocol ceiling %d",
			MaxAppInstallRedirectTTLSeconds, MaxAppInstallChallengeTTLSeconds)
	}
	_, _, _, challenge, _ := installFixture(t)

	atLimit := challenge
	atLimit.ExpiresAt = atLimit.IssuedAt + MaxAppInstallRedirectTTLSeconds
	if err := AppInstallRedirectTTLAdmitted(atLimit); err != nil {
		t.Fatalf("a challenge exactly at the redirect ttl was refused: %v", err)
	}
	if _, err := DeriveInstallStateToken(atLimit, redirectTestURI); err != nil {
		t.Fatalf("a challenge exactly at the redirect ttl derived no token: %v", err)
	}

	overLimit := challenge
	overLimit.ExpiresAt = overLimit.IssuedAt + MaxAppInstallRedirectTTLSeconds + 1
	// It is still a valid challenge protocol-wide: this is a narrowing, not a
	// new wire rule.
	if err := ValidateAppInstallChallenge(overLimit); err != nil {
		t.Fatalf("the over-limit challenge should remain protocol-valid: %v", err)
	}
	if err := AppInstallRedirectTTLAdmitted(overLimit); err == nil {
		t.Fatal("a challenge over the redirect ttl was admitted")
	}
	if _, err := DeriveInstallStateToken(overLimit, redirectTestURI); err == nil {
		t.Fatal("a challenge over the redirect ttl derived a state token")
	}

	// The protocol ceiling still refuses what it always refused.
	beyondProtocol := challenge
	beyondProtocol.ExpiresAt = beyondProtocol.IssuedAt + MaxAppInstallChallengeTTLSeconds + 1
	if err := ValidateAppInstallChallenge(beyondProtocol); err == nil {
		t.Fatal("a challenge beyond the protocol ceiling was accepted")
	}
}

// A state token confers nothing, so a malformed or unadmitted consent must not
// produce one even when the redirect target is perfectly fine.
func TestAppInstallStateRequiresACanonicalConsent(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	broken := challenge
	broken.ScopeProfiles = []AppScopeProfile{"task:everything"}
	if _, err := MintAppInstallState(redirectPatterns(), broken, redirectTestURI); err == nil {
		t.Fatal("a challenge naming an unknown scope profile minted a state token")
	}
	noninstall := challenge
	noninstall.TargetPubKey = noninstall.InstallerPubKey
	if _, err := MintAppInstallState(redirectPatterns(), noninstall, redirectTestURI); err == nil {
		t.Fatal("a self-targeted challenge minted a state token")
	}
}
