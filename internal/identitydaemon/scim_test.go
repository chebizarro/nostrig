package identitydaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type scimBindings struct{ values map[string]string }

func (b *scimBindings) ResolveBinding(_ context.Context, _ string, hash string) (string, bool, error) {
	v, ok := b.values[hash]
	return v, ok, nil
}

type scimProvisioner struct {
	changes              []SCIMChange
	published            []Artifact
	completeAfterPublish bool
	checks               map[string]int
}

func (p *scimProvisioner) Prepare(_ context.Context, c SCIMChange) (SCIMPrepared, error) {
	raw, _ := json.Marshal(c)
	grant := c.GrantID
	if grant == "" {
		grant = hashID("grant", string(raw), string([]byte{byte(len(p.changes))}))
	}
	artifact := Artifact{Operation: map[bool]string{true: "grant-issue", false: "grant-revoke"}[c.Kind == SCIMGrantIssue], InnerEventJSON: append([]byte("inner:"), raw...), GiftWrapEventJSON: append([]byte("outer:"), raw...), RequestEventID: strings.Repeat("a", 64), PublishedEventID: strings.Repeat("b", 64), Recipient: strings.Repeat("c", 64), CorrelationID: hashID(string(raw))}
	p.changes = append(p.changes, c)
	return SCIMPrepared{Artifact: artifact, Target: SCIMTarget{Kind: c.Kind, Team: c.Team, Principal: c.Principal, GrantID: grant, RotationEventID: hashID("rotation", string(raw))}}, nil
}
func (p *scimProvisioner) Publish(_ context.Context, a Artifact) (PublishResult, error) {
	p.published = append(p.published, a)
	return PublishResult{Acknowledged: true, AckEventID: strings.Repeat("d", 64), OperationID: "operation"}, nil
}
func (p *scimProvisioner) Materialized(_ context.Context, target SCIMTarget) (bool, error) {
	if p.checks == nil {
		p.checks = map[string]int{}
	}
	key := string(target.Kind) + ":" + target.GrantID
	p.checks[key]++
	return p.completeAfterPublish && p.checks[key] > 1, nil
}

