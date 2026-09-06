package apiecosystem

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// installedProfiles is the pair this walk installs. It is deliberately one read
// profile and one write profile: a walk that installed only reads could not
// tell a scope ceiling from a read-only service.
var installedProfiles = []protocol.AppScopeProfile{
	protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead,
}

// declaredProfiles is what the APP asks for. It is deliberately wider than what
// gets installed, so the walk proves that a registration declaring a profile is
// not consent to it.
var declaredProfiles = []protocol.AppScopeProfile{
	protocol.AppScopeCommentWrite, protocol.AppScopeProjectRead,
	protocol.AppScopeTaskRead, protocol.AppScopeTaskWrite,
}

func (f *fixture) walkToInstalled(t *testing.T) string {
	t.Helper()
	f.publishOrigins()
	f.registerApp(declaredProfiles...)
	f.publishTeam()
	return f.installApp(f.at.Add(30*time.Minute), installedProfiles...)
}

// THE Phase 3 criterion, proven against the real coordinator seam.
//
// An installed app is admitted for EXACTLY the methods its referenced profiles
// enumerate -- counted, not sampled -- and refused for every other method the
// registry serves, each with the coordinator's own exact wording.
func TestInstalledAppIsAdmittedForExactlyItsProfileMethods(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)

	admitted, err := protocol.AppScopeProfileSetMethods(installedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	if len(admitted) != 7 {
		t.Fatalf("task:read + comment:write should enumerate 7 methods, the contract says %d: %v", len(admitted), admitted)
	}

	// Every method in the installed set is admitted. The count is asserted so a
	// silently shrinking profile cannot pass by admitting fewer.
	accepted := 0
	for _, method := range admitted {
		if err := f.authorize(method); err != nil {
			t.Errorf("the installed app was refused %s, which its profiles admit: %v", method, err)
			continue
		}
		accepted++
	}
	if accepted != len(admitted) {
		t.Fatalf("the installation admitted %d of its %d declared methods", accepted, len(admitted))
	}

	// Every OTHER registry method is refused. Not one exception, across the
	// whole registry.
	refused, checked, reachedGate := 0, 0, 0
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if containsString(admitted, descriptor.Name) {
			continue
		}
		checked++
		err := f.authorize(descriptor.Name)
		if err == nil {
			t.Errorf("the installed app called %s, which no installed profile admits", descriptor.Name)
			continue
		}
		refused++

		// Some methods refuse EARLIER than the app gate, because this walk does
		// not supply the signed entity their own parameter contract requires --
		// a project mutation wants a signed project event, for instance. That
		// is a fail-closed refusal too, and demanding a specific reason from a
		// request that never reached the gate would be asserting something
		// untrue. So the reason is asserted for exactly the requests that got
		// there, and "got there" is decided by the refusal NOT being the
		// pre-authorization one.
		var authErr *taskfabric.AuthorizationError
		if !errors.As(err, &authErr) {
			t.Errorf("%s refused with a non-authorization error: %v", descriptor.Name, err)
			continue
		}
		if authErr.Reason == "repo_unresolved" {
			continue
		}
		reachedGate++
		if !inAnyProfile(descriptor.Name) {
			// A method no v1 profile admits may refuse on the registry role
			// ceiling instead: integration-bot is listed by exactly the profile
			// union, so such a method is denied before the app gate is asked.
			// Both are correct.
			continue
		}
		want := taskfabric.AppInstallationScopeExceededMessage(installedProfiles, descriptor.Name, admitted)
		if authErr.Reason != want {
			t.Errorf("%s refused with %q\n  want the exact scope message %q", descriptor.Name, authErr.Reason, want)
		}
	}
	if checked == 0 || refused != checked {
		t.Fatalf("checked %d out-of-profile methods and refused %d", checked, refused)
	}
	// The gate must actually have been exercised, or a walk in which every
	// request failed early would pass this trivially.
	if reachedGate < checked/2 {
		t.Fatalf("only %d of %d out-of-profile methods reached the authorization gate", reachedGate, checked)
	}
	t.Logf("criterion: %d admitted, %d refused (%d reaching the authorization gate), of %d registry methods",
		accepted, refused, reachedGate, len(taskfabric.MethodDescriptors()))
}

// A profile the app DECLARED but the installation did not reference is refused.
// A registration is what an app may ask for; consent is what it was given.
func TestDeclaringAProfileIsNotConsentToIt(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)

	installed, err := protocol.AppScopeProfileSetMethods(installedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []protocol.AppScopeProfile{protocol.AppScopeTaskWrite, protocol.AppScopeProjectRead} {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			if containsString(installed, method) {
				continue
			}
			err := f.authorize(method)
			var authErr *taskfabric.AuthorizationError
			if !errors.As(err, &authErr) {
				t.Fatalf("declared-but-uninstalled %s was admitted: %v", method, err)
			}
			want := taskfabric.AppInstallationScopeExceededMessage(installedProfiles, method, installed)
			if authErr.Reason != want {
				t.Errorf("%s refused with %q\n  want %q", method, authErr.Reason, want)
			}
		}
	}
}

