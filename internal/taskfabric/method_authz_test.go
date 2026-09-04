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

var methodAuthAt = time.Unix(1_700_000_000, 0).UTC()

func readDecision() teampolicy.PermissionDecision {
	decision := allowedDecision()
	decision.MethodScopes = []string{"task/list", "task/get"}
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleReadOnly}
	decision.Team = ""
	return decision
}

func methodAuthRequest(caller, method string) MethodAuthorizationRequest {
	return MethodAuthorizationRequest{
		Signer: caller, Repository: signedTestRepository, Method: method,
		Params: map[string]any{"repo_addr": signedTestRepository}, CommandAt: methodAuthAt,
	}
}

// The HTTP seam resolves authority through the same rules ContextVM dispatch
// uses. It is the whole reason this method exists: reimplementing the resource,
// role, scope, and overlay checks beside them is how two authorization paths
// over one method surface come to disagree.
func TestAuthorizeMethodResolvesThroughSignedGrants(t *testing.T) {
	resolver := &stubPermissionResolver{decision: readDecision()}
	h, audit := signedHandler(t, resolver, nil)
	decision, err := h.AuthorizeMethod(context.Background(), methodAuthRequest(signedTestKey(1), "task/list"))
	if err != nil {
		t.Fatalf("an authorized read was refused: %v", err)
	}
	switch {
	case decision.RootPrincipal != signedTestKey(1):
		t.Fatalf("root principal = %q", decision.RootPrincipal)
	case decision.Role != RoleReadOnly:
		t.Fatalf("role = %q", decision.Role)
	case decision.GrantID == "" || decision.ChainDigest == "":
		t.Fatal("the decision carries no grant evidence for an audit to name")
	}
	if len(resolver.requests) != 1 || resolver.requests[0].Method != "task/list" {
		t.Fatalf("resolver saw %#v", resolver.requests)
	}
	if len(audit.records) != 1 || audit.records[0].Decision != "allow" {
		t.Fatalf("audit = %#v", audit.records)
	}
}

// A derived credential names one grant, and the resolved chain must contain
// exactly it. That is what stops a credential from outliving, reviving, or
// re-scoping the grant it was issued against.
func TestAuthorizeMethodPinsTheExactGrantACredentialNames(t *testing.T) {
	resolver := &stubPermissionResolver{decision: readDecision()}
	h, _ := signedHandler(t, resolver, nil)
	request := methodAuthRequest(signedTestKey(1), "task/list")
	request.GrantReference = "30918:" + strings.Repeat("a", 64) + ":ci"
	if _, err := h.AuthorizeMethod(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if got := resolver.requests[0].GrantReference; got != request.GrantReference {
		t.Fatalf("the grant pin did not reach the resolver: %q", got)
	}
	// A signed command still pins nothing, so existing callers keep their
	// behaviour exactly.
	plain := &stubPermissionResolver{decision: allowedDecision()}
	handler, _ := signedHandler(t, plain, nil)
	if err := signedAuthorize(t, handler, signedTestKey(1), "task/create",
		map[string]any{"task_id": "t", "title": "t"}); err != nil {
		t.Fatal(err)
	}
	if got := plain.requests[0].GrantReference; got != "" {
		t.Fatalf("a signed command pinned grant %q", got)
	}
}

// A credential that resolved to a different principal has been re-pointed, and
// nothing about that is recoverable.
func TestAuthorizeMethodRefusesARootPrincipalMismatch(t *testing.T) {
	resolver := &stubPermissionResolver{decision: readDecision()}
	h, _ := signedHandler(t, resolver, nil)
	request := methodAuthRequest(signedTestKey(1), "task/list")
	request.ExpectedRootPrincipal = signedTestKey(5)
	_, err := h.AuthorizeMethod(context.Background(), request)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Unresolved || authErr.Reason != "root_principal_mismatch" {
		t.Fatalf("error = %v, want a root principal denial", err)
	}
}

// A local static ACL is a local file, and a local file is exactly the thing an
// HTTP identity must not be able to outrun an on-Nostr revocation with.
func TestAuthorizeMethodRefusesLegacyStaticMode(t *testing.T) {
	h := &Handler{
		RepoAddrs: []string{signedTestRepository}, Audit: &recordingAudit{},
		ACL: map[string]CallerPolicy{signedTestKey(1): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}},
	}
	_, err := h.AuthorizeMethod(context.Background(), methodAuthRequest(signedTestKey(1), "task/list"))
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Reason != "signed_grants_required" {
		t.Fatalf("error = %v, want a signed-grants refusal", err)
	}
}

// An alias is a second spelling of a capability, and a grant scope may only
// name canonical methods. Accepting one here would let a caller address a
// capability by a name no scope can deny.
func TestAuthorizeMethodRefusesAliasesAndUnknownMethods(t *testing.T) {
	h, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, nil)
	for name, method := range map[string]string{
		"alias":   "queue/dequeue",
		"unknown": "task/nonesuch",
		"empty":   "",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := h.AuthorizeMethod(context.Background(), methodAuthRequest(signedTestKey(1), method)); err == nil {
				t.Fatal("a non-canonical method was authorized")
			}
		})
	}
}

