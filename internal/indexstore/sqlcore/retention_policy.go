package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) RetentionPolicy(ctx context.Context, repository, generation string) (indexstore.RetentionPolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM retention_policy_projections WHERE repository=? AND generation_id=?`, repository, generation).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RetentionPolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RetentionPolicyRecord{}, false, err
	}
	record, err := decodeRetentionPolicy(body, repository, generation)
	return record, err == nil, err
}

func (r *readTx) RetentionPolicyRevision(ctx context.Context, repository, generation, eventID string) (indexstore.RetentionPolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM retention_policy_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generation, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RetentionPolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RetentionPolicyRecord{}, false, err
	}
	record, err := decodeRetentionPolicy(body, repository, generation)
	if err == nil && record.EventID != eventID {
		err = fmt.Errorf("%w: retention policy event identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return record, err == nil, err
}

func (r *readTx) ListRetentionPolicyRevisions(ctx context.Context, generation string, query indexstore.RetentionPolicyQuery) ([]indexstore.RetentionPolicyRecord, error) {
	statement := `SELECT record_json FROM retention_policy_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generation}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY created_at,event_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []indexstore.RetentionPolicyRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRetentionPolicy(body, query.Repository, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutRetentionPolicyRevision(ctx context.Context, input indexstore.RetentionPolicyRecord) error {
	record, err := indexstore.CanonicalRetentionPolicyRecord(input)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO retention_policy_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, body)
	return mapSQLError(err)
}

func (w *writeTx) ReplaceRetentionPolicyProjection(ctx context.Context, input indexstore.RetentionPolicyRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalRetentionPolicyRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM retention_policy_projections WHERE repository=? AND generation_id=?`, "retention policy", expected, record.Repository, record.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO retention_policy_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func decodeRetentionPolicy(body []byte, repository, generation string) (indexstore.RetentionPolicyRecord, error) {
	record, err := decodeRecord[indexstore.RetentionPolicyRecord](body, "retention policy")
	if err != nil {
		return record, err
	}
	if record.Repository != repository || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: retention policy row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalRetentionPolicyRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return record, fmt.Errorf("%w: retention policy row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
