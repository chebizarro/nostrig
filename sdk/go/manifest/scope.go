package manifest

import (
	"fmt"
	"sort"
	"strings"
)

// Client-side scope validation.
//
// THE COORDINATOR IS THE ONLY AUTHORITY. This check exists so a call that
// cannot possibly succeed fails before it costs a signature and a round trip,
// and it is deliberately one-directional: it refuses exactly what the
// coordinator refuses, and it never admits anything. A local "yes" is not a
// decision -- it is the absence of an obvious no.
//
// The wording is shared with the coordinator rather than paraphrased. A client
// that explained the rule in its own words would eventually explain it
// differently from the authority enforcing it, and an integrator would be
// debugging two rules instead of one.

// ScopeExceededMessage is the coordinator's exact refusal wording for a method
// an installation's scope profiles do not admit.
//
// It is reproduced here rather than imported because this SDK must stay
// publishable on its own. TestScopeMessageIsByteIdenticalToTheCoordinator, in
// the service module, proves the two agree over a matrix of inputs -- so the
// duplication is checked rather than trusted.
func ScopeExceededMessage(profiles []ScopeProfile, method string, admitted []string) string {
	return fmt.Sprintf("installed app scope profiles %s do not admit %s; they admit %s",
		ScopeProfileList(profiles), method, strings.Join(admitted, ", "))
}

// ScopeProfileList renders a profile set the way the coordinator renders it.
func ScopeProfileList(profiles []ScopeProfile) string {
	out := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, string(profile))
	}
	return strings.Join(out, ",")
}

// Valid reports whether a profile is in the closed v1 vocabulary.
func (p ScopeProfile) Valid() bool {
	_, ok := scopeProfileMethods[p]
	return ok
}

// Methods returns the exact sorted method set one profile admits. The returned
// slice is a copy: a caller that mutated it would change what every later
// validation means.
func (p ScopeProfile) Methods() ([]string, bool) {
	methods, ok := scopeProfileMethods[p]
	if !ok {
		return nil, false
	}
	return append([]string(nil), methods...), true
}

// Method looks one method up in the published contract.
func Method(name string) (MethodInfo, bool) {
	info, ok := methodInfo[name]
	if !ok {
		return MethodInfo{}, false
	}
	info.AllowedRoles = append([]string(nil), info.AllowedRoles...)
	info.RequiredParams = append([]string(nil), info.RequiredParams...)
	info.OptionalParams = append([]string(nil), info.OptionalParams...)
	info.ScopeProfiles = append([]ScopeProfile(nil), info.ScopeProfiles...)
	info.GraphQLFields = append([]string(nil), info.GraphQLFields...)
	return info, true
}

// Installation is the scope an installed app presents.
//
// It is what the client validates against, and it is deliberately the caller's
// statement of what it believes it holds -- not a credential. The credential is
// the signed grant on Nostr, and the coordinator resolves it on every request.
type Installation struct {
	// Repository the installation is anchored in.
	Repository string
	// Profiles are the scope profiles the installation grant references. An
	// empty set admits nothing, which is the correct reading: an installation
	// naming no profile could describe no authority.
	Profiles []ScopeProfile
}

// AdmittedMethods returns the sorted union of every profile's methods.
func (i Installation) AdmittedMethods() ([]string, error) {
	seen := map[string]struct{}{}
	for _, profile := range i.Profiles {
		methods, ok := profile.Methods()
		if !ok {
			return nil, fmt.Errorf("scope profile %q is not one of %s",
				string(profile), strings.Join(scopeProfileNames(), ", "))
		}
		for _, method := range methods {
			seen[method] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for method := range seen {
		out = append(out, method)
	}
	sort.Strings(out)
	return out, nil
}

// Validate refuses an installation naming an unknown or empty profile set,
// before it is ever used to decide anything.
func (i Installation) Validate() error {
	if strings.TrimSpace(i.Repository) == "" {
		return fmt.Errorf("an installation must name the repository it is anchored in")
	}
	if len(i.Profiles) == 0 {
		return fmt.Errorf("an installation must reference at least one of %s",
			strings.Join(scopeProfileNames(), ", "))
	}
	for _, profile := range i.Profiles {
		if !profile.Valid() {
			return fmt.Errorf("scope profile %q is not one of %s",
				string(profile), strings.Join(scopeProfileNames(), ", "))
		}
	}
	return nil
}

// CheckMethod is the fast-fail check. It returns nil when the installation
// admits the method AND this API exposes a way to reach it.
//
// The two failures are separate types, because "your installation does not allow
// this" and "this surface does not offer this" send an integrator to different
// fixes.
func (i Installation) CheckMethod(method string) error {
	if err := i.Validate(); err != nil {
		return err
	}
	info, known := Method(method)
	if !known {
		return fmt.Errorf("method %q is not in the published v1 contract", method)
	}
	admitted, err := i.AdmittedMethods()
	if err != nil {
		return err
	}
	if !containsString(admitted, method) {
		return &ScopeError{Method: method, Profiles: i.Profiles, Admitted: admitted}
	}
	if !info.ServedByThisAPI() {
		return &UnservedMethodError{Method: method}
	}
	return nil
}

func scopeProfileNames() []string {
	out := make([]string, 0, len(scopeProfileMethods))
	for profile := range scopeProfileMethods {
		out = append(out, string(profile))
	}
	sort.Strings(out)
	return out
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// ServedByThisAPI reports whether the v1 GraphQL surface offers any way to
// reach this method.
//
// The rule is derived from the published manifest and nothing else: a mutation
// is reachable through prepareMutation/submitSignedMutation whatever its name,
// and everything else is reachable only through a root Query field. A method
// that is neither is one an installation can admit and this API cannot serve.
//
// Note that the manifest's Read flag is NOT the test. It means "in the
// coordinator's projected read catalog", which is a different question: being
// answerable by the coordinator and being reachable through this API are two
// separate facts, and only the second one decides whether sending a request is
// worth a signature. Deriving this from the Read flag was the first cut and was
// wrong; it is derived from the published fields instead.
func (m MethodInfo) ServedByThisAPI() bool {
	return m.Mutation != "" || len(m.GraphQLFields) != 0
}
