package taskfabric

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The redirect flow is UX over the coordinator's existing signed operation, and
// these tests exist to keep it that way. Everything below asserts a NEGATIVE:
// the state token adds no authority, changes no admission rule, and creates no
// second installation.

const fixtureRedirectURI = "https://apps.example.com/cb"

// A state token names exactly the consent the coordinator goes on to verify.
// If these two ever disagreed, a browser could be shown one installation and
// the coordinator handed another.
func TestRedirectStateNamesTheSameConsentTheCoordinatorVerifies(t *testing.T) {
	f := newInstallChallengeFixture(t)
	challenge := f.challenge(protocol.AppScopeTaskRead)
	patterns := []string{fixtureRedirectURI}

	state, err := protocol.MintAppInstallState(patterns, challenge, fixtureRedirectURI)
	if err != nil {
		t.Fatalf("a well-formed redirect install minted no state: %v", err)
	}
	if err := protocol.VerifyAppInstallState(patterns, challenge, fixtureRedirectURI, state.StateToken); err != nil {
		t.Fatalf("the state token did not verify against its own consent: %v", err)
	}

	// The same challenge bytes travel to the coordinator and are accepted by
	// the unchanged install path.
	request, installation := f.request(t, protocol.AppScopeTaskRead)
	got, verified, err := verifyAppInstallChallenge(request, f.at)
	if err != nil {
		t.Fatalf("the coordinator refused the consent the state token names: %v", err)
	}
	if !reflect.DeepEqual(got, installation) {
		t.Fatalf("installation = %+v want %+v", got, installation)
	}
	// The consent the coordinator verified is the one the state was minted for.
	coordinatorState, err := protocol.MintAppInstallState(patterns, verified, fixtureRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	if coordinatorState.StateToken != state.StateToken {
		t.Fatalf("the coordinator verified a different consent than the state token names:\n%s\n%s",
			coordinatorState.StateToken, state.StateToken)
	}
}

// The pubkey-substitution refusal, which is the one a redirect flow actually
// invites: a state token minted for one installer, presented with another
// installer's signature.
//
// Two independent rules refuse it, and both are asserted because either alone
// would be a single point of failure: the token does not match a challenge
// naming a different installer, and the coordinator refuses a challenge whose
// signer is not the installing principal.
func TestRedirectStateCannotBeReplayedForADifferentPubkey(t *testing.T) {
	f := newInstallChallengeFixture(t)
	patterns := []string{fixtureRedirectURI}
	challenge := f.challenge(protocol.AppScopeTaskRead)
	state, err := protocol.MintAppInstallState(patterns, challenge, fixtureRedirectURI)
	if err != nil {
		t.Fatal(err)
	}

	substituted := challenge
	substituted.InstallerPubKey = f.member
	if err := protocol.VerifyAppInstallState(patterns, substituted, fixtureRedirectURI, state.StateToken); err == nil {
		t.Fatal("a state token verified against a challenge naming a different installer")
	}

	// And at the coordinator: the consent must be signed by the installing
	// principal, so a substituted signer is refused regardless of any token.
	stolen, _ := f.request(t, protocol.AppScopeTaskRead)
	stolen.ChallengeEvent = f.challengeEvent(t, challenge, f.memberKey)
	if _, _, err := verifyAppInstallChallenge(stolen, f.at); err == nil {
		t.Fatal("the coordinator accepted a consent signed by a different key")
	}
}

// The claim stated exactly: an identical replay CONVERGES on one installation.
//
// This is not a replay barrier and the test says so. Nothing burns the nonce,
// so presenting the same consent twice is at-least-once delivery of one
// approval, and it must resolve to the one installation the installer approved
// rather than a second one.
func TestRedirectInstallReplayConvergesOnOneInstallation(t *testing.T) {
	f := newInstallChallengeFixture(t)
	request, installation := f.request(t, protocol.AppScopeTaskRead)

	first, firstChallenge, err := verifyAppInstallChallenge(request, f.at)
	if err != nil {
		t.Fatal(err)
	}
	second, secondChallenge, err := verifyAppInstallChallenge(request, f.at.Add(time.Second))
	if err != nil {
		t.Fatalf("an identical replay inside the window was refused: %v", err)
	}
	if !reflect.DeepEqual(first, second) || !reflect.DeepEqual(firstChallenge, secondChallenge) {
		t.Fatalf("a replay produced a different installation:\n%+v\n%+v", first, second)
	}
	if !reflect.DeepEqual(first, installation) {
		t.Fatalf("installation = %+v want %+v", first, installation)
	}
	// One consent, one challenge event, one grant: the pin is what makes the
	// convergence observable to an auditor.
	if first.ChallengeEventID != second.ChallengeEventID {
		t.Fatalf("a replay pinned a different consent: %q vs %q", first.ChallengeEventID, second.ChallengeEventID)
	}
	// Convergence is bounded by the window, not unbounded: outside the TTL the
	// same bytes are refused, which is the existing freshness rule unchanged.
	if _, _, err := verifyAppInstallChallenge(request, f.at.Add(301*time.Second)); err == nil {
		t.Fatal("a replay outside the consent window was accepted")
	}
}

// The 8h5 scope-exceeding assertion, re-asserted in the presence of a valid
// state token.
//
// This is the self-review guard for this item: a state token is a correlation
// binding, so holding one must not admit a single method the installer could
// not already delegate. The refusal must still be item 1's exact words.
func TestRedirectStateTokenConfersNoScopeAuthority(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t)

	// A perfectly valid state token exists for a task:read installation of this
	// same app, so the refusal below cannot be explained by a missing token.
	consent := newInstallChallengeFixture(t)
	state, err := protocol.MintAppInstallState([]string{fixtureRedirectURI},
		consent.challenge(protocol.AppScopeTaskRead), fixtureRedirectURI)
	if err != nil {
		t.Fatalf("the fixture consent minted no state token: %v", err)
	}
	if state.StateToken == "" {
		t.Fatal("no state token")
	}

	// An admin narrowed to four of task:read's five methods.
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleAdmin}
	decision.MethodScopes = []string{"app/install", "task/get", "task/graph", "task/history", "task/list"}
	decision.RootPrincipal = signedTestKey(1)
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader

	err = h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1),
		f.installation, time.Unix(1_700_000_000, 0))
	if err == nil {
		t.Fatal("a valid state token admitted a profile wider than the installer's authority")
	}
	// Item 1's exact words, reused and not reimplemented.
	want := ScopeExceedingMessage(protocol.AppScopeTaskRead, []string{"task/search"})
	if err.Error() != want {
		t.Fatalf("message = %q\nwant      %q", err.Error(), want)
	}
}
