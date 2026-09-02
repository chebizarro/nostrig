package taskfabric

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// SignedPermissionResolver is the on-Nostr authority source. It is an interface
// so the service depends on the decision, not on how the projection is read.
type SignedPermissionResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
	EvidenceStatus(context.Context, string) (teampolicy.EvidenceStatus, error)
}

// effectiveAuthority is the positive authority one request resolved to, before
// any local narrowing. In legacy mode it comes from the static caller policy;
// in signed mode it comes from the grant chain. Nothing else may produce one.
type effectiveAuthority struct {
	mode AuthorizationMode
	// caller is the key that signed the command. In signed mode it may be a
	// delegated device key.
	caller string
	// rootPrincipal is the grant chain's root. In legacy mode it equals caller.
	rootPrincipal string
	// delegatedKey is set only when a device key signed for its principal.
	delegatedKey string
	roles        []Role
	repositories []string
	methods      []string
	// projects are the exact project coordinates a grant is scoped to. An
	// empty list is repository-wide project authority, which is the existing
	// meaning of an empty scope list everywhere else; a non-empty list is an
	// exact-coordinate restriction and never a filter to apply after the fact.
	projects []string
	// workerIdentity and reviewerIdentity are ceilings the authority itself
	// carries; a request asserting a different identity is refused.
	workerIdentity   string
	reviewerIdentity string
	grantID          string
	chainDigest      string
	policyRevision   string
	generation       string
	signedRoles      []protocol.GrantRole
}

// callerPolicy renders the authority as the shape the existing field and
// close-policy checks already consume, so signed mode reuses those rules rather
// than growing a parallel copy of them.
func (a effectiveAuthority) callerPolicy() CallerPolicy {
	return CallerPolicy{
		Roles: append([]Role(nil), a.roles...), Repositories: append([]string(nil), a.repositories...),
		Methods: append([]string(nil), a.methods...), WorkerID: a.workerIdentity,
	}
}

// unresolvedAuthorityError reports that evidence was insufficient to decide.
// It is deliberately distinct from a denial: a caller must be able to retry an
// unresolved request without concluding it was refused.
type unresolvedAuthorityError struct {
	reason indexstore.ReasonCode
	detail string
}

func (e *unresolvedAuthorityError) Error() string {
	if e.detail == "" {
		return string(e.reason)
	}
	return string(e.reason) + ": " + e.detail
}

// resolveSignedAuthority asks the on-Nostr resolver what the command signer may
// do. It never consults the legacy ACL, and an unresolved answer never becomes
// an allow or a fallback.
func (h *Handler) resolveSignedAuthority(ctx context.Context, caller, repository, method string, commandAt int64, request signedIdentityAssertions) (effectiveAuthority, error) {
	if h == nil || h.SignedPermissions == nil {
		return effectiveAuthority{}, &unresolvedAuthorityError{
			reason: indexstore.ReasonProjectionUnavailable,
			detail: "signed-grant resolver is not configured",
		}
	}
	if len(h.SignedRepositories) != 0 && !contains(cleanStrings(h.SignedRepositories), repository) {
		return effectiveAuthority{}, fmt.Errorf("repository is not configured for signed-grant authorization")
	}
	descriptor, ok := methodDescriptor(method)
	if !ok {
		return effectiveAuthority{}, fmt.Errorf("unsupported method %q", method)
	}
	decision, err := h.SignedPermissions.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: repository, Signer: strings.ToLower(strings.TrimSpace(caller)), CommandAt: commandAt,
		// The canonical descriptor name is asked for, never the alias the
		// caller happened to use, so a scope written against one spelling
		// cannot be evaded by sending the other.
		Method: descriptor.Name,
		// The resource context is asked for too, so a grant scoped to one team
		// or one project is resolved against the resource actually named
		// rather than against the repository as a whole.
		Team:           request.team,
		Project:        request.project,
		WorkerIdentity: request.workerIdentity, ReviewerIdentity: request.reviewerIdentity,
	})
	if err != nil {
		return effectiveAuthority{}, &unresolvedAuthorityError{reason: indexstore.ReasonProjectionUnavailable, detail: err.Error()}
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		return effectiveAuthority{}, fmt.Errorf("signed grants deny this request: %s", decision.Reason)
	default:
		return effectiveAuthority{}, &unresolvedAuthorityError{reason: decision.Reason, detail: decision.Detail}
	}

	authority := effectiveAuthority{
		mode: AuthorizationModeSignedGrants, caller: strings.ToLower(strings.TrimSpace(caller)),
		rootPrincipal: decision.RootPrincipal, roles: ServiceRolesForGrantRoles(decision.EffectiveRoles),
		repositories: decision.RepositoryScopes, methods: decision.MethodScopes,
		projects:       append([]string(nil), decision.ProjectScopes...),
		workerIdentity: decision.WorkerIdentity, reviewerIdentity: decision.ReviewerIdentity,
		grantID: decision.GrantID, policyRevision: decision.PolicyRevision, generation: decision.Generation,
		signedRoles: decision.EffectiveRoles, chainDigest: chainEvidenceDigest(decision.ChainEventIDs),
	}
	if authority.rootPrincipal != authority.caller {
		// Possession of a device key is not authority. The resolver already
		// proved an unexpired grant certifies it; recording it separately keeps
		// the audit able to name both identities.
		authority.delegatedKey = authority.caller
	}
	if len(authority.roles) == 0 {
		return effectiveAuthority{}, fmt.Errorf("signed grants confer no service role for this request")
	}
	if reason := authority.narrowProjectScope(descriptor, request.project); reason != "" {
		return effectiveAuthority{}, fmt.Errorf("signed grants deny this request: %s", reason)
	}
	return authority, nil
}

