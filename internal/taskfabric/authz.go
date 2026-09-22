package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	memorysvc "github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type Role string

const (
	RoleAdmin      Role = "admin"
	RoleOperator   Role = "operator"
	RoleMaintainer Role = "maintainer"
	RoleDispatcher Role = "dispatcher"
	RoleWorker     Role = "worker"
	RoleReviewer   Role = "reviewer"
	RoleReadOnly   Role = "read-only"
	RoleGuest      Role = "guest"
	// RoleNotificationWorker is the one service role Phase 2 adds, and it is
	// added because it inherits from nothing. Deriving who should be told what,
	// and sending it to them privately, is not something an admin or an
	// operator implicitly may do: mapping the signed notification-worker role
	// onto any existing service role would hand that capability to everybody
	// who already held a broader one.
	RoleNotificationWorker Role = "notification-worker"
	// RoleIntegrationBot is the service role an installed third-party app acts
	// under, and it is added for the same reason RoleNotificationWorker was: it
	// inherits from nothing. Mapping the signed integration-bot role onto an
	// existing service role would hand every installed app the authority of
	// whichever human role it borrowed.
	//
	// Its descriptor membership is DERIVED from the frozen v1 scope-profile
	// table rather than hand-listed (see appProfileUnionRoles), so the registry
	// ceiling and the profile vocabulary cannot drift apart. An app is bounded
	// by that ceiling, then by its own profile, then by its grant's method
	// scopes -- three narrowings, all fail-closed.
	RoleIntegrationBot Role = "integration-bot"
	// RoleTriager is the service role the signed triager role narrows onto, and
	// it exists for the same reason RoleNotificationWorker and RoleIntegrationBot
	// do: it inherits from nothing.
	//
	// It was missing, and its absence was a real contradiction rather than a
	// gap. The indexer admits a triage decision only from the repository owner
	// or from a signer holding the triager role (coordination.triagerGrant),
	// while the registry admitted triage/* to admin, operator, and maintainer
	// alone. Since the signed triager role narrowed onto RoleDispatcher, a
	// triager was refused method_denied by the coordinator, and an administrator
	// who was not also a triager passed the coordinator only to have every
	// indexer refuse the event it signed. The single principal who could
	// complete a triage end to end was the repository owner.
	//
	// Mapping the signed triager role onto an existing service role would not
	// have fixed it: widening RoleDispatcher would hand triage to every agent
	// that dispatches work, which is exactly the authority the triager role was
	// introduced to keep separate.
	RoleTriager Role = "triager"
)

// serviceRoles is the closed set a method descriptor may list, declared in
// role-selection priority order: allowedRole walks this slice first-match-wins,
// so a caller holding several roles is authorized as the earliest one here that
// admits the method. The two service roles come after the human ones and inherit
// nothing, so they are only chosen when nothing broader in the authority matches
// -- integration-bot last, because an installed app never borrows a human role.
// Phase 3 adds integration-bot, because an installed app inherits from no human
// role, and triager, because deciding whose requests become work is not
// something a dispatcher implicitly may do: a signed role narrows onto one of
// these, and no descriptor grows a new role by adding one to the signed
// vocabulary.
func serviceRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleTriager, RoleWorker, RoleReviewer, RoleReadOnly, RoleGuest, RoleNotificationWorker, RoleIntegrationBot}
}

// AuthorizationMode is the closed operating mode of the service ACL.
//
// There is no automatic transition between the two and no fallback from signed
// mode to legacy mode. An operator migrates by proving grant evidence complete,
// changing configuration, and restarting; anything else would let a relay
// outage silently restore a broader authority.
type AuthorizationMode string

const (
	// AuthorizationModeLegacyStatic is the default. The validated static caller
	// allowlist is the sole positive authority, exactly as before Phase 2.
	AuthorizationModeLegacyStatic AuthorizationMode = "legacy-static"
	// AuthorizationModeSignedGrants makes on-Nostr effective permission the sole
	// positive authority. Local configuration can only narrow it.
	AuthorizationModeSignedGrants AuthorizationMode = "signed-grants"
)

func (m AuthorizationMode) Valid() bool {
	return m == AuthorizationModeLegacyStatic || m == AuthorizationModeSignedGrants
}

// PrincipalRestriction narrows what one root principal may do locally. Every
// field is a ceiling, never a grant: an omitted list imposes no restriction, a
// present list restricts to its members, and a present empty list is invalid
// because it cannot be told apart from "unset" once decoded.
type PrincipalRestriction struct {
	// Deny is the explicit deny-all form.
	Deny               bool     `json:"deny,omitempty"`
	Roles              []Role   `json:"roles,omitempty"`
	Repositories       []string `json:"repositories,omitempty"`
	Methods            []string `json:"methods,omitempty"`
	DeniedFields       []string `json:"denied_fields,omitempty"`
	WorkerIdentities   []string `json:"worker_identities,omitempty"`
	ReviewerIdentities []string `json:"reviewer_identities,omitempty"`
}

// LocalAuthorizationOverlay is the signed-mode local policy. It is a separate
// schema from the legacy caller map on purpose: reinterpreting a positive
// allowlist as a ceiling would silently change what an existing document means.
type LocalAuthorizationOverlay struct {
	// Default is allow or deny for principals with no explicit restriction.
	Default OverlayDefault `json:"default"`
	// Principals is keyed by resolved root principal, never by a delegated
	// device key: a device key is an expression of its principal's authority,
	// so restricting the principal must restrict every device it certifies.
	Principals map[string]PrincipalRestriction `json:"principals,omitempty"`
}

type OverlayDefault string

const (
	OverlayDefaultAllow OverlayDefault = "allow"
	OverlayDefaultDeny  OverlayDefault = "deny"
)

func (d OverlayDefault) Valid() bool {
	return d == OverlayDefaultAllow || d == OverlayDefaultDeny
}

// OverlayRoleCeiling normalizes an overlay role to the service role it caps.
//
// A signed role such as team-lead is accepted here so an operator can write the
// vocabulary they granted with; it is normalized through the same matrix the
// authorizer uses, so it can only ever name a ceiling that already exists.
func OverlayRoleCeiling(role Role) (Role, bool) {
	for _, candidate := range serviceRoles() {
		if role == candidate {
			return candidate, true
		}
	}
	mapped := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRole(role)})
	switch len(mapped) {
	case 1:
		return mapped[0], true
	case 0:
		// A reserved signed role with no service implication. It is a valid
		// ceiling of "nothing", which narrows; it never widens.
		if protocol.GrantRole(role).Valid() {
			return "", true
		}
		return "", false
	default:
		return "", false
	}
}

type CallerPolicy struct {
	Roles        []Role   `json:"roles"`
	Repositories []string `json:"repositories"`
	Methods      []string `json:"methods,omitempty"`
	WorkerID     string   `json:"worker_id,omitempty"`
}

type ClosePolicy struct {
	RequireQuality  bool `json:"require_quality,omitempty"`
	RequireReviewer bool `json:"require_reviewer,omitempty"`
}

