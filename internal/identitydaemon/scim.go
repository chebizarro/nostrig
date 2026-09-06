package identitydaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	SCIMUserSchema            = "urn:ietf:params:scim:schemas:core:2.0:User"
	SCIMGroupSchema           = "urn:ietf:params:scim:schemas:core:2.0:Group"
	SCIMListSchema            = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	SCIMErrorSchema           = "urn:ietf:params:scim:api:messages:2.0:Error"
	SCIMPatchSchema           = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	SCIMServiceProviderSchema = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	SCIMIdentityExtension     = "urn:manifest:params:scim:schemas:extension:identity:2.0:User"
)

type SCIMBindingResolver interface {
	ResolveBinding(context.Context, string, string) (string, bool, error)
}
type SCIMChangeKind string

const (
	SCIMGrantIssue  SCIMChangeKind = "grant"
	SCIMGrantRevoke SCIMChangeKind = "revoke"
)

type SCIMChange struct {
	Kind                                          SCIMChangeKind       `json:"kind"`
	UserID                                        string               `json:"user_id"`
	GroupID                                       string               `json:"group_id"`
	Team                                          string               `json:"team"`
	Principal                                     string               `json:"principal"`
	GrantID                                       string               `json:"grant_id,omitempty"`
	Roles                                         []protocol.GrantRole `json:"roles,omitempty"`
	RepositoryScopes, ProjectScopes, MethodScopes []string
}
type SCIMTarget struct {
	Kind            SCIMChangeKind `json:"kind"`
	Team            string         `json:"team"`
	Principal       string         `json:"principal"`
	GrantID         string         `json:"grant_id"`
	RotationEventID string         `json:"rotation_event_id,omitempty"`
}
type SCIMPrepared struct {
	Artifact Artifact   `json:"artifact"`
	Target   SCIMTarget `json:"target"`
}
type SCIMProvisioner interface {
	Prepare(context.Context, SCIMChange) (SCIMPrepared, error)
	Publish(context.Context, Artifact) (PublishResult, error)
	Materialized(context.Context, SCIMTarget) (bool, error)
}

type SCIMAuth struct{ digest [32]byte }

func LoadSCIMAuth(path string) (SCIMAuth, error) {
	token, err := ReadOwnerOnlySecret(path)
	if err != nil {
		return SCIMAuth{}, err
	}
	return SCIMAuth{digest: sha256.Sum256([]byte(token))}, nil
}
func (a SCIMAuth) Authorized(header string) bool {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return false
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], a.digest[:]) == 1
}

func ValidateSCIMListener(listen string, allowExternal bool) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return errors.New("SCIM listen address must include host and port")
	}
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
	if !loopback && !allowExternal {
		return errors.New("non-loopback SCIM listener requires --allow-external-listen and reverse-proxy TLS")
	}
	return nil
}

type SCIMService struct {
	store       *Store
	authority   protocol.IdentityAuthorityV1
	auth        SCIMAuth
	bindings    SCIMBindingResolver
	provisioner SCIMProvisioner
	now         func() time.Time
	mu          sync.Mutex
}

func NewSCIMService(store *Store, authority protocol.IdentityAuthorityV1, auth SCIMAuth, bindings SCIMBindingResolver, provisioner SCIMProvisioner) (*SCIMService, error) {
	if store == nil || bindings == nil || provisioner == nil || authority.SCIM == nil {
		return nil, errors.New("complete signed SCIM provisioning configuration is required")
	}
	if err := protocol.ValidateIdentityAuthority(authority); err != nil {
		return nil, err
	}
	return &SCIMService{store: store, authority: authority, auth: auth, bindings: bindings, provisioner: provisioner, now: time.Now}, nil
}

