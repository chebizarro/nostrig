package taskfabric

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// This file owns the Phase 3 acceptance criterion "API applications cannot
// exceed their referenced grant scopes."
//
// The criterion is a statement about DELEGATION, and delegation has exactly one
// safe rule: a principal may hand out only authority it holds itself. An
// installation grant references a scope profile by name, the profile names an
// exact method set, and this helper answers one question about that set —
// is every method in it something the granting principal could call?
//
// It is deliberately a pure function of (authority, profile) with no store
// access and no clock. The grant path (workstream item 2) calls it before a
// grant is prepared; nothing here publishes, signs, or reads state, so the same
// inputs always produce the same verdict and the same words.

// GrantingAuthority is the granting principal's own effective authority, as
// projected from signed grant state. It is the ceiling, never the request.
//
// MethodScopes empty means "not narrowed by method", which is exactly what an
// unscoped grant means everywhere else in the registry — it does NOT mean "no
// methods". RepositoryOwner is the implicit root authority a repository
// coordinate confers on its own owner, which no signed grant can name.
type GrantingAuthority struct {
	Principal       string
	Repository      string
	RepositoryOwner bool
	Roles           []protocol.GrantRole
	MethodScopes    []string
}

// GrantingAuthorityFromDecision reads a resolver decision into the ceiling
// form. The caller states separately whether this principal is the repository
// owner, because owner-ness is derived from the repository coordinate rather
// than from any grant.
func GrantingAuthorityFromDecision(repository string, decision teampolicy.PermissionDecision, repositoryOwner bool) GrantingAuthority {
	return GrantingAuthority{
		Principal: decision.RootPrincipal, Repository: repository, RepositoryOwner: repositoryOwner,
		Roles:        append([]protocol.GrantRole(nil), decision.EffectiveRoles...),
		MethodScopes: append([]string(nil), decision.MethodScopes...),
	}
}

// AdmitsMethod reports whether this authority could itself call one canonical
// registry method.
//
// Three gates, all of which must pass, and every one of them fails closed:
// the method must be registered under its canonical name, one of the
// authority's service roles must be allowed to call it, and — when the grant
// narrows by method at all — the method must be named in that narrowing.
func (a GrantingAuthority) AdmitsMethod(method string) bool {
	method = strings.TrimSpace(method)
	if !CanonicalMethodName(method) {
		// A profile naming a method the registry does not serve admits nothing
		// and must never be treated as harmless.
		return false
	}
	if a.RepositoryOwner {
		return true
	}
	if _, ok := allowedRole(ServiceRolesForGrantRoles(a.Roles), method); !ok {
		return false
	}
	scopes := cleanStrings(a.MethodScopes)
	if len(scopes) == 0 {
		return true
	}
	return contains(scopes, method)
}

// ScopeProfileAdmission is the verdict for one referenced profile.
type ScopeProfileAdmission struct {
	Profile protocol.AppScopeProfile `json:"profile"`
	// Admitted is true only when EVERY method the profile admits is one the
	// granting principal could call. A partially covered profile is refused
	// whole: narrowing it silently would grant an app a scope nobody named.
	Admitted bool `json:"admitted"`
	// Methods is the profile's exact method set, and ExceedingMethods the
	// sorted subset the granting principal may not call.
	Methods          []string `json:"methods,omitempty"`
	ExceedingMethods []string `json:"exceeding_methods,omitempty"`
	// Message is empty on admission and the exact refusal words otherwise.
	Message string `json:"message,omitempty"`
}

// ScopeExceedingMessage is the exact refusal wording, in one place so the
// grant path, the CLI, and the tests cannot spell it three ways.
func ScopeExceedingMessage(profile protocol.AppScopeProfile, exceeding []string) string {
	return fmt.Sprintf("scope profile %q exceeds the granting principal's own authority: the granting principal may not call %s",
		string(profile), strings.Join(exceeding, ", "))
}

// AdmitScopeProfile decides one referenced profile against a granting
// principal's own authority.
//
// An unknown profile name is refused by name with the whole accepted
// vocabulary listed, because a caller told only that their profile was invalid
// cannot tell a typo from a version skew.
func AdmitScopeProfile(profile protocol.AppScopeProfile, authority GrantingAuthority) (ScopeProfileAdmission, error) {
	methods, ok := protocol.AppScopeProfileMethods(profile)
	if !ok {
		return ScopeProfileAdmission{Profile: profile}, fmt.Errorf("scope profile %q is not one of %s",
			string(profile), strings.Join(protocol.AppScopeProfileNames(), ", "))
	}
	admission := ScopeProfileAdmission{Profile: profile, Methods: methods, Admitted: true}
	for _, method := range methods {
		if !authority.AdmitsMethod(method) {
			admission.ExceedingMethods = append(admission.ExceedingMethods, method)
		}
	}
	if len(admission.ExceedingMethods) > 0 {
		sort.Strings(admission.ExceedingMethods)
		admission.Admitted = false
		admission.Message = ScopeExceedingMessage(profile, admission.ExceedingMethods)
	}
	return admission, nil
}

// AdmitScopeProfiles decides every referenced profile and reports the first
// refusal as the error, with each profile's verdict returned alongside so a
// caller can show a complete consent decision rather than one line of it.
//
// Referencing no profile at all is refused: an installation that names no scope
// is an installation whose authority nobody could describe.
func AdmitScopeProfiles(profiles []protocol.AppScopeProfile, authority GrantingAuthority) ([]ScopeProfileAdmission, error) {
	if len(profiles) == 0 {
		return nil, fmt.Errorf("an installation must reference at least one of %s", strings.Join(protocol.AppScopeProfileNames(), ", "))
	}
	admissions := make([]ScopeProfileAdmission, 0, len(profiles))
	var refusal error
	for _, profile := range profiles {
		admission, err := AdmitScopeProfile(profile, authority)
		if err != nil {
			return admissions, err
		}
		admissions = append(admissions, admission)
		if !admission.Admitted && refusal == nil {
			refusal = fmt.Errorf("%s", admission.Message)
		}
	}
	return admissions, refusal
}

// appProfileUnionRoles widens exactly the descriptors named by the frozen v1
// scope-profile table to admit RoleIntegrationBot, and nothing else.
//
// It is DERIVED rather than hand-listed on each descriptor, and that is a
// deliberate departure from the registry's usual explicitness. The property
// that matters here is an equality -- the set of methods an installed app may
// ever reach IS the union of the v1 profiles -- and an equality maintained by
// two hand-edited lists is an equality that eventually is not one. The
// derivation source is itself explicit and frozen: extending it requires a new
// schema name, not an edit. TestIntegrationBotCeilingIsExactlyTheProfileUnion
// states the property in both directions anyway.
func init() {
	union := map[string]struct{}{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			union[method] = struct{}{}
		}
	}
	for index := range methodRegistry {
		if _, ok := union[methodRegistry[index].Name]; !ok {
			continue
		}
		roles := append([]Role(nil), methodRegistry[index].AllowedRoles...)
		if !containsRole(roles, RoleIntegrationBot) {
			roles = append(roles, RoleIntegrationBot)
		}
		methodRegistry[index].AllowedRoles = roles
	}
}

// withoutRole removes one service role from an authority. It exists so a
// narrowing reads as a narrowing at the call site rather than as a filter
// somebody has to check the direction of.
func withoutRole(roles []Role, drop Role) []Role {
	out := make([]Role, 0, len(roles))
	for _, role := range roles {
		if role != drop {
			out = append(out, role)
		}
	}
	return out
}