// narrowProjectScope refuses a request the grant's project scopes do not cover.
//
// Two rules, and they differ on purpose. A command naming an exact project is
// covered when that coordinate is in the scope list, or when the list is empty
// and therefore repository-wide. A command that names no project -- creating
// one, or listing and ordering all of them -- requires repository-wide
// authority outright: filtering a listing after disclosure would still have
// disclosed which projects exist, and a create cannot be covered by a scope
// naming a project that does not exist yet.
func (a effectiveAuthority) narrowProjectScope(descriptor MethodDescriptor, project string) string {
	if descriptor.Resource != ResourceProject {
		return ""
	}
	if len(a.projects) == 0 {
		return ""
	}
	if strings.TrimSpace(project) == "" {
		return "project_scope_requires_repository_authority"
	}
	if !contains(cleanStrings(a.projects), strings.TrimSpace(project)) {
		return "project_scope_denied"
	}
	return ""
}

// signedIdentityAssertions are the worker and reviewer identities a request
// claims, so the resolver can refuse a claim the grant does not support.
type signedIdentityAssertions struct {
	workerIdentity   string
	reviewerIdentity string
	// team and project are the resource context resolved from the request, not
	// asserted by the caller: both are derived from parameters the repository
	// resolution already proved belong to this repository.
	team    string
	project string
}

func chainEvidenceDigest(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	sorted := append([]string(nil), chain...)
	sort.Strings(sorted)
	return indexstore.DigestBytes([]byte(strings.Join(sorted, "\n")))
}

// narrowByOverlay intersects local policy with resolved authority.
//
// Every branch here can only remove capability. There is deliberately no path
// that adds a role, repository, method, or identity, because the whole point of
// the overlay is that a local file cannot restore what signed state withheld.
func narrowByOverlay(overlay *LocalAuthorizationOverlay, authority effectiveAuthority, repository, method string, fields []string) (effectiveAuthority, string) {
	if overlay == nil {
		return authority, ""
	}
	restriction, explicit := overlay.Restriction(authority.rootPrincipal)
	if !explicit {
		if overlay.Default == OverlayDefaultDeny {
			return authority, "overlay_default_deny"
		}
		return authority, ""
	}
	if restriction.Deny {
		return authority, "overlay_principal_denied"
	}
	if restriction.Roles != nil {
		ceiling := map[Role]struct{}{}
		for _, role := range restriction.Roles {
			if mapped, ok := OverlayRoleCeiling(role); ok && mapped != "" {
				ceiling[mapped] = struct{}{}
			}
		}
		kept := make([]Role, 0, len(authority.roles))
		for _, role := range authority.roles {
			if _, ok := ceiling[role]; ok {
				kept = append(kept, role)
			}
		}
		if len(kept) == 0 {
			return authority, "overlay_role_denied"
		}
		authority.roles = kept
	}
	if restriction.Repositories != nil && !contains(cleanStrings(restriction.Repositories), repository) {
		return authority, "overlay_repo_denied"
	}
	if restriction.Methods != nil {
		descriptor, _ := methodDescriptor(method)
		allowed := cleanStrings(restriction.Methods)
		if !contains(allowed, descriptor.Name) && !contains(allowed, method) {
			return authority, "overlay_method_denied"
		}
	}
	if restriction.DeniedFields != nil {
		denied := cleanStrings(restriction.DeniedFields)
		for _, field := range fields {
			if contains(denied, field) {
				return authority, "overlay_field_denied"
			}
		}
	}
	if restriction.WorkerIdentities != nil {
		if authority.workerIdentity == "" || !contains(cleanStrings(restriction.WorkerIdentities), authority.workerIdentity) {
			return authority, "overlay_worker_identity_denied"
		}
	}
	if restriction.ReviewerIdentities != nil {
		if authority.reviewerIdentity == "" || !contains(cleanStrings(restriction.ReviewerIdentities), authority.reviewerIdentity) {
			return authority, "overlay_reviewer_identity_denied"
		}
	}
	return authority, ""
}