func (s *SCIMService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /scim/v2/ServiceProviderConfig", s.wrap(s.serviceProvider))
	mux.HandleFunc("POST /scim/v2/Users", s.wrap(s.createUser))
	mux.HandleFunc("GET /scim/v2/Users", s.wrap(s.listUsers))
	mux.HandleFunc("GET /scim/v2/Users/{id}", s.wrap(s.getUser))
	mux.HandleFunc("PATCH /scim/v2/Users/{id}", s.wrap(s.patchUser))
	mux.HandleFunc("DELETE /scim/v2/Users/{id}", s.wrap(s.deleteUser))
	mux.HandleFunc("POST /scim/v2/Groups", s.wrap(s.createGroup))
	mux.HandleFunc("GET /scim/v2/Groups", s.wrap(s.listGroups))
	mux.HandleFunc("GET /scim/v2/Groups/{id}", s.wrap(s.getGroup))
	mux.HandleFunc("PATCH /scim/v2/Groups/{id}", s.wrap(s.patchGroup))
	mux.HandleFunc("DELETE /scim/v2/Groups/{id}", s.wrap(s.deleteGroup))
	return mux
}
func (s *SCIMService) wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		if len(r.Header.Values("Authorization")) != 1 || !s.auth.Authorized(r.Header.Get("Authorization")) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			scimError(w, 401, "", "authentication required")
			return
		}
		next(w, r)
	}
}
func (s *SCIMService) serviceProvider(w http.ResponseWriter, _ *http.Request) {
	scimJSON(w, 200, map[string]any{"schemas": []string{SCIMServiceProviderSchema}, "patch": map[string]bool{"supported": true}, "bulk": map[string]bool{"supported": false}, "filter": map[string]any{"supported": true, "maxResults": 100}, "changePassword": map[string]bool{"supported": false}, "sort": map[string]bool{"supported": false}, "etag": map[string]bool{"supported": true}})
}

type scimUserWrite struct {
	Schemas    []string `json:"schemas"`
	ExternalID string   `json:"externalId"`
	UserName   string   `json:"userName"`
	Active     *bool    `json:"active,omitempty"`
	Extension  *struct {
		PubKeyHint string `json:"pubkeyHint,omitempty"`
	} `json:"urn:manifest:params:scim:schemas:extension:identity:2.0:User,omitempty"`
}
type scimMember struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Ref     string `json:"$ref,omitempty"`
}
type scimGroupWrite struct {
	Schemas     []string     `json:"schemas"`
	ExternalID  string       `json:"externalId"`
	DisplayName string       `json:"displayName"`
	Members     []scimMember `json:"members,omitempty"`
}
type scimPatch struct {
	Schemas    []string `json:"schemas"`
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path,omitempty"`
		Value json.RawMessage `json:"value,omitempty"`
	} `json:"Operations"`
}

func decodeSCIM(r *http.Request, out any) error {
	if media := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])); media != "application/scim+json" && media != "application/json" {
		return scimFault{status: 415, detail: "Content-Type must be application/scim+json"}
	}
	if strings.TrimSpace(r.Header.Get("Content-Encoding")) != "" {
		return scimFault{status: 415, detail: "compressed SCIM requests are not supported"}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		return scimFault{status: 400, kind: "invalidSyntax", detail: "invalid SCIM JSON"}
	}
	if len(raw) > 1<<20 {
		return scimFault{status: 413, detail: "SCIM request body is too large"}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return scimFault{status: 400, kind: "invalidSyntax", detail: "invalid SCIM JSON"}
	}
	return nil
}

type scimFault struct {
	status       int
	kind, detail string
}

