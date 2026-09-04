package graphql

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func newTestAuthenticator(t *testing.T, records []TokenRecord) *Authenticator {
	t.Helper()
	verifier, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: authTestBase},
		NewReplayCache(64), func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewTokenRegistry(records)
	if err != nil {
		t.Fatal(err)
	}
	return &Authenticator{NIP98: verifier, Tokens: registry, Now: func() time.Time { return authTestNow }}
}

// Exactly one credential is resolved from a request. There is no anonymous path
// and no fallback between schemes: an endpoint that answered when
// authentication was merely unrecognized would answer whenever an attacker
// could make it unrecognizable.
func TestAuthenticatorResolvesExactlyOneCredential(t *testing.T) {
	record := validTokenRecord()
	authenticator := newTestAuthenticator(t, []TokenRecord{record})
	key := fixtureSecretKey(51)

	event := authEvent(t, key, authTestNow, gonostr.Tags{{"u", authTestBase + "/graphql"}, {"method", "GET"}})
	identity, err := authenticator.Authenticate(authRequest(http.MethodGet, "/graphql", nil, authHeader(t, event)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if identity.Mode != AuthModeNIP98 || identity.PresentedKey != strings.ToLower(key.Public().Hex()) {
		t.Fatalf("nip98 identity = %+v", identity)
	}
	if identity.ExpectedRootPrincipal != "" {
		t.Fatal("a signed request claimed a principal the chain has not yet resolved")
	}

	bearer := authRequest(http.MethodPost, "/graphql", []byte("{}"), "Bearer "+TokenPrefix+"ci.s3cret")
	identity, err = authenticator.Authenticate(bearer, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if identity.Mode != AuthModeToken || identity.ExpectedRootPrincipal != record.RootPrincipal {
		t.Fatalf("token identity = %+v", identity)
	}
	if identity.PresentedKey != "" {
		t.Fatal("a derived credential presented a Nostr key it does not have")
	}
	if identity.GrantReference != record.GrantReference {
		t.Fatal("a derived credential did not carry the grant it was issued against")
	}

	for name, header := range map[string]string{
		"absent":      "",
		"unsupported": "Basic abc",
		"malformed":   "Nostr",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := authenticator.Authenticate(authRequest(http.MethodGet, "/graphql", nil, header), nil); err == nil {
				t.Fatal("an unusable Authorization header was accepted")
			}
		})
	}
}

// A signed request presents its own key and lets the chain decide the
// principal. A derived credential names the principal it may present and must
// resolve to exactly that one.
func TestGrantAuthorizerBindsIdentityToTheSharedSeam(t *testing.T) {
	methods := &stubMethodAuthorizer{}
	signed := GrantAuthorizer{
		Identity: RequestIdentity{Mode: AuthModeNIP98, PresentedKey: fixtureReader, GrantReference: "grant-a"},
		Methods:  methods, Now: func() time.Time { return authTestNow },
	}
	if _, err := signed.Authorize(context.Background(), AuthorizationRequest{
		Method: "task/list", Repository: "30617:a:one", RequireRepositoryWide: true,
	}); err != nil {
		t.Fatal(err)
	}
	request := lastRequest(t, methods)
	switch {
	case request.Signer != fixtureReader:
		t.Fatalf("signer = %q", request.Signer)
	case request.ExpectedRootPrincipal != "":
		t.Fatal("a signed request pinned a principal the chain has not resolved")
	case request.GrantReference != "grant-a":
		t.Fatal("the request's grant pin did not travel")
	case !request.RequireRepositoryWide:
		t.Fatal("the repository-wide requirement did not travel")
	}

	token := GrantAuthorizer{
		Identity: RequestIdentity{
			Mode: AuthModeToken, ExpectedRootPrincipal: fixtureOwner, GrantReference: "grant-b",
		},
		Methods: methods, Now: func() time.Time { return authTestNow },
	}
	authorization, err := token.Authorize(context.Background(), AuthorizationRequest{
		Method: "task/list", Repository: "30617:a:one",
	})
	if err != nil {
		t.Fatal(err)
	}
	request = lastRequest(t, methods)
	switch {
	case request.Signer != fixtureOwner:
		t.Fatalf("a derived credential resolved against %q", request.Signer)
	case request.ExpectedRootPrincipal != fixtureOwner:
		t.Fatal("a derived credential did not require its own principal")
	case request.GrantReference != "grant-b":
		t.Fatal("a derived credential did not require its own grant")
	}
	if authorization.RootPrincipal != fixtureOwner {
		t.Fatalf("resolved principal = %q", authorization.RootPrincipal)
	}
}

// Local narrowing may only remove reach, so a credential provisioned for other
// repositories is refused before any grant is resolved.
func TestGrantAuthorizerRefusesARepositoryTheCredentialWasNotProvisionedFor(t *testing.T) {
	methods := &stubMethodAuthorizer{}
	authorizer := GrantAuthorizer{
		Identity: RequestIdentity{
			Mode: AuthModeToken, ExpectedRootPrincipal: fixtureOwner,
			GrantReference: "grant", Repositories: []string{"30617:a:one"},
		},
		Methods: methods, Now: func() time.Time { return authTestNow },
	}
	if _, err := authorizer.Authorize(context.Background(), AuthorizationRequest{
		Method: "task/list", Repository: "30617:a:two",
	}); err == nil {
		t.Fatal("a credential reached beyond its provisioned repositories")
	}
	if len(methods.recordedRequests()) != 0 {
		t.Fatal("a refused repository still resolved a grant")
	}
}

// "The evidence says no" and "the evidence does not support a decision" are
// different answers. Collapsing them is how an incomplete projection comes to
// read as a denial, or how a retry policy written for one papers over the other.
func TestAuthorizationOutcomesStayDistinguishable(t *testing.T) {
	for name, testCase := range map[string]struct {
		err  error
		want string
	}{
		"denied":     {&taskfabric.AuthorizationError{Reason: "signed_grant_denied"}, CodeForbidden},
		"unresolved": {&taskfabric.AuthorizationError{Reason: "incomplete_team_evidence", Unresolved: true}, CodeIncompleteAuthorization},
	} {
		t.Run(name, func(t *testing.T) {
			authorizer := GrantAuthorizer{
				Identity: RequestIdentity{Mode: AuthModeNIP98, PresentedKey: fixtureReader},
				Methods:  &stubMethodAuthorizer{err: testCase.err},
			}
			_, err := authorizer.Authorize(context.Background(), AuthorizationRequest{
				Method: "task/list", Repository: "30617:a:one",
			})
			assertAPICode(t, err, testCase.want)
		})
	}
}

// An identity with no key at all resolves nothing.
func TestGrantAuthorizerRefusesAnEmptyIdentity(t *testing.T) {
	authorizer := GrantAuthorizer{Identity: RequestIdentity{}, Methods: &stubMethodAuthorizer{}}
	_, err := authorizer.Authorize(context.Background(), AuthorizationRequest{
		Method: "task/list", Repository: "30617:a:one",
	})
	assertAPICode(t, err, CodeUnauthenticated)
}

// Authorization is resolved on every field of every request. A grant revoked
// between two fields of one document must stop the second one.
func TestAuthorizationIsResolvedPerFieldRatherThanCached(t *testing.T) {
	f := newFixture(t, false)
	document := `query($repository: String!) {
  a: tasks(repository: $repository) { tasks { id } }
  b: tasks(repository: $repository, limit: 5) { tasks { id } }
}`
	f.execData(t, document, map[string]any{"repository": f.repository})
	if len(f.authorizer.recordedRequests()) < 2 {
		t.Fatalf("two root fields resolved %d authorizations", len(f.authorizer.recordedRequests()))
	}
	for _, request := range f.authorizer.recordedRequests() {
		if request.Method != "task/list" {
			t.Fatalf("a field authorized against %q", request.Method)
		}
		if request.CommandAt.IsZero() {
			t.Fatal("a grant was resolved without an explicit instant")
		}
	}
}

// lastRequest reports the most recent authorization question the double saw.
func lastRequest(t *testing.T, methods *stubMethodAuthorizer) taskfabric.MethodAuthorizationRequest {
	t.Helper()
	recorded := methods.recordedRequests()
	if len(recorded) == 0 {
		t.Fatal("no authorization question was asked")
	}
	return recorded[len(recorded)-1]
}
