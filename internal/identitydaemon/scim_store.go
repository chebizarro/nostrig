package identitydaemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type scimUserRecord struct {
	ID, ExternalID, UserName, SubjectHash, PubKeyHint, GrantsStatus string
	Active, Deleted                                                 bool
	Version                                                         int64
	CreatedAt, UpdatedAt                                            time.Time
}
type scimGroupRecord struct {
	ID, ExternalID, DisplayName string
	Deleted                     bool
	Version                     int64
	CreatedAt, UpdatedAt        time.Time
}
type scimGrantRecord struct{ GroupID, UserID, Team, Principal, GrantID, ScopeDigest, State string }
type scimStepRecord struct {
	ID       string
	Change   SCIMChange
	Prepared SCIMPrepared
	Status   string
}

const scimSchema = `
CREATE TABLE IF NOT EXISTS scim_users(id TEXT PRIMARY KEY,external_id TEXT NOT NULL,user_name TEXT NOT NULL,subject_hash TEXT NOT NULL UNIQUE,pubkey_hint TEXT NOT NULL DEFAULT '',active INTEGER NOT NULL,deleted INTEGER NOT NULL DEFAULT 0,version INTEGER NOT NULL,grants_status TEXT NOT NULL DEFAULT 'pending',created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS scim_users_external_id ON scim_users(external_id);
CREATE TABLE IF NOT EXISTS scim_groups(id TEXT PRIMARY KEY,external_id TEXT NOT NULL UNIQUE,display_name TEXT NOT NULL,deleted INTEGER NOT NULL DEFAULT 0,version INTEGER NOT NULL,created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS scim_members(group_id TEXT NOT NULL,user_id TEXT NOT NULL,PRIMARY KEY(group_id,user_id));
CREATE TABLE IF NOT EXISTS scim_managed_grants(group_id TEXT NOT NULL,user_id TEXT NOT NULL,team TEXT NOT NULL,principal TEXT NOT NULL,grant_id TEXT NOT NULL,scope_digest TEXT NOT NULL,state TEXT NOT NULL,PRIMARY KEY(group_id,user_id,team));
CREATE TABLE IF NOT EXISTS scim_steps(id TEXT PRIMARY KEY,change_json BLOB NOT NULL,prepared_json BLOB NOT NULL,status TEXT NOT NULL,ack_event_id TEXT NOT NULL DEFAULT '',operation_id TEXT NOT NULL DEFAULT '');
`

func (s *Store) initSCIM() error { _, err := s.db.Exec(scimSchema); return err }
func (s *Store) putSCIMUser(ctx context.Context, v scimUserRecord, now time.Time) (scimUserRecord, bool, error) {
	current, err := s.scimUser(ctx, v.ID)
	if err == nil {
		if current.ExternalID == v.ExternalID && current.UserName == v.UserName && current.Active == v.Active && current.PubKeyHint == v.PubKeyHint && !current.Deleted {
			return current, false, nil
		}
		return v, false, scimFault{status: 409, kind: "uniqueness", detail: "SCIM User already exists with different attributes"}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return v, false, err
	}
	v.Version = 1
	v.CreatedAt = now.UTC()
	v.UpdatedAt = v.CreatedAt
	_, err = s.db.ExecContext(ctx, "INSERT INTO scim_users(id,external_id,user_name,subject_hash,pubkey_hint,active,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)", v.ID, v.ExternalID, v.UserName, v.SubjectHash, v.PubKeyHint, boolInt(v.Active), v.Version, v.CreatedAt.Unix(), v.UpdatedAt.Unix())
	return v, true, err
}
func (s *Store) scimUser(ctx context.Context, id string) (scimUserRecord, error) {
	var v scimUserRecord
	var active, deleted int
	var created, updated int64
	err := s.db.QueryRowContext(ctx, "SELECT id,external_id,user_name,subject_hash,pubkey_hint,active,deleted,version,grants_status,created_at,updated_at FROM scim_users WHERE id=?", id).Scan(&v.ID, &v.ExternalID, &v.UserName, &v.SubjectHash, &v.PubKeyHint, &active, &deleted, &v.Version, &v.GrantsStatus, &created, &updated)
	v.Active = active != 0
	v.Deleted = deleted != 0
	v.CreatedAt = time.Unix(created, 0).UTC()
	v.UpdatedAt = time.Unix(updated, 0).UTC()
	return v, err
}
func (s *Store) listSCIMUsers(ctx context.Context) ([]scimUserRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM scim_users ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scimUserRecord
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			continue
		}
		v, e := s.scimUser(ctx, id)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) updateSCIMUser(ctx context.Context, v scimUserRecord, expectedVersion int64) error {
	result, err := s.db.ExecContext(ctx, "UPDATE scim_users SET user_name=?,pubkey_hint=?,active=?,deleted=?,version=?,updated_at=?,grants_status='pending' WHERE id=? AND version=?", v.UserName, v.PubKeyHint, boolInt(v.Active), boolInt(v.Deleted), v.Version, v.UpdatedAt.Unix(), v.ID, expectedVersion)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return scimFault{status: 412, detail: "version mismatch"}
	}
	return nil
}
func (s *Store) removeUserMemberships(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM scim_members WHERE user_id=?", id)
	return err
}
func (s *Store) userHasActiveGrants(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM scim_managed_grants WHERE user_id=? AND state='active'", id).Scan(&n)
	return n > 0, err
}

