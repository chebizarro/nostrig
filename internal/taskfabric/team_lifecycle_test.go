package taskfabric

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// lifecycleAuthorizer admits every structurally valid team-policy event. Signer
// authority is proven by internal/coordination and exercised there; this file
// proves what the *service* does with the resulting projection.
type lifecycleAuthorizer struct{}

func (lifecycleAuthorizer) result() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityCoordination, materializer.CapabilityMutation},
		},
	}, nil
}

func (a lifecycleAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.result()
}
func (a lifecycleAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.result()
}
func (a lifecycleAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.result()
}
func (a lifecycleAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.result()
}
func (a lifecycleAuthorizer) DecideRoleGrant(context.Context, indexer.AuthorizedEvent, protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	return a.result()
}
func (a lifecycleAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return a.result()
}

type lifecycle struct {
	t            *testing.T
	ctx          context.Context
	store        indexstore.Store
	index        *indexer.Indexer
	ownerKey     gonostr.SecretKey
	principalKey gonostr.SecretKey
	deviceKey    gonostr.SecretKey
	strangerKey  gonostr.SecretKey
	owner        string
	principal    string
	device       string
	stranger     string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	at           time.Time
	frontier     []string
	grantID      string
}

func newLifecycle(t *testing.T, visibility protocol.OrganizationVisibility) *lifecycle {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, lifecycleAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var owner, principal, device, stranger gonostr.SecretKey
	owner[31], principal[31], device[31], stranger[31] = 51, 52, 53, 54
	l := &lifecycle{
		t: t, ctx: ctx, store: store, index: index,
		ownerKey: owner, principalKey: principal, deviceKey: device, strangerKey: stranger,
		owner: owner.Public().Hex(), principal: principal.Public().Hex(),
		device: device.Public().Hex(), stranger: stranger.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	l.repository = "30617:" + l.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, l.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	l.policy = "30910:" + l.owner + ":" + policyD
	if l.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, l.owner, l.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if l.team, err = protocol.EntityCoordinate(protocol.EntityTeam, l.owner, l.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	l.createOrganization()
	l.createTeam(visibility, 0, "")
	return l
}

func (l *lifecycle) ingest(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	l.t.Helper()
	if err := event.Sign(key); err != nil {
		l.t.Fatal(err)
	}
	result, err := l.index.Ingest(l.ctx, indexer.SourceEnvelope{Event: event})
	if err != nil {
		l.t.Fatalf("ingest: %v", err)
	}
	if result.Status != indexer.IngestApplied {
		l.t.Fatalf("ingest status = %q reason = %q", result.Status, result.Reason)
	}
	return event
}

func (l *lifecycle) createOrganization() {
	l.t.Helper()
	event, err := nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: l.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{l.repository}, Policy: l.policy, PolicyEventID: l.policyEvent,
	}, l.at)
	if err != nil {
		l.t.Fatal(err)
	}
	l.ingest(event, l.ownerKey)
}

func (l *lifecycle) createTeam(visibility protocol.OrganizationVisibility, epoch uint64, rotation string) {
	l.t.Helper()
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: l.repository, Organization: l.organization, Parent: l.organization,
		Visibility: visibility, RepositoryScopes: []string{l.repository},
		Policy: l.policy, PolicyEventID: l.policyEvent,
	}
	if visibility == protocol.VisibilityPrivate {
		payload.CurrentGroupKeyEpoch = &protocol.TeamGroupKeyEpochRef{Epoch: epoch, RotationEventID: rotation}
	}
	// A team entity is a replaceable event, so a republish must advance
	// created_at to win under NIP-01. The genesis team lands at at+1s; each
	// republish (e.g. flipping the team to private at a higher epoch) lands one
	// second later per epoch so the newest revision is unambiguously current.
	// Seeding two revisions at the same second would make the live revision
	// depend on which same-second event id sorts lower — the tie-break
	// direction pinned by TestReplaceableEntityWinsNIP01TieBreak — which is not
	// what this test means to exercise.
	createdAt := l.at.Add(time.Second + time.Duration(epoch)*time.Second)
	event, err := nostrig.BuildTeamEntityEvent(payload, createdAt)
	if err != nil {
		l.t.Fatal(err)
	}
	l.ingest(event, l.ownerKey)
}

func (l *lifecycle) security(payload protocol.SecurityOperationPayload, at time.Time, parents ...string) *gonostr.Event {
	l.t.Helper()
	// The frontier may already contain a coordinate the caller names explicitly;
	// the protocol requires sorted unique parents, so duplicates are collapsed.
	sorted := indexstore.SortedUniqueStrings(parents)
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: l.policy, PolicyEventID: l.policyEvent, Team: l.team, Parents: sorted, Payload: payload,
	}, at)
	if err != nil {
		l.t.Fatal(err)
	}
	signed := l.ingest(event, l.ownerKey)
	l.frontier = []string{signed.ID.Hex()}
	return signed
}

