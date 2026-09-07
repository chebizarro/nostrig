package taskfabric

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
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
	tasks    []string
	// workerIdentity and reviewerIdentity are ceilings the authority itself
	// carries; a request asserting a different identity is refused.
	workerIdentity   string
	reviewerIdentity string
	grantID          string
	chainDigest      string
	policyRevision   string
	generation       string
	signedRoles      []protocol.GrantRole
	// team is the team the resolved grant is scoped to, empty for a
	// repository-wide one. It is retained so a caller asking a question about
	// the repository as a whole can be refused a team-scoped grant's answer.
	team string
	// appInstallation is set exactly when the resolved grant installs a
	// third-party app. It is the runtime half of the Phase 3 criterion: the
	// coordinator narrows the request against the app's current registration
	// and the profile it was consented under, so an app can never exceed the
	// scope its installation referenced.
	appInstallation *protocol.GrantAppInstallationV1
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
		// A method call is a request to act now, so the clock governs: the
		// command instant must be inside the skew window and every grant in the
		// chain must still be live. This is the seam a replayed or
		// future-dated NIP-98 request is refused at.
		Check: teampolicy.AuthorityCheckDispatchLive,
		// The canonical descriptor name is asked for, never the alias the
		// caller happened to use, so a scope written against one spelling
		// cannot be evaded by sending the other.
		Method: descriptor.Name,
		// The resource context is asked for too, so a grant scoped to one team
		// or one project is resolved against the resource actually named
		// rather than against the repository as a whole.
		Team:           request.team,
		Project:        request.project,
		Task:           request.task,
		WorkerIdentity: request.workerIdentity, ReviewerIdentity: request.reviewerIdentity,
		// GrantReference pins the exact grant a derived credential was issued
		// against. Existing callers leave it empty and keep their behaviour; a
		// caller that supplies one requires the resolved chain to contain that
		// grant, which is what stops a token from outliving, reviving, or
		// re-scoping the grant it names.
		GrantReference: request.grantReference,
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
		tasks:          append([]string(nil), decision.TaskScopes...),
		workerIdentity: decision.WorkerIdentity, reviewerIdentity: decision.ReviewerIdentity,
		grantID: decision.GrantID, policyRevision: decision.PolicyRevision, generation: decision.Generation,
		signedRoles: decision.EffectiveRoles, chainDigest: chainEvidenceDigest(decision.ChainEventIDs),
		team: decision.Team,
	}
	if authority.rootPrincipal != authority.caller {
		// Possession of a device key is not authority. The resolver already
		// proved an unexpired grant certifies it; recording it separately keeps
		// the audit able to name both identities.
		authority.delegatedKey = authority.caller
	}
	// integration-bot is the app role, and it means nothing on its own. Without
	// an installation block naming the app, the profile, and the consented
	// registration revision, an ordinary grant carrying the role would reach
	// every method in the profile union with NO app narrowing at all -- which
	// would make the whole installation machinery optional. Dropping it here is
	// a narrowing, so it can only ever refuse.
	if decision.AppInstallation == nil {
		authority.roles = withoutRole(authority.roles, RoleIntegrationBot)
	}
	authority.appInstallation = decision.AppInstallation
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
// and therefore repository-wide. project/list may omit a single coordinate
// because its projection query applies the signed project ceiling before rows,
// pagination, and counts. Other commands naming no project require repository-
// wide authority outright.
func (a effectiveAuthority) narrowProjectScope(descriptor MethodDescriptor, project string) string {
	if descriptor.Resource != ResourceProject {
		return ""
	}
	if len(a.projects) == 0 {
		return ""
	}
	if strings.TrimSpace(project) == "" {
		if descriptor.Name == "project/list" {
			return ""
		}
		return "project_scope_requires_repository_authority"
	}
	if !contains(cleanStrings(a.projects), strings.TrimSpace(project)) {
		return "project_scope_denied"
	}
	return ""
}

