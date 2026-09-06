package graphql

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// This file is the end-to-end proof for the API half of the Phase 3 criterion.
//
// It stubs exactly two things -- the projected grant state and the projected app
// registration -- and runs everything else for real: a real signed NIP-98
// header, the real verifier, the real authenticator, the real GrantAuthorizer,
// and the real taskfabric authorization seam with its installation narrowing.
// A test that stubbed the authorizer would prove only that the stub was called.

type stubResolver struct{ decision teampolicy.PermissionDecision }

func (s stubResolver) Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	return s.decision, nil
}

func (s stubResolver) EvidenceStatus(context.Context, string) (teampolicy.EvidenceStatus, error) {
	return teampolicy.EvidenceStatus{Configured: true, Complete: true}, nil
}

type stubAppReader struct {
	current map[string]indexstore.AppRegistrationRecord
	pinned  map[string]indexstore.AppRegistrationRecord
}

func (s stubAppReader) LoadAppRegistration(_ context.Context, _, coordinate string) (indexstore.AppRegistrationRecord, bool, error) {
	record, ok := s.current[coordinate]
	return record, ok, nil
}

func (s stubAppReader) LoadAppRegistrationRevision(_ context.Context, _, eventID string) (indexstore.AppRegistrationRecord, bool, error) {
	record, ok := s.pinned[eventID]
	return record, ok, nil
}

func (s stubAppReader) ListAppRegistrations(context.Context, indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	return nil, nil
}

func (s stubAppReader) LoadAppOrigins(context.Context, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return indexstore.ConversationOriginsRecord{}, false, nil
}

func (s stubAppReader) LoadAppOriginsRevision(context.Context, string, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return indexstore.ConversationOriginsRecord{}, false, nil
}

type discardAuditSink struct{}

func (discardAuditSink) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }

type installationHarness struct {
	repository   string
	serviceKey   gonostr.SecretKey
	servicePub   string
	coordinate   string
	appEventID   string
	installation protocol.GrantAppInstallationV1
	reader       stubAppReader
	handler      *taskfabric.Handler
	limiter      *RateLimiter
	now          time.Time
}

func newInstallationHarness(t *testing.T, profiles ...protocol.AppScopeProfile) *installationHarness {
	t.Helper()
	if len(profiles) == 0 {
		profiles = []protocol.AppScopeProfile{protocol.AppScopeTaskRead}
	}
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	serviceKey := fixtureSecretKey(77)
	servicePub := strings.ToLower(serviceKey.Public().Hex())

	coordinate, err := protocol.AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	registration, err := protocol.CanonicalAppRegistrationV1(protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: strings.Repeat("b", 64), OriginsEventID: strings.Repeat("f", 64),
		Action: protocol.AppRegistrationRegister, Name: "Helpdesk",
		HomepageURL:         "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/cb"},
		ContactPubKey:       strings.Repeat("d", 64), ScopeProfiles: profiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	key, err := indexstore.AppRegistrationKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	appEventID := strings.Repeat("c", 64)
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: "live-v1", App: registration, EventID: appEventID,
		Author: owner, CreatedAt: 1700000000,
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := stubAppReader{
		current: map[string]indexstore.AppRegistrationRecord{coordinate: record},
		pinned:  map[string]indexstore.AppRegistrationRecord{appEventID: record},
	}
	installation := protocol.GrantAppInstallationV1{
		AppCoordinate: coordinate, AppEventID: appEventID,
		ScopeProfiles:    append([]protocol.AppScopeProfile(nil), profiles...),
		ChallengeEventID: strings.Repeat("e", 64), InstallerPubKey: owner,
	}
	grantID := strings.Repeat("3", 64)
	handler := &taskfabric.Handler{
		RepoAddrs: []string{repository}, Audit: discardAuditSink{},
		AuthorizationMode: taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions: stubResolver{decision: teampolicy.PermissionDecision{
			Resolution: indexstore.AuthorizationAllowed, RootPrincipal: servicePub,
			GrantID: grantID, EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
			RepositoryScopes: []string{repository}, Completeness: indexstore.CompletenessComplete,
			AppInstallation: &installation,
		}},
		Apps: reader,
	}
	limiter, err := NewRateLimiter(RateLimitConfig{}, func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	return &installationHarness{
		repository: repository, serviceKey: serviceKey, servicePub: servicePub,
		coordinate: coordinate, appEventID: appEventID, installation: installation,
		reader: reader, handler: handler, limiter: limiter, now: authTestNow,
	}
}

// call runs one whole authenticated request: sign a NIP-98 event over the exact
// method and URL, authenticate it, and authorize one method through the real
// taskfabric seam.
func (h *installationHarness) call(t *testing.T, method string) error {
	t.Helper()
	body := []byte(`{"query":"{ __typename }"}`)
	target := authTestBase + "/graphql"
	event := authEvent(t, h.serviceKey, h.now, gonostr.Tags{
		{"u", target}, {"method", "POST"}, payloadTag(body),
	})
	request := authRequest("POST", "/graphql", body, authHeader(t, event))
	verifier, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: authTestBase},
		NewReplayCache(MaxReplayCacheEntries), func() time.Time { return h.now })
	if err != nil {
		t.Fatal(err)
	}
	authenticator := &Authenticator{NIP98: verifier, Now: func() time.Time { return h.now }}
	identity, err := authenticator.Authenticate(request, body)
	if err != nil {
		t.Fatalf("authenticating a correctly signed request failed: %v", err)
	}
	if identity.Mode != AuthModeNIP98 || identity.PresentedKey != h.servicePub {
		t.Fatalf("identity = %+v", identity)
	}
	authorizer := GrantAuthorizer{
		Identity: identity, Methods: h.handler, Limits: h.limiter,
		Now: func() time.Time { return h.now },
	}
	_, err = authorizer.Authorize(context.Background(), AuthorizationRequest{
		Method: method, Repository: h.repository,
		Params: map[string]any{"repo_addr": h.repository},
	})
	return err
}

