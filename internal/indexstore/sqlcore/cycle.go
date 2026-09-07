package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Cycle(ctx context.Context, key indexstore.CycleKey, generationID string) (indexstore.CycleRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM cycle_projections WHERE repository=? AND generation_id=? AND scope=? AND cycle_id=?`,
		key.Repository, generationID, key.Scope, key.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.CycleRecord{}, false, nil
	}
	if err != nil {
		return indexstore.CycleRecord{}, false, err
	}
	record, err := decodeCycle(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) CycleRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.CycleRecord, bool, error) {
	var scope, cycleID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT scope,cycle_id,record_json FROM cycle_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&scope, &cycleID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.CycleRecord{}, false, nil
	}
	if err != nil {
		return indexstore.CycleRecord{}, false, err
	}
	record, err := decodeCycle(body, indexstore.CycleKey{Repository: repository, Scope: scope, ID: cycleID}, generationID)
	if err != nil {
		return indexstore.CycleRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.CycleRecord{}, false, fmt.Errorf("%w: cycle revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListCycles(ctx context.Context, generationID string, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error) {
	statement, args := cycleSelector(`SELECT scope,cycle_id,record_json FROM cycle_projections`, generationID, query, true)
	// Scope order is (scope, sequence, coordinate). The sequence is what a
	// reader thinks in, and the coordinate breaks the tie two siblings claiming
	// one number produce, so two readers of one generation see one order.
	statement += ` ORDER BY scope, sequence, coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanCycles(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListCycleRevisions(ctx context.Context, generationID string, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error) {
	statement, args := cycleSelector(`SELECT scope,cycle_id,record_json FROM cycle_revisions`, generationID, query, false)
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanCycles(ctx, generationID, query.Repository, statement, args)
}

// cycleSelector builds the shared WHERE clause. Closed cycles are excluded by
// default because a schedule is about live and upcoming work, and admitted
// explicitly because a closed cycle holds the velocity history.
//
// The closed filter is deliberately not applied to a revision listing: a fold
// must see every retained revision of a scope, including the terminal one, or
// it would decide that a closed cycle's successor is missing its predecessor.
func cycleSelector(prefix, generationID string, query indexstore.CycleQuery, projection bool) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Scope != "" {
		statement += ` AND scope=?`
		args = append(args, query.Scope)
	}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if projection && !query.IncludeClosed {
		statement += ` AND closed=0`
	}
	return statement, args
}

func (r *readTx) scanCycles(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.CycleRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.CycleRecord{}
	for rows.Next() {
		var scope, cycleID string
		var body []byte
		if err := rows.Scan(&scope, &cycleID, &body); err != nil {
			return nil, err
		}
		record, err := decodeCycle(body, indexstore.CycleKey{Repository: repository, Scope: scope, ID: cycleID}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutCycleRevision(ctx context.Context, record indexstore.CycleRecord) error {
	canonical, err := indexstore.CanonicalCycleRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO cycle_revisions(repository,generation_id,event_id,scope,cycle_id,coordinate,action,sequence,predecessor_cycle,predecessor_event_id,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Scope,
		canonical.Key.ID, canonical.Coordinate, string(canonical.Cycle.Action), canonical.Cycle.Sequence,
		canonical.Cycle.PredecessorCycle, canonical.Cycle.PredecessorEventID, canonical.PreviousEventID,
		canonical.Author, canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceCycleProjection(ctx context.Context, record indexstore.CycleRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalCycleRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM cycle_projections WHERE repository=? AND generation_id=? AND scope=? AND cycle_id=?`,
		"cycle", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		canonical.Key.Scope, canonical.Key.ID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	closed := 0
	if canonical.Closed() {
		closed = 1
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO cycle_projections(repository,generation_id,scope,cycle_id,coordinate,team,action,sequence,predecessor_cycle,predecessor_event_id,time_zone,start_date,end_date,cooldown_days,closed,event_id,previous_event_id,author,created_at,completeness,chain_reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,scope,cycle_id) DO UPDATE SET coordinate=excluded.coordinate,team=excluded.team,action=excluded.action,sequence=excluded.sequence,predecessor_cycle=excluded.predecessor_cycle,predecessor_event_id=excluded.predecessor_event_id,time_zone=excluded.time_zone,start_date=excluded.start_date,end_date=excluded.end_date,cooldown_days=excluded.cooldown_days,closed=excluded.closed,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,chain_reason=excluded.chain_reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Scope, canonical.Key.ID,
		canonical.Coordinate, canonical.Cycle.Team, string(canonical.Cycle.Action), canonical.Cycle.Sequence,
		canonical.Cycle.PredecessorCycle, canonical.Cycle.PredecessorEventID, canonical.Cycle.TimeZone,
		canonical.Cycle.StartDate, canonical.Cycle.EndDate, canonical.Cycle.CooldownDays, closed,
		canonical.EventID, canonical.PreviousEventID, canonical.Author, canonical.CreatedAt,
		canonical.Completeness, string(canonical.ChainReason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeCycle(body []byte, key indexstore.CycleKey, generationID string) (indexstore.CycleRecord, error) {
	record, err := decodeRecord[indexstore.CycleRecord](body, "cycle projection")
	if err != nil {
		return indexstore.CycleRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.CycleRecord{}, fmt.Errorf("%w: cycle identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalCycleRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.CycleRecord{}, fmt.Errorf("%w: cycle projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