// signedIdentityAssertions are the worker and reviewer identities a request
// claims, so the resolver can refuse a claim the grant does not support.
func (h *Handler) projectionVisibility(ctx context.Context, ev *gonostr.Event, caller, repository, method string, params map[string]any, now time.Time) (ProjectionVisibility, error) {
	if h.authorizationMode() != AuthorizationModeSignedGrants {
		return ProjectionVisibility{}, nil
	}
	authority, reason, err := h.resolveAuthority(ctx, ev, caller, repository, method, params, now)
	if err != nil {
		return ProjectionVisibility{}, err
	}
	if reason != "" {
		return ProjectionVisibility{}, fmt.Errorf("authorization denied: %s", reason)
	}
	role, ok := allowedRole(authority.roles, method)
	if !ok {
		return ProjectionVisibility{}, nil
	}
	guest := role == RoleGuest
	return ProjectionVisibility{
		TaskRestricted:    guest || len(authority.tasks) != 0,
		ProjectRestricted: guest || len(authority.projects) != 0,
		TaskIDs:           append([]string(nil), authority.tasks...),
		ProjectIDs:        append([]string(nil), authority.projects...),
	}, nil
}

type signedIdentityAssertions struct {
	workerIdentity   string
	reviewerIdentity string
	// team and project are the resource context resolved from the request, not
	// asserted by the caller: both are derived from parameters the repository
	// resolution already proved belong to this repository.
	team    string
	project string
	task    string
	// grantReference optionally pins the exact grant the request claims. It is
	// empty for every signed command: a signed request proves its own key, and
	// the chain the resolver finds for that key is the answer. It is set only
	// by a derived credential, which names one grant and may never be answered
	// by another.
	grantReference string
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

// MethodAuthorizationRequest is one authorization question about a caller that
// did not arrive as a signed ContextVM command.
//
// It exists so an HTTP facade authorizes through exactly the resource, role,
// scope, and overlay rules ContextVM dispatch uses. Reimplementing them beside
// this package is how two authorization paths over one method surface come to
// disagree, and the one that disagrees quietly is always the newer one.
type MethodAuthorizationRequest struct {
	// Signer is the key the transport verified. It is never a parameter the
	// caller supplied: a claimed identity is not an identity.
	Signer string
	// ExpectedRootPrincipal, when set, requires the resolved chain to root in
	// exactly this principal. A derived credential names the principal it was
	// issued for, and a credential that resolved to somebody else is a
	// credential that has been re-pointed.
	ExpectedRootPrincipal string
	Repository            string
	Method                string
	Params                map[string]any
	// GrantReference pins the exact grant a derived credential was issued
	// against.
	GrantReference string
	CommandAt      time.Time
	// RequireRepositoryWide marks a question about the repository as a whole. A
	// grant narrowed to one team or one project cannot answer it: the answer
	// would contain rows from outside the grant's scope.
	RequireRepositoryWide bool
}

// MethodAuthorization is the resolved authority for one method call, with the
// evidence an audit needs to name both identities involved.
type MethodAuthorization struct {
	PresentedKey   string `json:"presented_key"`
	RootPrincipal  string `json:"root_principal"`
	DelegatedKey   string `json:"delegated_key,omitempty"`
	GrantID        string `json:"grant_id,omitempty"`
	ChainDigest    string `json:"chain_digest,omitempty"`
	PolicyRevision string `json:"policy_revision,omitempty"`
	Generation     string `json:"generation,omitempty"`
	Roles          []Role `json:"roles"`
	// Role is the single role the descriptor was satisfied by.
	Role          Role     `json:"role"`
	Team          string   `json:"team,omitempty"`
	Project       string   `json:"project,omitempty"`
	ProjectScopes []string `json:"project_scopes,omitempty"`
	TaskScopes    []string `json:"task_scopes,omitempty"`
	// AppInstallation is set exactly when this authorization came from an
	// installed third-party app. A caller of this seam needs it to tell an app
	// apart from a human without inferring it from a role name.
	AppInstallation *protocol.GrantAppInstallationV1 `json:"app_installation,omitempty"`
}

// AuthorizeMethod resolves one caller's authority for one canonical method.
//
// It is the shared seam ContextVM dispatch and the HTTP facade both consume. It
// deliberately requires signed-grant mode: the legacy static ACL is a local
// file, and a local file is exactly the thing an HTTP identity must not be able
// to outrun an on-Nostr revocation with.
func (h *Handler) AuthorizeMethod(ctx context.Context, request MethodAuthorizationRequest) (MethodAuthorization, error) {
	now := request.CommandAt.UTC()
	if now.IsZero() {
		return MethodAuthorization{}, &AuthorizationError{Reason: "command_time_required"}
	}
	method := strings.TrimSpace(request.Method)
	caller := strings.ToLower(strings.TrimSpace(request.Signer))
	params := request.Params
	if params == nil {
		params = map[string]any{}
	}
	fields := make([]string, 0, len(params))
	for field := range params {
		fields = append(fields, field)
	}
	sort.Strings(fields)

	record := AuthzAuditRecord{
		Time: now, Caller: caller, Method: method, Fields: fields, Decision: "deny",
		Mode: h.authorizationMode(),
	}
	if h != nil {
		record.Recipient = strings.TrimSpace(h.Recipient)
	}
	deny := func(reason string) (MethodAuthorization, error) {
		record.Reason = reason
		if h != nil && h.Audit != nil {
			_ = h.Audit.Record(ctx, record)
		}
		return MethodAuthorization{}, &AuthorizationError{Reason: reason}
	}
	unresolved := func(reason string) (MethodAuthorization, error) {
		record.Decision, record.Reason = "unresolved", reason
		if h != nil && h.Audit != nil {
			_ = h.Audit.Record(ctx, record)
		}
		return MethodAuthorization{}, &AuthorizationError{Reason: reason, Unresolved: true}
	}

	switch {
	case h == nil:
		return MethodAuthorization{}, &AuthorizationError{Reason: "acl_unconfigured"}
	case h.Audit == nil:
		return MethodAuthorization{}, &AuthorizationError{Reason: "audit_unconfigured"}
	case caller == "":
		return deny("caller_required")
	case h.authorizationMode() != AuthorizationModeSignedGrants:
		// Refusing is the whole protection. A deployment that answered HTTP
		// callers from a static local ACL would be answering them from state no
		// revocation on Nostr can reach.
		return deny("signed_grants_required")
	case !CanonicalMethodName(method):
		// An alias is a second spelling of a capability, and a grant scope may
		// only name canonical methods. Accepting one here would let a caller
		// address a capability by a name no scope can deny.
		return deny("method_denied")
	}
	descriptor, _ := methodDescriptor(method)

	repo, issue, err := h.resolveMethodAuthorizationRepository(ctx, descriptor, params, strings.TrimSpace(request.Repository))
	if err != nil {
		return deny("repo_unresolved")
	}
	record.RepoAddr = repo
	if requested := strings.TrimSpace(request.Repository); requested != "" && requested != repo {
		// The repository under authorization is the one the request's own
		// parameters resolve to. A caller cannot have one repository authorized
		// while addressing another.
		return deny("repo_mismatch")
	}
	if allowed := cleanStrings(h.RepoAddrs); len(allowed) > 0 && !contains(allowed, repo) {
		return deny("repo_not_served")
	}

	assertions := signedIdentityAssertions{
		workerIdentity:   stringParam(params, "worker_identity"),
		reviewerIdentity: stringParam(params, "reviewer_identity"),
		grantReference:   strings.TrimSpace(request.GrantReference),
	}
	assertions.team, assertions.project = projectResourceContext(method, params, repo)
	if descriptor.Resource == ResourceTask {
		assertions.task = strings.TrimPrefix(strings.TrimSpace(stringParam(params, "task_id")), "task:")
	}
	if team, ok := savedViewResourceTeam(method, params, repo); ok {
		assertions.team = team
	}
	if team, ok := dashboardResourceTeam(method, params, repo); ok {
		assertions.team = team
	}
	authority, err := h.resolveSignedAuthority(ctx, caller, repo, method, now.Unix(), assertions)
	if err != nil {
		var pending *unresolvedAuthorityError
		if errors.As(err, &pending) {
			record.RootPrincipal = authority.rootPrincipal
			return unresolved(pending.Error())
		}
		return deny("signed_grant_denied")
	}
	record.RootPrincipal, record.DelegatedKey = authority.rootPrincipal, authority.delegatedKey
	record.GrantID, record.GrantChainDigest = authority.grantID, authority.chainDigest
	record.ProjectionGeneration, record.PolicyRevision = authority.generation, authority.policyRevision
	for _, role := range authority.signedRoles {
		record.SignedRoles = append(record.SignedRoles, string(role))
	}

	if expected := strings.ToLower(strings.TrimSpace(request.ExpectedRootPrincipal)); expected != "" &&
		expected != strings.ToLower(strings.TrimSpace(authority.rootPrincipal)) {
		// The credential named one principal and the chain rooted in another.
		// Nothing about that is recoverable: a derived credential that can be
		// answered by a different principal is not a derived credential.
		return deny("root_principal_mismatch")
	}

	policy := authority.callerPolicy()
	if len(policy.Methods) > 0 && !contains(cleanStrings(policy.Methods), descriptor.Name) {
		return deny("method_denied")
	}
	if !contains(cleanStrings(policy.Repositories), repo) && !contains(cleanStrings(policy.Repositories), "*") {
		return deny("repo_denied")
	}
	// Local narrowing runs before the role is chosen so a ceiling on roles can
	// remove the very role that would have satisfied the descriptor.
	narrowed, overlayReason := narrowByOverlay(h.Overlay, authority, repo, method, fields)
	if overlayReason != "" {
		return deny(overlayReason)
	}
	authority = narrowed
	policy = authority.callerPolicy()

	// An installed app is narrowed by its own registration and profile set here
	// too. This is the surface a third-party integration actually calls, so a
	// narrowing applied only on the relay command path would leave the API
	// bounded by the registry ceiling alone -- the profile union rather than the
	// profiles this installation was consented under -- and would leave app
	// revocation with nothing to cascade through.
	if reason, appErr := h.admitInstalledApp(ctx, repo, method, authority.appInstallation); appErr != nil {
		return unresolved(appErr.Error())
	} else if reason != "" {
		return deny(reason)
	}

	if request.RequireRepositoryWide {
		if strings.TrimSpace(authority.team) != "" {
			return deny("team_scope_requires_repository_authority")
		}
		if len(cleanStrings(authority.projects)) != 0 {
			return deny("project_scope_requires_repository_authority")
		}
	}

	role, ok := allowedRole(policy.Roles, method)
	if !ok {
		return deny("method_denied")
	}
	record.Role = role
	if reason := authorizeFields(role, policy, method, params, issue, caller); reason != "" {
		return deny(reason)
	}
	if descriptor.Resource == ResourceMemory {
		if reason := h.authorizeMemory(ctx, method, params, caller, policy, &record); reason != "" {
			return deny(reason)
		}
	}
	if reason := h.authorizeClosePolicy(ctx, method, params, caller, policy, role, issue); reason != "" {
		return deny(reason)
	}

	record.Decision, record.Reason = "allow", "authorized"
	if err := h.Audit.Record(ctx, record); err != nil {
		return MethodAuthorization{}, &AuthorizationError{Reason: "audit_failed"}
	}
	return MethodAuthorization{
		PresentedKey: caller, RootPrincipal: authority.rootPrincipal, DelegatedKey: authority.delegatedKey,
		GrantID: authority.grantID, ChainDigest: authority.chainDigest,
		PolicyRevision: authority.policyRevision, Generation: authority.generation,
		Roles: append([]Role(nil), policy.Roles...), Role: role,
		Team: authority.team, Project: assertions.project,
		ProjectScopes: append([]string(nil), authority.projects...), TaskScopes: append([]string(nil), authority.tasks...),
		AppInstallation: authority.appInstallation,
	}, nil
}

// resolveMethodAuthorizationRepository binds the repository one method call is
// authorized against.
//
// Mutations go through the same resolution ContextVM dispatch uses, which is
// what makes the repository an authorization fact rather than a caller
// assertion. A non-mutating task read is the one exception: it names its
// repository directly and is answered from that repository's own projection, so
// a task belonging to another repository is simply absent there. Binding it
// through the coordinator's mutable task ledger instead would make every read
// require a ledger that a read-only deployment deliberately does not have.
func (h *Handler) resolveMethodAuthorizationRepository(ctx context.Context, descriptor MethodDescriptor, params map[string]any, requested string) (string, *beadIssue, error) {
	if descriptor.Mutation == MutationNone && descriptor.Resource == ResourceTask {
		if requested == "" {
			return "", nil, fmt.Errorf("repo_addr is required")
		}
		return requested, nil, nil
	}
	return h.resolveAuthorizationRepo(ctx, descriptor.Name, params)
}
