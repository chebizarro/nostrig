package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Policy(ctx context.Context, repository, generation string) (indexstore.PolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM policy_projections WHERE repository=? AND generation_id=?`, repository, generation).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.PolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.PolicyRecord{}, false, err
	}
	record, err := decodePolicy(body, repository, generation)
	return record, err == nil, err
}

func (r *readTx) PolicyRevision(ctx context.Context, repository, generation, eventID string) (indexstore.PolicyRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM policy_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generation, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.PolicyRecord{}, false, nil
	}
	if err != nil {
		return indexstore.PolicyRecord{}, false, err
	}
	record, err := decodePolicy(body, repository, generation)
	if err == nil && record.EventID != eventID {
		err = fmt.Errorf("%w: repository policy event identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return record, err == nil, err
}

func (r *readTx) ListPolicyRevisions(ctx context.Context, generation string, query indexstore.PolicyQuery) ([]indexstore.PolicyRecord, error) {
	statement := `SELECT record_json FROM policy_revisions WHERE repository=? AND generation_id=?`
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
	out := []indexstore.PolicyRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodePolicy(body, query.Repository, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (r *readTx) PolicyRevisionFloor(ctx context.Context, repository string) (indexstore.PolicyRevisionFloorRecord, bool, error) {
	var createdAt int64
	var eventID string
	err := r.q.QueryRowContext(ctx, `SELECT created_at,event_id FROM policy_revision_floors WHERE repository=?`, repository).Scan(&createdAt, &eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.PolicyRevisionFloorRecord{}, false, nil
	}
	if err != nil {
		return indexstore.PolicyRevisionFloorRecord{}, false, err
	}
	return indexstore.PolicyRevisionFloorRecord{Repository: repository, CreatedAt: createdAt, EventID: eventID}, true, nil
}

func (w *writeTx) PutPolicyRevision(ctx context.Context, input indexstore.PolicyRecord) error {
	record, err := indexstore.CanonicalPolicyRecord(input)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO policy_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, body)
	return mapSQLError(err)
}

func (w *writeTx) ReplacePolicyProjection(ctx context.Context, input indexstore.PolicyRecord, expected uint64) (uint64, error) {
	record, err := indexstore.CanonicalPolicyRecord(input)
	if err != nil {
		return 0, err
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM policy_projections WHERE repository=? AND generation_id=?`, "repository policy", expected, record.Repository, record.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	record.RowRevision = revision
	body, err := marshalRecord(record)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO policy_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, record.Repository, record.ProjectionGeneration, record.EventID, record.Author, record.CreatedAt, record.Completeness, revision, body)
	return revision, mapSQLError(err)
}

func (w *writeTx) AdvancePolicyRevisionFloor(ctx context.Context, candidate indexstore.PolicyRevisionFloorRecord) (indexstore.PolicyRevisionFloorRecord, error) {
	if candidate.Repository == "" || !lowerHexFloorEventID(candidate.EventID) {
		return indexstore.PolicyRevisionFloorRecord{}, fmt.Errorf("policy revision floor requires a repository and lowercase hex event id")
	}
	current, found, err := (&readTx{q: w.q, d: w.d}).PolicyRevisionFloor(ctx, candidate.Repository)
	if err != nil {
		return indexstore.PolicyRevisionFloorRecord{}, err
	}
	if found && floorAtOrAbove(current, candidate) {
		return current, nil
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO policy_revision_floors(repository,created_at,event_id) VALUES(?,?,?) ON CONFLICT(repository) DO UPDATE SET created_at=excluded.created_at,event_id=excluded.event_id`, candidate.Repository, candidate.CreatedAt, candidate.EventID)
	if err != nil {
		return indexstore.PolicyRevisionFloorRecord{}, mapSQLError(err)
	}
	return candidate, nil
}

// floorAtOrAbove reports whether the persisted floor is already at or above the
// advancing candidate, in which case the floor is held rather than lowered. The
// ordering is the NIP-01 replaceable rule (lowest event id wins on an equal
// created_at), derived from the shared indexstore.ReplaceableEntityWins so the
// durable floor tracks the same revision the live fold and rebuild select as the
// winner. The old highest-id ">=" ratchet stored the same-second loser and could
// later let a rebuild regress the projection to it. current is at or above
// candidate exactly when candidate does not supersede current.
func floorAtOrAbove(current, candidate indexstore.PolicyRevisionFloorRecord) bool {
	return !indexstore.ReplaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID)
}

func lowerHexFloorEventID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func decodePolicy(body []byte, repository, generation string) (indexstore.PolicyRecord, error) {
	record, err := decodeRecord[indexstore.PolicyRecord](body, "repository policy")
	if err != nil {
		return record, err
	}
	if record.Repository != repository || record.ProjectionGeneration != generation {
		return record, fmt.Errorf("%w: repository policy row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalPolicyRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return record, fmt.Errorf("%w: repository policy row is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
