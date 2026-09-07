package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) ConversationOrigins(ctx context.Context, repository, generation string) (indexstore.ConversationOriginsRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM conversation_origin_projections WHERE repository=? AND generation_id=?`, repository, generation).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ConversationOriginsRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ConversationOriginsRecord{}, false, err
	}
	record, err := decodeConversationOrigins(body, repository, generation)
	return record, err == nil, err
}

func (r *readTx) ConversationOriginsRevision(ctx context.Context, repository, generation, eventID string) (indexstore.ConversationOriginsRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM conversation_origin_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generation, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ConversationOriginsRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ConversationOriginsRecord{}, false, err
	}
	record, err := decodeConversationOrigins(body, repository, generation)
	if err == nil && record.EventID != eventID {
		err = fmt.Errorf("%w: conversation origins event identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return record, err == nil, err
}

func (r *readTx) ListConversationOriginsRevisions(ctx context.Context, generation string, query indexstore.ConversationOriginsQuery) ([]indexstore.ConversationOriginsRecord, error) {
	statement := `SELECT record_json FROM conversation_origin_revisions WHERE repository=? AND generation_id=?`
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
	out := []indexstore.ConversationOriginsRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeConversationOrigins(body, query.Repository, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (r *readTx) ConversationProjection(ctx context.Context, key indexstore.ConversationTargetKey, generation string) (indexstore.ConversationProjectionRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM conversation_projections WHERE repository=? AND generation_id=? AND target_kind=? AND target=?`, key.Repository, generation, string(key.Kind), key.Target).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ConversationProjectionRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ConversationProjectionRecord{}, false, err
	}
	record, err := decodeConversationProjection(body, key, generation)
	return record, err == nil, err
}

func (r *readTx) ListConversationProjections(ctx context.Context, generation string, query indexstore.ConversationProjectionQuery) ([]indexstore.ConversationProjectionRecord, error) {
	statement := `SELECT record_json FROM conversation_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generation}
	if query.Kind != "" {
		statement += ` AND target_kind=?`
		args = append(args, string(query.Kind))
	}
	if query.Target != "" {
		statement += ` AND target=?`
		args = append(args, query.Target)
	}
	statement += ` ORDER BY target_kind,target`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []indexstore.ConversationProjectionRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		envelope, err := decodeRecord[indexstore.ConversationProjectionRecord](body, "conversation projection")
		if err != nil {
			return nil, err
		}
		record, err := decodeConversationProjection(body, envelope.Key, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutConversationOriginsRevision(ctx context.Context, input indexstore.ConversationOriginsRecord) error {
	record, err := indexstore.CanonicalConversationOriginsRecord(input)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO conversation_origin_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, body)
	return mapSQLError(err)
}

func (w *writeTx) ReplaceConversationOriginsProjection(ctx context.Context, input indexstore.ConversationOriginsRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalConversationOriginsRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM conversation_origin_projections WHERE repository=? AND generation_id=?`, "conversation origins", expected, record.Repository, record.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO conversation_origin_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func (w *writeTx) ReplaceConversationProjection(ctx context.Context, input indexstore.ConversationProjectionRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalConversationProjectionRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM conversation_projections WHERE repository=? AND generation_id=? AND target_kind=? AND target=?`, "conversation", expected, record.Key.Repository, record.ProjectionGeneration, string(record.Key.Kind), record.Key.Target)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO conversation_projections(repository,generation_id,target_kind,target,frontier_digest,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,target_kind,target) DO UPDATE SET frontier_digest=excluded.frontier_digest,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Key.Repository, record.ProjectionGeneration, string(record.Key.Kind), record.Key.Target, record.FrontierDigest, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func decodeConversationOrigins(body []byte, repository, generation string) (indexstore.ConversationOriginsRecord, error) {
	record, err := decodeRecord[indexstore.ConversationOriginsRecord](body, "conversation origins")
	if err != nil {
		return record, err
	}
	if record.Repository != repository || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: conversation origins row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalConversationOriginsRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return record, fmt.Errorf("%w: conversation origins row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeConversationProjection(body []byte, key indexstore.ConversationTargetKey, generation string) (indexstore.ConversationProjectionRecord, error) {
	record, err := decodeRecord[indexstore.ConversationProjectionRecord](body, "conversation projection")
	if err != nil {
		return record, err
	}
	if record.Key != key || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: conversation projection row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalConversationProjectionRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest {
		return record, fmt.Errorf("%w: conversation projection row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
