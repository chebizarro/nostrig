package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func decodeMoleculeRecord(raw []byte, key indexstore.MoleculeRunKey, generation string) (indexstore.MoleculeRunRecord, error) {
	rec, err := decodeRecord[indexstore.MoleculeRunRecord](raw, "molecule run projection")
	if err != nil {
		return rec, err
	}
	if rec.Key != key || rec.ProjectionGeneration != generation {
		return rec, fmt.Errorf("%w: molecule projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalMoleculeRunRecord(rec)
	if err != nil || canonical.ProjectionDigest != rec.ProjectionDigest {
		return rec, fmt.Errorf("%w: molecule projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = rec.RowRevision
	return canonical, nil
}

func (r *readTx) MoleculeRun(ctx context.Context, key indexstore.MoleculeRunKey, generation string) (indexstore.MoleculeRunRecord, bool, error) {
	var raw []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM molecule_run_projections WHERE repository=? AND generation_id=? AND run_id=?`, key.Repository, generation, key.RunID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.MoleculeRunRecord{}, false, nil
	}
	if err != nil {
		return indexstore.MoleculeRunRecord{}, false, err
	}
	rec, err := decodeMoleculeRecord(raw, key, generation)
	return rec, err == nil, err
}

func (r *readTx) ListMoleculeRuns(ctx context.Context, generation string, query indexstore.MoleculeRunQuery) (indexstore.MoleculeRunPage, error) {
	statement := `SELECT run_id,record_json FROM molecule_run_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generation}
	for _, f := range []struct {
		column string
		value  any
		set    bool
	}{{"run_id", query.RunID, query.RunID != ""}, {"instance_key", query.InstanceKey, query.InstanceKey != ""}, {"formula_id", query.FormulaID, query.FormulaID != ""}, {"category", query.Category, query.Category != ""}, {"mode", query.Mode, query.Mode != ""}, {"lifecycle", query.Lifecycle, query.Lifecycle != ""}} {
		if f.set {
			statement += ` AND ` + f.column + `=?`
			args = append(args, f.value)
		}
	}
	statement += ` ORDER BY run_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return indexstore.MoleculeRunPage{}, err
	}
	defer rows.Close()
	page := indexstore.MoleculeRunPage{Runs: []indexstore.MoleculeRunRecord{}}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return page, err
		}
		rec, err := decodeMoleculeRecord(raw, indexstore.MoleculeRunKey{Repository: query.Repository, RunID: id}, generation)
		if err != nil {
			return page, err
		}
		page.Runs = append(page.Runs, rec)
	}
	return page, rows.Err()
}

func (r *readTx) ListExpiredWisps(ctx context.Context, repository, generation string, at time.Time) ([]indexstore.MoleculeRunRecord, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT run_id,record_json FROM molecule_run_projections WHERE repository=? AND generation_id=? AND mode=? AND lifecycle NOT IN (?,?) AND expires_at IS NOT NULL AND expires_at<=? ORDER BY expires_at,run_id`, repository, generation, protocol.MoleculeModeWisp, protocol.MoleculeLifecycleBurning, protocol.MoleculeLifecycleBurned, at.UTC().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []indexstore.MoleculeRunRecord{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		rec, err := decodeMoleculeRecord(raw, indexstore.MoleculeRunKey{Repository: repository, RunID: id}, generation)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (w *writeTx) ReplaceMoleculeRunProjection(ctx context.Context, record indexstore.MoleculeRunRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalMoleculeRunRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	var current uint64
	err = w.q.QueryRowContext(ctx, `SELECT row_revision FROM molecule_run_projections WHERE repository=? AND generation_id=? AND run_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.RunID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: molecule row revision is %d, expected %d", indexstore.ErrProjectionConflict, current, expected)
	}
	canonical.RowRevision = current + 1
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO molecule_run_projections(repository,generation_id,run_id,instance_key,formula_id,category,mode,lifecycle,expires_at,lifecycle_revision,event_id,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,run_id) DO UPDATE SET instance_key=excluded.instance_key,formula_id=excluded.formula_id,category=excluded.category,mode=excluded.mode,lifecycle=excluded.lifecycle,expires_at=excluded.expires_at,lifecycle_revision=excluded.lifecycle_revision,event_id=excluded.event_id,row_revision=excluded.row_revision,record_json=excluded.record_json`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.RunID, canonical.Run.InstanceKey, canonical.Run.FormulaID, canonical.Run.Category, canonical.Run.Mode, canonical.Run.Lifecycle, canonical.Run.ExpiresAt, canonical.Run.LifecycleRevision, canonical.EventID, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}
