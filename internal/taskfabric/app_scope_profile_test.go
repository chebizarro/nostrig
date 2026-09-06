package taskfabric

import (
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The class-level rule for the frozen profile table: every method a v1 scope
// profile names must be a canonical registry method identity.
//
// The rule exists because internal/protocol cannot import the registry, so the
// table is a list of strings that compiles whatever it says. A profile naming a
// method nobody serves would admit nothing while a consent screen said it
// admitted something, and a profile naming an ALIAS would be a second spelling
// of a capability — exactly the drift ValidateGrantMethodScopes refuses for
// grant method scopes.
func TestEveryScopeProfileMethodIsACanonicalRegistryMethod(t *testing.T) {
	for _, profile := range protocol.AppScopeProfiles() {
		methods, ok := protocol.AppScopeProfileMethods(profile)
		if !ok || len(methods) == 0 {
			t.Fatalf("profile %q admits nothing", profile)
		}
		if err := ValidateGrantMethodScopes(methods); err != nil {
			t.Errorf("profile %q: %v", profile, err)
		}
		for _, method := range methods {
			descriptor, ok := methodDescriptor(method)
			if !ok {
				t.Errorf("profile %q names unregistered method %q", profile, method)
				continue
			}
			if descriptor.Name != method {
				t.Errorf("profile %q names %q, which is an alias of %q", profile, method, descriptor.Name)
			}
		}
	}
}

// The converse direction: no method appears in two profiles, so a consent
// screen that lists two profiles is not silently listing one capability twice,
// and revoking one profile cannot leave the same method admitted by another.
func TestScopeProfilesPartitionTheMethodsTheyName(t *testing.T) {
	owner := map[string]protocol.AppScopeProfile{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			if previous, duplicate := owner[method]; duplicate {
				t.Errorf("method %s appears in both %q and %q", method, previous, profile)
			}
			owner[method] = profile
		}
	}
}

// No v1 profile may admit a mutation the registry refuses to queue offline for
// destructive reasons; more precisely, no profile may admit a method outside
// the task, project, initiative, roadmap, inbox, and notify-prefs surfaces the
// v1 vocabulary describes. A profile that quietly reached grant/issue would let
// an app mint authority.
func TestNoScopeProfileReachesAuthorityAdministration(t *testing.T) {
	forbidden := []string{"grant/", "identity/", "org/", "team/", "workflow/publish", "app/"}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			for _, prefix := range forbidden {
				if strings.HasPrefix(method, prefix) {
					t.Errorf("profile %q admits administrative method %s", profile, method)
				}
			}
		}
	}
}

func adminAuthority() GrantingAuthority {
	return GrantingAuthority{
		Principal: strings.Repeat("a", 64), Repository: "30617:" + strings.Repeat("a", 64) + ":manifest",
		Roles: []protocol.GrantRole{protocol.GrantRoleAdmin},
	}
}

// THE Phase 3 criterion, in its narrowest form: a principal may hand out only
// authority it holds itself.
func TestScopeProfileWiderThanTheGrantingAuthorityIsRefusedByName(t *testing.T) {
	// A read-only principal holds nothing that writes.
	reader := GrantingAuthority{
		Principal: strings.Repeat("b", 64), Repository: adminAuthority().Repository,
		Roles: []protocol.GrantRole{protocol.GrantRoleReadOnly},
	}
	admission, err := AdmitScopeProfile(protocol.AppScopeTaskRead, reader)
	if err != nil || !admission.Admitted {
		t.Fatalf("a read-only principal could not delegate task:read: %+v err=%v", admission, err)
	}
	if admission.Message != "" || len(admission.ExceedingMethods) != 0 {
		t.Fatalf("an admitted profile carried a refusal: %+v", admission)
	}

	admission, err = AdmitScopeProfile(protocol.AppScopeTaskWrite, reader)
	if err != nil {
		t.Fatal(err)
	}
	if admission.Admitted {
		t.Fatal("a read-only principal delegated task:write")
	}
	// The refusal names the exceeding methods exactly, sorted, and nothing
	// else: an operator has to be able to see which capability is missing.
	want, _ := protocol.AppScopeProfileMethods(protocol.AppScopeTaskWrite)
	sort.Strings(want)
	if strings.Join(admission.ExceedingMethods, ",") != strings.Join(want, ",") {
		t.Fatalf("exceeding methods = %v", admission.ExceedingMethods)
	}
	if admission.Message != ScopeExceedingMessage(protocol.AppScopeTaskWrite, want) {
		t.Fatalf("message = %q", admission.Message)
	}
	for _, method := range want {
		if !strings.Contains(admission.Message, method) {
			t.Fatalf("message omits %s: %q", method, admission.Message)
		}
	}
}

