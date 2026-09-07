package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// stubPermissionResolver returns a scripted decision so the composition rules
// can be exercised without a projection behind them.
type stubPermissionResolver struct {
	decision  teampolicy.PermissionDecision
	err       error
	status    teampolicy.EvidenceStatus
	statusErr error
	requests  []teampolicy.PermissionRequest
}

func (s *stubPermissionResolver) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	s.requests = append(s.requests, request)
	return s.decision, s.err
}

func (s *stubPermissionResolver) EvidenceStatus(context.Context, string) (teampolicy.EvidenceStatus, error) {
	return s.status, s.statusErr
}

type recordingAudit struct{ records []AuthzAuditRecord }

func (a *recordingAudit) Record(_ context.Context, record AuthzAuditRecord) error {
	a.records = append(a.records, record)
	return nil
}

const signedTestRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo"

// signedTestKeys are real curve points: the ACL and overlay both validate
// public keys, so repeated-hex placeholders would be refused by configuration
// before any authorization rule could be exercised.
var signedTestKeys = func() []string {
	keys := make([]string, 16)
	for index := range keys {
		var secret gonostr.SecretKey
		secret[31] = byte(index + 1)
		keys[index] = secret.Public().Hex()
	}
	return keys
}()

func signedTestKey(n byte) string { return signedTestKeys[int(n)%len(signedTestKeys)] }

func allowedDecision() teampolicy.PermissionDecision {
	return teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: signedTestKey(1),
		Team: "30910:x", GrantID: strings.Repeat("3", 64),
		EffectiveRoles:   []protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{signedTestRepository},
		MethodScopes:     []string{"task/create", "task/claim"},
		ChainEventIDs:    []string{strings.Repeat("3", 64)},
		PolicyRevision:   strings.Repeat("c", 64), Generation: "live-v1",
		Completeness: indexstore.CompletenessComplete,
	}
}

func signedHandler(t *testing.T, resolver SignedPermissionResolver, overlay *LocalAuthorizationOverlay) (*Handler, *recordingAudit) {
	t.Helper()
	audit := &recordingAudit{}
	return &Handler{
		RepoAddrs: []string{signedTestRepository}, Audit: audit,
		AuthorizationMode: AuthorizationModeSignedGrants, SignedPermissions: resolver, Overlay: overlay,
		// A legacy ACL is deliberately present and must never be consulted.
		ACL: map[string]CallerPolicy{
			signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
		},
	}, audit
}

func signedAuthorize(t *testing.T, h *Handler, caller, method string, params map[string]any) error {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["repo_addr"] = signedTestRepository
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(time.Unix(1_700_000_000, 0).Unix())}
	return h.authorize(context.Background(), event, method, params, caller, time.Unix(1_700_000_000, 0).UTC())
}

// TestSignedModeIsTheSolePositiveAuthority proves the legacy allowlist stops
// conferring anything once signed mode is on. A caller present in the ACL and
// absent from signed state must be refused.
func TestSignedModeIsTheSolePositiveAuthority(t *testing.T) {
	resolver := &stubPermissionResolver{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationDenied, Reason: indexstore.ReasonGrantAbsent,
		Completeness: indexstore.CompletenessComplete,
	}}
	h, audit := signedHandler(t, resolver, nil)
	err := signedAuthorize(t, h, signedTestKey(9), "task/create", map[string]any{"task_id": "t", "title": "t"})
	if err == nil {
		t.Fatal("a legacy ACL entry authorized a request in signed mode")
	}
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || authErr.Unresolved {
		t.Fatalf("error = %v, want a denial", err)
	}
	if len(audit.records) != 1 || audit.records[0].Mode != AuthorizationModeSignedGrants {
		t.Fatalf("audit = %#v", audit.records)
	}
}