// SignedAuthorizationReadiness reports whether every configured repository has
// complete team-policy evidence. Readiness never changes the operating mode: a
// degraded service refuses with unresolved rather than reverting to legacy
// authority.
type SignedAuthorizationReadiness struct {
	Mode         AuthorizationMode             `json:"mode"`
	Ready        bool                          `json:"ready"`
	Repositories []RepositoryEvidenceReadiness `json:"repositories"`
}

// RepositoryEvidenceReadiness is per-repository evidence, with counts only. It
// never carries a grant payload, a delegated key, ciphertext, or a secret.
type RepositoryEvidenceReadiness struct {
	Repository    string                `json:"repository"`
	Generation    string                `json:"generation,omitempty"`
	Configured    bool                  `json:"configured"`
	Complete      bool                  `json:"complete"`
	Organizations int                   `json:"organizations"`
	Teams         int                   `json:"teams"`
	Grants        int                   `json:"grants"`
	Reason        indexstore.ReasonCode `json:"reason,omitempty"`
}

// AuthorizationReadiness reports the service's authorization posture.
func (h *Handler) AuthorizationReadiness(ctx context.Context) SignedAuthorizationReadiness {
	mode := AuthorizationModeLegacyStatic
	if h != nil && h.AuthorizationMode != "" {
		mode = h.AuthorizationMode
	}
	readiness := SignedAuthorizationReadiness{Mode: mode, Ready: true, Repositories: []RepositoryEvidenceReadiness{}}
	if mode != AuthorizationModeSignedGrants {
		return readiness
	}
	if h.SignedPermissions == nil {
		readiness.Ready = false
		return readiness
	}
	repositories := cleanStrings(h.SignedRepositories)
	if len(repositories) == 0 {
		repositories = cleanStrings(h.RepoAddrs)
	}
	sort.Strings(repositories)
	for _, repository := range repositories {
		status, err := h.SignedPermissions.EvidenceStatus(ctx, repository)
		entry := RepositoryEvidenceReadiness{Repository: repository}
		if err != nil {
			entry.Reason = indexstore.ReasonProjectionUnavailable
			readiness.Ready = false
			readiness.Repositories = append(readiness.Repositories, entry)
			continue
		}
		entry.Generation, entry.Configured, entry.Complete = status.Generation, status.Configured, status.Complete
		entry.Organizations, entry.Teams, entry.Grants = status.Organizations, status.Teams, status.Grants
		entry.Reason = status.Reason
		if !status.Configured || !status.Complete {
			readiness.Ready = false
		}
		readiness.Repositories = append(readiness.Repositories, entry)
	}
	return readiness
}

// buildSignedPermissionResolver composes the effective-permission resolver from
// the same index the team-policy projection is written to, so authorization and
// projection can never diverge.
func buildSignedPermissionResolver(opts ServeOptions, store indexstore.Store) (SignedPermissionResolver, error) {
	if opts.TeamPolicyResolver != nil {
		return opts.TeamPolicyResolver, nil
	}
	if store == nil {
		return nil, fmt.Errorf("a team-policy index is required; set ServeOptions.TeamPolicyStore or HierarchyIndexPath")
	}
	return teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock:        opts.CoordinationClock,
		MaxClockSkew: opts.TeamAuthMaxSkew,
	})
}

// firstNonNilStore prefers a dedicated team-policy index and falls back to the
// hierarchy index, which is the same projection the indexer writes.
func firstNonNilStore(stores ...indexstore.Store) indexstore.Store {
	for _, store := range stores {
		if store != nil {
			return store
		}
	}
	return nil
}