// A grant narrowed by method scope is narrower than its roles, and the profile
// check has to see the narrowing. This is the case that made the criterion
// worth a helper: the roles say "admin", so a role-only check would admit
// everything.
func TestMethodScopedAuthorityCannotDelegateBeyondItsScopes(t *testing.T) {
	authority := adminAuthority()
	authority.MethodScopes = []string{"task/get", "task/graph", "task/history", "task/list"}
	admission, err := AdmitScopeProfile(protocol.AppScopeTaskRead, authority)
	if err != nil {
		t.Fatal(err)
	}
	if admission.Admitted {
		t.Fatal("a method-scoped admin delegated a profile wider than its scopes")
	}
	if strings.Join(admission.ExceedingMethods, ",") != "task/search" {
		t.Fatalf("exceeding = %v", admission.ExceedingMethods)
	}
	// Widen the scope to exactly the profile and it is admitted — the ceiling
	// is the scopes, not the roles.
	authority.MethodScopes = append(authority.MethodScopes, "task/search")
	admission, err = AdmitScopeProfile(protocol.AppScopeTaskRead, authority)
	if err != nil || !admission.Admitted {
		t.Fatalf("an exactly covering scope set was refused: %+v err=%v", admission, err)
	}
}

func TestRepositoryOwnerAndUnscopedRolesDelegateWithinTheirRoles(t *testing.T) {
	owner := GrantingAuthority{Principal: strings.Repeat("a", 64), Repository: adminAuthority().Repository, RepositoryOwner: true}
	for _, profile := range protocol.AppScopeProfiles() {
		admission, err := AdmitScopeProfile(profile, owner)
		if err != nil || !admission.Admitted {
			t.Fatalf("the repository owner could not delegate %q: %+v err=%v", profile, admission, err)
		}
	}
	// An unscoped admin grant is bounded by its roles, not by nothing.
	admin := adminAuthority()
	for _, profile := range protocol.AppScopeProfiles() {
		if _, err := AdmitScopeProfile(profile, admin); err != nil {
			t.Fatalf("admin %q: %v", profile, err)
		}
	}
	// A principal with no roles at all delegates nothing.
	nobody := GrantingAuthority{Principal: strings.Repeat("c", 64), Repository: admin.Repository}
	for _, profile := range protocol.AppScopeProfiles() {
		admission, err := AdmitScopeProfile(profile, nobody)
		if err != nil {
			t.Fatal(err)
		}
		if admission.Admitted {
			t.Fatalf("a principal holding no grant delegated %q", profile)
		}
	}
}

func TestUnknownProfileIsRefusedWithTheAcceptedNamesListed(t *testing.T) {
	_, err := AdmitScopeProfile("task:admin", adminAuthority())
	if err == nil {
		t.Fatal("an unknown profile was admitted")
	}
	for _, name := range protocol.AppScopeProfileNames() {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("refusal omits %s: %v", name, err)
		}
	}
	if _, err := AdmitScopeProfiles(nil, adminAuthority()); err == nil {
		t.Fatal("an installation referencing no profile was admitted")
	}
}

func TestAdmitScopeProfilesReportsEveryVerdictAndTheFirstRefusal(t *testing.T) {
	reader := GrantingAuthority{Principal: strings.Repeat("b", 64), Repository: adminAuthority().Repository,
		Roles: []protocol.GrantRole{protocol.GrantRoleReadOnly}}
	admissions, err := AdmitScopeProfiles([]protocol.AppScopeProfile{protocol.AppScopeTaskRead, protocol.AppScopeTaskWrite, protocol.AppScopeCommentWrite}, reader)
	if err == nil {
		t.Fatal("a set containing a scope-exceeding profile was admitted")
	}
	if len(admissions) != 3 {
		t.Fatalf("verdicts = %d; a caller must see every profile, not only the first refusal", len(admissions))
	}
	if !admissions[0].Admitted || admissions[1].Admitted || admissions[2].Admitted {
		t.Fatalf("verdicts = %+v", admissions)
	}
	if err.Error() != admissions[1].Message {
		t.Fatalf("the reported refusal is not the first one: %v", err)
	}
}

func TestGrantingAuthorityIsReadFromAResolverDecision(t *testing.T) {
	decision := teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: strings.Repeat("d", 64),
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleWorker}, MethodScopes: []string{"task/get"},
	}
	authority := GrantingAuthorityFromDecision("30617:"+strings.Repeat("a", 64)+":manifest", decision, false)
	if authority.Principal != decision.RootPrincipal || len(authority.Roles) != 1 || len(authority.MethodScopes) != 1 {
		t.Fatalf("authority = %+v", authority)
	}
	// The copy is defensive: mutating the decision after the fact must not
	// change a ceiling already taken.
	decision.MethodScopes[0] = "task/purge"
	if authority.MethodScopes[0] != "task/get" {
		t.Fatal("the granting authority aliased the resolver decision")
	}
	if !authority.AdmitsMethod("task/get") || authority.AdmitsMethod("task/purge") || authority.AdmitsMethod("task/does-not-exist") {
		t.Fatal("method admission does not follow the scopes")
	}
}
