package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The registry ceiling and the frozen profile table state the same fact, and
// this test states it in both directions. The ceiling is derived from the table
// at init, so the equality holds by construction -- which is exactly why the
// property is worth writing down: a future change that hand-edits either side
// has to break this test first.
func TestIntegrationBotCeilingIsExactlyTheProfileUnion(t *testing.T) {
	union := map[string]struct{}{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			union[method] = struct{}{}
		}
	}
	admitting := map[string]struct{}{}
	for _, descriptor := range MethodDescriptors() {
		if containsRole(descriptor.AllowedRoles, RoleIntegrationBot) {
			admitting[descriptor.Name] = struct{}{}
		}
	}
	for method := range union {
		if _, ok := admitting[method]; !ok {
			t.Errorf("profile method %s does not admit integration-bot, so no app could ever call it", method)
		}
	}
	for method := range admitting {
		if _, ok := union[method]; !ok {
			t.Errorf("method %s admits integration-bot but is in no v1 scope profile", method)
		}
	}
	// The ceiling is a ceiling: nothing administrative may be inside it.
	for method := range admitting {
		for _, prefix := range []string{"grant/", "identity/", "org/", "team/", "app/"} {
			if strings.HasPrefix(method, prefix) {
				t.Errorf("the app ceiling admits administrative method %s", method)
			}
		}
	}
}

// fakeAppReader answers the two projection reads the runtime narrowing makes.
type fakeAppReader struct {
	current map[string]indexstore.AppRegistrationRecord
	pinned  map[string]indexstore.AppRegistrationRecord
	loadErr error
}

func (f *fakeAppReader) LoadAppRegistration(_ context.Context, _, coordinate string) (indexstore.AppRegistrationRecord, bool, error) {
	if f.loadErr != nil {
		return indexstore.AppRegistrationRecord{}, false, f.loadErr
	}
	record, ok := f.current[coordinate]
	return record, ok, nil
}

func (f *fakeAppReader) LoadAppRegistrationRevision(_ context.Context, _, eventID string) (indexstore.AppRegistrationRecord, bool, error) {
	record, ok := f.pinned[eventID]
	return record, ok, nil
}

func (f *fakeAppReader) ListAppRegistrations(context.Context, indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	return nil, nil
}

func (f *fakeAppReader) LoadAppOrigins(context.Context, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return indexstore.ConversationOriginsRecord{}, false, nil
}

func (f *fakeAppReader) LoadAppOriginsRevision(context.Context, string, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return indexstore.ConversationOriginsRecord{}, false, nil
}

type installedAppFixture struct {
	repository   string
	coordinate   string
	appEventID   string
	installation protocol.GrantAppInstallationV1
	reader       *fakeAppReader
}

func newInstalledAppFixture(t *testing.T, profiles ...protocol.AppScopeProfile) *installedAppFixture {
	t.Helper()
	if len(profiles) == 0 {
		profiles = []protocol.AppScopeProfile{protocol.AppScopeTaskRead}
	}
	owner := strings.Repeat("a", 64)
	repository := signedTestRepository
	coordinate, err := protocol.AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	appEventID := strings.Repeat("c", 64)
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: strings.Repeat("b", 64), OriginsEventID: strings.Repeat("f", 64),
		Action: protocol.AppRegistrationRegister, Name: "Helpdesk",
		HomepageURL: "https://apps.example.com/helpdesk", RedirectURIPatterns: []string{"https://apps.example.com/cb"},
		ContactPubKey: strings.Repeat("d", 64), ScopeProfiles: profiles,
	}
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	key, err := indexstore.AppRegistrationKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: "live-v1", App: canonical, EventID: appEventID,
		Author: owner, CreatedAt: 1700000000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &installedAppFixture{
		repository: repository, coordinate: coordinate, appEventID: appEventID,
		installation: protocol.GrantAppInstallationV1{
			AppCoordinate: coordinate, AppEventID: appEventID, ScopeProfiles: append([]protocol.AppScopeProfile(nil), profiles...),
			ChallengeEventID: strings.Repeat("e", 64), InstallerPubKey: owner,
		},
		reader: &fakeAppReader{
			current: map[string]indexstore.AppRegistrationRecord{coordinate: record},
			pinned:  map[string]indexstore.AppRegistrationRecord{appEventID: record},
		},
	}
}

