package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) RoutingRules(ctx context.Context, repository, generation string) (indexstore.RoutingRulesRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM routing_rule_projections WHERE repository=? AND generation_id=?`, repository, generation).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RoutingRulesRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RoutingRulesRecord{}, false, err
	}
	record, err := decodeRoutingRules(body, repository, generation)
	return record, err == nil, err
}

func (r *readTx) RoutingRulesRevision(ctx context.Context, repository, generation, eventID string) (indexstore.RoutingRulesRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM routing_rule_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generation, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RoutingRulesRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RoutingRulesRecord{}, false, err
	}
	record, err := decodeRoutingRules(body, repository, generation)
	if err == nil && record.EventID != eventID {
		err = fmt.Errorf("%w: routing rules event identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return record, err == nil, err
}

func (r *readTx) ListRoutingRulesRevisions(ctx context.Context, generation string, query indexstore.RoutingRulesQuery) ([]indexstore.RoutingRulesRecord, error) {
	statement := `SELECT record_json FROM routing_rule_revisions WHERE repository=? AND generation_id=?`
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
	out := []indexstore.RoutingRulesRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRoutingRules(body, query.Repository, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutRoutingRulesRevision(ctx context.Context, input indexstore.RoutingRulesRecord) error {
	record, err := indexstore.CanonicalRoutingRulesRecord(input)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO routing_rule_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, body)
	return mapSQLError(err)
}

func (w *writeTx) ReplaceRoutingRulesProjection(ctx context.Context, input indexstore.RoutingRulesRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalRoutingRulesRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM routing_rule_projections WHERE repository=? AND generation_id=?`, "routing rules", expected, record.Repository, record.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO routing_rule_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func decodeRoutingRules(body []byte, repository, generation string) (indexstore.RoutingRulesRecord, error) {
	record, err := decodeRecord[indexstore.RoutingRulesRecord](body, "routing rules")
	if err != nil {
		return record, err
	}
	if record.Repository != repository || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: routing rules row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalRoutingRulesRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return record, fmt.Errorf("%w: routing rules row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