// TestUnresolvedNeverFallsBackToLegacy is the no-fallback guarantee: missing
// evidence must stay unresolved even when the legacy ACL would have allowed it.
func TestUnresolvedNeverFallsBackToLegacy(t *testing.T) {
	for name, resolver := range map[string]*stubPermissionResolver{
		"incomplete projection": {decision: teampolicy.PermissionDecision{
			Resolution: indexstore.AuthorizationUnresolved, Reason: indexstore.ReasonIncompleteTeamEvidence,
		}},
		"index unavailable": {err: errors.New("relay gap")},
	} {
		t.Run(name, func(t *testing.T) {
			h, audit := signedHandler(t, resolver, nil)
			err := signedAuthorize(t, h, signedTestKey(9), "task/create", map[string]any{"task_id": "t", "title": "t"})
			var authErr *AuthorizationError
			if !errors.As(err, &authErr) || !authErr.Unresolved {
				t.Fatalf("error = %v, want an unresolved authorization", err)
			}
			if len(audit.records) != 1 || audit.records[0].Decision != "unresolved" {
				t.Fatalf("audit = %#v", audit.records)
			}
		})
	}

	// A handler configured for signed mode with no resolver at all is also
	// unresolved, never a silent legacy fallback.
	audit := &recordingAudit{}
	h := &Handler{RepoAddrs: []string{signedTestRepository}, Audit: audit, AuthorizationMode: AuthorizationModeSignedGrants,
		ACL: map[string]CallerPolicy{signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}}}
	err := signedAuthorize(t, h, signedTestKey(9), "task/create", map[string]any{"task_id": "t", "title": "t"})
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("unconfigured resolver error = %v", err)
	}
}

// TestSignedRolesMapOntoRegistryRoles proves a signed role only confers what
// the registry already lists for the service role it maps to.
func TestSignedRolesMapOntoRegistryRoles(t *testing.T) {
	resolver := &stubPermissionResolver{decision: allowedDecision()}
	h, audit := signedHandler(t, resolver, nil)
	if err := signedAuthorize(t, h, signedTestKey(1), "task/create", map[string]any{"task_id": "t", "title": "t"}); err != nil {
		t.Fatalf("team-lead was refused task/update: %v", err)
	}
	if len(audit.records) != 1 || audit.records[0].Role != RoleMaintainer {
		t.Fatalf("resolved role = %q, want maintainer", audit.records[0].Role)
	}
	if got := audit.records[0].SignedRoles; len(got) != 2 {
		t.Fatalf("signed roles = %v", got)
	}

	// The resolver is always asked about the canonical descriptor name, so a
	// method scope cannot be evaded by sending an alias.
	resolver.requests = nil
	_ = signedAuthorize(t, h, signedTestKey(1), "queue/dequeue", map[string]any{"queue": "q"})
	if len(resolver.requests) == 0 || resolver.requests[0].Method != "queue/claim-next" {
		t.Fatalf("resolver was asked about %q, want the canonical name", resolver.requests[0].Method)
	}
}

// TestReservedSignedRolesConferNothing proves integration-bot and
// notification-worker do not silently inherit an existing role's capability.
//
// integration-bot now maps to its own service role, which the v1 scope-profile
// union does list -- so this test also pins the narrowing that keeps that from
// becoming a bypass: WITHOUT an app installation the role is dropped, and a
// plain grant naming integration-bot authorizes nothing. Otherwise an admin
// could issue an ordinary integration-bot grant and reach every profile method
// with no app, no consent challenge, and no revocation cascade.
func TestReservedSignedRolesConferNothing(t *testing.T) {
	decision := allowedDecision()
	decision.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleIntegrationBot, protocol.GrantRoleNotificationWorker}
	h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
	if err := signedAuthorize(t, h, signedTestKey(1), "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
		t.Fatal("a reserved signed role authorized a task mutation")
	}
	// task/get is in task:read, so the role reaches it at the registry level.
	// It must still be refused without an installation.
	if err := signedAuthorize(t, h, signedTestKey(1), "task/get", map[string]any{"task_id": "t"}); err == nil {
		t.Fatal("integration-bot reached a profile method with no app installation")
	}
}