// revoke replaces the CURRENT projection with the app's signed tombstone,
// leaving the pinned revision retained exactly as a real revocation does.
func (f *installedAppFixture) revoke(t *testing.T) {
	t.Helper()
	current := f.reader.current[f.coordinate]
	payload := current.Clone().App
	payload.Action = protocol.AppRegistrationRevoke
	payload.PreviousEventID = current.EventID
	at := int64(1700000500)
	payload.RevokedAt = &at
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: current.Key, ProjectionGeneration: "live-v1", App: canonical,
		EventID: strings.Repeat("9", 64), Author: current.Author, CreatedAt: 1700000600,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.reader.current[f.coordinate] = record
}

func installedHandler(t *testing.T, f *installedAppFixture, installation *protocol.GrantAppInstallationV1) *Handler {
	t.Helper()
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleIntegrationBot}
	decision.MethodScopes = nil
	decision.RootPrincipal = signedTestKey(1)
	decision.AppInstallation = installation
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader
	return h
}

// THE runtime half of the Phase 3 criterion: an installed app admits exactly
// the methods its profile enumerates.
//
// The matrix runs against the narrowing itself rather than through the whole
// authorize path, because most task methods resolve their repository from a
// ledger lookup and a missing task would refuse for a reason that has nothing
// to do with the app. The end-to-end refusal, including its exact wording, is
// asserted separately below.
func TestInstalledAppAdmitsExactlyItsProfile(t *testing.T) {
	ctx := context.Background()
	union := map[string]struct{}{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			union[method] = struct{}{}
		}
	}
	for _, profile := range protocol.AppScopeProfiles() {
		f := newInstalledAppFixture(t, profile)
		h := installedHandler(t, f, &f.installation)
		admitted, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range admitted {
			reason, err := h.admitInstalledApp(ctx, f.repository, method, &f.installation)
			if err != nil || reason != "" {
				t.Errorf("profile %q refused %s, which it admits: reason=%q err=%v", profile, method, reason, err)
			}
		}
		// Everything in the union that this profile does not name, plus a
		// destructive method and an administrative one that are in no profile.
		for method := range union {
			if contains(admitted, method) {
				continue
			}
			reason, err := h.admitInstalledApp(ctx, f.repository, method, &f.installation)
			if err != nil || reason == "" {
				t.Errorf("profile %q admitted %s, which belongs to another profile", profile, method)
			}
		}
		for _, method := range []string{"task/delete", "task/purge", "grant/issue", "app/install"} {
			reason, err := h.admitInstalledApp(ctx, f.repository, method, &f.installation)
			if err != nil || reason == "" {
				t.Errorf("profile %q admitted %s", profile, method)
			}
		}
	}
}

// The end-to-end refusal is the coordinator's exact scope-exceeding message,
// and it names what IS admitted.
func TestInstalledAppRefusalCarriesTheExactCoordinatorMessage(t *testing.T) {
	f := newInstalledAppFixture(t, protocol.AppScopeTaskRead)
	h := installedHandler(t, f, &f.installation)

	// task/list and task/search resolve their repository from repo_addr, so
	// these are whole-path authorizations with nothing stubbed behind them.
	for _, method := range []string{"task/list", "task/search"} {
		if err := signedAuthorize(t, h, signedTestKey(1), method, map[string]any{}); err != nil {
			t.Errorf("an installed app was refused %s, which task:read admits: %v", method, err)
		}
	}

	admitted, _ := protocol.AppScopeProfileMethods(protocol.AppScopeTaskRead)
	err := signedAuthorize(t, h, signedTestKey(1), "project/list", map[string]any{})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) {
		t.Fatalf("an app scoped to task:read listed projects: %v", err)
	}
	want := AppInstallationScopeExceededMessage([]protocol.AppScopeProfile{protocol.AppScopeTaskRead}, "project/list", admitted)
	if authErr.Reason != want {
		t.Fatalf("reason = %q\nwant     %q", authErr.Reason, want)
	}
	for _, method := range admitted {
		if !strings.Contains(authErr.Reason, method) {
			t.Fatalf("the refusal omits admitted method %s: %q", method, authErr.Reason)
		}
	}
	if authErr.Unresolved {
		t.Fatal("a scope-exceeding request produced an unresolved authorization")
	}
}