func (s *Store) scimResourcePending(ctx context.Context, resourceType, id string, authority protocol.IdentityAuthorityV1) (bool, error) {
	changes, err := s.desiredSCIMChanges(ctx, authority)
	if err != nil {
		return false, err
	}
	for _, change := range changes {
		if (resourceType == "User" && change.UserID == id) || (resourceType == "Group" && change.GroupID == id) {
			return true, nil
		}
	}
	rows, err := s.db.QueryContext(ctx, "SELECT change_json FROM scim_steps WHERE status!='materialized'")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var change SCIMChange
		if err = rows.Scan(&raw); err != nil {
			return false, err
		}
		if json.Unmarshal(raw, &change) != nil {
			return false, errors.New("SCIM journal integrity failure")
		}
		if (resourceType == "User" && change.UserID == id) || (resourceType == "Group" && change.GroupID == id) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) putSCIMGroup(ctx context.Context, v scimGroupRecord, members []string, now time.Time) (scimGroupRecord, bool, error) {
	current, err := s.scimGroup(ctx, v.ID)
	if err == nil {
		old, _ := s.groupMembers(ctx, v.ID)
		if current.ExternalID == v.ExternalID && current.DisplayName == v.DisplayName && equalStrings(old, members) && !current.Deleted {
			return current, false, nil
		}
		return v, false, scimFault{status: 409, kind: "uniqueness", detail: "SCIM Group already exists with different attributes"}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return v, false, err
	}
	v.Version = 1
	v.CreatedAt = now.UTC()
	v.UpdatedAt = v.CreatedAt
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return v, false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO scim_groups(id,external_id,display_name,version,created_at,updated_at) VALUES(?,?,?,?,?,?)", v.ID, v.ExternalID, v.DisplayName, v.Version, v.CreatedAt.Unix(), v.UpdatedAt.Unix()); err != nil {
		return v, false, err
	}
	for _, id := range members {
		result, execErr := tx.ExecContext(ctx, "INSERT INTO scim_members(group_id,user_id) SELECT ?,? WHERE EXISTS(SELECT 1 FROM scim_users WHERE id=? AND deleted=0)", v.ID, id, id)
		if execErr != nil {
			return v, false, execErr
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return v, false, scimFault{status: 400, kind: "invalidValue", detail: "Group member User does not exist"}
		}
	}
	return v, true, tx.Commit()
}
func (s *Store) scimGroup(ctx context.Context, id string) (scimGroupRecord, error) {
	var v scimGroupRecord
	var deleted int
	var created, updated int64
	err := s.db.QueryRowContext(ctx, "SELECT id,external_id,display_name,deleted,version,created_at,updated_at FROM scim_groups WHERE id=?", id).Scan(&v.ID, &v.ExternalID, &v.DisplayName, &deleted, &v.Version, &created, &updated)
	v.Deleted = deleted != 0
	v.CreatedAt = time.Unix(created, 0).UTC()
	v.UpdatedAt = time.Unix(updated, 0).UTC()
	return v, err
}
func (s *Store) listSCIMGroups(ctx context.Context) ([]scimGroupRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,external_id,display_name,deleted,version,created_at,updated_at FROM scim_groups ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scimGroupRecord
	for rows.Next() {
		var v scimGroupRecord
		var deleted int
		var created, updated int64
		if err = rows.Scan(&v.ID, &v.ExternalID, &v.DisplayName, &deleted, &v.Version, &created, &updated); err != nil {
			return nil, err
		}
		v.Deleted = deleted != 0
		v.CreatedAt = time.Unix(created, 0).UTC()
		v.UpdatedAt = time.Unix(updated, 0).UTC()
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) groupMembers(ctx context.Context, id string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT user_id FROM scim_members WHERE group_id=? ORDER BY user_id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) updateSCIMGroup(ctx context.Context, v scimGroupRecord, members []string, expectedVersion int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE scim_groups SET display_name=?,deleted=?,version=?,updated_at=? WHERE id=? AND version=?", v.DisplayName, boolInt(v.Deleted), v.Version, v.UpdatedAt.Unix(), v.ID, expectedVersion)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return scimFault{status: 412, detail: "version mismatch"}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM scim_members WHERE group_id=?", v.ID); err != nil {
		return err
	}
	for _, id := range members {
		result, execErr := tx.ExecContext(ctx, "INSERT INTO scim_members(group_id,user_id) SELECT ?,? WHERE EXISTS(SELECT 1 FROM scim_users WHERE id=? AND deleted=0)", v.ID, id, id)
		if execErr != nil {
			return execErr
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return scimFault{status: 400, kind: "invalidValue", detail: "Group member User does not exist"}
		}
	}
	return tx.Commit()
}

