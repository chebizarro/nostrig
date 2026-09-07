package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Organization(ctx context.Context, key indexstore.OrganizationKey, generationID string) (indexstore.OrganizationRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM organization_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		key.Repository, generationID, key.Coordinate).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.OrganizationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.OrganizationRecord{}, false, err
	}
	record, err := decodeOrganization(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ListOrganizations(ctx context.Context, generationID string, query indexstore.OrganizationQuery) ([]indexstore.OrganizationRecord, error) {
	statement := `SELECT coordinate,record_json FROM organization_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	statement += ` ORDER BY coordinate`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.OrganizationRecord{}
	for rows.Next() {
		var coordinate string
		var body []byte
		if err := rows.Scan(&coordinate, &body); err != nil {
			return nil, err
		}
		record, err := decodeOrganization(body, indexstore.OrganizationKey{Repository: query.Repository, Coordinate: coordinate}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) Team(ctx context.Context, key indexstore.TeamKey, generationID string) (indexstore.TeamRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM team_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		key.Repository, generationID, key.Coordinate).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.TeamRecord{}, false, nil
	}
	if err != nil {
		return indexstore.TeamRecord{}, false, err
	}
	record, err := decodeTeam(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ListTeams(ctx context.Context, generationID string, query indexstore.TeamQuery) ([]indexstore.TeamRecord, error) {
	statement := `SELECT coordinate,record_json FROM team_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.Organization != "" {
		statement += ` AND organization=?`
		args = append(args, query.Organization)
	}
	if query.Parent != "" {
		statement += ` AND parent=?`
		args = append(args, query.Parent)
	}
	statement += ` ORDER BY coordinate`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.TeamRecord{}
	for rows.Next() {
		var coordinate string
		var body []byte
		if err := rows.Scan(&coordinate, &body); err != nil {
			return nil, err
		}
		record, err := decodeTeam(body, indexstore.TeamKey{Repository: query.Repository, Coordinate: coordinate}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) RoleGrant(ctx context.Context, key indexstore.RoleGrantKey, generationID string) (indexstore.RoleGrantRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM role_grant_projections WHERE repository=? AND generation_id=? AND team=? AND principal=?`,
		key.Repository, generationID, key.Team, key.Principal).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RoleGrantRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RoleGrantRecord{}, false, err
	}
	record, err := decodeRoleGrant(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ListRoleGrants(ctx context.Context, generationID string, query indexstore.RoleGrantQuery) ([]indexstore.RoleGrantRecord, error) {
	statement := `SELECT team,principal,record_json FROM role_grant_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.Principal != "" {
		statement += ` AND principal=?`
		args = append(args, query.Principal)
	}
	if query.DelegatedKey != "" {
		statement += ` AND delegated_key=?`
		args = append(args, query.DelegatedKey)
	}
	if query.ParentGrantID != "" {
		statement += ` AND parent_grant_id=?`
		args = append(args, query.ParentGrantID)
	}
	if query.State != "" {
		statement += ` AND state=?`
		args = append(args, string(query.State))
	}
	statement += ` ORDER BY team, principal`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.RoleGrantRecord{}
	for rows.Next() {
		var team, principal string
		var body []byte
		if err := rows.Scan(&team, &principal, &body); err != nil {
			return nil, err
		}
		record, err := decodeRoleGrant(body, indexstore.RoleGrantKey{Repository: query.Repository, Team: team, Principal: principal}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) TeamSecurity(ctx context.Context, key indexstore.TeamSecurityKey, generationID string) (indexstore.TeamSecurityRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM team_security_projections WHERE repository=? AND generation_id=? AND team=?`,
		key.Repository, generationID, key.Team).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.TeamSecurityRecord{}, false, nil
	}
	if err != nil {
		return indexstore.TeamSecurityRecord{}, false, err
	}
	record, err := decodeTeamSecurity(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) listTeamSecurity(ctx context.Context, repository, generationID, team string) ([]indexstore.TeamSecurityRecord, error) {
	statement := `SELECT team,record_json FROM team_security_projections WHERE repository=? AND generation_id=?`
	args := []any{repository, generationID}
	if team != "" {
		statement += ` AND team=?`
		args = append(args, team)
	}
	statement += ` ORDER BY team`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.TeamSecurityRecord{}
	for rows.Next() {
		var key string
		var body []byte
		if err := rows.Scan(&key, &body); err != nil {
			return nil, err
		}
		record, err := decodeTeamSecurity(body, indexstore.TeamSecurityKey{Repository: repository, Team: key}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) TeamPolicySnapshot(ctx context.Context, repository, generationID string, query indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, error) {
	snapshot := indexstore.TeamPolicySnapshot{Repository: repository, GenerationID: generationID}
	var err error
	if snapshot.Organizations, err = r.ListOrganizations(ctx, generationID, indexstore.OrganizationQuery{Repository: repository}); err != nil {
		return indexstore.TeamPolicySnapshot{}, err
	}
	if snapshot.Teams, err = r.ListTeams(ctx, generationID, indexstore.TeamQuery{Repository: repository, Coordinate: query.Team}); err != nil {
		return indexstore.TeamPolicySnapshot{}, err
	}
	// A delegation chain walks upward through parent grants, and a scope
	// intersection must see every hop, so the grant set is never narrowed by
	// principal here. Narrowing it would let a chain look shorter than it is.
	if snapshot.RoleGrants, err = r.ListRoleGrants(ctx, generationID, indexstore.RoleGrantQuery{Repository: repository, Team: query.Team}); err != nil {
		return indexstore.TeamPolicySnapshot{}, err
	}
	if snapshot.TeamSecurity, err = r.listTeamSecurity(ctx, repository, generationID, query.Team); err != nil {
		return indexstore.TeamPolicySnapshot{}, err
	}
	return snapshot, nil
}

func (w *writeTx) ReplaceOrganizationProjection(ctx context.Context, record indexstore.OrganizationRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalOrganizationRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM organization_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		"organization", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Coordinate)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO organization_projections(repository,generation_id,coordinate,organization_id,visibility,event_id,author,created_at,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,coordinate) DO UPDATE SET organization_id=excluded.organization_id,visibility=excluded.visibility,event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Coordinate, canonical.Organization.ID,
		canonical.Organization.Visibility, canonical.EventID, canonical.Author, canonical.CreatedAt, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) ReplaceTeamProjection(ctx context.Context, record indexstore.TeamRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalTeamRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM team_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		"team", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Coordinate)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO team_projections(repository,generation_id,coordinate,organization,parent,team_id,visibility,hierarchy_depth,event_id,author,created_at,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,coordinate) DO UPDATE SET organization=excluded.organization,parent=excluded.parent,team_id=excluded.team_id,visibility=excluded.visibility,hierarchy_depth=excluded.hierarchy_depth,event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Coordinate, canonical.Team.Organization,
		canonical.Team.Parent, canonical.Team.ID, canonical.Team.Visibility, canonical.HierarchyDepth,
		canonical.EventID, canonical.Author, canonical.CreatedAt, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) ReplaceRoleGrantProjection(ctx context.Context, record indexstore.RoleGrantRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalRoleGrantRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM role_grant_projections WHERE repository=? AND generation_id=? AND team=? AND principal=?`,
		"role grant", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Team, canonical.Key.Principal)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO role_grant_projections(repository,generation_id,team,principal,grant_id,parent_grant_id,state,delegated_key,expires_at,delegation_depth,issued_at,completeness,scope_digest,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,team,principal) DO UPDATE SET grant_id=excluded.grant_id,parent_grant_id=excluded.parent_grant_id,state=excluded.state,delegated_key=excluded.delegated_key,expires_at=excluded.expires_at,delegation_depth=excluded.delegation_depth,issued_at=excluded.issued_at,completeness=excluded.completeness,scope_digest=excluded.scope_digest,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Team, canonical.Key.Principal,
		canonical.GrantID, canonical.ParentGrantID, canonical.State, canonical.DelegatedKey, canonical.ExpiresAt,
		canonical.DelegationDepth, canonical.IssuedAt, canonical.Completeness, canonical.ScopeDigest, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) ReplaceTeamSecurityProjection(ctx context.Context, record indexstore.TeamSecurityRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalTeamSecurityRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM team_security_projections WHERE repository=? AND generation_id=? AND team=?`,
		"team security", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Team)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	rotationRequired := 0
	if canonical.RotationRequired {
		rotationRequired = 1
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO team_security_projections(repository,generation_id,team,epoch,epoch_rotation_event_id,frontier_digest,rotation_required,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,team) DO UPDATE SET epoch=excluded.epoch,epoch_rotation_event_id=excluded.epoch_rotation_event_id,frontier_digest=excluded.frontier_digest,rotation_required=excluded.rotation_required,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Team, canonical.Epoch,
		canonical.EpochRotationEventID, canonical.FrontierDigest, rotationRequired, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) nextTeamPolicyRevision(ctx context.Context, statement, label string, expected uint64, args ...any) (uint64, error) {
	var current uint64
	err := w.q.QueryRowContext(ctx, statement, args...).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: %s row revision is %d, expected %d", indexstore.ErrProjectionConflict, label, current, expected)
	}
	return current + 1, nil
}

func decodeOrganization(body []byte, key indexstore.OrganizationKey, generationID string) (indexstore.OrganizationRecord, error) {
	record, err := decodeRecord[indexstore.OrganizationRecord](body, "organization projection")
	if err != nil {
		return indexstore.OrganizationRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.OrganizationRecord{}, fmt.Errorf("%w: organization projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalOrganizationRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.OrganizationRecord{}, fmt.Errorf("%w: organization projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeTeam(body []byte, key indexstore.TeamKey, generationID string) (indexstore.TeamRecord, error) {
	record, err := decodeRecord[indexstore.TeamRecord](body, "team projection")
	if err != nil {
		return indexstore.TeamRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.TeamRecord{}, fmt.Errorf("%w: team projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalTeamRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.TeamRecord{}, fmt.Errorf("%w: team projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeRoleGrant(body []byte, key indexstore.RoleGrantKey, generationID string) (indexstore.RoleGrantRecord, error) {
	record, err := decodeRecord[indexstore.RoleGrantRecord](body, "role grant projection")
	if err != nil {
		return indexstore.RoleGrantRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.RoleGrantRecord{}, fmt.Errorf("%w: role grant projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalRoleGrantRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.ScopeDigest != record.ScopeDigest {
		return indexstore.RoleGrantRecord{}, fmt.Errorf("%w: role grant projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeTeamSecurity(body []byte, key indexstore.TeamSecurityKey, generationID string) (indexstore.TeamSecurityRecord, error) {
	record, err := decodeRecord[indexstore.TeamSecurityRecord](body, "team security projection")
	if err != nil {
		return indexstore.TeamSecurityRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.TeamSecurityRecord{}, fmt.Errorf("%w: team security projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalTeamSecurityRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.FrontierDigest != record.FrontierDigest {
		return indexstore.TeamSecurityRecord{}, fmt.Errorf("%w: team security projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