// A plain writer's authority is irrelevant to what an app may call: the
// profile is the ceiling, and destruction is in no v1 profile at all. This is
// the boundary the brief asks to be proven rather than assumed.
func TestNoProfileAdmitsDestructionSoNoInstallationCanDestroy(t *testing.T) {
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			switch method {
			case "task/delete", "task/purge", "task/restore", "task/unarchive":
				if method != "task/unarchive" {
					t.Fatalf("profile %q admits destructive method %s", profile, method)
				}
			}
		}
	}
	ctx := context.Background()
	f := newInstalledAppFixture(t, protocol.AppScopeTaskWrite)
	h := installedHandler(t, f, &f.installation)
	// task:write is the widest v1 profile and it still cannot destroy.
	for _, method := range []string{"task/delete", "task/purge", "task/restore"} {
		reason, err := h.admitInstalledApp(ctx, f.repository, method, &f.installation)
		if err != nil || reason == "" {
			t.Errorf("an app installed with task:write reached %s", method)
		}
	}
	// And it CAN do the ordinary writing it was installed for.
	if reason, err := h.admitInstalledApp(ctx, f.repository, "task/create", &f.installation); err != nil || reason != "" {
		t.Fatalf("an app installed with task:write could not create a task: reason=%q err=%v", reason, err)
	}
}

// Revoking the app registration renders every installation of it inert, with
// no grant touched. This is the cascade.
func TestAppRevocationRendersExistingInstallationsInert(t *testing.T) {
	f := newInstalledAppFixture(t)
	h := installedHandler(t, f, &f.installation)
	if err := signedAuthorize(t, h, signedTestKey(1), "task/list", map[string]any{}); err != nil {
		t.Fatalf("a live installation was refused: %v", err)
	}

	f.revoke(t)

	err := signedAuthorize(t, h, signedTestKey(1), "task/list", map[string]any{})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) {
		t.Fatalf("a revoked app's installation still authorized: %v", err)
	}
	if authErr.Reason != AppInstallationRevokedMessage(f.coordinate) {
		t.Fatalf("reason = %q", authErr.Reason)
	}
	// The refusal is a DECISION, not missing evidence: an operator who revoked
	// an app must not be told the answer is still pending.
	if authErr.Unresolved {
		t.Fatal("a revoked app produced an unresolved authorization")
	}
}

// An installation may only ever be worth what it was worth when consented to.
func TestInstallationIsBoundToItsPinnedRevisionAndProfile(t *testing.T) {
	f := newInstalledAppFixture(t)

	// A pin naming a revision nobody retained is unresolved, never allowed.
	unknownPin := f.installation
	unknownPin.AppEventID = strings.Repeat("7", 64)
	h := installedHandler(t, f, &unknownPin)
	err := signedAuthorize(t, h, signedTestKey(1), "task/list", map[string]any{})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("an unretained pin was not unresolved: %v", err)
	}

	// A profile the pinned revision never declared is refused, even though the
	// profile itself is a valid v1 name. The installer consented to what the
	// app declared at that revision and to nothing else.
	undeclared := f.installation
	undeclared.ScopeProfiles = []protocol.AppScopeProfile{protocol.AppScopeProjectWrite}
	h = installedHandler(t, f, &undeclared)
	err = signedAuthorize(t, h, signedTestKey(1), "project/create", map[string]any{"project_id": "p"})
	if err == nil {
		t.Fatal("an installation used a profile its pinned revision never declared")
	}

	// An app anchored in another repository is refused outright.
	foreign := f.installation
	other, coordErr := protocol.AppRegistrationCoordinate(strings.Repeat("8", 64), "30617:"+strings.Repeat("8", 64)+":other", "helpdesk")
	if coordErr != nil {
		t.Fatal(coordErr)
	}
	foreign.AppCoordinate = other
	h = installedHandler(t, f, &foreign)
	if err := signedAuthorize(t, h, signedTestKey(1), "task/list", map[string]any{}); err == nil {
		t.Fatal("an installation of an app from another repository authorized")
	}
}

// Without a projection reader the answer is unresolved: "this deployment does
// not index app registrations" and "this app is revoked" are different answers.
func TestInstallationWithoutProjectionEvidenceIsUnresolved(t *testing.T) {
	f := newInstalledAppFixture(t)
	h := installedHandler(t, f, &f.installation)
	h.Apps = nil
	err := signedAuthorize(t, h, signedTestKey(1), "task/list", map[string]any{})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("missing app evidence did not fail closed as unresolved: %v", err)
	}
}

