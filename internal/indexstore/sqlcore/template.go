package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Template(ctx context.Context, key indexstore.TemplateKey, generationID string) (indexstore.TemplateRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM template_projections WHERE repository=? AND generation_id=? AND scope=? AND template_id=?`,
		key.Repository, generationID, key.Scope, key.TemplateID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.TemplateRecord{}, false, nil
	}
	if err != nil {
		return indexstore.TemplateRecord{}, false, err
	}
	record, err := decodeTemplate(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) TemplateRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.TemplateRecord, bool, error) {
	var scope, templateID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT scope,template_id,record_json FROM template_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&scope, &templateID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.TemplateRecord{}, false, nil
	}
	if err != nil {
		return indexstore.TemplateRecord{}, false, err
	}
	record, err := decodeTemplate(body, indexstore.TemplateKey{Repository: repository, Scope: scope, TemplateID: templateID}, generationID)
	if err != nil {
		return indexstore.TemplateRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.TemplateRecord{}, false, fmt.Errorf("%w: template revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListTemplates(ctx context.Context, generationID string, query indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error) {
	statement := `SELECT scope,template_id,record_json FROM template_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	statement, args = appendTemplateFilters(statement, args, query)
	statement += ` ORDER BY scope,template_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanTemplates(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListTemplateRevisions(ctx context.Context, generationID string, query indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error) {
	statement := `SELECT scope,template_id,record_json FROM template_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	statement, args = appendTemplateFilters(statement, args, query)
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanTemplates(ctx, generationID, query.Repository, statement, args)
}

func appendTemplateFilters(statement string, args []any, query indexstore.TemplateQuery) (string, []any) {
	if query.Scope != "" {
		statement += ` AND scope=?`
		args = append(args, query.Scope)
	}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.TemplateID != "" {
		statement += ` AND template_id=?`
		args = append(args, query.TemplateID)
	}
	if query.Variant != "" {
		statement += ` AND variant=?`
		args = append(args, string(query.Variant))
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if query.Recurring {
		statement += ` AND recurring=1`
	}
	return statement, args
}

func (r *readTx) scanTemplates(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.TemplateRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.TemplateRecord{}
	for rows.Next() {
		var scope, templateID string
		var body []byte
		if err := rows.Scan(&scope, &templateID, &body); err != nil {
			return nil, err
		}
		record, err := decodeTemplate(body, indexstore.TemplateKey{Repository: repository, Scope: scope, TemplateID: templateID}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutTemplateRevision(ctx context.Context, record indexstore.TemplateRecord) error {
	canonical, err := indexstore.CanonicalTemplateRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	// A retained revision is immutable evidence keyed by its own event ID, so a
	// repeated ingest of the same bytes updates nothing but its completeness
	// qualification, which the fold owns.
	_, err = w.q.ExecContext(ctx, `INSERT INTO template_revisions(repository,generation_id,event_id,scope,team,template_id,variant,coordinate,previous_event_id,author,created_at,policy,policy_event_id,recurring,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Scope,
		canonical.Template.Team, canonical.Key.TemplateID, string(canonical.Variant), canonical.Coordinate,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID,
		boolToInt(canonical.Recurring()), canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceTemplateProjection(ctx context.Context, record indexstore.TemplateRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalTemplateRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM template_projections WHERE repository=? AND generation_id=? AND scope=? AND template_id=?`,
		"template", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Scope, canonical.Key.TemplateID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO template_projections(repository,generation_id,scope,template_id,team,variant,coordinate,event_id,previous_event_id,author,created_at,recurring,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,scope,template_id) DO UPDATE SET team=excluded.team,variant=excluded.variant,coordinate=excluded.coordinate,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,recurring=excluded.recurring,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Scope, canonical.Key.TemplateID,
		canonical.Template.Team, string(canonical.Variant), canonical.Coordinate, canonical.EventID,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, boolToInt(canonical.Recurring()),
		canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeTemplate(body []byte, key indexstore.TemplateKey, generationID string) (indexstore.TemplateRecord, error) {
	record, err := decodeRecord[indexstore.TemplateRecord](body, "template projection")
	if err != nil {
		return indexstore.TemplateRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.TemplateRecord{}, fmt.Errorf("%w: template identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalTemplateRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.TemplateRecord{}, fmt.Errorf("%w: template projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
