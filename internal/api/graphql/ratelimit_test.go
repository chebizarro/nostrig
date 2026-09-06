package graphql

import (
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestRateLimiterRefillsAndIsolatesInstallations(t *testing.T) {
	now := authTestNow
	limiter, err := NewRateLimiter(RateLimitConfig{RequestsPerMinute: 60, Burst: 2},
		func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	alice := InstallationKey{Repository: "30617:a:manifest", GrantID: strings.Repeat("1", 64)}
	bob := InstallationKey{Repository: "30617:a:manifest", GrantID: strings.Repeat("2", 64)}

	for attempt := 0; attempt < 2; attempt++ {
		if err := limiter.Allow(alice); err != nil {
			t.Fatalf("burst request %d refused: %v", attempt, err)
		}
	}
	if err := limiter.Allow(alice); err == nil {
		t.Fatal("an exhausted bucket allowed a request")
	}
	// A second installation has its own budget: one noisy app must not be able
	// to refuse another.
	if err := limiter.Allow(bob); err != nil {
		t.Fatalf("a second installation was refused by the first one's spending: %v", err)
	}
	// One second at 60/min is exactly one token.
	now = now.Add(time.Second)
	if err := limiter.Allow(alice); err != nil {
		t.Fatalf("a refilled bucket refused: %v", err)
	}
	if err := limiter.Allow(alice); err == nil {
		t.Fatal("a bucket refilled by more than it earned")
	}
	// Refill is capped at the burst: an idle installation banks a burst and no
	// more, so a long silence cannot be converted into an unbounded spike.
	now = now.Add(time.Hour)
	for attempt := 0; attempt < 2; attempt++ {
		if err := limiter.Allow(alice); err != nil {
			t.Fatalf("post-idle request %d refused: %v", attempt, err)
		}
	}
	if err := limiter.Allow(alice); err == nil {
		t.Fatal("an idle bucket banked more than its burst")
	}
}

// Rotating an installation is revoke plus install, which mints a new grant.
// The budget is keyed on the grant, so the new installation neither inherits a
// spent budget nor is punished for its predecessor.
func TestRotatingAnInstallationResetsItsBudget(t *testing.T) {
	now := authTestNow
	limiter, err := NewRateLimiter(RateLimitConfig{RequestsPerMinute: 60, Burst: 1},
		func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:a:manifest"
	old := InstallationKey{Repository: repository, GrantID: strings.Repeat("1", 64)}
	if err := limiter.Allow(old); err != nil {
		t.Fatal(err)
	}
	if err := limiter.Allow(old); err == nil {
		t.Fatal("an exhausted bucket allowed a request")
	}
	rotated := InstallationKey{Repository: repository, GrantID: strings.Repeat("2", 64)}
	if err := limiter.Allow(rotated); err != nil {
		t.Fatalf("a rotated installation inherited a spent budget: %v", err)
	}
}

func TestRateLimiterBoundsConfigurationAndFailsOpenWhenAbsent(t *testing.T) {
	if err := (RateLimitConfig{RequestsPerMinute: MaxInstallationRequestsPerMinute + 1}).Validate(); err == nil {
		t.Fatal("a rate above the published ceiling was accepted")
	}
	if err := (RateLimitConfig{Burst: MaxInstallationBurst + 1}).Validate(); err == nil {
		t.Fatal("a burst above the published ceiling was accepted")
	}
	if err := (RateLimitConfig{}).Validate(); err != nil {
		t.Fatalf("the frozen defaults are not valid: %v", err)
	}
	// A nil limiter and a disabled one do not limit. A deployment that
	// configured none is not thereby refusing everything.
	var absent *RateLimiter
	if err := absent.Allow(InstallationKey{Repository: "r", GrantID: "g"}); err != nil {
		t.Fatalf("an unconfigured limiter refused: %v", err)
	}
	disabled, err := NewRateLimiter(RateLimitConfig{Disabled: true, Burst: 1, RequestsPerMinute: 60}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 5; attempt++ {
		if err := disabled.Allow(InstallationKey{Repository: "r", GrantID: "g"}); err != nil {
			t.Fatalf("a disabled limiter refused: %v", err)
		}
	}
	// A request with no installation identity is not this limiter's business:
	// limiting it would rate-limit every ordinary human caller.
	bounded, err := NewRateLimiter(RateLimitConfig{RequestsPerMinute: 60, Burst: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 5; attempt++ {
		if err := bounded.Allow(InstallationKey{}); err != nil {
			t.Fatalf("a non-installation request was rate-limited: %v", err)
		}
	}
	if bounded.Tracked() != 0 {
		t.Fatalf("a non-installation request allocated a bucket")
	}
}

func TestRateLimitedMessageStatesAWholeSecond(t *testing.T) {
	if got := RateLimitedMessage(0); got != "rate-limited, retry after 1s" {
		t.Fatalf("message = %q", got)
	}
	if got := RateLimitedMessage(1500 * time.Millisecond); got != "rate-limited, retry after 2s" {
		t.Fatalf("a partial second was rounded down into a retry that would be refused again: %q", got)
	}
}

// Kind 27235 now carries two different things in one binary: the NIP-98 HTTP
// authorization event this API verifies, and the app-install consent challenge
// the coordinator verifies. Neither verifier may accept the other's event.
//
// This is the cross-protocol confusion risk the installation flow accepted when
// it reused the NIP-98 kind, so it is asserted rather than asserted-about.
func TestHTTPAuthAndInstallChallengeCannotBeMistakenForEachOther(t *testing.T) {
	key := fixtureSecretKey(91)
	owner := strings.ToLower(key.Public().Hex())
	repository := "30617:" + owner + ":manifest"
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "platform")
	if err != nil {
		t.Fatal(err)
	}
	appCoordinate, err := protocol.AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := nostrig.BuildAppInstallChallengeEvent(protocol.AppInstallChallengeV1{
		Schema: protocol.SchemaAppInstallChallengeV1, Repository: repository, Team: team,
		AppCoordinate: appCoordinate, AppEventID: strings.Repeat("c", 64),
		ScopeProfiles:   []protocol.AppScopeProfile{protocol.AppScopeTaskRead},
		InstallerPubKey: owner, TargetPubKey: strings.Repeat("b", 64),
		Nonce: strings.Repeat("d", 64), IssuedAt: authTestNow.Unix(), ExpiresAt: authTestNow.Unix() + 300,
	}, authTestNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := challenge.Sign(key); err != nil {
		t.Fatal(err)
	}

	// A consent challenge presented as an HTTP credential is refused: it
	// carries no method and no url tag, so it commits to no request at all.
	verifier := newAuthVerifier(t)
	body := []byte(`{"query":"{ __typename }"}`)
	request := authRequest("POST", "/graphql", body, authHeader(t, *challenge))
	if _, err := verifier.Verify(request, body); err == nil {
		t.Fatal("an app-install consent challenge authenticated an HTTP request")
	}

	// And an HTTP authorization event presented as a consent challenge is
	// refused: its content is not the challenge schema.
	httpAuth := authEvent(t, key, authTestNow, gonostr.Tags{
		{"u", authTestBase + "/graphql"}, {"method", "POST"}, payloadTag(body),
	})
	if _, err := protocol.DecodeAppInstallChallengeEvent(&httpAuth); err == nil {
		t.Fatal("an HTTP authorization event decoded as an install consent challenge")
	}
}