// THE install-time half, wired to item 1's helper: a principal may hand out
// only authority it holds itself.
func TestInstallRefusesAScopeProfileWiderThanTheInstallerAuthority(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t)
	// An ADMIN whose grant is narrowed to four of task:read's five methods.
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleAdmin}
	decision.MethodScopes = []string{"app/install", "task/get", "task/graph", "task/history", "task/list"}
	decision.RootPrincipal = signedTestKey(1)
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader

	err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), f.installation, time.Unix(1_700_000_000, 0))
	if err == nil {
		t.Fatal("a method-scoped admin installed a profile wider than its own authority")
	}
	// Item 1's exact words, naming the exceeding method.
	want := ScopeExceedingMessage(protocol.AppScopeTaskRead, []string{"task/search"})
	if err.Error() != want {
		t.Fatalf("message = %q\nwant      %q", err.Error(), want)
	}

	// Widen the scope to exactly cover the profile and the same install passes.
	decision.MethodScopes = append(decision.MethodScopes, "task/search")
	h, _ = signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader
	if err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), f.installation, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatalf("an exactly covering installer was refused: %v", err)
	}
}

// The repository owner is the implicit root authority no grant can name, so it
// may install any profile.
func TestRepositoryOwnerCanInstallEveryProfile(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t)
	owner, err := protocol.RepositoryCoordinateOwner(signedTestRepository)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := signedHandler(t, &stubPermissionResolver{}, nil)
	h.Apps = f.reader
	for _, profile := range protocol.AppScopeProfiles() {
		installation := f.installation
		installation.ScopeProfiles = []protocol.AppScopeProfile{profile}
		if err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", owner, installation, time.Unix(1_700_000_000, 0)); err != nil {
			t.Fatalf("the repository owner could not install %q: %v", profile, err)
		}
	}
}

// An installed app may not install another app: an app that could would widen
// its own reach without any human consenting again.
func TestAnInstalledAppMayNotInstallAnotherApp(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t)
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleIntegrationBot}
	decision.MethodScopes = nil
	decision.AppInstallation = &f.installation
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader
	err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), f.installation, time.Unix(1_700_000_000, 0))
	if err == nil || !strings.Contains(err.Error(), "may not install another app") {
		t.Fatalf("err = %v", err)
	}
}

// Without projected grant state there is no evidence of what an installer
// holds, and an installation may not be admitted on a guess.
func TestInstallWithoutSignedEvidenceIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t)
	h := &Handler{Audit: discardAudit{}, Apps: f.reader}
	if err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), f.installation, time.Unix(1_700_000_000, 0)); err == nil {
		t.Fatal("an installation was admitted with no signed permission resolver")
	}
	// A denied resolution is refused too, naming the method that was denied.
	denied := teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied, Detail: "no grant"}
	h, _ = signedHandler(t, &stubPermissionResolver{decision: denied}, nil)
	h.Apps = f.reader
	err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), f.installation, time.Unix(1_700_000_000, 0))
	if err == nil || !strings.Contains(err.Error(), AppInstallMethod) {
		t.Fatalf("err = %v", err)
	}
}

// The workstream acceptance walk, in one test.
//
// An app installed with task:read AND comment:write calls every method both
// profiles enumerate and nothing else -- including nothing from the profiles it
// was NOT installed with, even though the same app registration declares them.
func TestInstallationWithTwoProfilesAdmitsTheirUnionAndNothingMore(t *testing.T) {
	ctx := context.Background()
	// The registration declares four profiles; the installation references two.
	f := newInstalledAppFixture(t,
		protocol.AppScopeTaskRead, protocol.AppScopeCommentWrite,
		protocol.AppScopeTaskWrite, protocol.AppScopeProjectRead)
	installation := f.installation
	installation.ScopeProfiles = []protocol.AppScopeProfile{protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead}
	h := installedHandler(t, f, &installation)

	union, err := protocol.AppScopeProfileSetMethods(installation.ScopeProfiles)
	if err != nil {
		t.Fatal(err)
	}
	if len(union) != 7 {
		t.Fatalf("task:read + comment:write should admit 7 methods, got %d: %v", len(union), union)
	}
	for _, method := range union {
		reason, err := h.admitInstalledApp(ctx, f.repository, method, &installation)
		if err != nil || reason != "" {
			t.Errorf("the installation refused %s, which its profiles admit: reason=%q err=%v", method, reason, err)
		}
	}

	// Declared by the app but NOT installed: still refused. A registration
	// stating what an app may ask for is not consent to it.
	notInstalled, err := protocol.AppScopeProfileSetMethods([]protocol.AppScopeProfile{protocol.AppScopeTaskWrite, protocol.AppScopeProjectRead})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range notInstalled {
		if contains(union, method) {
			continue
		}
		reason, err := h.admitInstalledApp(ctx, f.repository, method, &installation)
		if err != nil || reason == "" {
			t.Errorf("the installation admitted %s from a profile it was not installed with", method)
		}
	}

	// And the refusal names both installed profiles, so an integrator can see
	// what the installation actually covers.
	reason, err := h.admitInstalledApp(ctx, f.repository, "task/create", &installation)
	if err != nil {
		t.Fatal(err)
	}
	if reason != AppInstallationScopeExceededMessage(installation.ScopeProfiles, "task/create", union) {
		t.Fatalf("reason = %q", reason)
	}
	if !strings.Contains(reason, "comment:write,task:read") {
		t.Fatalf("the refusal does not name both installed profiles: %q", reason)
	}
}