// THE acceptance walk for the API surface: a NIP-98-authenticated installation
// credential admits every method in its profile and refuses everything else
// with the exact scope-exceeding message.
func TestNIP98InstallationCredentialAdmitsInProfileAndRefusesOutOfProfile(t *testing.T) {
	h := newInstallationHarness(t, protocol.AppScopeTaskRead, protocol.AppScopeCommentWrite)

	admitted, err := protocol.AppScopeProfileSetMethods(h.installation.ScopeProfiles)
	if err != nil {
		t.Fatal(err)
	}
	// Only the methods whose repository resolves from repo_addr alone are
	// exercised whole-path here; the rest need a projected task, and the
	// narrowing they share is proven method-by-method in taskfabric.
	for _, method := range []string{"task/list", "task/search"} {
		if !containsMethod(admitted, method) {
			t.Fatalf("%s is not in the installed profile set", method)
		}
		if err := h.call(t, method); err != nil {
			t.Errorf("an installed app was refused %s, which its profiles admit: %v", method, err)
		}
	}

	for _, method := range []string{"project/list", "grant/list", "view/list"} {
		err := h.call(t, method)
		if err == nil {
			t.Fatalf("an app scoped to %s called %s",
				protocol.AppScopeProfileList(h.installation.ScopeProfiles), method)
		}
		apiErr, ok := err.(*Error)
		if !ok {
			t.Fatalf("%s refused with %T", method, err)
		}
		if apiErr.Code != CodeForbidden {
			t.Fatalf("%s refused with %s, want %s (%s)", method, apiErr.Code, CodeForbidden, apiErr.Message)
		}
		want := taskfabric.AppInstallationScopeExceededMessage(h.installation.ScopeProfiles, method, admitted)
		if !strings.Contains(apiErr.Message, want) {
			t.Fatalf("%s message = %q\nwant it to contain %q", method, apiErr.Message, want)
		}
	}
}

// Revoking the app registration renders the credential inert on this surface
// too, with no grant touched and no re-authentication involved.
func TestNIP98InstallationCredentialGoesInertWhenTheAppIsRevoked(t *testing.T) {
	h := newInstallationHarness(t)
	if err := h.call(t, "task/list"); err != nil {
		t.Fatalf("a live installation was refused: %v", err)
	}
	current := h.reader.current[h.coordinate]
	payload := current.Clone().App
	payload.Action = protocol.AppRegistrationRevoke
	payload.PreviousEventID = current.EventID
	at := int64(1700000500)
	payload.RevokedAt = &at
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: current.Key, ProjectionGeneration: "live-v1", App: canonical,
		EventID: strings.Repeat("9", 64), Author: current.Author, CreatedAt: 1700000600,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.reader.current[h.coordinate] = revoked

	err = h.call(t, "task/list")
	apiErr, ok := err.(*Error)
	if !ok {
		t.Fatalf("a revoked app still authorized: %v", err)
	}
	if apiErr.Code != CodeForbidden ||
		!strings.Contains(apiErr.Message, taskfabric.AppInstallationRevokedMessage(h.coordinate)) {
		t.Fatalf("refusal = %s %q", apiErr.Code, apiErr.Message)
	}
}

// The bucket is per installation grant, and exhausting it is a distinct,
// retryable outcome rather than a denial.
func TestInstallationRateLimitRefusesWithARetryInterval(t *testing.T) {
	h := newInstallationHarness(t)
	limiter, err := NewRateLimiter(RateLimitConfig{RequestsPerMinute: 60, Burst: 2},
		func() time.Time { return h.now })
	if err != nil {
		t.Fatal(err)
	}
	h.limiter = limiter

	for attempt := 0; attempt < 2; attempt++ {
		if err := h.call(t, "task/list"); err != nil {
			t.Fatalf("request %d was refused inside the burst: %v", attempt, err)
		}
	}
	err = h.call(t, "task/list")
	apiErr, ok := err.(*Error)
	if !ok {
		t.Fatalf("an over-budget request was not refused: %v", err)
	}
	if apiErr.Code != CodeRateLimited {
		t.Fatalf("code = %s, want %s", apiErr.Code, CodeRateLimited)
	}
	if apiErr.Message != RateLimitedMessage(time.Second) {
		t.Fatalf("message = %q, want %q", apiErr.Message, RateLimitedMessage(time.Second))
	}
	// The refusal is NOT a denial: the grant still admits the request, so a
	// client must retry rather than re-authorize.
	if apiErr.Code == CodeForbidden {
		t.Fatal("a rate limit read as a denial")
	}
}

func containsMethod(methods []string, want string) bool {
	for _, method := range methods {
		if method == want {
			return true
		}
	}
	return false
}