func (e scimFault) Error() string { return e.detail }
func writeFault(w http.ResponseWriter, err error) {
	var f scimFault
	if errors.As(err, &f) {
		scimError(w, f.status, f.kind, f.detail)
		return
	}
	scimError(w, 500, "", "SCIM operation failed")
}
func scimError(w http.ResponseWriter, status int, kind, detail string) {
	v := map[string]any{"schemas": []string{SCIMErrorSchema}, "status": fmt.Sprint(status), "detail": detail}
	if kind != "" {
		v["scimType"] = kind
	}
	scimJSON(w, status, v)
}
func scimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func validSchemas(got []string, want string) bool {
	found := false
	for _, v := range got {
		if v == want {
			found = true
			continue
		}
		if want == SCIMUserSchema && v == SCIMIdentityExtension {
			continue
		}
		return false
	}
	return found
}
func etag(version int64) string { return fmt.Sprintf("W/\"%d\"", version) }
func matchETag(r *http.Request, version int64) bool {
	value := strings.TrimSpace(r.Header.Get("If-Match"))
	return value == "" || value == "*" || value == etag(version)
}
func hashID(parts ...string) string {
	h := sha256.New()
	for _, v := range parts {
		_, _ = h.Write([]byte(v))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *SCIMService) createUser(w http.ResponseWriter, r *http.Request) {
	var in scimUserWrite
	if err := decodeSCIM(r, &in); err != nil {
		writeFault(w, err)
		return
	}
	if !validSchemas(in.Schemas, SCIMUserSchema) || !opaque(in.ExternalID, 1024) || !opaque(in.UserName, 512) {
		scimError(w, 400, "invalidValue", "externalId and userName are required")
		return
	}
	hash, err := protocol.IdentitySubjectHash(s.authority.Salt, s.authority.SCIM.Issuer, in.ExternalID)
	if err != nil {
		scimError(w, 400, "invalidValue", "externalId is invalid")
		return
	}
	active := true
	if in.Active != nil {
		active = *in.Active
	}
	hint := ""
	if in.Extension != nil {
		hint = strings.ToLower(strings.TrimSpace(in.Extension.PubKeyHint))
		if hint != "" && !lowerHex(hint, 64) {
			scimError(w, 400, "invalidValue", "pubkeyHint is invalid")
			return
		}
	}
	record, created, err := s.store.putSCIMUser(r.Context(), scimUserRecord{ID: hash, ExternalID: in.ExternalID, UserName: in.UserName, SubjectHash: hash, Active: active, PubKeyHint: hint}, s.now())
	if err != nil {
		writeFault(w, err)
		return
	}
	_ = s.Reconcile(r.Context())
	record, _ = s.store.scimUser(r.Context(), hash)
	w.Header().Set("ETag", etag(record.Version))
	w.Header().Set("Location", "/scim/v2/Users/"+hash)
	pending, err := s.store.scimResourcePending(r.Context(), "User", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	status := http.StatusOK
	if pending || record.GrantsStatus == "pending" {
		status = http.StatusAccepted
	} else if created {
		status = http.StatusCreated
	}
	scimJSON(w, status, s.renderUser(r.Context(), record))
}
func (s *SCIMService) getUser(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimUser(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "User not found")
		return
	}
	w.Header().Set("ETag", etag(record.Version))
	scimJSON(w, 200, s.renderUser(r.Context(), record))
}
func (s *SCIMService) listUsers(w http.ResponseWriter, r *http.Request) {
	records, err := s.store.listSCIMUsers(r.Context())
	if err != nil {
		writeFault(w, err)
		return
	}
	records, err = filterUsers(records, r.URL.Query().Get("filter"))
	if err != nil {
		writeFault(w, err)
		return
	}
	all := make([]any, 0, len(records))
	for _, v := range records {
		if !v.Deleted {
			all = append(all, s.renderUser(r.Context(), v))
		}
	}
	resources, start, err := paginateSCIM(all, r)
	if err != nil {
		writeFault(w, err)
		return
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{SCIMListSchema}, "totalResults": len(all), "startIndex": start, "itemsPerPage": len(resources), "Resources": resources})
}
func (s *SCIMService) patchUser(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimUser(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "User not found")
		return
	}
	if !matchETag(r, record.Version) {
		scimError(w, 412, "", "version mismatch")
		return
	}
	var patch scimPatch
	if err = decodeSCIM(r, &patch); err != nil {
		writeFault(w, err)
		return
	}
	if !validSchemas(patch.Schemas, SCIMPatchSchema) || len(patch.Operations) == 0 {
		scimError(w, 400, "invalidSyntax", "PatchOp schema and Operations are required")
		return
	}
	originalActive := record.Active
	for _, op := range patch.Operations {
		if !strings.EqualFold(op.Op, "replace") || !strings.EqualFold(op.Path, "active") {
			scimError(w, 400, "invalidPath", "only replace active is supported for Users")
			return
		}
		var active bool
		if json.Unmarshal(op.Value, &active) != nil {
			scimError(w, 400, "invalidValue", "active must be boolean")
			return
		}
		record.Active = active
	}
	if record.Active == originalActive {
		w.Header().Set("ETag", etag(record.Version))
		scimJSON(w, 200, s.renderUser(r.Context(), record))
		return
	}
	expectedVersion := record.Version
	record.Version++
	record.UpdatedAt = s.now().UTC()
	if err = s.store.updateSCIMUser(r.Context(), record, expectedVersion); err != nil {
		writeFault(w, err)
		return
	}
	_ = s.Reconcile(r.Context())
	record, _ = s.store.scimUser(r.Context(), record.ID)
	w.Header().Set("ETag", etag(record.Version))
	pending, err := s.store.scimResourcePending(r.Context(), "User", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	status := http.StatusOK
	if pending {
		status = http.StatusAccepted
	}
	scimJSON(w, status, s.renderUser(r.Context(), record))
}
func (s *SCIMService) deleteUser(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimUser(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "User not found")
		return
	}
	if !matchETag(r, record.Version) {
		scimError(w, 412, "", "version mismatch")
		return
	}
	record.Active = false
	record.Deleted = true
	expectedVersion := record.Version
	record.Version++
	record.UpdatedAt = s.now().UTC()
	if err = s.store.updateSCIMUser(r.Context(), record, expectedVersion); err != nil {
		writeFault(w, err)
		return
	}
	_ = s.store.removeUserMemberships(r.Context(), record.ID)
	_ = s.Reconcile(r.Context())
	pending, err := s.store.scimResourcePending(r.Context(), "User", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	if pending {
		w.Header().Set("Location", "/scim/v2/Users/"+record.ID)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *SCIMService) createGroup(w http.ResponseWriter, r *http.Request) {
	var in scimGroupWrite
	if err := decodeSCIM(r, &in); err != nil {
		writeFault(w, err)
		return
	}
	if !validSchemas(in.Schemas, SCIMGroupSchema) || !opaque(in.ExternalID, 1024) || !opaque(in.DisplayName, 512) {
		scimError(w, 400, "invalidValue", "externalId and displayName are required")
		return
	}
	id, err := protocol.SCIMGroupExternalIDHash(s.authority.Salt, s.authority.SCIM.Issuer, in.ExternalID)
	if err != nil {
		scimError(w, 400, "invalidValue", "externalId is invalid")
		return
	}
	if _, ok := s.groupMapping(id); !ok {
		scimError(w, 409, "uniqueness", "group is not present in signed mapping state")
		return
	}
	members := memberIDs(in.Members)
	if len(members) != len(in.Members) {
		scimError(w, 400, "invalidValue", "Group members must be unique valid User ids")
		return
	}
	record, created, err := s.store.putSCIMGroup(r.Context(), scimGroupRecord{ID: id, ExternalID: in.ExternalID, DisplayName: in.DisplayName}, members, s.now())
	if err != nil {
		writeFault(w, err)
		return
	}
	_ = s.Reconcile(r.Context())
	record, _ = s.store.scimGroup(r.Context(), id)
	w.Header().Set("ETag", etag(record.Version))
	w.Header().Set("Location", "/scim/v2/Groups/"+id)
	pending, err := s.store.scimResourcePending(r.Context(), "Group", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	status := http.StatusOK
	if pending {
		status = http.StatusAccepted
	} else if created {
		status = http.StatusCreated
	}
	scimJSON(w, status, s.renderGroup(r.Context(), record))
}
func (s *SCIMService) getGroup(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimGroup(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "Group not found")
		return
	}
	w.Header().Set("ETag", etag(record.Version))
	scimJSON(w, 200, s.renderGroup(r.Context(), record))
}
func (s *SCIMService) listGroups(w http.ResponseWriter, r *http.Request) {
	records, err := s.store.listSCIMGroups(r.Context())
	if err != nil {
		writeFault(w, err)
		return
	}
	records, err = filterGroups(records, r.URL.Query().Get("filter"))
	if err != nil {
		writeFault(w, err)
		return
	}
	all := []any{}
	for _, v := range records {
		if !v.Deleted {
			all = append(all, s.renderGroup(r.Context(), v))
		}
	}
	resources, start, err := paginateSCIM(all, r)
	if err != nil {
		writeFault(w, err)
		return
	}
	scimJSON(w, 200, map[string]any{"schemas": []string{SCIMListSchema}, "totalResults": len(all), "startIndex": start, "itemsPerPage": len(resources), "Resources": resources})
}
func (s *SCIMService) patchGroup(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimGroup(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "Group not found")
		return
	}
	if !matchETag(r, record.Version) {
		scimError(w, 412, "", "version mismatch")
		return
	}
	var patch scimPatch
	if err = decodeSCIM(r, &patch); err != nil {
		writeFault(w, err)
		return
	}
	if !validSchemas(patch.Schemas, SCIMPatchSchema) || len(patch.Operations) == 0 {
		scimError(w, 400, "invalidSyntax", "PatchOp schema and Operations are required")
		return
	}
	members, err := s.store.groupMembers(r.Context(), record.ID)
	if err != nil {
		writeFault(w, err)
		return
	}
	originalMembers := append([]string(nil), members...)
	set := map[string]bool{}
	for _, id := range members {
		set[id] = true
	}
	for _, op := range patch.Operations {
		kind := strings.ToLower(op.Op)
		path := op.Path
		if (kind == "add" || kind == "replace") && strings.EqualFold(path, "members") {
			var values []scimMember
			if json.Unmarshal(op.Value, &values) != nil {
				scimError(w, 400, "invalidValue", "members value is invalid")
				return
			}
			ids := memberIDs(values)
			if len(ids) != len(values) {
				scimError(w, 400, "invalidValue", "Group members must be unique valid User ids")
				return
			}
			if kind == "replace" {
				set = map[string]bool{}
			}
			for _, id := range ids {
				set[id] = true
			}
			continue
		}
		if kind == "remove" && strings.HasPrefix(path, "members[value eq \"") && strings.HasSuffix(path, "\"]") {
			id := strings.TrimSuffix(strings.TrimPrefix(path, "members[value eq \""), "\"]")
			delete(set, id)
			continue
		}
		scimError(w, 400, "invalidPath", "unsupported Group PATCH operation")
		return
	}
	members = members[:0]
	for id := range set {
		members = append(members, id)
	}
	sort.Strings(members)
	if equalStrings(originalMembers, members) {
		w.Header().Set("ETag", etag(record.Version))
		scimJSON(w, 200, s.renderGroup(r.Context(), record))
		return
	}
	expectedVersion := record.Version
	record.Version++
	record.UpdatedAt = s.now().UTC()
	if err = s.store.updateSCIMGroup(r.Context(), record, members, expectedVersion); err != nil {
		writeFault(w, err)
		return
	}
	_ = s.Reconcile(r.Context())
	w.Header().Set("ETag", etag(record.Version))
	pending, err := s.store.scimResourcePending(r.Context(), "Group", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	status := http.StatusOK
	if pending {
		status = http.StatusAccepted
	}
	scimJSON(w, status, s.renderGroup(r.Context(), record))
}
func (s *SCIMService) deleteGroup(w http.ResponseWriter, r *http.Request) {
	record, err := s.store.scimGroup(r.Context(), r.PathValue("id"))
	if err != nil || record.Deleted {
		scimError(w, 404, "", "Group not found")
		return
	}
	if !matchETag(r, record.Version) {
		scimError(w, 412, "", "version mismatch")
		return
	}
	record.Deleted = true
	expectedVersion := record.Version
	record.Version++
	record.UpdatedAt = s.now().UTC()
	if err = s.store.updateSCIMGroup(r.Context(), record, nil, expectedVersion); err != nil {
		writeFault(w, err)
		return
	}
	_ = s.Reconcile(r.Context())
	pending, err := s.store.scimResourcePending(r.Context(), "Group", record.ID, s.authority)
	if err != nil {
		writeFault(w, err)
		return
	}
	if pending {
		w.Header().Set("Location", "/scim/v2/Groups/"+record.ID)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *SCIMService) groupMapping(hash string) (protocol.IdentitySCIMGroupMappingV1, bool) {
	for _, v := range s.authority.SCIM.Groups {
		if v.ExternalIDHash == hash {
			return v, true
		}
	}
	return protocol.IdentitySCIMGroupMappingV1{}, false
}
func memberIDs(in []scimMember) []string {
	set := map[string]bool{}
	for _, v := range in {
		if lowerHex(v.Value, 64) {
			set[v.Value] = true
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
func (s *SCIMService) renderUser(ctx context.Context, v scimUserRecord) map[string]any {
	pub, found, _ := s.bindings.ResolveBinding(ctx, s.authority.SCIM.Issuer, v.SubjectHash)
	binding := "pending"
	mismatch := false
	if found {
		binding = "bound"
		mismatch = v.PubKeyHint != "" && v.PubKeyHint != pub
	}
	grants := v.GrantsStatus
	if grants == "" {
		grants = "pending"
	}
	return map[string]any{"schemas": []string{SCIMUserSchema, SCIMIdentityExtension}, "id": v.ID, "externalId": v.ExternalID, "userName": v.UserName, "active": v.Active, "meta": map[string]any{"resourceType": "User", "version": etag(v.Version), "created": v.CreatedAt.Format(time.RFC3339), "lastModified": v.UpdatedAt.Format(time.RFC3339)}, SCIMIdentityExtension: map[string]any{"binding": binding, "grants": grants, "pubkeyHintMismatch": mismatch}}
}
func (s *SCIMService) renderGroup(ctx context.Context, v scimGroupRecord) map[string]any {
	ids, _ := s.store.groupMembers(ctx, v.ID)
	members := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		members = append(members, map[string]string{"value": id, "$ref": "/scim/v2/Users/" + id})
	}
	return map[string]any{"schemas": []string{SCIMGroupSchema}, "id": v.ID, "externalId": v.ExternalID, "displayName": v.DisplayName, "members": members, "meta": map[string]any{"resourceType": "Group", "version": etag(v.Version), "created": v.CreatedAt.Format(time.RFC3339), "lastModified": v.UpdatedAt.Format(time.RFC3339)}}
}
func paginateSCIM(all []any, r *http.Request) ([]any, int, error) {
	start, count := 1, 100
	var err error
	if raw := r.URL.Query().Get("startIndex"); raw != "" {
		start, err = strconv.Atoi(raw)
	}
	if err == nil {
		if raw := r.URL.Query().Get("count"); raw != "" {
			count, err = strconv.Atoi(raw)
		}
	}
	if err != nil || start < 1 || count < 0 || count > 100 {
		return nil, 0, scimFault{status: 400, kind: "invalidValue", detail: "invalid SCIM pagination"}
	}
	from := start - 1
	if from > len(all) {
		from = len(all)
	}
	to := from + count
	if to > len(all) {
		to = len(all)
	}
	return all[from:to], start, nil
}

func parseFilter(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	parts := strings.SplitN(raw, " eq ", 2)
	if len(parts) != 2 {
		return "", "", scimFault{status: 400, kind: "invalidFilter", detail: "unsupported SCIM filter"}
	}
	var value string
	if json.Unmarshal([]byte(parts[1]), &value) != nil {
		return "", "", scimFault{status: 400, kind: "invalidFilter", detail: "unsupported SCIM filter"}
	}
	return parts[0], value, nil
}
func filterUsers(in []scimUserRecord, raw string) ([]scimUserRecord, error) {
	attr, value, err := parseFilter(raw)
	if err != nil {
		return nil, err
	}
	if attr == "" {
		return in, nil
	}
	if attr != "userName" && attr != "externalId" {
		return nil, scimFault{status: 400, kind: "invalidFilter", detail: "unsupported User filter"}
	}
	out := in[:0]
	for _, v := range in {
		if attr == "userName" && v.UserName == value || attr == "externalId" && v.ExternalID == value {
			out = append(out, v)
		}
	}
	return out, nil
}
func filterGroups(in []scimGroupRecord, raw string) ([]scimGroupRecord, error) {
	attr, value, err := parseFilter(raw)
	if err != nil {
		return nil, err
	}
	if attr == "" {
		return in, nil
	}
	if attr != "externalId" {
		return nil, scimFault{status: 400, kind: "invalidFilter", detail: "unsupported Group filter"}
	}
	out := in[:0]
	for _, v := range in {
		if v.ExternalID == value {
			out = append(out, v)
		}
	}
	return out, nil
}

// Reconcile is the durable provisioning worker. It never trusts a hinted key:
// grants are prepared only after the identity binding projection supplies the
// proven pubkey. Prepared artifacts are persisted before publication.
func (s *SCIMService) Reconcile(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if step, found, err := s.store.nextSCIMStep(ctx); err != nil {
		return err
	} else if found {
		return s.runStep(ctx, step)
	}
	changes, err := s.store.desiredSCIMChanges(ctx, s.authority)
	if err != nil {
		return err
	}
	stale, found, err := s.store.staleSCIMGrant(ctx, s.authority, s.bindings)
	if err != nil {
		return err
	}
	if found {
		changes = []SCIMChange{stale}
	}
	for _, change := range changes {
		if change.Kind == SCIMGrantIssue {
			user, err := s.store.scimUser(ctx, change.UserID)
			if err != nil {
				return err
			}
			pub, found, err := s.bindings.ResolveBinding(ctx, s.authority.SCIM.Issuer, user.SubjectHash)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			change.Principal = pub
		}
		prepared, err := s.provisioner.Prepare(ctx, change)
		if err != nil {
			return err
		}
		step := scimStepRecord{ID: hashID(string(change.Kind), change.UserID, change.GroupID, change.Team, change.GrantID, prepared.Target.GrantID), Change: change, Prepared: prepared, Status: "prepared"}
		if err = s.store.putSCIMStep(ctx, step); err != nil {
			return err
		}
		return s.runStep(ctx, step)
	}
	return s.store.refreshSCIMStatuses(ctx, s.authority, s.bindings)
}
func (s *SCIMService) runStep(ctx context.Context, step scimStepRecord) error {
	materialized, err := s.provisioner.Materialized(ctx, step.Prepared.Target)
	if err != nil {
		return err
	}
	if !materialized {
		result, err := s.provisioner.Publish(ctx, step.Prepared.Artifact)
		if e := s.store.markSCIMStepPublished(ctx, step.ID, result); e != nil {
			return e
		}
		if err != nil {
			return errors.New("SCIM signed operation publication failed")
		}
		materialized, err = s.provisioner.Materialized(ctx, step.Prepared.Target)
		if err != nil {
			return err
		}
	}
	if !materialized {
		return nil
	}
	if err = s.store.materializeSCIMStep(ctx, step); err != nil {
		return err
	}
	return s.store.refreshSCIMStatuses(ctx, s.authority, s.bindings)
}