// grantPrincipal issues a grant certifying both the principal and its device.
func (l *lifecycle) grantPrincipal(expires *int64) string {
	l.t.Helper()
	event := l.security(protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: l.team, Principal: l.principal,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamLead}, RepositoryScopes: []string{l.repository},
		MethodScopes: []string{"task/create", "task/claim"},
		DelegatedKey: l.device, ExpiresAt: expires,
	}, l.at.Add(2*time.Second), l.frontier...)
	l.grantID = event.ID.Hex()
	return l.grantID
}

func (l *lifecycle) revokeGrant() {
	l.t.Helper()
	l.security(protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: l.team, GrantID: l.grantID, Reason: "membership ended",
	}, l.at.Add(3*time.Second), append(append([]string(nil), l.frontier...), l.grantID)...)
}

func (l *lifecycle) handler(overlay *LocalAuthorizationOverlay) (*Handler, *recordingAudit) {
	l.t.Helper()
	resolver, err := teampolicy.NewEffectivePermissionResolver(l.store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return l.at.Add(10 * time.Second) },
	})
	if err != nil {
		l.t.Fatal(err)
	}
	audit := &recordingAudit{}
	return &Handler{
		RepoAddrs: []string{l.repository}, Audit: audit,
		AuthorizationMode: AuthorizationModeSignedGrants, SignedPermissions: resolver, Overlay: overlay,
		// A permissive legacy allowlist that must never take effect.
		ACL: map[string]CallerPolicy{
			l.stranger: {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
		},
	}, audit
}

func (l *lifecycle) authorize(h *Handler, caller string) error {
	l.t.Helper()
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(l.at.Add(10 * time.Second).Unix())}
	return h.authorize(l.ctx, event, "task/create", map[string]any{
		"repo_addr": l.repository, "task_id": "fleet-1", "title": "Ship it",
	}, caller, l.at.Add(10*time.Second))
}

// TestTeamLifecycleThroughTheServeAuthorizationPath is the item's acceptance
// criterion end to end: organization, team, grant, a delegated device key
// signing a real command, revocation cutting both off, and a local overlay that
// narrows but cannot restore.
func TestTeamLifecycleThroughTheServeAuthorizationPath(t *testing.T) {
	l := newLifecycle(t, protocol.VisibilityPublic)
	h, audit := l.handler(nil)

	// Before any grant, signed state confers nothing, and the legacy allowlist
	// entry for the stranger is inert.
	if err := l.authorize(h, l.principal); err == nil {
		t.Fatal("an ungranted principal was authorized")
	}
	if err := l.authorize(h, l.stranger); err == nil {
		t.Fatal("a legacy ACL admin was authorized in signed mode")
	}

	expires := l.at.Add(time.Hour).Unix()
	l.grantPrincipal(&expires)

	// The root principal may act.
	if err := l.authorize(h, l.principal); err != nil {
		t.Fatalf("granted principal was refused: %v", err)
	}
	// So may its certified device key, and the audit names both identities.
	audit.records = nil
	if err := l.authorize(h, l.device); err != nil {
		t.Fatalf("certified device key was refused: %v", err)
	}
	record := audit.records[len(audit.records)-1]
	if record.RootPrincipal != l.principal || record.DelegatedKey != l.device {
		t.Fatalf("audit does not name both identities: %#v", record)
	}
	if record.GrantID != l.grantID || record.GrantChainDigest == "" || record.ProjectionGeneration == "" {
		t.Fatalf("audit lacks grant-chain evidence: %#v", record)
	}
	if record.Role != RoleMaintainer {
		t.Fatalf("team-lead resolved to role %q", record.Role)
	}
	// An unrelated key is still refused.
	if err := l.authorize(h, l.stranger); err == nil {
		t.Fatal("a stranger was authorized after an unrelated grant")
	}

	// Revocation cuts off the principal and every device it certified.
	l.revokeGrant()
	for name, caller := range map[string]string{"principal": l.principal, "device": l.device} {
		err := l.authorize(h, caller)
		if err == nil {
			t.Fatalf("%s retained access after revocation", name)
		}
		var authErr *AuthorizationError
		if !errors.As(err, &authErr) || authErr.Unresolved {
			t.Fatalf("%s post-revocation error = %v, want a denial", name, err)
		}
	}
}

