package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (r *readTx) Project(ctx context.Context, key indexstore.ProjectKey, generationID string) (indexstore.ProjectRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM project_projections WHERE repository=? AND generation_id=? AND entity_type=? AND project_id=?`,
		key.Repository, generationID, string(key.EntityType), key.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ProjectRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ProjectRecord{}, false, err
	}
	record, err := decodeProject(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ProjectRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.ProjectRecord, bool, error) {
	var entityType, projectID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT entity_type,project_id,record_json FROM project_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&entityType, &projectID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ProjectRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ProjectRecord{}, false, err
	}
	record, err := decodeProject(body, projectRowKey(repository, entityType, projectID), generationID)
	if err != nil {
		return indexstore.ProjectRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.ProjectRecord{}, false, fmt.Errorf("%w: project revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListProjects(ctx context.Context, generationID string, query indexstore.ProjectQuery) ([]indexstore.ProjectRecord, error) {
	statement, args := projectSelector(`SELECT entity_type,project_id,record_json FROM project_projections`, generationID, query)
	// Roadmap order is (team, rank, coordinate); a listing that is not asked for
	// a roadmap still returns it, so two readers of one repository always see
	// the same sequence.
	statement += ` ORDER BY team, roadmap_rank, coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanProjects(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListProjectRevisions(ctx context.Context, generationID string, query indexstore.ProjectQuery) ([]indexstore.ProjectRecord, error) {
	statement, args := projectSelector(`SELECT entity_type,project_id,record_json FROM project_revisions`, generationID, query)
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanProjects(ctx, generationID, query.Repository, statement, args)
}

// projectSelector builds the shared WHERE clause. Archived projects are
// excluded by default because a roadmap is about live work, and admitted
// explicitly because they remain readable.
func projectSelector(prefix, generationID string, query indexstore.ProjectQuery) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.VisibilityRestricted {
		coordinates := indexstore.SortedUniqueStrings(query.Coordinates)
		if len(coordinates) == 0 {
			statement += ` AND 1=0`
		} else {
			statement += ` AND coordinate IN (` + strings.TrimRight(strings.Repeat("?,", len(coordinates)), ",") + `)`
			for _, coordinate := range coordinates {
				args = append(args, coordinate)
			}
		}
	}
	if query.Variant != "" {
		statement += ` AND variant=?`
		args = append(args, string(query.Variant))
	}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.Parent != "" {
		statement += ` AND parent=?`
		args = append(args, query.Parent)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if !query.IncludeArchived {
		statement += ` AND archived=0`
	}
	return statement, args
}

func (r *readTx) scanProjects(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.ProjectRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.ProjectRecord{}
	for rows.Next() {
		var entityType, projectID string
		var body []byte
		if err := rows.Scan(&entityType, &projectID, &body); err != nil {
			return nil, err
		}
		record, err := decodeProject(body, projectRowKey(repository, entityType, projectID), generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) ProjectHealth(ctx context.Context, key indexstore.ProjectHealthKey, generationID string) (indexstore.ProjectHealthProjectionRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM project_health_projections WHERE repository=? AND generation_id=? AND project=?`,
		key.Repository, generationID, key.Project).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ProjectHealthProjectionRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ProjectHealthProjectionRecord{}, false, err
	}
	record, err := decodeProjectHealthProjection(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ListProjectHealthUpdates(ctx context.Context, generationID string, query indexstore.ProjectHealthQuery) ([]indexstore.ProjectHealthRecord, error) {
	statement := `SELECT record_json FROM project_health_updates WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Project != "" {
		statement += ` AND project=?`
		args = append(args, query.Project)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.ProjectHealthRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.ProjectHealthRecord](body, "project health update")
		if err != nil {
			return nil, err
		}
		if record.Repository != query.Repository || record.ProjectionGeneration != generationID {
			return nil, fmt.Errorf("%w: project health update identity disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		canonical, err := indexstore.CanonicalProjectHealthRecord(record)
		if err != nil || canonical.RecordDigest != record.RecordDigest {
			return nil, fmt.Errorf("%w: project health update is not canonical", indexstore.ErrIntegrityViolation)
		}
		output = append(output, canonical)
	}
	return output, rows.Err()
}

func (w *writeTx) PutProjectRevision(ctx context.Context, record indexstore.ProjectRecord) error {
	canonical, err := indexstore.CanonicalProjectRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO project_revisions(repository,generation_id,event_id,entity_type,project_id,coordinate,variant,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, string(canonical.Key.EntityType),
		canonical.Key.ID, canonical.Coordinate, string(canonical.Project.Variant), canonical.PreviousEventID,
		canonical.Author, canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceProjectProjection(ctx context.Context, record indexstore.ProjectRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalProjectRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM project_projections WHERE repository=? AND generation_id=? AND entity_type=? AND project_id=?`,
		"project", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		string(canonical.Key.EntityType), canonical.Key.ID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	archived := 0
	if canonical.Project.Archived() {
		archived = 1
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO project_projections(repository,generation_id,entity_type,project_id,coordinate,variant,team,parent,owner,lead,status,priority,roadmap_rank,archived,event_id,previous_event_id,author,created_at,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,entity_type,project_id) DO UPDATE SET coordinate=excluded.coordinate,variant=excluded.variant,team=excluded.team,parent=excluded.parent,owner=excluded.owner,lead=excluded.lead,status=excluded.status,priority=excluded.priority,roadmap_rank=excluded.roadmap_rank,archived=excluded.archived,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, string(canonical.Key.EntityType), canonical.Key.ID,
		canonical.Coordinate, string(canonical.Project.Variant), canonical.Project.Team, canonical.Project.Parent,
		canonical.Project.Owner, canonical.Project.Lead, string(canonical.Project.Status), canonical.Project.Priority,
		canonical.Project.RoadmapRank, archived, canonical.EventID, canonical.PreviousEventID, canonical.Author,
		canonical.CreatedAt, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) PutProjectHealthUpdate(ctx context.Context, record indexstore.ProjectHealthRecord) error {
	canonical, err := indexstore.CanonicalProjectHealthRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO project_health_updates(repository,generation_id,event_id,project,project_event_id,author,created_at,health,disposition,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET disposition=excluded.disposition,completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Project,
		canonical.ProjectEventID, canonical.Author, canonical.CreatedAt, string(canonical.Health),
		canonical.Disposition, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceProjectHealthProjection(ctx context.Context, record indexstore.ProjectHealthProjectionRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalProjectHealthProjectionRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM project_health_projections WHERE repository=? AND generation_id=? AND project=?`,
		"project health", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Project)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO project_health_projections(repository,generation_id,project,seed,health,current_event_id,frontier_digest,update_count,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,project) DO UPDATE SET seed=excluded.seed,health=excluded.health,current_event_id=excluded.current_event_id,frontier_digest=excluded.frontier_digest,update_count=excluded.update_count,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Project, string(canonical.Seed),
		string(canonical.Health), canonical.CurrentEventID, canonical.FrontierDigest, canonical.UpdateCount,
		canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

// projectRowKey rebuilds a key from row columns. An unrecognized entity type
// needs no separate check: the decoded record must equal this key, and a record
// only ever carries a type its coordinate parsed as.
func projectRowKey(repository, entityType, projectID string) indexstore.ProjectKey {
	return indexstore.ProjectKey{Repository: repository, EntityType: protocol.EntityType(entityType), ID: projectID}
}

func decodeProject(body []byte, key indexstore.ProjectKey, generationID string) (indexstore.ProjectRecord, error) {
	record, err := decodeRecord[indexstore.ProjectRecord](body, "project projection")
	if err != nil {
		return indexstore.ProjectRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.ProjectRecord{}, fmt.Errorf("%w: project identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalProjectRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.ProjectRecord{}, fmt.Errorf("%w: project projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeProjectHealthProjection(body []byte, key indexstore.ProjectHealthKey, generationID string) (indexstore.ProjectHealthProjectionRecord, error) {
	record, err := decodeRecord[indexstore.ProjectHealthProjectionRecord](body, "project health projection")
	if err != nil {
		return indexstore.ProjectHealthProjectionRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.ProjectHealthProjectionRecord{}, fmt.Errorf("%w: project health identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalProjectHealthProjectionRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest {
		return indexstore.ProjectHealthProjectionRecord{}, fmt.Errorf("%w: project health projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