func (s *Store) nextSCIMStep(ctx context.Context) (scimStepRecord, bool, error) {
	var v scimStepRecord
	var change, prepared []byte
	err := s.db.QueryRowContext(ctx, "SELECT id,change_json,prepared_json,status FROM scim_steps WHERE status!='materialized' ORDER BY id LIMIT 1").Scan(&v.ID, &change, &prepared, &v.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if json.Unmarshal(change, &v.Change) != nil || json.Unmarshal(prepared, &v.Prepared) != nil {
		return v, false, errors.New("SCIM journal integrity failure")
	}
	return v, true, nil
}
func (s *Store) putSCIMStep(ctx context.Context, v scimStepRecord) error {
	change, _ := json.Marshal(v.Change)
	prepared, _ := json.Marshal(v.Prepared)
	_, err := s.db.ExecContext(ctx, "INSERT INTO scim_steps(id,change_json,prepared_json,status) VALUES(?,?,?,?)", v.ID, change, prepared, v.Status)
	return err
}
func (s *Store) markSCIMStepPublished(ctx context.Context, id string, r PublishResult) error {
	_, err := s.db.ExecContext(ctx, "UPDATE scim_steps SET status='published',ack_event_id=?,operation_id=? WHERE id=?", r.AckEventID, r.OperationID, id)
	return err
}
func (s *Store) materializeSCIMStep(ctx context.Context, v scimStepRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v.Change.Kind == SCIMGrantIssue {
		digest := protocol.GrantScopeDigest(v.Change.Roles, v.Change.RepositoryScopes, v.Change.ProjectScopes, nil, v.Change.MethodScopes, "", "")
		_, err = tx.ExecContext(ctx, "INSERT INTO scim_managed_grants(group_id,user_id,team,principal,grant_id,scope_digest,state) VALUES(?,?,?,?,?,?,'active') ON CONFLICT(group_id,user_id,team) DO UPDATE SET principal=excluded.principal,grant_id=excluded.grant_id,scope_digest=excluded.scope_digest,state='active'", v.Change.GroupID, v.Change.UserID, v.Change.Team, v.Change.Principal, v.Prepared.Target.GrantID, digest)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE scim_managed_grants SET state='revoked' WHERE group_id=? AND user_id=? AND team=? AND grant_id=?", v.Change.GroupID, v.Change.UserID, v.Change.Team, v.Change.GrantID)
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE scim_steps SET status='materialized' WHERE id=?", v.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) desiredSCIMChanges(ctx context.Context, authority protocol.IdentityAuthorityV1) ([]SCIMChange, error) {
	users, err := s.listSCIMUsers(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.listSCIMGroups(ctx)
	if err != nil {
		return nil, err
	}
	desired := map[string]SCIMChange{}
	for _, group := range groups {
		mapping, ok := mappingFor(authority, group.ID)
		if !ok {
			continue
		}
		members, err := s.groupMembers(ctx, group.ID)
		if err != nil {
			return nil, err
		}
		if group.Deleted {
			members = nil
		}
		for _, userID := range members {
			user, err := s.scimUser(ctx, userID)
			if err != nil {
				return nil, err
			}
			if !user.Active || user.Deleted {
				continue
			}
			key := group.ID + "\x00" + userID + "\x00" + mapping.Team
			desired[key] = SCIMChange{Kind: SCIMGrantIssue, GroupID: group.ID, UserID: userID, Team: mapping.Team, Roles: mapping.Roles, RepositoryScopes: mapping.RepositoryScopes, ProjectScopes: mapping.ProjectScopes, MethodScopes: mapping.MethodScopes}
		}
	}
	_ = users
	rows, err := s.db.QueryContext(ctx, "SELECT group_id,user_id,team,principal,grant_id,scope_digest,state FROM scim_managed_grants WHERE state='active'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := map[string]scimGrantRecord{}
	for rows.Next() {
		var v scimGrantRecord
		if err = rows.Scan(&v.GroupID, &v.UserID, &v.Team, &v.Principal, &v.GrantID, &v.ScopeDigest, &v.State); err != nil {
			return nil, err
		}
		active[v.GroupID+"\x00"+v.UserID+"\x00"+v.Team] = v
	}
	out := []SCIMChange{}
	for key, want := range desired {
		if _, ok := active[key]; !ok {
			out = append(out, want)
		}
	}
	for key, grant := range active {
		if _, ok := desired[key]; !ok {
			out = append(out, SCIMChange{Kind: SCIMGrantRevoke, GroupID: grant.GroupID, UserID: grant.UserID, Team: grant.Team, Principal: grant.Principal, GrantID: grant.GrantID})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == SCIMGrantRevoke
		}
		return out[i].Team+out[i].UserID < out[j].Team+out[j].UserID
	})
	return out, nil
}
func (s *Store) staleSCIMGrant(ctx context.Context, authority protocol.IdentityAuthorityV1, bindings SCIMBindingResolver) (SCIMChange, bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT group_id,user_id,team,principal,grant_id,scope_digest,state FROM scim_managed_grants WHERE state='active' ORDER BY group_id,user_id,team")
	if err != nil {
		return SCIMChange{}, false, err
	}
	var grants []scimGrantRecord
	for rows.Next() {
		var grant scimGrantRecord
		if err = rows.Scan(&grant.GroupID, &grant.UserID, &grant.Team, &grant.Principal, &grant.GrantID, &grant.ScopeDigest, &grant.State); err != nil {
			rows.Close()
			return SCIMChange{}, false, err
		}
		grants = append(grants, grant)
	}
	if err = rows.Close(); err != nil {
		return SCIMChange{}, false, err
	}
	for _, grant := range grants {
		mapping, mapped := mappingFor(authority, grant.GroupID)
		group, groupErr := s.scimGroup(ctx, grant.GroupID)
		user, userErr := s.scimUser(ctx, grant.UserID)
		member := false
		if groupErr == nil && userErr == nil {
			var count int
			err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM scim_members WHERE group_id=? AND user_id=?", grant.GroupID, grant.UserID).Scan(&count)
			if err != nil {
				return SCIMChange{}, false, err
			}
			member = count == 1
		}
		currentPubKey, bound := "", false
		if userErr == nil {
			var bindErr error
			currentPubKey, bound, bindErr = bindings.ResolveBinding(ctx, authority.SCIM.Issuer, user.SubjectHash)
			if bindErr != nil {
				return SCIMChange{}, false, bindErr
			}
		}
		digest := ""
		if mapped {
			digest = protocol.GrantScopeDigest(mapping.Roles, mapping.RepositoryScopes, mapping.ProjectScopes, nil, mapping.MethodScopes, "", "")
		}
		if !mapped || groupErr != nil || userErr != nil || group.Deleted || user.Deleted || !user.Active || !member || !bound || currentPubKey != grant.Principal || digest != grant.ScopeDigest {
			return SCIMChange{Kind: SCIMGrantRevoke, GroupID: grant.GroupID, UserID: grant.UserID, Team: grant.Team, Principal: grant.Principal, GrantID: grant.GrantID}, true, nil
		}
	}
	return SCIMChange{}, false, nil
}

func (s *Store) refreshSCIMStatuses(ctx context.Context, authority protocol.IdentityAuthorityV1, bindings SCIMBindingResolver) error {
	users, err := s.listSCIMUsers(ctx)
	if err != nil {
		return err
	}
	for _, user := range users {
		status := "pending"
		if !user.Active || user.Deleted {
			active, _ := s.userHasActiveGrants(ctx, user.ID)
			if !active {
				status = "deprovisioned"
			}
		} else if _, found, _ := bindings.ResolveBinding(ctx, authority.SCIM.Issuer, user.SubjectHash); found {
			var missing int
			err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM scim_members m JOIN scim_groups g ON g.id=m.group_id AND g.deleted=0 LEFT JOIN scim_managed_grants x ON x.group_id=m.group_id AND x.user_id=m.user_id AND x.state='active' WHERE m.user_id=? AND x.grant_id IS NULL", user.ID).Scan(&missing)
			if err == nil && missing == 0 {
				status = "provisioned"
			}
		}
		_, err = s.db.ExecContext(ctx, "UPDATE scim_users SET grants_status=? WHERE id=?", status, user.ID)
		if err != nil {
			return err
		}
	}
	return nil
}
func mappingFor(a protocol.IdentityAuthorityV1, id string) (protocol.IdentitySCIMGroupMappingV1, bool) {
	if a.SCIM == nil {
		return protocol.IdentitySCIMGroupMappingV1{}, false
	}
	for _, v := range a.SCIM.Groups {
		if v.ExternalIDHash == id {
			return v, true
		}
	}
	return protocol.IdentitySCIMGroupMappingV1{}, false
}
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