// TestOverlayCanOnlyNarrow is the adversarial half: every attempted local
// broadening must remain ineffective, and every restriction must bite.
func TestOverlayCanOnlyNarrow(t *testing.T) {
	principal := signedTestKey(1)
	otherRepository := "30617:" + strings.Repeat("b", 64) + ":other"

	t.Run("restrictions bite", func(t *testing.T) {
		cases := map[string]PrincipalRestriction{
			"deny all":           {Deny: true},
			"role ceiling":       {Roles: []Role{RoleReadOnly}},
			"repository ceiling": {Repositories: []string{otherRepository}},
			"method ceiling":     {Methods: []string{"task/claim"}},
			"field ceiling":      {DeniedFields: []string{"task_id"}},
			"worker identity":    {WorkerIdentities: []string{"someone-else"}},
			"reviewer identity":  {ReviewerIdentities: []string{"someone-else"}},
		}
		for name, restriction := range cases {
			t.Run(name, func(t *testing.T) {
				overlay := &LocalAuthorizationOverlay{
					Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{principal: restriction},
				}
				h, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, overlay)
				if err := signedAuthorize(t, h, principal, "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
					t.Fatalf("restriction %q did not narrow", name)
				}
			})
		}
	})

	t.Run("broadening is ineffective", func(t *testing.T) {
		// The signed decision confers only team-lead/team-member on one
		// repository and two methods. Each overlay below names strictly more.
		narrow := allowedDecision()
		narrow.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleTeamGuest}
		narrow.MethodScopes = []string{"task/create"}
		cases := map[string]struct {
			restriction PrincipalRestriction
			method      string
			repository  string
		}{
			"role":       {PrincipalRestriction{Roles: []Role{RoleAdmin}}, "task/create", signedTestRepository},
			"method":     {PrincipalRestriction{Methods: []string{"task/claim", "task/create"}}, "task/claim", signedTestRepository},
			"repository": {PrincipalRestriction{Repositories: []string{signedTestRepository, otherRepository}}, "task/create", otherRepository},
		}
		for name, test := range cases {
			t.Run(name, func(t *testing.T) {
				overlay := &LocalAuthorizationOverlay{
					Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{principal: test.restriction},
				}
				audit := &recordingAudit{}
				h := &Handler{
					RepoAddrs: []string{signedTestRepository, otherRepository}, Audit: audit,
					AuthorizationMode: AuthorizationModeSignedGrants,
					SignedPermissions: &stubPermissionResolver{decision: narrow}, Overlay: overlay,
				}
				params := map[string]any{"task_id": "t", "repo_addr": test.repository}
				event := &gonostr.Event{CreatedAt: gonostr.Timestamp(1_700_000_000)}
				if err := h.authorize(context.Background(), event, test.method, params, principal, time.Unix(1_700_000_000, 0).UTC()); err == nil {
					t.Fatalf("overlay broadened %s beyond the signed grant", name)
				}
			})
		}
	})

	t.Run("default deny applies to unlisted principals", func(t *testing.T) {
		overlay := &LocalAuthorizationOverlay{Default: OverlayDefaultDeny}
		h, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, overlay)
		if err := signedAuthorize(t, h, principal, "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
			t.Fatal("an unlisted principal was allowed under default deny")
		}
	})

	t.Run("no restriction leaves signed authority intact", func(t *testing.T) {
		overlay := &LocalAuthorizationOverlay{Default: OverlayDefaultAllow}
		h, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, overlay)
		if err := signedAuthorize(t, h, principal, "task/create", map[string]any{"task_id": "t", "title": "t"}); err != nil {
			t.Fatalf("an empty overlay narrowed a signed grant: %v", err)
		}
	})
}

// TestOverlayIsKeyedByRootPrincipalNotDeviceKey proves restricting a principal
// also restricts every device key it certifies.
func TestOverlayIsKeyedByRootPrincipalNotDeviceKey(t *testing.T) {
	principal, device := signedTestKey(1), signedTestKey(2)
	overlay := &LocalAuthorizationOverlay{
		Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{principal: {Deny: true}},
	}
	h, audit := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, overlay)
	if err := signedAuthorize(t, h, device, "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
		t.Fatal("a device key escaped its principal's restriction")
	}
	if len(audit.records) != 1 {
		t.Fatalf("audit = %#v", audit.records)
	}
	record := audit.records[0]
	if record.RootPrincipal != principal || record.DelegatedKey != device || record.Caller != device {
		t.Fatalf("audit does not name both identities: %#v", record)
	}

	// An overlay keyed by the device key itself is simply not a restriction on
	// the principal, so it must not be read as one.
	deviceKeyed := &LocalAuthorizationOverlay{
		Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{device: {Deny: true}},
	}
	allowed, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, deviceKeyed)
	if err := signedAuthorize(t, allowed, device, "task/create", map[string]any{"task_id": "t", "title": "t"}); err != nil {
		t.Fatalf("a device-keyed overlay entry was applied as a principal restriction: %v", err)
	}
}

