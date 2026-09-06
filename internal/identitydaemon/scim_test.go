package identitydaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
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
