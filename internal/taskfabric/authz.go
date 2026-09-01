package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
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
)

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
	Callers     map[string]CallerPolicy `json:"callers"`
	ClosePolicy ClosePolicy             `json:"close_policy,omitempty"`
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

func validRole(role Role) bool {
	switch role {
	case RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer, RoleReadOnly:
		return true
	default:
		return false
	}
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
	Decision        string               `json:"decision"`
	Reason          string               `json:"reason"`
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
}

func (e *AuthorizationError) Error() string {
	return "authorization denied: " + e.Reason
}

type authorizationDecision struct {
	repo string
	role Role
}

func (h *Handler) authorize(ctx context.Context, ev *gonostr.Event, method string, p map[string]any, caller string, now time.Time) error {
	fields := make([]string, 0, len(p))
	for field := range p {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	record := AuthzAuditRecord{Time: now.UTC(), Caller: caller, Method: method, Fields: fields, Decision: "deny"}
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
	if h == nil || len(h.ACL) == 0 {
		return deny("acl_unconfigured")
	}
	if h.Audit == nil {
		return deny("audit_unconfigured")
	}
	policy, ok := h.ACL[strings.ToLower(strings.TrimSpace(caller))]
	if !ok {
		return deny("unknown_caller")
	}
	if !supportedMethod(method) {
		return deny("method_denied")
	}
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

	repo, issue, err := h.resolveAuthorizationRepo(ctx, method, p)
	if err != nil {
		return deny("repo_unresolved")
	}
	record.RepoAddr = repo
	if allowed := cleanStrings(h.RepoAddrs); len(allowed) > 0 && !contains(allowed, repo) {
		return deny("repo_not_served")
	}
	if !contains(cleanStrings(policy.Repositories), repo) && !contains(cleanStrings(policy.Repositories), "*") {
		return deny("repo_denied")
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
	descriptor, _ := methodDescriptor(method)
	if descriptor.Handler == handleTaskClose || descriptor.Handler == handleEpicCloseEligible {
		reviewRequired := h.ClosePolicy.RequireReviewer || (issue != nil && issue.ReviewRequired)
		if reviewRequired && role != RoleReviewer && role != RoleAdmin && role != RoleOperator {
			return deny("reviewer_required")
		}
		if issue != nil && issue.ReviewRequired {
			reviewerIdentity := strings.TrimSpace(policy.WorkerID)
			if reviewerIdentity == "" {
				reviewerIdentity = caller
			}
			if issue.Reviewer != "" && issue.Reviewer != caller && issue.Reviewer != reviewerIdentity && role != RoleAdmin && role != RoleOperator {
				return deny("designated_reviewer_required")
			}
			if len(cleanStrings(paramList(p, "acceptance_evidence_ids"))) == 0 {
				return deny("acceptance_evidence_required")
			}
		}
		qualityRequired := h.ClosePolicy.RequireQuality || (issue != nil && issue.QualityRequired)
		if qualityRequired {
			if h.Quality == nil || issue == nil {
				return deny("quality_required")
			}
			quality, err := h.Quality.GetQuality(ctx, []string{issue.Id})
			if err != nil || quality[issue.Id].State != QualityPassing || quality[issue.Id].BlocksMerge {
				return deny("quality_required")
			}
		}
	}
	record.Decision, record.Reason = "allow", "authorized"
	if err := h.Audit.Record(ctx, record); err != nil {
		return &AuthorizationError{Reason: "audit_failed"}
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
		if requestedRepo == "" {
			return "", nil, fmt.Errorf("repo_addr is required")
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
		if requestedRepo == "" {
			return "", nil, fmt.Errorf("repo_addr is required")
		}
		return requestedRepo, nil, nil
	case ResourceTaskSet:
		if requestedRepo == "" {
			return "", nil, fmt.Errorf("repo_addr is required")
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
		if requestedRepo == "" {
			return "", nil, fmt.Errorf("repo_addr is required")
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
		return "", nil, fmt.Errorf("method resource is not configured")
	}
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
	for _, role := range []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer, RoleReadOnly} {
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