// TestPossessionOfADelegatedKeyIsNotAuthority proves the service never treats a
// signing key as capability without an active grant certifying it.
func TestPossessionOfADelegatedKeyIsNotAuthority(t *testing.T) {
	for name, decision := range map[string]teampolicy.PermissionDecision{
		"expired grant": {Resolution: indexstore.AuthorizationDenied, Reason: indexstore.ReasonGrantExpired, Completeness: indexstore.CompletenessComplete},
		"revoked grant": {Resolution: indexstore.AuthorizationDenied, Reason: indexstore.ReasonGrantRevoked, Completeness: indexstore.CompletenessComplete},
		"no grant":      {Resolution: indexstore.AuthorizationDenied, Reason: indexstore.ReasonGrantAbsent, Completeness: indexstore.CompletenessComplete},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := signedHandler(t, &stubPermissionResolver{decision: decision}, nil)
			if err := signedAuthorize(t, h, signedTestKey(2), "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
				t.Fatal("a key with no active certifying grant was authorized")
			}
		})
	}
}

// TestLegacyModeIsUnchanged proves an existing deployment keeps working exactly
// as before: no resolver, no overlay, same allowlist semantics.
func TestLegacyModeIsUnchanged(t *testing.T) {
	audit := &recordingAudit{}
	h := &Handler{
		RepoAddrs: []string{signedTestRepository}, Audit: audit,
		ACL: map[string]CallerPolicy{
			signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{signedTestRepository}},
		},
	}
	if h.authorizationMode() != AuthorizationModeLegacyStatic {
		t.Fatal("the zero handler is not legacy-static")
	}
	if err := signedAuthorize(t, h, signedTestKey(9), "task/create", map[string]any{"task_id": "t", "title": "t"}); err != nil {
		t.Fatalf("legacy allowlist was refused: %v", err)
	}
	if err := signedAuthorize(t, h, signedTestKey(8), "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
		t.Fatal("an unknown legacy caller was authorized")
	}
	if len(audit.records) != 2 || audit.records[0].Mode != AuthorizationModeLegacyStatic {
		t.Fatalf("audit = %#v", audit.records)
	}
	// Legacy mode consults no resolver at all.
	if audit.records[0].RootPrincipal != signedTestKey(9) || audit.records[0].GrantID != "" {
		t.Fatalf("legacy audit carries signed evidence: %#v", audit.records[0])
	}
}

func TestAuthorizationConfigModeValidation(t *testing.T) {
	valid := map[string]AuthorizationConfig{
		"legacy default": {Callers: map[string]CallerPolicy{
			signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{signedTestRepository}}}},
		"explicit legacy": {Mode: AuthorizationModeLegacyStatic, Callers: map[string]CallerPolicy{
			signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{signedTestRepository}}}},
		"signed": {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{Default: OverlayDefaultAllow}},
		"signed with restriction": {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{
			Default:    OverlayDefaultDeny,
			Principals: map[string]PrincipalRestriction{signedTestKey(1): {Roles: []Role{"team-lead"}, Methods: []string{"task/update"}}},
		}},
	}
	for name, config := range valid {
		if err := config.Validate(); err != nil {
			t.Fatalf("%s was refused: %v", name, err)
		}
	}

	invalid := map[string]AuthorizationConfig{
		"both schemas": {Callers: map[string]CallerPolicy{signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}},
			Overlay: &LocalAuthorizationOverlay{Default: OverlayDefaultAllow}},
		"signed without overlay": {Mode: AuthorizationModeSignedGrants},
		"legacy with overlay":    {Mode: AuthorizationModeLegacyStatic, Overlay: &LocalAuthorizationOverlay{Default: OverlayDefaultAllow}},
		"unknown mode":           {Mode: "hybrid", Callers: map[string]CallerPolicy{signedTestKey(9): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}}},
		"bad overlay default":    {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{Default: "maybe"}},
		"unknown overlay role": {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{
			Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{signedTestKey(1): {Roles: []Role{"root"}}}}},
		"unknown overlay method": {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{
			Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{signedTestKey(1): {Methods: []string{"task/nope"}}}}},
		"empty overlay list": {Mode: AuthorizationModeSignedGrants, Overlay: &LocalAuthorizationOverlay{
			Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{signedTestKey(1): {Repositories: []string{}}}}},
	}
	for name, config := range invalid {
		if err := config.Validate(); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}

	// A legacy allowlist may not name a Phase 2 role: no descriptor lists one,
	// so the entry would grant nothing while appearing to grant something.
	legacyPhase2 := AuthorizationConfig{Callers: map[string]CallerPolicy{
		signedTestKey(9): {Roles: []Role{"team-lead"}, Repositories: []string{signedTestRepository}}}}
	if err := legacyPhase2.Validate(); err == nil {
		t.Fatal("a legacy allowlist accepted a Phase 2 signed role")
	}
}