// A question about the repository as a whole cannot be answered by a grant
// narrowed to one team: the answer would contain rows from outside its scope.
func TestAuthorizeMethodRequiresRepositoryWideAuthorityWhenAsked(t *testing.T) {
	scoped := readDecision()
	scoped.Team = "30910:" + strings.Repeat("b", 64) + ":team"
	h, _ := signedHandler(t, &stubPermissionResolver{decision: scoped}, nil)
	request := methodAuthRequest(signedTestKey(1), "task/list")
	request.RequireRepositoryWide = true
	_, err := h.AuthorizeMethod(context.Background(), request)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Reason != "team_scope_requires_repository_authority" {
		t.Fatalf("error = %v, want a repository-wide refusal", err)
	}
	// The same grant answers a question scoped to its own team.
	request.RequireRepositoryWide = false
	if _, err := h.AuthorizeMethod(context.Background(), request); err != nil {
		t.Fatalf("a team-scoped grant was refused its own team's question: %v", err)
	}
}

// Local narrowing can only remove capability, and it runs before the role is
// chosen so a ceiling can remove the very role that would have satisfied the
// descriptor.
func TestAuthorizeMethodAppliesLocalNarrowing(t *testing.T) {
	overlay := &LocalAuthorizationOverlay{
		Default: OverlayDefaultAllow,
		Principals: map[string]PrincipalRestriction{
			signedTestKey(1): {Deny: true},
		},
	}
	h, _ := signedHandler(t, &stubPermissionResolver{decision: readDecision()}, overlay)
	_, err := h.AuthorizeMethod(context.Background(), methodAuthRequest(signedTestKey(1), "task/list"))
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Reason != "overlay_principal_denied" {
		t.Fatalf("error = %v, want an overlay denial", err)
	}
}

// Unresolved evidence is not a denial. A caller must be able to retry an
// unresolved request without concluding it was refused.
func TestAuthorizeMethodKeepsUnresolvedEvidenceDistinct(t *testing.T) {
	resolver := &stubPermissionResolver{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationUnresolved,
		Reason:     indexstore.ReasonIncompleteTeamEvidence,
	}}
	h, audit := signedHandler(t, resolver, nil)
	_, err := h.AuthorizeMethod(context.Background(), methodAuthRequest(signedTestKey(1), "task/list"))
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("error = %v, want an unresolved outcome", err)
	}
	if len(audit.records) != 1 || audit.records[0].Decision != "unresolved" {
		t.Fatalf("audit = %#v", audit.records)
	}
}

// A repository this service does not serve is refused before any grant is
// resolved, and a caller cannot have one repository authorized while addressing
// another.
func TestAuthorizeMethodBindsTheRepositoryItAuthorizes(t *testing.T) {
	h, _ := signedHandler(t, &stubPermissionResolver{decision: readDecision()}, nil)
	other := "30617:" + strings.Repeat("d", 64) + ":other"
	request := methodAuthRequest(signedTestKey(1), "task/list")
	request.Repository = other
	request.Params = map[string]any{"repo_addr": other}
	_, err := h.AuthorizeMethod(context.Background(), request)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Reason != "repo_not_served" {
		t.Fatalf("error = %v, want an unserved repository refusal", err)
	}

	mismatched := methodAuthRequest(signedTestKey(1), "task/list")
	mismatched.Params = map[string]any{"repo_addr": other}
	if _, err := h.AuthorizeMethod(context.Background(), mismatched); err == nil {
		t.Fatal("a request naming two repositories was authorized")
	}
}

// A caller with no verified key resolves nothing.
func TestAuthorizeMethodRefusesAnEmptyCaller(t *testing.T) {
	h, _ := signedHandler(t, &stubPermissionResolver{decision: readDecision()}, nil)
	request := methodAuthRequest("", "task/list")
	if _, err := h.AuthorizeMethod(context.Background(), request); err == nil {
		t.Fatal("an empty caller was authorized")
	}
	timeless := methodAuthRequest(signedTestKey(1), "task/list")
	timeless.CommandAt = time.Time{}
	if _, err := h.AuthorizeMethod(context.Background(), timeless); err == nil {
		t.Fatal("a request with no command instant was authorized")
	}
}

// A non-mutating task read names its repository directly and is answered from
// that repository's own projection, so it must not require the coordinator's
// mutable task ledger that a read-only deployment deliberately does not have.
func TestAuthorizeMethodResolvesTaskReadsWithoutALedger(t *testing.T) {
	h, _ := signedHandler(t, &stubPermissionResolver{decision: readDecision()}, nil)
	if h.Ledger != nil {
		t.Fatal("this rule is only meaningful without a ledger")
	}
	request := methodAuthRequest(signedTestKey(1), "task/get")
	request.Params["task_id"] = "task-1"
	if _, err := h.AuthorizeMethod(context.Background(), request); err != nil {
		t.Fatalf("a task read required a coordinator ledger: %v", err)
	}
}