// Rotation is revoke plus a new install, and there is no refresh surface. The
// old grant must be inert the moment it is revoked, and the new one must admit.
func TestRotatingAnInstallationRetiresTheOldGrantAndAdmitsTheNew(t *testing.T) {
	f := newFixture(t)
	first := f.walkToInstalled(t)

	if err := f.authorize("task/list"); err != nil {
		t.Fatalf("the first installation was refused: %v", err)
	}

	// Revoke through the ordinary grant path.
	f.revokeInstallation(first, f.at.Add(40*time.Minute))
	if err := f.authorize("task/list"); err == nil {
		t.Fatal("a revoked installation still authorized")
	}

	// Install again. The new grant is a new authorization, and it admits.
	second := f.installApp(f.at.Add(50*time.Minute), installedProfiles...)
	if second == first {
		t.Fatal("rotation produced the same grant identity")
	}
	if err := f.authorize("task/list"); err != nil {
		t.Fatalf("the rotated installation was refused: %v", err)
	}
	// And the rotation did not widen anything: the ceiling is still the same set.
	if err := f.authorize("task/create"); err == nil {
		t.Fatal("rotation widened the installation")
	}
}

// Revoking the APP renders every installation of it inert, with no grant
// touched. This is the cascade, proven from signed state.
func TestAppRevocationRendersTheInstallationInert(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)
	if err := f.authorize("task/list"); err != nil {
		t.Fatalf("a live installation was refused: %v", err)
	}

	f.revokeApp()

	err := f.authorize("task/list")
	var authErr *taskfabric.AuthorizationError
	if !errors.As(err, &authErr) {
		t.Fatalf("a revoked app's installation still authorized: %v", err)
	}
	want := taskfabric.AppInstallationRevokedMessage(f.appCoordinate)
	if authErr.Reason != want {
		t.Fatalf("reason = %q\nwant     %q", authErr.Reason, want)
	}
	// It is a DECISION, not missing evidence: an operator who revoked an app
	// must not be told the answer is still pending.
	if authErr.Unresolved {
		t.Fatal("a revoked app produced an unresolved authorization")
	}
	// The grant itself was never touched -- the cascade is entirely in the app
	// projection.
	if f.grantEventID == "" {
		t.Fatal("the walk published no installation grant")
	}
}

// Restart safety: a second reader, given only the signed events, reaches the
// same authorization answers. Nothing in this chain lives in memory.
func TestASecondReaderReachesTheSameAnswersFromSignedEventsAlone(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)

	admitted, err := protocol.AppScopeProfileSetMethods(installedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]bool{}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		before[descriptor.Name] = f.authorize(descriptor.Name) == nil
	}

	// A fresh store, a fresh indexer, a fresh resolver, a fresh handler -- and
	// the same signed events in the same order.
	replay := newFixture(t)
	replay.appCoordinate, replay.appEventID = f.appCoordinate, f.appEventID
	replay.grantEventID = f.grantEventID
	for _, event := range f.published {
		replay.ingest(event)
	}

	divergences := 0
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if got := replay.authorize(descriptor.Name) == nil; got != before[descriptor.Name] {
			t.Errorf("%s: original admitted=%v, replay admitted=%v", descriptor.Name, before[descriptor.Name], got)
			divergences++
		}
	}
	if divergences != 0 {
		t.Fatalf("%d methods answered differently after a restart", divergences)
	}
	// The replay must actually have admitted something, or an all-denying
	// reader would pass this trivially.
	admittedAfterReplay := 0
	for _, method := range admitted {
		if replay.authorize(method) == nil {
			admittedAfterReplay++
		}
	}
	if admittedAfterReplay != len(admitted) {
		t.Fatalf("after replay the installation admits %d of %d methods", admittedAfterReplay, len(admitted))
	}
}

// A rebuild from retained history reaches the same projection, which is what
// makes the answers above reproducible rather than incidental.
func TestRebuildPreservesTheInstallationAndTheAppProjection(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)

	admitted, err := protocol.AppScopeProfileSetMethods(installedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range admitted {
		if err := f.authorize(method); err != nil {
			t.Fatalf("pre-rebuild refusal of %s: %v", method, err)
		}
	}
	result, err := f.indexer.RebuildRepository(f.ctx, f.repository, rebuildFullHistory())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}
	for _, method := range admitted {
		if err := f.authorize(method); err != nil {
			t.Fatalf("post-rebuild refusal of %s: %v", method, err)
		}
	}
	if err := f.authorize("task/create"); err == nil {
		t.Fatal("a rebuild widened the installation")
	}
}

func inAnyProfile(method string) bool {
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		if containsString(methods, method) {
			return true
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	index := sort.SearchStrings(values, want)
	if index < len(values) && values[index] == want {
		return true
	}
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func profileNames(profiles []protocol.AppScopeProfile) string {
	out := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, string(profile))
	}
	return strings.Join(out, ",")
}