type AuthorizationConfig struct {
	// Mode defaults to legacy-static when omitted, so every existing document
	// keeps its exact current meaning.
	Mode        AuthorizationMode          `json:"mode,omitempty"`
	Callers     map[string]CallerPolicy    `json:"callers,omitempty"`
	Overlay     *LocalAuthorizationOverlay `json:"overlay,omitempty"`
	ClosePolicy ClosePolicy                `json:"close_policy,omitempty"`
}

// ResolvedMode returns the configured mode with the legacy default applied.
func (c AuthorizationConfig) ResolvedMode() AuthorizationMode {
	if c.Mode == "" {
		return AuthorizationModeLegacyStatic
	}
	return c.Mode
}

func LoadAuthorizationConfig(path string) (AuthorizationConfig, error) {
	f, err := os.Open(strings.TrimSpace(path))
	if err != nil {
		return AuthorizationConfig{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var cfg AuthorizationConfig
	if err := dec.Decode(&cfg); err != nil {
		return AuthorizationConfig{}, fmt.Errorf("decode caller ACL: %w", err)
	}
	if err := ensureJSONEOF(dec); err != nil {
		return AuthorizationConfig{}, err
	}
	normalized := make(map[string]CallerPolicy, len(cfg.Callers))
	for caller, policy := range cfg.Callers {
		key := strings.ToLower(strings.TrimSpace(caller))
		if _, exists := normalized[key]; exists {
			return AuthorizationConfig{}, fmt.Errorf("caller ACL contains duplicate pubkey %q", caller)
		}
		normalized[key] = policy
	}
	cfg.Callers = normalized
	if err := cfg.Validate(); err != nil {
		return AuthorizationConfig{}, err
	}
	return cfg, nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode caller ACL: trailing JSON value")
		}
		return fmt.Errorf("decode caller ACL: %w", err)
	}
	return nil
}

func (c AuthorizationConfig) Validate() error {
	if c.Mode != "" && !c.Mode.Valid() {
		return fmt.Errorf("unknown authorization mode %q", c.Mode)
	}
	// The two schemas are mutually exclusive. A document carrying both would
	// have to be read as either a positive allowlist or a ceiling, and reading
	// a legacy allowlist as signed authority is exactly the mistake this
	// separation exists to prevent.
	if len(c.Callers) != 0 && c.Overlay != nil {
		return fmt.Errorf("caller ACL and signed-grant overlay are mutually exclusive")
	}
	if c.ResolvedMode() == AuthorizationModeSignedGrants {
		if len(c.Callers) != 0 {
			return fmt.Errorf("signed-grants mode forbids a legacy callers map; use overlay")
		}
		if c.Overlay == nil {
			return fmt.Errorf("signed-grants mode requires an overlay")
		}
		return c.Overlay.Validate()
	}
	if c.Overlay != nil {
		return fmt.Errorf("legacy-static mode forbids a signed-grant overlay")
	}
	if len(c.Callers) == 0 {
		return fmt.Errorf("caller ACL must contain at least one caller")
	}
	for caller, policy := range c.Callers {
		if _, err := gonostr.PubKeyFromHex(strings.TrimSpace(caller)); err != nil {
			return fmt.Errorf("caller ACL contains invalid pubkey %q", caller)
		}
		if len(policy.Roles) == 0 {
			return fmt.Errorf("caller %s has no roles", caller)
		}
		for _, role := range policy.Roles {
			if !validRole(role) {
				return fmt.Errorf("caller %s has unknown role %q", caller, role)
			}
		}
		if len(cleanStrings(policy.Repositories)) == 0 {
			return fmt.Errorf("caller %s has no repositories", caller)
		}
		for _, method := range cleanStrings(policy.Methods) {
			if !supportedMethod(method) {
				return fmt.Errorf("caller %s has unknown method %q", caller, method)
			}
		}
	}
	return nil
}

// validRole is the legacy caller vocabulary. It deliberately does not admit the
// Phase 2 signed roles: a legacy allowlist is a positive grant, and a role that
// no descriptor lists would be an entry that grants nothing while looking like
// it grants something.
func validRole(role Role) bool {
	if role == RoleGuest {
		return false
	}
	for _, candidate := range serviceRoles() {
		if role == candidate {
			return true
		}
	}
	return false
}

// Validate enforces the overlay's narrowing-only shape.
func (o *LocalAuthorizationOverlay) Validate() error {
	if o == nil {
		return fmt.Errorf("overlay is required in signed-grants mode")
	}
	if !o.Default.Valid() {
		return fmt.Errorf("overlay default must be allow or deny")
	}
	for principal, restriction := range o.Principals {
		key := strings.ToLower(strings.TrimSpace(principal))
		if _, err := gonostr.PubKeyFromHex(key); err != nil {
			return fmt.Errorf("overlay principal %q is not a public key", principal)
		}
		for _, role := range restriction.Roles {
			if _, ok := OverlayRoleCeiling(role); !ok {
				return fmt.Errorf("overlay principal %s names unknown role %q", principal, role)
			}
		}
		for _, method := range restriction.Methods {
			if !supportedMethod(strings.TrimSpace(method)) {
				return fmt.Errorf("overlay principal %s names unknown method %q", principal, method)
			}
		}
		// A present empty list cannot be distinguished from an absent one after
		// decoding, so it is refused rather than silently meaning "no
		// restriction" when the operator wrote it to mean "nothing allowed".
		for name, values := range map[string][]string{
			"repositories": restriction.Repositories, "methods": restriction.Methods,
			"denied_fields": restriction.DeniedFields, "worker_identities": restriction.WorkerIdentities,
			"reviewer_identities": restriction.ReviewerIdentities,
		} {
			if values != nil && len(cleanStrings(values)) == 0 {
				return fmt.Errorf("overlay principal %s has an empty %s list; use deny:true for deny-all", principal, name)
			}
		}
		if restriction.Roles != nil && len(restriction.Roles) == 0 {
			return fmt.Errorf("overlay principal %s has an empty roles list; use deny:true for deny-all", principal)
		}
	}
	return nil
}

// Restriction returns the ceiling for one root principal.
func (o *LocalAuthorizationOverlay) Restriction(principal string) (PrincipalRestriction, bool) {
	if o == nil {
		return PrincipalRestriction{}, false
	}
	restriction, ok := o.Principals[strings.ToLower(strings.TrimSpace(principal))]
	return restriction, ok
}

func supportedMethod(method string) bool {
	_, ok := methodDescriptor(method)
	return ok
}

type MemoryPolicyAccess string

const (
	MemoryPolicyRead  MemoryPolicyAccess = "read"
	MemoryPolicyWrite MemoryPolicyAccess = "write"
)

type MemoryPolicyRequest struct {
	Repository     string
	MemoryID       string
	Scope          protocol.MemoryScope
	ScopeRef       string
	Owner          string
	Signer         string
	Access         MemoryPolicyAccess
	Policy         string
	PolicyRevision string
}

type MemoryPolicyDecision struct {
	Resolution     indexstore.AuthorizationResolution
	PolicyRevision string
	Reason         string
}

// MemoryPolicyResolver must distinguish deny from unresolved; neither is an
// implicit allow. Personal and agent ownership is checked locally.
type MemoryPolicyResolver interface {
	ResolveMemoryPolicy(context.Context, MemoryPolicyRequest) (MemoryPolicyDecision, error)
}

