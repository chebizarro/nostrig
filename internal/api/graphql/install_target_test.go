package graphql

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const installTestBase = "https://api.manifest.example"

func installTargetVerifier(t *testing.T) *NIP98Verifier {
	t.Helper()
	verifier, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: installTestBase},
		NewReplayCache(MaxReplayCacheEntries), func() time.Time { return authTestNow })
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

type installTargetStub struct {
	repo         string
	generationID string
	grant        *indexstore.RoleGrantRecord
	grantFound   bool
	appReg       *indexstore.AppRegistrationRecord
	appRegFound  bool
}

func (s *installTargetStub) View(_ context.Context, fn func(indexstore.ReadTx) error) error {
	return fn(&installTargetReadTx{stub: s})
}

func (s *installTargetStub) SchemaVersion(context.Context) (int, error)                  { return 0, nil }
func (s *installTargetStub) Write(context.Context, func(indexstore.WriteTx) error) error { return nil }
func (s *installTargetStub) Close() error                                                { return nil }

type installTargetReadTx struct {
	indexstore.ReadTx
	stub *installTargetStub
}

func (tx *installTargetReadTx) ActiveGeneration(_ context.Context, repo string) (string, bool, error) {
	if repo == tx.stub.repo {
		return tx.stub.generationID, true, nil
	}
	return "", false, nil
}

func (tx *installTargetReadTx) RoleGrant(_ context.Context, _ indexstore.RoleGrantKey, _ string) (indexstore.RoleGrantRecord, bool, error) {
	if !tx.stub.grantFound {
		return indexstore.RoleGrantRecord{}, false, nil
	}
	return *tx.stub.grant, true, nil
}

func (tx *installTargetReadTx) AppRegistration(_ context.Context, _ indexstore.AppRegistrationKey, _ string) (indexstore.AppRegistrationRecord, bool, error) {
	if !tx.stub.appRegFound {
		return indexstore.AppRegistrationRecord{}, false, nil
	}
	return *tx.stub.appReg, true, nil
}

func buildInstallTargetHandler(t *testing.T, stub *installTargetStub) http.Handler {
	t.Helper()
	deps := installTargetDeps{
		store:         stub,
		authenticator: &Authenticator{NIP98: installTargetVerifier(t)},
		publicBaseURL: installTestBase,
	}
	return http.HandlerFunc(deps.serveHTTP)
}

type installTargetFixture struct {
	owner        string
	repo         string
	appID        string
	appCoord     string
	appEventID   string
	org          string
	team         string
	principal    string
	principalKey gonostr.SecretKey
	homepageURL  string
	policy       string
}

func newInstallTargetFixture(t *testing.T) *installTargetFixture {
	t.Helper()
	key := fixtureSecretKey(71)
	owner := strings.ToLower(key.Public().Hex())
	repo := "30617:" + owner + ":manifest"
	appID := "helpdesk"
	appCoord, err := protocol.AppRegistrationCoordinate(owner, repo, appID)
	if err != nil {
		t.Fatal(err)
	}
	org := fmt.Sprintf("30910:%s:org:%s:org", owner, url.QueryEscape(repo))
	team := fmt.Sprintf("30910:%s:team:%s:team", owner, url.QueryEscape(org))
	principalKey := fixtureSecretKey(72)
	principal := strings.ToLower(principalKey.Public().Hex())
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repo, "current")
	if err != nil {
		t.Fatal(err)
	}
	policyCoord := "30910:" + owner + ":" + policyD

	return &installTargetFixture{
		owner: owner, repo: repo, appID: appID, appCoord: appCoord,
		appEventID: strings.Repeat("c", 64), org: org, team: team,
		principal: principal, principalKey: principalKey,
		homepageURL: "https://apps.example.com/helpdesk",
		policy:      policyCoord,
	}
}

func (f *installTargetFixture) activeAppRecord() indexstore.AppRegistrationRecord {
	key, _ := indexstore.AppRegistrationKeyForCoordinate(f.appCoord)
	app, err := protocol.CanonicalAppRegistrationV1(protocol.AppRegistrationV1{
		Schema:              protocol.SchemaAppRegistrationV1,
		ID:                  f.appID,
		AppCoordinate:       f.appCoord,
		Repository:          f.repo,
		Policy:              f.policy,
		PolicyEventID:       strings.Repeat("b", 64),
		OriginsEventID:      strings.Repeat("f", 64),
		Action:              protocol.AppRegistrationRegister,
		Name:                "Helpdesk",
		HomepageURL:         f.homepageURL,
		RedirectURIPatterns: []string{"https://apps.example.com/cb"},
		ContactPubKey:       strings.Repeat("d", 64),
		ScopeProfiles:       []protocol.AppScopeProfile{protocol.AppScopeTaskRead},
	})
	if err != nil {
		panic(err)
	}
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: "gen-1", App: app,
		EventID: f.appEventID, Author: f.owner, CreatedAt: 1700000000,
	})
	if err != nil {
		panic(err)
	}
	return record
}

