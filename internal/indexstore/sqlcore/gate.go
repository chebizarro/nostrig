package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) GateState(ctx context.Context, key indexstore.GateKey, generation string) (indexstore.GateStateRecord, bool, error) {
	var raw []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM gate_state_projections WHERE repository=? AND generation_id=? AND source_task_id=? AND gate_id=?`, key.Repository, generation, key.SourceTaskID, key.GateID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.GateStateRecord{}, false, nil
	}
	if err != nil {
		return indexstore.GateStateRecord{}, false, err
	}
	rec, err := decodeRecord[indexstore.GateStateRecord](raw, "gate state projection")
	if err != nil {
		return rec, false, err
	}
	if rec.Key != key || rec.ProjectionGeneration != generation {
		return rec, false, fmt.Errorf("%w: gate projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical := indexstore.CanonicalGateStateRecord(rec)
	if canonical.ProjectionDigest != rec.ProjectionDigest {
		return rec, false, fmt.Errorf("%w: gate projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = rec.RowRevision
	return canonical, true, nil
}

func (w *writeTx) ReplaceGateStateProjection(ctx context.Context, record indexstore.GateStateRecord, expected uint64) (uint64, error) {
	canonical := indexstore.CanonicalGateStateRecord(record)
	var current uint64
	err := w.q.QueryRowContext(ctx, `SELECT row_revision FROM gate_state_projections WHERE repository=? AND generation_id=? AND source_task_id=? AND gate_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.SourceTaskID, canonical.Key.GateID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: gate row revision is %d, expected %d", indexstore.ErrProjectionConflict, current, expected)
	}
	canonical.RowRevision = current + 1
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO gate_state_projections(repository,generation_id,source_task_id,gate_id,run_id,decision,winner_event_id,proof_revision,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,source_task_id,gate_id) DO UPDATE SET run_id=excluded.run_id,decision=excluded.decision,winner_event_id=excluded.winner_event_id,proof_revision=excluded.proof_revision,row_revision=excluded.row_revision,record_json=excluded.record_json`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.SourceTaskID, canonical.Key.GateID, canonical.RunID, canonical.Decision, canonical.WinnerEventID, canonical.ProofRevision, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}