// TestShippedACLExamplesValidate proves both documented examples load, and that
// they are separate documents rather than one hybrid.
func TestShippedACLExamplesValidate(t *testing.T) {
	for _, name := range []string{"nostrig-acl.example.json", "nostrig-acl-signed-grants.example.json"} {
		path := filepath.Join("..", "..", "config", name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var config AuthorizationConfig
		if err := json.Unmarshal(raw, &config); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := config.Validate(); err != nil {
			t.Fatalf("%s failed validation: %v", name, err)
		}
		if len(config.Callers) != 0 && config.Overlay != nil {
			t.Fatalf("%s combines both schemas", name)
		}
	}
}

func TestOverlayRoleCeilingNormalizesSignedRoles(t *testing.T) {
	cases := map[Role]Role{
		"admin": RoleAdmin, "maintainer": RoleMaintainer,
		"team-lead": RoleMaintainer, "team-member": RoleWorker, "team-guest": RoleGuest,
		"organization-admin": RoleOperator,
		// "triager" now names a service role of its own, so an overlay writing
		// it caps at triage rather than at dispatcher. That is the narrower
		// reading of the same word, and an overlay may only ever narrow: an
		// operator who means "may triage AND may file work" writes both roles.
		"triager": RoleTriager,
	}
	for input, want := range cases {
		got, ok := OverlayRoleCeiling(input)
		if !ok || got != want {
			t.Fatalf("ceiling(%q) = %q,%v want %q", input, got, ok, want)
		}
	}
	// Neither app-facing role is reserved any more: each ceilings onto its own
	// service role. integration-bot is additionally inert without an app
	// installation, which resolveSignedAuthority enforces rather than the
	// ceiling.
	if got, ok := OverlayRoleCeiling("integration-bot"); !ok || got != RoleIntegrationBot {
		t.Fatalf("ceiling(integration-bot) = %q,%v", got, ok)
	}
	if got, ok := OverlayRoleCeiling("notification-worker"); !ok || got != RoleNotificationWorker {
		t.Fatalf("ceiling(notification-worker) = %q,%v", got, ok)
	}
	if _, ok := OverlayRoleCeiling("root"); ok {
		t.Fatal("an unknown role produced a ceiling")
	}
}

func TestAuthorizationReadinessReportsEvidenceWithoutSecrets(t *testing.T) {
	ctx := context.Background()
	resolver := &stubPermissionResolver{status: teampolicy.EvidenceStatus{
		Repository: signedTestRepository, Generation: "live-v1", Configured: true, Complete: true,
		Organizations: 1, Teams: 2, Grants: 3,
	}}
	h, _ := signedHandler(t, resolver, nil)
	readiness := h.AuthorizationReadiness(ctx)
	if !readiness.Ready || readiness.Mode != AuthorizationModeSignedGrants || len(readiness.Repositories) != 1 {
		t.Fatalf("readiness = %#v", readiness)
	}
	encoded, err := json.Marshal(readiness)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"nsec", "bunker://", "epoch_key", "ciphertext", "delegated_key", "grant_id"} {
		if strings.Contains(strings.ToLower(string(encoded)), marker) {
			t.Fatalf("readiness diagnostics leak %q: %s", marker, encoded)
		}
	}

	// Runtime evidence loss degrades readiness; it never changes the mode.
	resolver.status = teampolicy.EvidenceStatus{Repository: signedTestRepository, Configured: true, Complete: false, Reason: indexstore.ReasonIncompleteTeamEvidence}
	degraded := h.AuthorizationReadiness(ctx)
	if degraded.Ready || degraded.Mode != AuthorizationModeSignedGrants {
		t.Fatalf("degraded readiness = %#v", degraded)
	}

	// A legacy handler is ready and reports no repositories.
	legacy := &Handler{Audit: &recordingAudit{}}
	if got := legacy.AuthorizationReadiness(ctx); !got.Ready || got.Mode != AuthorizationModeLegacyStatic {
		t.Fatalf("legacy readiness = %#v", got)
	}
}