func (f *installTargetFixture) activeInstallGrant() indexstore.RoleGrantRecord {
	installation := protocol.GrantAppInstallationV1{
		AppCoordinate:    f.appCoord,
		AppEventID:       f.appEventID,
		ScopeProfiles:    []protocol.AppScopeProfile{protocol.AppScopeTaskRead},
		ChallengeEventID: strings.Repeat("e", 64),
		InstallerPubKey:  f.owner,
	}
	return indexstore.RoleGrantRecord{
		Key: indexstore.RoleGrantKey{
			Repository: f.repo, Team: f.team, Principal: f.principal,
		},
		ProjectionGeneration: "gen-1",
		GrantID:              strings.Repeat("3", 64),
		State:                protocol.RoleGrantActive,
		Roles:                []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
		RepositoryScopes:     []string{f.repo},
		IssuedAt:             1700000000,
		IssuedByEventID:      strings.Repeat("b", 64),
		SecurityFrontier:     []string{strings.Repeat("a", 64)},
		Policy:               f.policy,
		PolicyEventID:        strings.Repeat("b", 64),
		App:                  &installation,
		Completeness:         indexstore.CompletenessComplete,
	}
}

func signInstallTargetAuth(t *testing.T, key gonostr.SecretKey, target string) string {
	t.Helper()
	event := authEvent(t, key, authTestNow, gonostr.Tags{
		{"u", target}, {"method", "GET"},
	})
	return authHeader(t, event)
}

func installTargetPath(appCoord, teamCoord string) string {
	return "/install-target?app=" + url.QueryEscape(appCoord) + "&team=" + url.QueryEscape(teamCoord)
}

func installTargetFullURL(appCoord, teamCoord string) string {
	return installTestBase + installTargetPath(appCoord, teamCoord)
}

func installTargetHTTPRequest(t *testing.T, appCoord, teamCoord, authHeader string) *http.Request {
	t.Helper()
	path := installTargetPath(appCoord, teamCoord)
	request, err := http.NewRequest(http.MethodGet, installTestBase+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request = request.WithContext(context.Background())
	if authHeader != "" {
		request.Header.Set("Authorization", authHeader)
	}
	return request
}

func rawRequest(t *testing.T, method, uri, authHeader string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, uri, nil)
	if authHeader != "" {
		request.Header.Set("Authorization", authHeader)
	}
	return request
}

// --- Tests ---

func TestInstallTargetHappyPathRedirectsToHomepage(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusFound, recorder.Body.String())
	}
	location := recorder.Header().Get("Location")
	if location != f.homepageURL {
		t.Fatalf("Location = %q, want %q", location, f.homepageURL)
	}
}

func TestInstallTargetRefusesUnauthenticated(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	request := installTargetHTTPRequest(t, f.appCoord, f.team, "")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
}

func TestInstallTargetRefusesMissingQueryParams(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTestBase+"/install-target")
	request := rawRequest(t, http.MethodGet, "/install-target", authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

func TestInstallTargetRefusesMissingInstallation(t *testing.T) {
	f := newInstallTargetFixture(t)
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grantFound: false,
		appReg:     &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalMissingInstall) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalMissingInstall)
	}
}

func TestInstallTargetRefusesAppMismatch(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	grant.App.AppCoordinate = f.appCoord + "-other"

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalAppMismatch) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalAppMismatch)
	}
}

func TestInstallTargetRefusesRevokedApp(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	revoked := appReg.Clone()
	revoked.AppJSON = nil
	revoked.App.Action = protocol.AppRegistrationRevoke
	at := int64(1700000500)
	revoked.App.RevokedAt = &at
	revoked.App.PreviousEventID = f.appEventID
	revoked.EventID = strings.Repeat("9", 64)
	canonical, err := indexstore.CanonicalAppRegistrationRecord(revoked)
	if err != nil {
		t.Fatal(err)
	}

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &canonical, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalRevokedApp) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalRevokedApp)
	}
}

func TestInstallTargetRefusesNotAnInstallation(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	grant.App = nil
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalMissingInstall) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalMissingInstall)
	}
}

func TestInstallTargetRefusesRevisionMismatch(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	grant.App.AppEventID = strings.Repeat("aa", 32)
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalAppMismatch) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalAppMismatch)
	}
}

func TestInstallTargetRefusesAppNotFound(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appRegFound: false,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalRevokedApp) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalRevokedApp)
	}
}

func TestInstallTargetRefusesPrincipalMismatch(t *testing.T) {
	f := newInstallTargetFixture(t)
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grantFound: false,
		appReg:     &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTargetFullURL(f.appCoord, f.team))
	request := installTargetHTTPRequest(t, f.appCoord, f.team, authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if refusal := recorder.Header().Get("X-Install-Target-Refusal"); refusal != string(InstallTargetRefusalMissingInstall) {
		t.Fatalf("refusal = %q, want %q", refusal, InstallTargetRefusalMissingInstall)
	}
}

func TestInstallTargetRefusesInvalidTeamCoordinate(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}
	handler := buildInstallTargetHandler(t, stub)

	authHeader := signInstallTargetAuth(t, f.principalKey, installTestBase+"/install-target?app="+url.QueryEscape(f.appCoord)+"&team=not-a-coordinate")
	request := rawRequest(t, http.MethodGet, "/install-target?app="+url.QueryEscape(f.appCoord)+"&team=not-a-coordinate", authHeader)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
	}
}

func TestInstallTargetRefusesWrongMethod(t *testing.T) {
	f := newInstallTargetFixture(t)
	grant := f.activeInstallGrant()
	appReg := f.activeAppRecord()

	stub := &installTargetStub{
		repo: f.repo, generationID: "gen-1",
		grant: &grant, grantFound: true,
		appReg: &appReg, appRegFound: true,
	}

	handler := buildInstallTargetHandler(t, stub)
	request := installTargetHTTPRequest(t, f.appCoord, f.team, "")
	// Override method to POST
	request.Method = http.MethodPost
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
}