type AuthzAuditRecord struct {
	Time            time.Time            `json:"time"`
	EventID         string               `json:"event_id,omitempty"`
	Caller          string               `json:"caller"`
	Recipient       string               `json:"recipient,omitempty"`
	Method          string               `json:"method"`
	RepoAddr        string               `json:"repo_addr,omitempty"`
	Role            Role                 `json:"role,omitempty"`
	MemoryID        string               `json:"memory_id,omitempty"`
	MemoryScope     protocol.MemoryScope `json:"memory_scope,omitempty"`
	OperationSigner string               `json:"operation_signer,omitempty"`
	PolicyRevision  string               `json:"policy_revision,omitempty"`
	Fields          []string             `json:"fields,omitempty"`
	// Signed-grant evidence. These are identities and digests only: no grant
	// payload, no delegated private key, no ciphertext, no secret.
	Mode                 AuthorizationMode `json:"mode,omitempty"`
	RootPrincipal        string            `json:"root_principal,omitempty"`
	DelegatedKey         string            `json:"delegated_key,omitempty"`
	GrantID              string            `json:"grant_id,omitempty"`
	GrantChainDigest     string            `json:"grant_chain_digest,omitempty"`
	ProjectionGeneration string            `json:"projection_generation,omitempty"`
	SignedRoles          []string          `json:"signed_roles,omitempty"`
	Decision             string            `json:"decision"`
	Reason               string            `json:"reason"`
}

type AuthzAuditSink interface {
	Record(context.Context, AuthzAuditRecord) error
}

type JSONAuditSink struct {
	mu sync.Mutex
	w  io.Writer
}

func NewJSONAuditSink(w io.Writer) *JSONAuditSink {
	if w == nil {
		w = os.Stderr
	}
	return &JSONAuditSink{w: w}
}