// TestOverlayNarrowsALiveGrantButCannotRestoreIt runs the adversarial half
// against a real projection rather than a stub.
func TestOverlayNarrowsALiveGrantButCannotRestoreIt(t *testing.T) {
	l := newLifecycle(t, protocol.VisibilityPublic)
	expires := l.at.Add(time.Hour).Unix()
	l.grantPrincipal(&expires)

	capped, _ := l.handler(&LocalAuthorizationOverlay{
		Default:    OverlayDefaultAllow,
		Principals: map[string]PrincipalRestriction{l.principal: {Roles: []Role{RoleReadOnly}}},
	})
	if err := l.authorize(capped, l.principal); err == nil {
		t.Fatal("a role ceiling did not narrow a live grant")
	}
	if err := l.authorize(capped, l.device); err == nil {
		t.Fatal("a role ceiling on the principal did not reach its device key")
	}

	// After revocation, no overlay can restore access.
	l.revokeGrant()
	permissive, _ := l.handler(&LocalAuthorizationOverlay{
		Default: OverlayDefaultAllow,
		Principals: map[string]PrincipalRestriction{
			l.principal: {Roles: []Role{RoleAdmin}, Repositories: []string{l.repository}, Methods: []string{"task/create"}},
		},
	})
	if err := l.authorize(permissive, l.principal); err == nil {
		t.Fatal("an overlay restored access that signed state revoked")
	}
}

// TestIncompleteEvidenceIsUnresolvedNotLegacy proves that losing coverage
// changes the answer to unresolved without invoking the legacy ACL.
func TestIncompleteEvidenceIsUnresolvedNotLegacy(t *testing.T) {
	l := newLifecycle(t, protocol.VisibilityPublic)
	expires := l.at.Add(time.Hour).Unix()
	l.grantPrincipal(&expires)
	h, audit := l.handler(nil)
	if err := l.authorize(h, l.principal); err != nil {
		t.Fatalf("complete evidence was refused: %v", err)
	}

	// Make the team's security evidence incomplete, exactly as a missing causal
	// parent would. Authorization must become unresolved, never fall back.
	if err := l.store.Write(l.ctx, func(tx indexstore.WriteTx) error {
		var current indexstore.TeamSecurityRecord
		var found bool
		if err := l.store.View(l.ctx, func(read indexstore.ReadTx) error {
			generation, ok, e := read.ActiveGeneration(l.ctx, l.repository)
			if e != nil || !ok {
				return e
			}
			current, found, e = read.TeamSecurity(l.ctx, indexstore.TeamSecurityKey{Repository: l.repository, Team: l.team}, generation)
			return e
		}); err != nil {
			return err
		}
		if !found {
			t.Fatal("team security projection is missing")
		}
		current.Completeness = indexstore.CompletenessBoundedIncomplete
		current.Reason = indexstore.ReasonMissingGrantParent
		canonical, err := indexstore.CanonicalTeamSecurityRecord(current)
		if err != nil {
			return err
		}
		_, err = tx.ReplaceTeamSecurityProjection(l.ctx, canonical, current.RowRevision)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	audit.records = nil
	err := l.authorize(h, l.principal)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("error = %v, want an unresolved authorization", err)
	}
	if len(audit.records) == 0 || audit.records[len(audit.records)-1].Decision != "unresolved" {
		t.Fatalf("audit = %#v", audit.records)
	}
	// The legacy allowlist is still inert.
	if err := l.authorize(h, l.stranger); err == nil {
		t.Fatal("incomplete evidence enabled the legacy ACL")
	}
}

// TestPrivateTeamMembershipChangeIsUnresolvedUntilRotation proves the staged
// two-authority interval is unresolved rather than partially active.
func TestPrivateTeamMembershipChangeIsUnresolvedUntilRotation(t *testing.T) {
	l := newLifecycle(t, protocol.VisibilityPublic)
	expires := l.at.Add(time.Hour).Unix()
	l.grantPrincipal(&expires)

	// Commit a genesis epoch over the current member set, then republish the
	// team as private pointing at it.
	recipients := []string{l.principal, l.device}
	sort.Strings(recipients)
	rotation := l.security(protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: l.team, Epoch: 1,
		Reason:          protocol.RotationMembershipChange,
		RecipientDigest: protocol.TeamKeyRecipientDigest(1, recipients), RecipientCount: uint32(len(recipients)),
	}, l.at.Add(4*time.Second), l.frontier...)
	l.createTeam(protocol.VisibilityPrivate, 1, rotation.ID.Hex())

	h, _ := l.handler(nil)
	if err := l.authorize(h, l.principal); err != nil {
		t.Fatalf("a settled private team refused its member: %v", err)
	}

	// A membership change without a rotation leaves the team unsettled.
	l.security(protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: l.team, Principal: l.stranger,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{l.repository},
	}, l.at.Add(5*time.Second), l.frontier...)

	err := l.authorize(h, l.principal)
	var authErr *AuthorizationError
	if !errors.As(err, &authErr) || !authErr.Unresolved {
		t.Fatalf("error = %v, want unresolved while awaiting rotation", err)
	}
	if !strings.Contains(authErr.Reason, string(indexstore.ReasonRotationRequired)) {
		t.Fatalf("unresolved reason = %q", authErr.Reason)
	}
}