// TestSignedModeRefusesUnconfiguredRepository proves signed mode does not
// silently authorize a repository it was not configured for.
func TestSignedModeRefusesUnconfiguredRepository(t *testing.T) {
	h, _ := signedHandler(t, &stubPermissionResolver{decision: allowedDecision()}, nil)
	h.SignedRepositories = []string{"30617:" + strings.Repeat("b", 64) + ":other"}
	if err := signedAuthorize(t, h, signedTestKey(1), "task/create", map[string]any{"task_id": "t", "title": "t"}); err == nil {
		t.Fatal("an unconfigured repository was authorized")
	}
}

// TestCommentModerationUsesResolvedAuthority proves moderation stops reading the
// legacy allowlist once signed mode is on.
func TestCommentModerationUsesResolvedAuthority(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	admin := allowedDecision()
	admin.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleTeamLead}
	granted, _ := signedHandler(t, &stubPermissionResolver{decision: admin}, nil)
	if !granted.callerCanModerateComments(ctx, signedTestKey(1), signedTestRepository, nil, now) {
		t.Fatal("a signed team-lead could not moderate")
	}

	member := allowedDecision()
	member.EffectiveRoles = []protocol.GrantRole{protocol.GrantRoleTeamMember}
	limited, _ := signedHandler(t, &stubPermissionResolver{decision: member}, nil)
	if limited.callerCanModerateComments(ctx, signedTestKey(1), signedTestRepository, nil, now) {
		t.Fatal("a signed team-member moderated")
	}

	// The legacy ACL entry on the handler must not confer moderation.
	if limited.callerCanModerateComments(ctx, signedTestKey(9), signedTestRepository, nil, now) {
		t.Fatal("a legacy ACL admin moderated in signed mode")
	}

	// An overlay that caps the principal below maintainer removes moderation.
	capped, _ := signedHandler(t, &stubPermissionResolver{decision: admin}, &LocalAuthorizationOverlay{
		Default: OverlayDefaultAllow, Principals: map[string]PrincipalRestriction{signedTestKey(1): {Roles: []Role{RoleReadOnly}}},
	})
	if capped.callerCanModerateComments(ctx, signedTestKey(1), signedTestRepository, nil, now) {
		t.Fatal("an overlay-capped principal moderated")
	}
}

// TestDiagnosticsRedactAuthorizationEvidence proves the observability surface
// reports posture and counts only. A diagnostics endpoint that leaked a grant
// payload or a device key would publish authorization state to anyone who could
// reach it.
func TestDiagnosticsRedactAuthorizationEvidence(t *testing.T) {
	observer := newServiceObserver([]string{"wss://relay.example"}, 1, 10)
	observer.setAuthorizationReadiness(SignedAuthorizationReadiness{
		Mode: AuthorizationModeSignedGrants, Ready: false,
		Repositories: []RepositoryEvidenceReadiness{{
			Repository: signedTestRepository, Generation: "live-v1", Configured: true,
			Complete: false, Organizations: 1, Teams: 2, Grants: 3,
			Reason: indexstore.ReasonIncompleteTeamEvidence,
		}},
	})
	server := httptest.NewServer(observer.handler())
	defer server.Close()

	response, err := http.Get(server.URL + "/diagnostics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.ToLower(string(body))
	if !strings.Contains(payload, "signed-grants") || !strings.Contains(payload, "incomplete_team_evidence") {
		t.Fatalf("diagnostics omit the authorization posture: %s", body)
	}
	for _, marker := range []string{"nsec", "bunker://", "epoch_key", "ciphertext", "delegated_key", "grant_id", "private_key"} {
		if strings.Contains(payload, marker) {
			t.Fatalf("diagnostics leak %q: %s", marker, body)
		}
	}

	// Incomplete evidence must also make the service report itself not ready.
	ready, err := http.Get(server.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Body.Close()
	if ready.StatusCode == http.StatusOK {
		t.Fatal("a service with incomplete signed-grant evidence reported ready")
	}
}
