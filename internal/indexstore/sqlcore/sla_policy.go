package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) SLAPolicy(ctx context.Context, repository, generation string) (indexstore.SLAPolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM sla_policy_projections WHERE repository=? AND generation_id=?`, repository, generation).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.SLAPolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.SLAPolicyRecord{}, false, err
	}
	record, err := decodeSLAPolicy(body, repository, generation)
	return record, err == nil, err
}

func (r *readTx) SLAPolicyRevision(ctx context.Context, repository, generation, eventID string) (indexstore.SLAPolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM sla_policy_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generation, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.SLAPolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.SLAPolicyRecord{}, false, err
	}
	record, err := decodeSLAPolicy(body, repository, generation)
	if err == nil && record.EventID != eventID {
		err = fmt.Errorf("%w: sla policy event identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return record, err == nil, err
}

func (r *readTx) ListSLAPolicyRevisions(ctx context.Context, generation string, query indexstore.SLAPolicyQuery) ([]indexstore.SLAPolicyRecord, error) {
	statement := `SELECT record_json FROM sla_policy_revisions WHERE repository=? AND generation_id=?`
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
	out := []indexstore.SLAPolicyRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeSLAPolicy(body, query.Repository, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutSLAPolicyRevision(ctx context.Context, input indexstore.SLAPolicyRecord) error {
	record, err := indexstore.CanonicalSLAPolicyRecord(input)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO sla_policy_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, body)
	return mapSQLError(err)
}

func (w *writeTx) ReplaceSLAPolicyProjection(ctx context.Context, input indexstore.SLAPolicyRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalSLAPolicyRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM sla_policy_projections WHERE repository=? AND generation_id=?`, "sla policy", expected, record.Repository, record.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO sla_policy_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func decodeSLAPolicy(body []byte, repository, generation string) (indexstore.SLAPolicyRecord, error) {
	record, err := decodeRecord[indexstore.SLAPolicyRecord](body, "sla policy")
	if err != nil {
		return record, err
	}
	if record.Repository != repository || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: sla policy row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalSLAPolicyRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return record, fmt.Errorf("%w: sla policy row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
