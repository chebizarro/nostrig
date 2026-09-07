package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) AppRegistration(ctx context.Context, key indexstore.AppRegistrationKey, generationID string) (indexstore.AppRegistrationRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM app_registration_projections WHERE repository=? AND generation_id=? AND app_id=?`, key.Repository, generationID, key.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.AppRegistrationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.AppRegistrationRecord{}, false, err
	}
	record, err := decodeAppRegistration(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) AppRegistrationRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.AppRegistrationRecord, bool, error) {
	var appID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT app_id,record_json FROM app_registration_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generationID, eventID).Scan(&appID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.AppRegistrationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.AppRegistrationRecord{}, false, err
	}
	record, err := decodeAppRegistration(body, indexstore.AppRegistrationKey{Repository: repository, ID: appID}, generationID)
	if err != nil {
		return indexstore.AppRegistrationRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.AppRegistrationRecord{}, false, fmt.Errorf("%w: app registration revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListAppRegistrations(ctx context.Context, generationID string, query indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	statement := `SELECT a.app_id,a.record_json FROM app_registration_projections a WHERE a.repository=? AND a.generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND a.coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.ID != "" {
		statement += ` AND a.app_id=?`
		args = append(args, query.ID)
	}
	if !query.IncludeRevoked {
		statement += ` AND a.revoked=0`
	}
	statement += ` ORDER BY a.name,a.coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanAppRegistrations(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListAppRegistrationRevisions(ctx context.Context, generationID string, query indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	statement := `SELECT a.app_id,a.record_json FROM app_registration_revisions a WHERE a.repository=? AND a.generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND a.coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.ID != "" {
		statement += ` AND a.app_id=?`
		args = append(args, query.ID)
	}
	if query.EventID != "" {
		statement += ` AND a.event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY a.created_at,a.event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanAppRegistrations(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) scanAppRegistrations(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.AppRegistrationRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []indexstore.AppRegistrationRecord{}
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		record, err := decodeAppRegistration(body, indexstore.AppRegistrationKey{Repository: repository, ID: id}, generationID)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutAppRegistrationRevision(ctx context.Context, record indexstore.AppRegistrationRecord) error {
	canonical, err := indexstore.CanonicalAppRegistrationRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO app_registration_revisions(repository,generation_id,event_id,app_id,coordinate,previous_event_id,author,created_at,policy,policy_event_id,origins_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.ID, canonical.Coordinate,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID,
		canonical.OriginsEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceAppRegistrationProjection(ctx context.Context, record indexstore.AppRegistrationRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalAppRegistrationRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM app_registration_projections WHERE repository=? AND generation_id=? AND app_id=?`, "app registration", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	revoked := 0
	if canonical.Revoked() {
		revoked = 1
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO app_registration_projections(repository,generation_id,app_id,coordinate,name,contact_pubkey,revoked,event_id,previous_event_id,author,created_at,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,app_id) DO UPDATE SET coordinate=excluded.coordinate,name=excluded.name,contact_pubkey=excluded.contact_pubkey,revoked=excluded.revoked,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID, canonical.Coordinate,
		canonical.App.Name, canonical.App.ContactPubKey, revoked, canonical.EventID, canonical.PreviousEventID,
		canonical.Author, canonical.CreatedAt, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	if _, err = w.q.ExecContext(ctx, `DELETE FROM app_registration_scope_profiles WHERE repository=? AND generation_id=? AND app_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID); err != nil {
		return 0, err
	}
	for _, profile := range canonical.App.ScopeProfiles {
		if _, err = w.q.ExecContext(ctx, `INSERT INTO app_registration_scope_profiles(repository,generation_id,app_id,app_coordinate,scope_profile) VALUES(?,?,?,?,?)`,
			canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID, canonical.Coordinate, string(profile)); err != nil {
			return 0, mapSQLError(err)
		}
	}
	return canonical.RowRevision, nil
}

func decodeAppRegistration(body []byte, key indexstore.AppRegistrationKey, generationID string) (indexstore.AppRegistrationRecord, error) {
	record, err := decodeRecord[indexstore.AppRegistrationRecord](body, "app registration projection")
	if err != nil {
		return indexstore.AppRegistrationRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.AppRegistrationRecord{}, fmt.Errorf("%w: app registration identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalAppRegistrationRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.AppRegistrationRecord{}, fmt.Errorf("%w: app registration projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