func (s *JSONAuditSink) Record(_ context.Context, record AuthzAuditRecord) error {
	if s == nil || s.w == nil {
		return fmt.Errorf("authorization audit sink is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.NewEncoder(s.w).Encode(record)
}

type AuthorizationError struct {
	Reason string
	// Unresolved distinguishes "the evidence does not support a decision" from
	// "the evidence says no". A caller may retry the first; the second is final.
	Unresolved bool
}

func (e *AuthorizationError) Error() string {
	if e.Unresolved {
		return "authorization unresolved: " + e.Reason
	}
	return "authorization denied: " + e.Reason
}

type authorizationDecision struct {
	repo string
	role Role
}

// authorize is the single service authorization chokepoint. Its phases are
// fixed and ordered: resolve the resource, resolve positive authority, validate
// the registry's role and field rules, narrow locally, then apply close policy.
//
// Only the positive-authority phase differs between modes. Everything after it
// is shared, so a rule can never hold in one mode and quietly lapse in the
// other, and local policy is applied strictly after authority is established so
// it can only subtract.
func (h *Handler) authorize(ctx context.Context, ev *gonostr.Event, method string, p map[string]any, caller string, now time.Time) error {
	fields := make([]string, 0, len(p))
	for field := range p {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	record := AuthzAuditRecord{Time: now.UTC(), Caller: caller, Method: method, Fields: fields, Decision: "deny"}
	record.Mode = h.authorizationMode()
	if ev != nil {
		record.EventID = ev.ID.Hex()
	}
	if h != nil {
		record.Recipient = strings.TrimSpace(h.Recipient)
	}
	deny := func(reason string) error {
		record.Reason = reason
		if h != nil && h.Audit != nil {
			_ = h.Audit.Record(ctx, record)
		}
		return &AuthorizationError{Reason: reason}
	}
	unresolved := func(reason string) error {
		record.Decision, record.Reason = "unresolved", reason
		if h != nil && h.Audit != nil {
			_ = h.Audit.Record(ctx, record)
		}
		return &AuthorizationError{Reason: reason, Unresolved: true}
	}
	if h == nil {
		return deny("acl_unconfigured")
	}
	if h.Audit == nil {
		return deny("audit_unconfigured")
	}
	if !supportedMethod(method) {
		return deny("method_denied")
	}

	repo, issue, err := h.resolveAuthorizationRepo(ctx, method, p)
	if err != nil {
		return deny("repo_unresolved")
	}
	record.RepoAddr = repo
	if allowed := cleanStrings(h.RepoAddrs); len(allowed) > 0 && !contains(allowed, repo) {
		return deny("repo_not_served")
	}

	authority, reason, unresolvedErr := h.resolveAuthority(ctx, ev, caller, repo, method, p, now)
	if unresolvedErr != nil {
		record.RootPrincipal = authority.rootPrincipal
		return unresolved(unresolvedErr.Error())
	}
	if reason != "" {
		return deny(reason)
	}
	record.RootPrincipal, record.DelegatedKey = authority.rootPrincipal, authority.delegatedKey
	record.GrantID, record.GrantChainDigest = authority.grantID, authority.chainDigest
	record.ProjectionGeneration = authority.generation
	if authority.policyRevision != "" {
		record.PolicyRevision = authority.policyRevision
	}
	for _, role := range authority.signedRoles {
		record.SignedRoles = append(record.SignedRoles, string(role))
	}

	policy := authority.callerPolicy()
	if len(policy.Methods) > 0 {
		allowedMethods := cleanStrings(policy.Methods)
		descriptor, _ := methodDescriptor(method)
		methodAllowed := contains(allowedMethods, method) || contains(allowedMethods, descriptor.Name)
		for _, alias := range descriptor.Aliases {
			methodAllowed = methodAllowed || contains(allowedMethods, alias)
		}
		if !methodAllowed {
			return deny("method_denied")
		}
	}
	if !contains(cleanStrings(policy.Repositories), repo) && !contains(cleanStrings(policy.Repositories), "*") {
		return deny("repo_denied")
	}

	// Local narrowing runs before the role is chosen so a ceiling on roles can
	// remove the very role that would have satisfied the descriptor.
	if h.authorizationMode() == AuthorizationModeSignedGrants {
		narrowed, overlayReason := narrowByOverlay(h.Overlay, authority, repo, method, fields)
		if overlayReason != "" {
			return deny(overlayReason)
		}
		authority = narrowed
		policy = authority.callerPolicy()
	}

	// An installed app is narrowed by its own registration and profile before a
	// role is chosen, so an app can never reach a method the profile it was
	// consented under does not enumerate.
	if reason, appErr := h.admitInstalledApp(ctx, repo, method, authority.appInstallation); appErr != nil {
		return unresolved(appErr.Error())
	} else if reason != "" {
		return deny(reason)
	}

	role, ok := allowedRole(policy.Roles, method)
	if !ok {
		return deny("method_denied")
	}
	record.Role = role
	if reason := authorizeFields(role, policy, method, p, issue, caller); reason != "" {
		return deny(reason)
	}
	if descriptor, _ := methodDescriptor(method); descriptor.Resource == ResourceMemory {
		if reason := h.authorizeMemory(ctx, method, p, caller, policy, &record); reason != "" {
			return deny(reason)
		}
	}
	if reason := h.authorizeClosePolicy(ctx, method, p, caller, policy, role, issue); reason != "" {
		return deny(reason)
	}
	record.Decision, record.Reason = "allow", "authorized"
	if err := h.Audit.Record(ctx, record); err != nil {
		return &AuthorizationError{Reason: "audit_failed"}
	}
	return nil
}

func (h *Handler) authorizationMode() AuthorizationMode {
	if h == nil || h.AuthorizationMode == "" {
		return AuthorizationModeLegacyStatic
	}
	return h.AuthorizationMode
}

// resolveAuthority produces the request's positive authority. It returns a deny
// reason, or an unresolved error when evidence was insufficient. It never
// returns an authority assembled from both sources.
func (h *Handler) resolveAuthority(ctx context.Context, ev *gonostr.Event, caller, repo, method string, p map[string]any, now time.Time) (effectiveAuthority, string, error) {
	if h.authorizationMode() == AuthorizationModeSignedGrants {
		commandAt := now.UTC().Unix()
		if ev != nil && ev.CreatedAt != 0 {
			commandAt = int64(ev.CreatedAt)
		}
		assertions := signedIdentityAssertions{
			workerIdentity:   stringParam(p, "worker_identity"),
			reviewerIdentity: stringParam(p, "reviewer_identity"),
		}
		assertions.team, assertions.project = projectResourceContext(method, p, repo)
		if descriptor, ok := methodDescriptor(method); ok && descriptor.Resource == ResourceTask {
			assertions.task = strings.TrimPrefix(strings.TrimSpace(stringParam(p, "task_id")), "task:")
		}
		if team, ok := savedViewResourceTeam(method, p, repo); ok {
			// A team view resolves against its own team's grants. Without this a
			// grant scoped to one team would be checked as though it were
			// repository-wide, which is the exact failure per-scope resolution
			// exists to prevent.
			assertions.team = team
		}
		if team, ok := dashboardResourceTeam(method, p, repo); ok {
			// A team dashboard resolves against its own team's grants for the
			// same reason.
			assertions.team = team
		}
		authority, err := h.resolveSignedAuthority(ctx, caller, repo, method, commandAt, assertions)
		if err != nil {
			var pending *unresolvedAuthorityError
			if errors.As(err, &pending) {
				return effectiveAuthority{rootPrincipal: authority.rootPrincipal}, "", pending
			}
			return effectiveAuthority{}, "signed_grant_denied", nil
		}
		return authority, "", nil
	}
	// Legacy mode is byte-for-byte the behavior that shipped before Phase 2.
	if len(h.ACL) == 0 {
		return effectiveAuthority{}, "acl_unconfigured", nil
	}
	policy, ok := h.ACL[strings.ToLower(strings.TrimSpace(caller))]
	if !ok {
		return effectiveAuthority{}, "unknown_caller", nil
	}
	lowered := strings.ToLower(strings.TrimSpace(caller))
	return effectiveAuthority{
		mode: AuthorizationModeLegacyStatic, caller: lowered, rootPrincipal: lowered,
		roles: policy.Roles, repositories: policy.Repositories, methods: policy.Methods,
		workerIdentity: policy.WorkerID,
	}, "", nil
}

// authorizeClosePolicy is the local close and quality requirement. It runs last
// in both modes: a close requirement is a narrowing rule, so it must never be
// able to admit a close that authority already refused.
func (h *Handler) authorizeClosePolicy(ctx context.Context, method string, p map[string]any, caller string, policy CallerPolicy, role Role, issue *beadIssue) string {
	descriptor, _ := methodDescriptor(method)
	if descriptor.Handler != handleTaskClose && descriptor.Handler != handleEpicCloseEligible {
		return ""
	}
	reviewRequired := h.ClosePolicy.RequireReviewer || (issue != nil && issue.ReviewRequired)
	if reviewRequired && role != RoleReviewer && role != RoleAdmin && role != RoleOperator {
		return "reviewer_required"
	}
	if issue != nil && issue.ReviewRequired {
		reviewerIdentity := strings.TrimSpace(policy.WorkerID)
		if reviewerIdentity == "" {
			reviewerIdentity = caller
		}
		if issue.Reviewer != "" && issue.Reviewer != caller && issue.Reviewer != reviewerIdentity && role != RoleAdmin && role != RoleOperator {
			return "designated_reviewer_required"
		}
		if len(cleanStrings(paramList(p, "acceptance_evidence_ids"))) == 0 {
			return "acceptance_evidence_required"
		}
	}
	qualityRequired := h.ClosePolicy.RequireQuality || (issue != nil && issue.QualityRequired)
	if qualityRequired {
		if h.Quality == nil || issue == nil {
			return "quality_required"
		}
		quality, err := h.Quality.GetQuality(ctx, []string{issue.Id})
		if err != nil || quality[issue.Id].State != QualityPassing || quality[issue.Id].BlocksMerge {
			return "quality_required"
		}
	}
	return ""
}

// requireRepoAddr rejects an absent repo_addr. It is the single home for the
// guard that opened 28 arms of resolveAuthorizationRepo verbatim. Only the
// require-arms call it: the three deriving families (ResourceTask,
// ResourceFormula, and the ResourceMemory mutation) validate the repository
// against their signed entity instead, and an unconfigured resource still falls
// through to the switch default so the errUnconfiguredMethodResource rule test
// keeps its teeth.
func requireRepoAddr(requestedRepo string) error {
	if requestedRepo == "" {
		return fmt.Errorf("repo_addr is required")
	}
	return nil
}

func (h *Handler) resolveAuthorizationRepo(ctx context.Context, method string, p map[string]any) (string, *beadIssue, error) {
	descriptor, ok := methodDescriptor(method)
	if !ok {
		return "", nil, fmt.Errorf("unsupported method %q", method)
	}
	requestedRepo := stringParam(p, "repo_addr")
	switch descriptor.Resource {
	case ResourceQueue, ResourceQueueTask:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Resource == ResourceQueueTask {
			issue, err := h.lookupAuthzTask(ctx, stringParam(p, "task_id"))
			if err != nil {
				return "", nil, err
			}
			if issue.RepoAddr != requestedRepo {
				return "", nil, fmt.Errorf("task repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceTaskCreate, ResourceImport, ResourceMolecule:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		return requestedRepo, nil, nil
	case ResourceTaskSet:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		ids := paramList(p, "task_ids")
		if id := stringParam(p, "task_id"); id != "" {
			ids = append(ids, id)
		}
		for _, id := range cleanTaskIDs(ids) {
			issue, err := h.lookupAuthzTask(ctx, id)
			if err != nil || issue.RepoAddr != requestedRepo {
				return "", nil, fmt.Errorf("task repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceOrganization, ResourceTeam, ResourceRoleGrant:
		// Team-policy methods act inside the repository their coordinates are
		// anchored in. Deriving that anchor here is what makes repo_addr an
		// authorization fact rather than a caller assertion: a caller authorized
		// for one repository cannot publish an organization, define a team, or
		// move a grant that belongs to another.
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if err := teamPolicyAuthorizationAnchors(descriptor, p, requestedRepo); err != nil {
			return "", nil, err
		}
		return requestedRepo, nil, nil
	case ResourceGate:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		event, err := decodeGateOperationParam(p)
		if err != nil || event == nil {
			return "", nil, fmt.Errorf("invalid gate operation")
		}
		operation, err := protocol.ValidateOperationEvent(event)
		if err != nil {
			return "", nil, fmt.Errorf("invalid gate operation")
		}
		if requestedRepo != operation.Repository {
			return "", nil, fmt.Errorf("gate operation repository mismatch")
		}
		return requestedRepo, nil, nil
	case ResourceCustomer:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		event, err := decodeSignedEventParam(p, "customer_event")
		if err != nil {
			return "", nil, fmt.Errorf("invalid customer entity")
		}
		_, payload, err := validateCustomerEntity(*event)
		if err != nil {
			return "", nil, fmt.Errorf("invalid customer entity")
		}
		if requestedRepo != payload.Repository {
			return "", nil, fmt.Errorf("customer repository mismatch")
		}
		if err := requireCustomerMethodAction(descriptor.Name, payload.Action); err != nil {
			return "", nil, err
		}
		return requestedRepo, nil, nil
	case ResourceRoutingRules:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationRoutingRules {
			event, err := decodeSignedEventParam(p, "routing_rules_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid routing rules entity")
			}
			entity, err := protocol.ValidateCollaborationEntityEvent(event)
			if err != nil || entity.Type != protocol.EntityRoutingRules {
				return "", nil, fmt.Errorf("invalid routing rules entity")
			}
			payload, err := protocol.DecodeRoutingRules(*entity)
			if err != nil || payload.Repository != requestedRepo {
				return "", nil, fmt.Errorf("routing rules repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceSLAPolicy:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationSLAPolicy {
			event, err := decodeSignedEventParam(p, "sla_policy_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid sla policy entity")
			}
			entity, err := protocol.ValidateCollaborationEntityEvent(event)
			if err != nil || entity.Type != protocol.EntitySLAPolicy {
				return "", nil, fmt.Errorf("invalid sla policy entity")
			}
			payload, err := protocol.DecodeSLAPolicy(*entity)
			if err != nil || payload.Repository != requestedRepo {
				return "", nil, fmt.Errorf("sla policy repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceAbuseBudget:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationAbuseBudget {
			event, err := decodeSignedEventParam(p, "abuse_budget_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid abuse budget entity")
			}
			entity, err := protocol.ValidateCollaborationEntityEvent(event)
			if err != nil || entity.Type != protocol.EntityAbuseBudget {
				return "", nil, fmt.Errorf("invalid abuse budget entity")
			}
			payload, err := protocol.DecodeAbuseBudget(*entity)
			if err != nil || payload.Repository != requestedRepo {
				return "", nil, fmt.Errorf("abuse budget repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceRetentionPolicy:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationRetentionPolicy {
			event, err := decodeSignedEventParam(p, "retention_policy_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid retention policy entity")
			}
			entity, err := protocol.ValidateCollaborationEntityEvent(event)
			if err != nil || entity.Type != protocol.EntityRetentionPolicy {
				return "", nil, fmt.Errorf("invalid retention policy entity")
			}
			payload, err := protocol.DecodeRetentionPolicy(*entity)
			if err != nil || payload.Repository != requestedRepo {
				return "", nil, fmt.Errorf("retention policy repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceCompaction:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		// The repository under authorization is the one the signed record itself
		// names, in BOTH the operation envelope and the payload, so a caller
		// authorized for one repository cannot record a compaction of another.
		// Deletion is the one act with no correction, so neither coordinate is
		// taken on the caller's word.
		event, err := decodeSignedEventParam(p, "compaction_event")
		if err != nil {
			return "", nil, fmt.Errorf("invalid compaction record")
		}
		operation, err := protocol.ValidateOperationEvent(event)
		if err != nil || operation.Domain != protocol.DomainRetention || operation.Op != protocol.OpRetentionCompact {
			return "", nil, fmt.Errorf("invalid compaction record")
		}
		payload, err := protocol.DecodeCompactionRecord(*operation)
		if err != nil {
			return "", nil, fmt.Errorf("invalid compaction record")
		}
		if requestedRepo != operation.Repository || requestedRepo != payload.Repository {
			return "", nil, fmt.Errorf("compaction record repository mismatch")
		}
		return requestedRepo, nil, nil
	case ResourceIdentityAuthority, ResourceIdentityBinding:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		param, typ := "identity_binding_event", protocol.EntityIdentityBinding
		if descriptor.Resource == ResourceIdentityAuthority {
			param, typ = "identity_authority_event", protocol.EntityIdentityAuthority
		}
		event, err := decodeSignedEventParam(p, param)
		if err != nil {
			return "", nil, fmt.Errorf("invalid identity entity")
		}
		entity, err := protocol.ValidateCollaborationEntityEvent(event)
		if err != nil || entity.Type != typ || entity.Scope != requestedRepo {
			return "", nil, fmt.Errorf("identity repository mismatch")
		}
		if typ == protocol.EntityIdentityBinding {
			payload, e := protocol.DecodeIdentityBinding(*entity)
			if e != nil || payload.Repository != requestedRepo {
				return "", nil, fmt.Errorf("invalid identity binding")
			}
			if want := strings.TrimPrefix(descriptor.Name, "identity/"); string(payload.Action) != want {
				return "", nil, fmt.Errorf("identity method/action mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceConversationOrigins:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		event, err := decodeSignedEventParam(p, "origins_event")
		if err != nil {
			return "", nil, fmt.Errorf("invalid conversation origins entity")
		}
		entity, err := protocol.ValidateCollaborationEntityEvent(event)
		if err != nil || entity.Type != protocol.EntityConversationOrigins {
			return "", nil, fmt.Errorf("invalid conversation origins entity")
		}
		payload, err := protocol.DecodeConversationOrigins(*entity)
		if err != nil || payload.Repository != requestedRepo {
			return "", nil, fmt.Errorf("conversation origins repository mismatch")
		}
		return requestedRepo, nil, nil
	case ResourceConversation:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationConversation {
			event, err := decodeSignedEventParam(p, "conversation_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid conversation operation")
			}
			op, payload, err := validateSignedConversationOperation(*event)
			if err != nil || op.Repository != requestedRepo {
				return "", nil, fmt.Errorf("invalid conversation operation")
			}
			if (descriptor.Name == "conversation/link") != (op.Op == protocol.OpConversationLink) {
				return "", nil, fmt.Errorf("conversation operation does not match method")
			}
			if payload.TargetKind == protocol.ConversationTargetIntake {
				_, repository, _, err := protocol.ParseIntakeRequestCoordinate(payload.Target)
				if err != nil || repository != requestedRepo {
					return "", nil, fmt.Errorf("conversation target repository mismatch")
				}
			}
		} else {
			kind := protocol.ConversationTargetKind(stringParam(p, "target_kind"))
			target := stringParam(p, "target")
			if !kind.Valid() || target == "" {
				return "", nil, fmt.Errorf("conversation target is invalid")
			}
			if kind == protocol.ConversationTargetIntake {
				_, repository, _, err := protocol.ParseIntakeRequestCoordinate(target)
				if err != nil || repository != requestedRepo {
					return "", nil, fmt.Errorf("conversation target repository mismatch")
				}
			}
		}
		return requestedRepo, nil, nil
	case ResourceProject:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationProject {
			// The repository under authorization is the one the signed entity
			// itself names, so a caller cannot have one repository authorized
			// while publishing a project into another.
			event, err := decodeSignedEventParam(p, "project_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid project entity")
			}
			entity, payload, err := validateProjectEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid project entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("project repository mismatch")
			}
			// An initiative command must carry an initiative and a project
			// command must not. Without this the two method scopes would be
			// interchangeable at the wire, and a grant naming only one of them
			// would authorize both.
			if err := requireProjectMethodVariant(descriptor.Name, entity.Type); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceCycle:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationCycleRollover {
			// A rollover names its repository through both signed entities, so a
			// caller cannot have one repository authorized while closing a cycle
			// in another.
			for _, name := range []string{"successor_event", "close_event"} {
				event, err := decodeSignedEventParam(p, name)
				if err != nil {
					return "", nil, fmt.Errorf("invalid cycle entity")
				}
				_, payload, err := validateCycleEntity(*event)
				if err != nil {
					return "", nil, fmt.Errorf("invalid cycle entity")
				}
				if requestedRepo != payload.Repository {
					return "", nil, fmt.Errorf("cycle repository mismatch")
				}
			}
			return requestedRepo, nil, nil
		}
		if descriptor.Mutation == MutationCycle {
			// The repository under authorization is the one the signed entity
			// itself names, so a caller cannot have one repository authorized
			// while publishing a cycle into another.
			event, err := decodeSignedEventParam(p, "cycle_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid cycle entity")
			}
			_, payload, err := validateCycleEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid cycle entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("cycle repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceSavedView:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationSavedView {
			// The repository under authorization is the one the signed entity
			// itself names, so a caller cannot have one repository authorized
			// while publishing a view into another.
			event, err := decodeSignedEventParam(p, "view_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid saved view entity")
			}
			_, payload, err := validateSavedViewEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid saved view entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("saved view repository mismatch")
			}
			// A share command must carry a shared view and a create must not.
			// Without this the two method scopes would be interchangeable at the
			// wire, and a grant naming only view/create would authorize defining
			// what a whole team looks at.
			if err := requireSavedViewMethodScope(descriptor.Name, payload); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceDashboard:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationDashboard {
			// The repository under authorization is the one the signed entity
			// itself names, so a caller cannot have one repository authorized
			// while publishing a dashboard into another.
			event, err := decodeSignedEventParam(p, "dashboard_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid dashboard entity")
			}
			_, payload, err := validateDashboardEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid dashboard entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("dashboard repository mismatch")
			}
			// The command and the signed action must agree, so the three method
			// scopes are not interchangeable at the wire.
			if err := requireDashboardMethodScope(descriptor.Name, payload); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceAppRegistration:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationAppRegistration {
			// The repository under authorization is the one the signed entity
			// itself names, so a caller cannot have one repository authorized
			// while registering an app into another.
			event, err := decodeSignedEventParam(p, "app_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid app registration entity")
			}
			_, payload, err := validateAppRegistrationEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid app registration entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("app registration repository mismatch")
			}
			// The command and the signed action must agree, so the three method
			// scopes are not interchangeable at the wire.
			if err := requireAppRegistrationMethodScope(descriptor.Name, payload); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceIntake:
		// The intake read commands are repository-scoped. What a caller
		// actually sees inside that repository is decided by the visibility
		// rule against their own key, not here.
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		return requestedRepo, nil, nil
	case ResourceTriage:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		// The repository under authorization is the one the signed decision
		// itself names, so a caller cannot have one repository authorized
		// while deciding a request in another. The intake coordinate carries
		// its own anchor, so both are checked rather than trusted.
		param := "decision_event"
		if descriptor.Mutation == MutationTriageAccept {
			param = "accept_event"
		}
		event, err := decodeSignedEventParam(p, param)
		if err != nil {
			return "", nil, fmt.Errorf("invalid triage decision")
		}
		operation, payload, err := validateTriageOperation(*event)
		if err != nil {
			return "", nil, fmt.Errorf("invalid triage decision")
		}
		if requestedRepo != operation.Repository {
			return "", nil, fmt.Errorf("triage decision repository mismatch")
		}
		anchor, err := protocol.IntakeCoordinateRepository(payload.Intake)
		if err != nil || anchor != requestedRepo {
			return "", nil, fmt.Errorf("triage decision subject repository mismatch")
		}
		// The method and the operation must agree. Without this the five
		// method scopes would be interchangeable at the wire, and a grant
		// naming only triage/snooze would authorize a decline.
		expected, ok := triageOperationForMethod(descriptor.Name)
		if !ok || operation.Op != expected {
			return "", nil, fmt.Errorf("method %s requires a %s operation", descriptor.Name, expected)
		}
		return requestedRepo, nil, nil
	case ResourceViewIntent:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationViewIntent {
			event, err := decodeSignedEventParam(p, "intent_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid view intent entity")
			}
			_, payload, err := validateViewUserIntentEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid view intent entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("view intent repository mismatch")
			}
			if err := requireViewIntentMethodScope(descriptor.Name, payload); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceNotificationDelivery:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationNotificationDelivery {
			event, err := decodeSignedEventParam(p, "delivery_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid notification delivery")
			}
			operation, err := protocol.ValidateOperationEvent(event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid notification delivery")
			}
			payload, err := protocol.DecodeNotificationDelivery(*operation, int64(event.CreatedAt))
			if err != nil {
				return "", nil, fmt.Errorf("invalid notification delivery")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("notification delivery repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceNotificationPreferences:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationNotificationPreferences {
			// The repository under authorization is the one the signed document
			// itself names, so a caller cannot have one repository authorized
			// while publishing preferences into another.
			event, err := decodeSignedEventParam(p, "preference_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid notification preferences entity")
			}
			_, payload, err := validateNotificationPreferencesEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid notification preferences entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("notification preferences repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceInbox:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationInboxState {
			event, err := decodeSignedEventParam(p, "inbox_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid inbox state entity")
			}
			_, payload, err := validateInboxStateEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid inbox state entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("inbox state repository mismatch")
			}
			if err := requireInboxMethodScope(descriptor.Name, payload); err != nil {
				return "", nil, err
			}
		}
		return requestedRepo, nil, nil
	case ResourceWorkflow:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationWorkflowConfiguration {
			// The repository under authorization is the one the signed
			// configuration itself names, so a caller cannot have one repository
			// authorized while publishing configuration for another.
			event, err := decodeSignedEventParam(p, "workflow_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid workflow configuration entity")
			}
			_, payload, _, _, err := validateWorkflowConfigurationEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid workflow configuration entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("workflow configuration repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceTemplate:
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		if descriptor.Mutation == MutationTemplate {
			// The repository under authorization is the one the signed template
			// itself names, so a caller cannot have one repository authorized
			// while publishing a template for another.
			event, err := decodeSignedEventParam(p, "template_event")
			if err != nil {
				return "", nil, fmt.Errorf("invalid template entity")
			}
			_, payload, _, _, err := validateTemplateEntity(*event)
			if err != nil {
				return "", nil, fmt.Errorf("invalid template entity")
			}
			if requestedRepo != payload.Repository {
				return "", nil, fmt.Errorf("template repository mismatch")
			}
		}
		return requestedRepo, nil, nil
	case ResourceFormula:
		event, entity, _, err := decodeFormulaEntityParam(p)
		if err != nil || event == nil || entity == nil {
			return "", nil, fmt.Errorf("invalid formula entity")
		}
		if requestedRepo == "" || requestedRepo != entity.Scope {
			return "", nil, fmt.Errorf("formula repository mismatch")
		}
		return requestedRepo, nil, nil
	case ResourceMemory:
		if descriptor.Mutation == MutationMemory {
			event, operation, _, err := decodeMemoryOperationParam(p)
			if err != nil || event == nil || operation == nil {
				return "", nil, fmt.Errorf("invalid memory operation")
			}
			if requestedRepo == "" || requestedRepo != operation.Repository {
				return "", nil, fmt.Errorf("memory repository mismatch")
			}
			return operation.Repository, nil, nil
		}
		if err := requireRepoAddr(requestedRepo); err != nil {
			return "", nil, err
		}
		return requestedRepo, nil, nil
	case ResourceTask:
		issue, err := h.lookupAuthzTask(ctx, taskResourceID(p))
		if err != nil {
			return "", nil, err
		}
		if requestedRepo != "" && requestedRepo != issue.RepoAddr {
			return "", nil, fmt.Errorf("task repository mismatch")
		}
		return issue.RepoAddr, issue, nil
	default:
		return "", nil, fmt.Errorf("%w: %s", errUnconfiguredMethodResource, descriptor.Resource)
	}
}

// errUnconfiguredMethodResource reports a registered resource that
// resolveAuthorizationRepo has no case for. Such a method is unreachable: every
// call is denied with repo_unresolved no matter what authority the caller
// holds. It is a distinct sentinel so a rule test can prove no registered
// resource is in that state — which is exactly how the org, team, and grant
// families shipped unreachable and green (nostrig-xuf).
var errUnconfiguredMethodResource = errors.New("method resource is not configured")

// teamPolicyAuthorizationAnchors proves every team-policy coordinate a request
// names is anchored in the repository being authorized.
//
// Publication derives the anchor from the signed entity itself, so the bytes
// that will be published are the bytes that were authorized. Reads and grant
// workflows derive it from the coordinates they select, because a team
// coordinate already contains its organization and repository.
func teamPolicyAuthorizationAnchors(descriptor MethodDescriptor, p map[string]any, repository string) error {
	if descriptor.Mutation == MutationTeamPolicy {
		switch descriptor.Handler {
		case handleOrganizationPublish, handleTeamPublish:
			entityParam, expected := "organization_event", protocol.EntityOrganization
			if descriptor.Handler == handleTeamPublish {
				entityParam, expected = "team_event", protocol.EntityTeam
			}
			event, err := decodeSignedEventParam(p, entityParam)
			if err != nil || event == nil {
				return fmt.Errorf("invalid %s entity", expected)
			}
			_, payload, _, err := validateTeamPolicyEntity(*event, expected)
			if err != nil {
				return fmt.Errorf("invalid %s entity", expected)
			}
			if payload.AuthorityRepository != repository {
				return fmt.Errorf("%s entity repository mismatch", expected)
			}
			return nil
		default:
			// Every grant workflow names the team it acts on; the team
			// coordinate is what binds it to a repository.
			team := strings.TrimSpace(stringParam(p, "team"))
			if team == "" {
				return fmt.Errorf("team is required")
			}
			return teamPolicyCoordinateAnchor(team, repository)
		}
	}
	for _, field := range []string{"organization", "team", "parent"} {
		value := strings.TrimSpace(stringParam(p, field))
		if value == "" {
			continue
		}
		if err := teamPolicyCoordinateAnchor(value, repository); err != nil {
			return err
		}
	}
	return nil
}

// teamPolicyCoordinateAnchor accepts an organization or team coordinate and
// requires it to be rooted in repository.
func teamPolicyCoordinateAnchor(coordinate, repository string) error {
	if anchor, _, err := protocol.ParseOrganizationCoordinate(coordinate); err == nil {
		if anchor != repository {
			return fmt.Errorf("organization is not anchored in %s", repository)
		}
		return nil
	}
	anchor, err := protocol.TeamAnchorRepository(coordinate)
	if err != nil {
		return fmt.Errorf("invalid team policy coordinate")
	}
	if anchor != repository {
		return fmt.Errorf("team is not anchored in %s", repository)
	}
	return nil
}

func taskResourceID(params map[string]any) string {
	if id := stringParam(params, "task_id"); id != "" {
		return id
	}
	return stringParam(params, "epic_task_id")
}

func (h *Handler) lookupAuthzTask(ctx context.Context, id string) (*beadIssue, error) {
	if h == nil || h.Ledger == nil {
		return nil, fmt.Errorf("handler ledger is nil")
	}
	id = strings.TrimPrefix(strings.TrimSpace(id), "task:")
	if id == "" {
		return nil, fmt.Errorf("task_id is required")
	}
	issue, err := h.Ledger.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, fmt.Errorf("task not found")
	}
	return authzIssue(issue), nil
}

func authzIssue(issue *beadspb.Issue) *beadIssue {
	if issue == nil {
		return nil
	}
	return &beadIssue{
		Id: issue.Id, Assignee: issue.Assignee, RepoAddr: taskRepository(issue),
		ReviewRequired: issue.GetReview().GetRequired(), Reviewer: issue.GetReview().GetReviewer(), QualityRequired: issue.GetQualityGate().GetRequired(),
	}
}

type beadIssue struct {
	Id              string
	Assignee        string
	RepoAddr        string
	ReviewRequired  bool
	Reviewer        string
	QualityRequired bool
}

func allowedRole(roles []Role, method string) (Role, bool) {
	// This list is the whole gate: a role absent from it can reach no method,
	// however many descriptors name it. serviceRoles() is declared in
	// role-selection priority order, so iterating it first-match-wins selects the
	// broadest role the caller holds that admits the method.
	for _, role := range serviceRoles() {
		if containsRole(roles, role) && roleAllows(role, method) {
			return role, true
		}
	}
	return "", false
}

func roleAllows(role Role, method string) bool {
	descriptor, ok := methodDescriptor(method)
	return ok && containsRole(descriptor.AllowedRoles, role)
}

func authorizeFields(role Role, policy CallerPolicy, method string, p map[string]any, issue *beadIssue, caller string) string {
	descriptor, ok := methodDescriptor(method)
	if !ok {
		return "field_denied"
	}
	authorization, constrained := fieldAuthorizationFor(descriptor, role)
	if !constrained {
		return ""
	}
	self := strings.TrimSpace(policy.WorkerID)
	if self == "" {
		self = caller
	}
	if authorization.EnforceWorkerIdentity {
		if claimer := stringParam(p, "claimer"); claimer != "" && claimer != self && claimer != caller {
			return "worker_identity_mismatch"
		}
	}
	if authorization.RequireAssignee {
		if issue == nil || ((!authorization.AllowUnassigned || issue.Assignee != "") && issue.Assignee != self && issue.Assignee != caller) {
			return "worker_not_assignee"
		}
	}
	if len(authorization.AllowedFields) > 0 {
		for field := range p {
			if !contains(authorization.AllowedFields, field) {
				return "field_denied"
			}
		}
	}
	for _, field := range authorization.DeniedFields {
		if field == "status:closed" {
			if strings.EqualFold(stringParam(p, "status"), "closed") {
				return "field_denied"
			}
			continue
		}
		if _, present := p[field]; present {
			return "field_denied"
		}
	}
	return ""
}

func (h *Handler) authorizeMemory(ctx context.Context, method string, params map[string]any, caller string, callerPolicy CallerPolicy, audit *AuthzAuditRecord) string {
	descriptor, _ := methodDescriptor(method)
	if descriptor.Mutation == MutationMemory {
		event, operation, payload, err := decodeMemoryOperationParam(params)
		if err != nil {
			return "memory_operation_invalid"
		}
		audit.MemoryID, audit.MemoryScope = payload.MemoryID, payload.Scope
		audit.OperationSigner, audit.PolicyRevision = event.PubKey.Hex(), operation.PolicyEventID
		if event.PubKey.Hex() != strings.ToLower(strings.TrimSpace(caller)) {
			return "memory_signer_mismatch"
		}
		if method == "memory/remember" && payload.Action != protocol.MemoryActionRemember || method == "memory/forget" && payload.Action != protocol.MemoryActionForget {
			return "memory_action_mismatch"
		}
		switch payload.Scope {
		case protocol.MemoryScopePersonal, protocol.MemoryScopeAgent:
			if payload.Owner != event.PubKey.Hex() {
				return "memory_owner_mismatch"
			}
			return ""
		case protocol.MemoryScopeRepository:
			if !containsRole(callerPolicy.Roles, RoleMaintainer) && !containsRole(callerPolicy.Roles, RoleOperator) {
				return "memory_repository_role_required"
			}
		case protocol.MemoryScopeTeam:
		default:
			return "memory_scope_invalid"
		}
		decision, reason := h.resolveMemoryPolicy(ctx, MemoryPolicyRequest{
			Repository: operation.Repository, MemoryID: payload.MemoryID, Scope: payload.Scope, ScopeRef: payload.ScopeRef,
			Owner: payload.Owner, Signer: event.PubKey.Hex(), Access: MemoryPolicyWrite,
			Policy: operation.Policy, PolicyRevision: operation.PolicyEventID,
		})
		audit.PolicyRevision = decision.PolicyRevision
		return reason
	}

	scopeValue := stringParam(params, "scope")
	if scopeValue == "" {
		return ""
	}
	scope := protocol.MemoryScope(scopeValue)
	if !scope.Valid() {
		return "memory_scope_invalid"
	}
	audit.MemoryScope = scope
	owner := strings.ToLower(stringParam(params, "owner"))
	switch scope {
	case protocol.MemoryScopePersonal, protocol.MemoryScopeAgent:
		if owner != "" && owner != strings.ToLower(strings.TrimSpace(caller)) {
			return "memory_owner_mismatch"
		}
		params["owner"] = strings.ToLower(strings.TrimSpace(caller))
		return ""
	case protocol.MemoryScopeRepository, protocol.MemoryScopeTeam:
		decision, reason := h.resolveMemoryPolicy(ctx, MemoryPolicyRequest{
			Repository: stringParam(params, "repo_addr"), Scope: scope, ScopeRef: stringParam(params, "scope_ref"),
			Owner: owner, Signer: strings.ToLower(strings.TrimSpace(caller)), Access: MemoryPolicyRead,
		})
		audit.PolicyRevision = decision.PolicyRevision
		return reason
	default:
		return "memory_scope_invalid"
	}
}

func (h *Handler) resolveMemoryPolicy(ctx context.Context, request MemoryPolicyRequest) (MemoryPolicyDecision, string) {
	if h == nil || h.MemoryPolicy == nil {
		return MemoryPolicyDecision{}, "memory_policy_unresolved"
	}
	decision, err := h.MemoryPolicy.ResolveMemoryPolicy(ctx, request)
	if err != nil || decision.Resolution == indexstore.AuthorizationUnresolved {
		return decision, "memory_policy_unresolved"
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		if decision.Reason != "" {
			return decision, decision.Reason
		}
		return decision, "memory_policy_denied"
	}
	if request.PolicyRevision != "" && decision.PolicyRevision != request.PolicyRevision {
		return decision, "memory_policy_revision_mismatch"
	}
	return decision, ""
}

type handlerMemoryAccessPolicy struct{ Resolver MemoryPolicyResolver }

func (p handlerMemoryAccessPolicy) CanReadMemory(ctx context.Context, principal memorysvc.ReadPrincipal, record indexstore.MemoryRecord) (bool, error) {
	snapshot := record.Snapshot
	switch snapshot.Scope {
	case protocol.MemoryScopePersonal, protocol.MemoryScopeAgent:
		return snapshot.Owner == strings.ToLower(strings.TrimSpace(principal.PubKey)), nil
	case protocol.MemoryScopeRepository, protocol.MemoryScopeTeam:
		if p.Resolver == nil {
			return false, nil
		}
		decision, err := p.Resolver.ResolveMemoryPolicy(ctx, MemoryPolicyRequest{
			Repository: snapshot.Repository, MemoryID: snapshot.MemoryID, Scope: snapshot.Scope, ScopeRef: snapshot.ScopeRef,
			Owner: snapshot.Owner, Signer: strings.ToLower(strings.TrimSpace(principal.PubKey)), Access: MemoryPolicyRead,
			Policy: snapshot.Policy, PolicyRevision: snapshot.PolicyEventID,
		})
		return err == nil && decision.Resolution == indexstore.AuthorizationAllowed && decision.PolicyRevision == snapshot.PolicyEventID, err
	default:
		return false, nil
	}
}

func stringParam(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	value, ok := p[key]
	if !ok || value == nil {
		return ""
	}
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

// requireInboxMethodScope proves the command an inbox revision arrived under
// matches the action it carries.
//
// Without it the four method scopes would be interchangeable at the wire, and a
// grant naming only inbox/read would authorize dismissing a notification --
// which is terminal, and which the owner may have wanted to keep.
func requireInboxMethodScope(method string, payload protocol.InboxStateV1) error {
	expected, ok := coordination.InboxMethodForAction(payload.Action)
	if !ok {
		return fmt.Errorf("inbox action %q has no authorizing method", payload.Action)
	}
	if method != expected {
		return fmt.Errorf("inbox action %q must be published under %s, not %s", payload.Action, expected, method)
	}
	return nil
}