func scimAuthority(t *testing.T) (protocol.IdentityAuthorityV1, string) {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repo := "30617:" + owner + ":repository"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repo, "current")
	org, _ := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repo, "acme")
	team, _ := protocol.EntityCoordinate(protocol.EntityTeam, owner, org, "engineering")
	issuer := "https://idp.example.com"
	groupHash, _ := protocol.SCIMGroupExternalIDHash(strings.Repeat("01", 32), issuer, "engineering-group")
	value := protocol.IdentityAuthorityV1{Schema: protocol.SchemaIdentityAuthorityV1, Repository: repo, Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64), AuthorityPubKey: strings.Repeat("c", 64), Salt: strings.Repeat("01", 32), OIDCIssuers: []string{issuer}, SCIM: &protocol.IdentitySCIMProvisioningV1{Issuer: issuer, Groups: []protocol.IdentitySCIMGroupMappingV1{{ExternalIDHash: groupHash, Team: team, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{repo}}}}}
	canonical, err := protocol.CanonicalIdentityAuthorityV1(value)
	if err != nil {
		t.Fatal(err)
	}
	return canonical, groupHash
}
func scimRequest(t *testing.T, h http.Handler, method, path string, body any, token string, etagValue string) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/scim+json")
	}
	if etagValue != "" {
		req.Header.Set("If-Match", etagValue)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestSCIMLazyGrantJourneyAndDeprovision(t *testing.T) {
	authority, groupID := scimAuthority(t)
	store, err := OpenStore(filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bindings := &scimBindings{values: map[string]string{}}
	publisher := &scimProvisioner{completeAfterPublish: true}
	auth := SCIMAuth{digest: sha256.Sum256([]byte("bearer-secret"))}
	service, err := NewSCIMService(store, authority, auth, bindings, publisher)
	if err != nil {
		t.Fatal(err)
	}
	handler := service.Handler()
	userBody := map[string]any{"schemas": []string{SCIMUserSchema}, "externalId": "employee-42", "userName": "employee@example.com", "active": true, SCIMIdentityExtension: map[string]any{"pubkeyHint": strings.Repeat("9", 64)}}
	created := scimRequest(t, handler, "POST", "/scim/v2/Users", userBody, "bearer-secret", "")
	if created.Code != 202 {
		t.Fatalf("create user status=%d body=%s", created.Code, created.Body.String())
	}
	var user map[string]any
	_ = json.Unmarshal(created.Body.Bytes(), &user)
	userID := user["id"].(string)
	groupBody := map[string]any{"schemas": []string{SCIMGroupSchema}, "externalId": "engineering-group", "displayName": "Engineering", "members": []map[string]string{{"value": userID}}}
	group := scimRequest(t, handler, "POST", "/scim/v2/Groups", groupBody, "bearer-secret", "")
	if group.Code != 202 {
		t.Fatalf("create group status=%d body=%s", group.Code, group.Body.String())
	}
	if len(publisher.changes) != 0 {
		t.Fatal("grant was prepared before a binding materialized")
	}
	pending := scimRequest(t, handler, "GET", "/scim/v2/Users/"+userID, nil, "bearer-secret", "")
	if !strings.Contains(pending.Body.String(), `"binding":"pending"`) || !strings.Contains(pending.Body.String(), `"grants":"pending"`) {
		t.Fatalf("pending status missing: %s", pending.Body.String())
	}
	boundPubkey := strings.Repeat("8", 64)
	bindings.values[userID] = boundPubkey
	if err = service.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(publisher.changes) != 1 || publisher.changes[0].Kind != SCIMGrantIssue || publisher.changes[0].Principal != boundPubkey {
		t.Fatalf("lazy grant mismatch: %#v", publisher.changes)
	}
	artifactJSON, _ := json.Marshal(publisher.published[0])
	if strings.Contains(string(artifactJSON), "employee-42") || strings.Contains(string(artifactJSON), "employee@example.com") {
		t.Fatal("raw SCIM identity leaked into a signed artifact")
	}
	ready := scimRequest(t, handler, "GET", "/scim/v2/Users/"+userID, nil, "bearer-secret", "")
	if !strings.Contains(ready.Body.String(), `"grants":"provisioned"`) || !strings.Contains(ready.Body.String(), `"pubkeyHintMismatch":true`) {
		t.Fatalf("provisioned status missing: %s", ready.Body.String())
	}
	again := scimRequest(t, handler, "POST", "/scim/v2/Users", userBody, "bearer-secret", "")
	if again.Code != 200 || len(publisher.changes) != 1 {
		t.Fatal("idempotent user reprovision changed grants")
	}
	patch := map[string]any{"schemas": []string{SCIMPatchSchema}, "Operations": []map[string]any{{"op": "Remove", "path": "members[value eq \"" + userID + "\"]"}}}
	removed := scimRequest(t, handler, "PATCH", "/scim/v2/Groups/"+groupID, patch, "bearer-secret", group.Header().Get("ETag"))
	if removed.Code != 200 {
		t.Fatalf("remove status=%d %s", removed.Code, removed.Body.String())
	}
	if len(publisher.changes) != 2 || publisher.changes[1].Kind != SCIMGrantRevoke || publisher.changes[1].GrantID == "" {
		t.Fatalf("revoke missing: %#v", publisher.changes)
	}
	if publisher.published[1].Operation != "grant-revoke" {
		t.Fatal("deprovision did not use signed revoke operation")
	}
	add := map[string]any{"schemas": []string{SCIMPatchSchema}, "Operations": []map[string]any{{"op": "Add", "path": "members", "value": []map[string]string{{"value": userID}}}}}
	readded := scimRequest(t, handler, "PATCH", "/scim/v2/Groups/"+groupID, add, "bearer-secret", removed.Header().Get("ETag"))
	if readded.Code != 200 || len(publisher.changes) != 3 || publisher.changes[2].Kind != SCIMGrantIssue {
		t.Fatalf("group re-add did not regrant: %d %#v", readded.Code, publisher.changes)
	}
	deactivate := map[string]any{"schemas": []string{SCIMPatchSchema}, "Operations": []map[string]any{{"op": "Replace", "path": "active", "value": false}}}
	deactivated := scimRequest(t, handler, "PATCH", "/scim/v2/Users/"+userID, deactivate, "bearer-secret", ready.Header().Get("ETag"))
	if deactivated.Code != 200 || len(publisher.changes) != 4 || publisher.changes[3].Kind != SCIMGrantRevoke {
		t.Fatalf("deactivate did not revoke: %d %#v", deactivated.Code, publisher.changes)
	}
	deleted := scimRequest(t, handler, "DELETE", "/scim/v2/Users/"+userID, nil, "bearer-secret", deactivated.Header().Get("ETag"))
	if deleted.Code != 204 {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestSCIMExactArtifactRestart(t *testing.T) {
	authority, groupID := scimAuthority(t)
	path := filepath.Join(t.TempDir(), "journal.sqlite")
	store, _ := OpenStore(path)
	bindings := &scimBindings{values: map[string]string{}}
	first := &scimProvisioner{}
	service, _ := NewSCIMService(store, authority, SCIMAuth{}, bindings, first)
	userHash, _ := protocol.IdentitySubjectHash(authority.Salt, authority.SCIM.Issuer, "employee-42")
	bindings.values[userHash] = strings.Repeat("8", 64)
	_, _, _ = store.putSCIMUser(context.Background(), scimUserRecord{ID: userHash, ExternalID: "employee-42", UserName: "employee", SubjectHash: userHash, Active: true}, service.now())
	_, _, _ = store.putSCIMGroup(context.Background(), scimGroupRecord{ID: groupID, ExternalID: "engineering-group", DisplayName: "Engineering"}, []string{userHash}, service.now())
	if err := service.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(first.published) != 1 {
		t.Fatal("first publication missing")
	}
	exact := first.published[0]
	store.Close()
	reopened, _ := OpenStore(path)
	defer reopened.Close()
	retry := &scimProvisioner{completeAfterPublish: true}
	resumed, _ := NewSCIMService(reopened, authority, SCIMAuth{}, bindings, retry)
	if err := resumed.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(retry.published) != 1 || string(retry.published[0].InnerEventJSON) != string(exact.InnerEventJSON) || string(retry.published[0].GiftWrapEventJSON) != string(exact.GiftWrapEventJSON) {
		t.Fatal("SCIM restart did not retry exact signed artifact bytes")
	}
}

// fakeNIP46Authority is the hermetic remote-signing seam: the daemon has no
// authority key and can only request signatures through this interface.
type fakeNIP46Authority struct {
	signer nip34.Signer
	calls  int
}

func (s *fakeNIP46Authority) SignEvent(ctx context.Context, event *gonostr.Event) error {
	s.calls++
	return s.signer.SignEvent(ctx, event)
}

type signedBindingPublisher struct {
	signer       nip34.Signer
	published    []Artifact
	materialized bool
}

func (p *signedBindingPublisher) Prepare(ctx context.Context, binding protocol.IdentityBindingV1) (Artifact, error) {
	event, err := nip34.BuildIdentityBindingEntityEvent(binding, time.Unix(1_700_000_000, 0))
	if err != nil {
		return Artifact{}, err
	}
	if err = p.signer.SignEvent(ctx, event); err != nil {
		return Artifact{}, err
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{Operation: "identity/bind", InnerEventJSON: raw, GiftWrapEventJSON: append([]byte(nil), raw...), RequestEventID: event.ID.Hex(), PublishedEventID: event.ID.Hex(), Recipient: event.PubKey.Hex(), CorrelationID: event.ID.Hex()}, nil
}
func (p *signedBindingPublisher) Publish(_ context.Context, artifact Artifact) (PublishResult, error) {
	artifact.InnerEventJSON = append([]byte(nil), artifact.InnerEventJSON...)
	artifact.GiftWrapEventJSON = append([]byte(nil), artifact.GiftWrapEventJSON...)
	p.published = append(p.published, artifact)
	return PublishResult{Acknowledged: true, AckEventID: artifact.PublishedEventID, OperationID: artifact.CorrelationID}, nil
}
func (p *signedBindingPublisher) Materialized(context.Context, protocol.IdentityBindingV1, string) (bool, error) {
	return p.materialized, nil
}

func TestEnterpriseIdentityLifecycleAcceptance(t *testing.T) {
	ctx := context.Background()
	idp := newFakeIDP(t)
	defer idp.close()

	authoritySigner, err := nip34.NewPrivateKeySigner(strings.Repeat("3", 64))
	if err != nil {
		t.Fatal(err)
	}
	authorityPub, err := authoritySigner.GetPublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	userSigner, err := nip34.NewPrivateKeySigner(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	userPub, _ := userSigner.GetPublicKey(ctx)
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":repository"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	organization, _ := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "acme")
	team, _ := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "guests")
	project, _ := protocol.EntityCoordinate(protocol.EntityProject, owner, team, "welcome")
	salt := strings.Repeat("04", 32)
	groupHash, _ := protocol.SCIMGroupExternalIDHash(salt, idp.server.URL, "guests")
	authority := protocol.IdentityAuthorityV1{
		Schema: protocol.SchemaIdentityAuthorityV1, Repository: repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		AuthorityPubKey: authorityPub.Hex(), Salt: salt, OIDCIssuers: []string{idp.server.URL},
		SCIM: &protocol.IdentitySCIMProvisioningV1{Issuer: idp.server.URL, Groups: []protocol.IdentitySCIMGroupMappingV1{{ExternalIDHash: groupHash, Team: team, Roles: []protocol.GrantRole{protocol.GrantRoleTeamGuest}, RepositoryScopes: []string{repository}, ProjectScopes: []string{project}}}},
	}
	authority, err = protocol.CanonicalIdentityAuthorityV1(authority)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "enterprise-identity.sqlite")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	bindings := &scimBindings{values: map[string]string{}}
	pendingProvisioner := &scimProvisioner{}
	scim, err := NewSCIMService(store, authority, SCIMAuth{digest: sha256.Sum256([]byte("scim-secret"))}, bindings, pendingProvisioner)
	if err != nil {
		t.Fatal(err)
	}
	userBody := map[string]any{"schemas": []string{SCIMUserSchema}, "externalId": "employee-42", "userName": "employee@example.com", "active": true}
	created := scimRequest(t, scim.Handler(), http.MethodPost, "/scim/v2/Users", userBody, "scim-secret", "")
	var user map[string]any
	_ = json.Unmarshal(created.Body.Bytes(), &user)
	userID, _ := user["id"].(string)
	groupBody := map[string]any{"schemas": []string{SCIMGroupSchema}, "externalId": "guests", "displayName": "Guests", "members": []map[string]string{{"value": userID}}}
	if group := scimRequest(t, scim.Handler(), http.MethodPost, "/scim/v2/Groups", groupBody, "scim-secret", ""); group.Code != http.StatusAccepted {
		t.Fatalf("SCIM group create=%d %s", group.Code, group.Body.String())
	}
	if len(pendingProvisioner.changes) != 0 || !strings.Contains(created.Body.String(), `"binding":"pending"`) || !strings.Contains(created.Body.String(), `"grants":"pending"`) {
		t.Fatalf("SCIM intent was not honestly pending: changes=%d body=%s", len(pendingProvisioner.changes), created.Body.String())
	}

	challenge, err := SignChallenge(ctx, userSigner, BindingChallenge{RequestID: "enterprise-request", Repository: repository, Issuer: idp.server.URL, SubjectHash: userID, PubKey: userPub.Hex(), Nonce: "pubkey-proof"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	remoteAuthority := &fakeNIP46Authority{signer: authoritySigner}
	bindingPublisher := &signedBindingPublisher{signer: remoteAuthority}
	factory := func(context.Context, string) (HTTPDoer, error) { return idp.server.Client(), nil }
	runtime, err := NewRuntime(store, AuthoritySnapshot{Authority: authority, EventID: strings.Repeat("c", 64)}, map[string]ResolvedClient{idp.server.URL: {Issuer: idp.server.URL, ClientID: "manifest-test", ClientSecret: "owner-file-secret"}}, "https://bridge.example", factory, bindingPublisher)
	if err != nil {
		t.Fatal(err)
	}
	begin, err := runtime.Begin(ctx, challenge)
	if err != nil {
		t.Fatal(err)
	}
	client := *idp.server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	login, err := client.Get(begin.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	redirect, _ := url.Parse(login.Header.Get("Location"))
	login.Body.Close()
	binding, err := runtime.Callback(ctx, redirect.Query().Get("state"), redirect.Query().Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	if binding.PubKey != userPub.Hex() || len(bindingPublisher.published) != 1 || remoteAuthority.calls != 1 {
		t.Fatalf("OIDC plus pubkey proof did not publish binding: %#v", binding)
	}
	var signedBinding map[string]any
	if err = json.Unmarshal(bindingPublisher.published[0].InnerEventJSON, &signedBinding); err != nil || signedBinding["sig"] == "" {
		t.Fatalf("authority did not sign the binding artifact: err=%v", err)
	}
	metadata := ProviderMetadata{Issuer: idp.server.URL, AuthorizationEndpoint: idp.server.URL + "/authorize", TokenEndpoint: idp.server.URL + "/token", JWKSURI: idp.server.URL + "/jwks"}
	verifier := OIDCClient{Issuer: idp.server.URL, ClientID: "manifest-test", HTTP: idp.server.Client()}
	if _, err = verifier.VerifyIDToken(ctx, metadata, idp.lastToken, "nonce-for-a-different-pubkey-flow"); err == nil {
		t.Fatal("OIDC token replay for a different pubkey challenge was accepted")
	}

	bindings.values[userID] = userPub.Hex()
	bindingPublisher.materialized = true
	if err = runtime.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = scim.Reconcile(ctx); err != nil || len(pendingProvisioner.published) != 1 {
		t.Fatalf("lazy guest grant publication failed: err=%v publishes=%d", err, len(pendingProvisioner.published))
	}
	if change := pendingProvisioner.changes[0]; change.Principal != userPub.Hex() || len(change.Roles) != 1 || change.Roles[0] != protocol.GrantRoleTeamGuest || len(change.ProjectScopes) != 1 || change.ProjectScopes[0] != project {
		t.Fatalf("grant did not target the proven pubkey with guest scope: %#v", change)
	}
	firstGrant := pendingProvisioner.published[0]
	if ready := scimRequest(t, scim.Handler(), http.MethodGet, "/scim/v2/Users/"+userID, nil, "scim-secret", ""); !strings.Contains(ready.Body.String(), `"grants":"pending"`) {
		t.Fatalf("ACK was misreported as materialized: %s", ready.Body.String())
	}

	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	materializingProvisioner := &scimProvisioner{completeAfterPublish: true}
	scim, err = NewSCIMService(store, authority, SCIMAuth{digest: sha256.Sum256([]byte("scim-secret"))}, bindings, materializingProvisioner)
	if err != nil {
		t.Fatal(err)
	}
	if err = scim.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if len(materializingProvisioner.published) != 1 || !bytes.Equal(materializingProvisioner.published[0].InnerEventJSON, firstGrant.InnerEventJSON) || !bytes.Equal(materializingProvisioner.published[0].GiftWrapEventJSON, firstGrant.GiftWrapEventJSON) {
		t.Fatal("restart did not resume the byte-identical grant artifact")
	}
	provisioned := scimRequest(t, scim.Handler(), http.MethodGet, "/scim/v2/Users/"+userID, nil, "scim-secret", "")
	if !strings.Contains(provisioned.Body.String(), `"binding":"bound"`) || !strings.Contains(provisioned.Body.String(), `"grants":"provisioned"`) {
		t.Fatalf("materialized state not reflected: %s", provisioned.Body.String())
	}

	// The ordinary coordinator resolver accepts a caller-signed operation only
	// under the materialized guest grant and its explicit project ceiling.
	at := time.Now().UTC()
	grantID := materializingProvisioner.published[0].PublishedEventID
	organizationRecord, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{Key: indexstore.OrganizationKey{Repository: repository, Coordinate: organization}, Organization: protocol.OrganizationTeamV1{Schema: protocol.SchemaOrganizationTeamV1, ID: "acme", DisplayName: "Acme", AuthorityRepository: repository, Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{repository}, Policy: authority.Policy, PolicyEventID: authority.PolicyEventID}, EventID: strings.Repeat("1", 64), Author: owner, CreatedAt: at.Unix(), Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	teamRecord, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{Key: indexstore.TeamKey{Repository: repository, Coordinate: team}, Team: protocol.OrganizationTeamV1{Schema: protocol.SchemaOrganizationTeamV1, ID: "guests", DisplayName: "Guests", AuthorityRepository: repository, Organization: organization, Parent: organization, Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{repository}, Policy: authority.Policy, PolicyEventID: authority.PolicyEventID}, HierarchyDepth: 1, EventID: strings.Repeat("2", 64), Author: owner, CreatedAt: at.Unix(), Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	securityRecord, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{Key: indexstore.TeamSecurityKey{Repository: repository, Team: team}, Frontier: []string{grantID}, AppliedEventIDs: []string{grantID}, Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	grantRecord, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{Key: indexstore.RoleGrantKey{Repository: repository, Team: team, Principal: userPub.Hex()}, GrantID: grantID, State: protocol.RoleGrantActive, Roles: []protocol.GrantRole{protocol.GrantRoleTeamGuest}, RepositoryScopes: []string{repository}, ProjectScopes: []string{project}, DelegationDepth: 1, IssuedAt: at.Unix() - 1, IssuedByEventID: grantID, SecurityFrontier: []string{grantID}, Policy: authority.Policy, PolicyEventID: authority.PolicyEventID, Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := indexstore.TeamPolicySnapshot{Repository: repository, GenerationID: "identity-acceptance", Organizations: []indexstore.OrganizationRecord{organizationRecord}, Teams: []indexstore.TeamRecord{teamRecord}, RoleGrants: []indexstore.RoleGrantRecord{grantRecord}, TeamSecurity: []indexstore.TeamSecurityRecord{securityRecord}}
	command, err := nip34.BuildContextVMCommand("project/get", strings.Repeat("e", 64), map[string]string{"repo_addr": repository, "project": project}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err = userSigner.SignEvent(ctx, command); err != nil {
		t.Fatal(err)
	}
	resolver := &teampolicy.EffectivePermissionResolver{}
	decision := resolver.ResolveSnapshot(snapshot, teampolicy.PermissionRequest{Repository: repository, Signer: command.PubKey.Hex(), CommandAt: int64(command.CreatedAt), Check: teampolicy.AuthorityCheckDispatchLive, Method: "project/get", Project: project})
	if decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("coordinator refused the proven user's signed scoped operation: %#v", decision)
	}
	outside := resolver.ResolveSnapshot(snapshot, teampolicy.PermissionRequest{Repository: repository, Signer: command.PubKey.Hex(), CommandAt: int64(command.CreatedAt), Check: teampolicy.AuthorityCheckDispatchLive, Method: "project/get", Project: project + "-ungranted"})
	if outside.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("guest visibility escaped its explicit project scope: %#v", outside)
	}

	deactivate := map[string]any{"schemas": []string{SCIMPatchSchema}, "Operations": []map[string]any{{"op": "Replace", "path": "active", "value": false}}}
	deactivated := scimRequest(t, scim.Handler(), http.MethodPatch, "/scim/v2/Users/"+userID, deactivate, "scim-secret", provisioned.Header().Get("ETag"))
	if len(materializingProvisioner.changes) != 1 || materializingProvisioner.changes[0].Kind != SCIMGrantRevoke || materializingProvisioner.changes[0].Principal != userPub.Hex() || !strings.Contains(deactivated.Body.String(), `"grants":"deprovisioned"`) {
		t.Fatalf("deprovision did not materialize revoke: %#v body=%s", materializingProvisioner.changes, deactivated.Body.String())
	}

	retainedSigner, _ := nip34.NewPrivateKeySigner(strings.Repeat("4", 64))
	retainedPub, _ := retainedSigner.GetPublicKey(ctx)
	recipients := []string{retainedPub.Hex()}
	rotation, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{Policy: authority.Policy, PolicyEventID: authority.PolicyEventID, Team: team, Parents: []string{strings.Repeat("d", 64)}, Payload: protocol.TeamKeyRotationV1{Schema: protocol.SchemaTeamKeyRotationV1, Team: team, Epoch: 2, PreviousRotationEventID: strings.Repeat("d", 64), Reason: protocol.RotationMembershipChange, RecipientDigest: protocol.TeamKeyRecipientDigest(2, recipients), RecipientCount: 1}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = authoritySigner.SignEvent(ctx, rotation); err != nil {
		t.Fatal(err)
	}
	distributor, _ := nip34.NewTeamKeyDistributor(authoritySigner)
	epochKey, _ := nip34.GenerateTeamEpochKey()
	delivery, err := distributor.Distribute(ctx, nip34.TeamKeyDistributionRequest{Rotation: rotation, Recipients: recipients, Key: epochKey, At: time.Now(), NotAfter: time.Now().Add(nip34.DefaultTeamKeyDistributionNotAfter)})
	if err != nil {
		t.Fatal(err)
	}
	removedReceiver, _ := nip34.NewTeamKeyReceiver(userSigner)
	if _, err = removedReceiver.Receive(ctx, delivery.Deliveries[0].GiftWrap, time.Now()); err == nil {
		t.Fatal("deprovisioned member opened the next epoch envelope")
	}
}

func TestSCIMAuthErrorsFiltersAndListenerRules(t *testing.T) {
	authority, _ := scimAuthority(t)
	store, _ := OpenStore(filepath.Join(t.TempDir(), "journal.sqlite"))
	defer store.Close()
	service, _ := NewSCIMService(store, authority, SCIMAuth{digest: sha256.Sum256([]byte("right"))}, &scimBindings{values: map[string]string{}}, &scimProvisioner{})
	runtimeHandler := (&Runtime{scim: service}).Handler()
	if w := scimRequest(t, runtimeHandler, "GET", "/scim/v2/ServiceProviderConfig", nil, "right", ""); w.Code != 200 {
		t.Fatalf("SCIM production route is unreachable: %d %s", w.Code, w.Body.String())
	}
	for _, token := range []string{"", "wrong", "right extra"} {
		w := scimRequest(t, service.Handler(), "GET", "/scim/v2/ServiceProviderConfig", nil, token, "")
		if w.Code != 401 {
			t.Fatalf("token %q status=%d", token, w.Code)
		}
	}
	if w := scimRequest(t, service.Handler(), "GET", "/scim/v2/Users?filter=emails%20eq%20%22x%22", nil, "right", ""); w.Code != 400 || !strings.Contains(w.Body.String(), "invalidFilter") {
		t.Fatalf("filter response=%d %s", w.Code, w.Body.String())
	}
	if ValidateSCIMListener("127.0.0.1:8091", false) != nil || ValidateSCIMListener("0.0.0.0:8091", false) == nil || ValidateSCIMListener("0.0.0.0:8091", true) != nil {
		t.Fatal("SCIM listener exposure rule failed")
	}
}