// A partially covered profile set is refused whole. Installing "the part they
// were allowed to" would create an installation nobody consented to.
func TestPartiallyCoveredProfileSetIsRefusedWhole(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t, protocol.AppScopeTaskRead, protocol.AppScopeCommentWrite)
	installation := f.installation
	installation.ScopeProfiles = []protocol.AppScopeProfile{protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead}

	// A principal who holds all of comment:write and none of task:read.
	comment, _ := protocol.AppScopeProfileMethods(protocol.AppScopeCommentWrite)
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleAdmin}
	decision.MethodScopes = append([]string{AppInstallMethod}, comment...)
	decision.RootPrincipal = signedTestKey(1)
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	h.Apps = f.reader

	err := h.admitInstallAgainstInstallerAuthority(ctx, signedTestRepository, "30910:x", signedTestKey(1), installation, time.Unix(1_700_000_000, 0))
	if err == nil {
		t.Fatal("a partially covered profile set was installed")
	}
	taskRead, _ := protocol.AppScopeProfileMethods(protocol.AppScopeTaskRead)
	if err.Error() != ScopeExceedingMessage(protocol.AppScopeTaskRead, taskRead) {
		t.Fatalf("message = %q", err.Error())
	}
}

// The GraphQL API is the surface a third-party integration actually calls, so
// the installation narrowing has to bind there too.
//
// This test exists because it did not, at first: the relay command path
// enforced the profile and AuthorizeMethod did not, which would have left the
// API bounded only by the registry ceiling -- the whole profile union rather
// than the profiles this installation was consented under -- and would have
// left app revocation with nothing to cascade through on that path.
func TestInstalledAppIsNarrowedOnTheAPIAuthorizationPathToo(t *testing.T) {
	ctx := context.Background()
	f := newInstalledAppFixture(t, protocol.AppScopeTaskRead)
	h := installedHandler(t, f, &f.installation)

	authorize := func(method string, params map[string]any) error {
		_, err := h.AuthorizeMethod(ctx, MethodAuthorizationRequest{
			Method: method, Signer: signedTestKey(1), Repository: signedTestRepository,
			Params: params, CommandAt: time.Unix(1_700_000_000, 0).UTC(),
		})
		return err
	}

	if err := authorize("task/list", map[string]any{"repo_addr": signedTestRepository}); err != nil {
		t.Fatalf("an installed app was refused task/list on the API path: %v", err)
	}

	admitted, _ := protocol.AppScopeProfileMethods(protocol.AppScopeTaskRead)
	err := authorize("project/list", map[string]any{"repo_addr": signedTestRepository})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) {
		t.Fatalf("an app scoped to task:read listed projects through the API: %v", err)
	}
	want := AppInstallationScopeExceededMessage([]protocol.AppScopeProfile{protocol.AppScopeTaskRead}, "project/list", admitted)
	if authErr.Reason != want {
		t.Fatalf("reason = %q\nwant     %q", authErr.Reason, want)
	}

	// And revocation cascades on this path as well.
	f.revoke(t)
	err = authorize("task/list", map[string]any{"repo_addr": signedTestRepository})
	if !errors.As(err, &authErr) || authErr.Reason != AppInstallationRevokedMessage(f.coordinate) {
		t.Fatalf("a revoked app still authorized through the API: %v", err)
	}
}
