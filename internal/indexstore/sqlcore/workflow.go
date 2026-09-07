package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) WorkflowConfiguration(ctx context.Context, key indexstore.WorkflowConfigurationKey, generationID string) (indexstore.WorkflowConfigurationRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM workflow_configuration_projections WHERE repository=? AND generation_id=? AND scope=?`,
		key.Repository, generationID, key.Scope).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.WorkflowConfigurationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.WorkflowConfigurationRecord{}, false, err
	}
	record, err := decodeWorkflowConfiguration(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) WorkflowConfigurationRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.WorkflowConfigurationRecord, bool, error) {
	var scope string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT scope,record_json FROM workflow_configuration_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&scope, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.WorkflowConfigurationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.WorkflowConfigurationRecord{}, false, err
	}
	record, err := decodeWorkflowConfiguration(body, indexstore.WorkflowConfigurationKey{Repository: repository, Scope: scope}, generationID)
	if err != nil {
		return indexstore.WorkflowConfigurationRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.WorkflowConfigurationRecord{}, false, fmt.Errorf("%w: workflow revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListWorkflowConfigurations(ctx context.Context, generationID string, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	statement := `SELECT scope,record_json FROM workflow_configuration_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Scope != "" {
		statement += ` AND scope=?`
		args = append(args, query.Scope)
	}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY scope`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanWorkflowConfigurations(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListWorkflowConfigurationRevisions(ctx context.Context, generationID string, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	statement := `SELECT scope,record_json FROM workflow_configuration_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Scope != "" {
		statement += ` AND scope=?`
		args = append(args, query.Scope)
	}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanWorkflowConfigurations(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) scanWorkflowConfigurations(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.WorkflowConfigurationRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.WorkflowConfigurationRecord{}
	for rows.Next() {
		var scope string
		var body []byte
		if err := rows.Scan(&scope, &body); err != nil {
			return nil, err
		}
		record, err := decodeWorkflowConfiguration(body, indexstore.WorkflowConfigurationKey{Repository: repository, Scope: scope}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutWorkflowConfigurationRevision(ctx context.Context, record indexstore.WorkflowConfigurationRecord) error {
	canonical, err := indexstore.CanonicalWorkflowConfigurationRecord(record)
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
	_, err = w.q.ExecContext(ctx, `INSERT INTO workflow_configuration_revisions(repository,generation_id,event_id,scope,team,coordinate,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Scope,
		canonical.Configuration.Team, canonical.Coordinate, canonical.PreviousEventID, canonical.Author,
		canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceWorkflowConfigurationProjection(ctx context.Context, record indexstore.WorkflowConfigurationRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalWorkflowConfigurationRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM workflow_configuration_projections WHERE repository=? AND generation_id=? AND scope=?`,
		"workflow configuration", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Scope)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO workflow_configuration_projections(repository,generation_id,scope,team,coordinate,event_id,previous_event_id,author,created_at,initial_state_id,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,scope) DO UPDATE SET team=excluded.team,coordinate=excluded.coordinate,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,initial_state_id=excluded.initial_state_id,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Scope, canonical.Configuration.Team,
		canonical.Coordinate, canonical.EventID, canonical.PreviousEventID, canonical.Author, canonical.CreatedAt,
		canonical.Configuration.InitialStateID, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeWorkflowConfiguration(body []byte, key indexstore.WorkflowConfigurationKey, generationID string) (indexstore.WorkflowConfigurationRecord, error) {
	record, err := decodeRecord[indexstore.WorkflowConfigurationRecord](body, "workflow configuration projection")
	if err != nil {
		return indexstore.WorkflowConfigurationRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.WorkflowConfigurationRecord{}, fmt.Errorf("%w: workflow configuration identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalWorkflowConfigurationRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.WorkflowConfigurationRecord{}, fmt.Errorf("%w: workflow configuration projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
