package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Formula(ctx context.Context, key indexstore.FormulaKey, generationID string) (indexstore.FormulaRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM formula_projections WHERE repository=? AND generation_id=? AND formula_id=?`, key.Repository, generationID, key.FormulaID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.FormulaRecord{}, false, nil
	}
	if err != nil {
		return indexstore.FormulaRecord{}, false, err
	}
	record, err := decodeRecord[indexstore.FormulaRecord](body, "formula projection")
	if err != nil {
		return indexstore.FormulaRecord{}, false, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.FormulaRecord{}, false, fmt.Errorf("%w: formula projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalFormulaRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.FormulaRecord{}, false, fmt.Errorf("%w: formula projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, true, nil
}

func (r *readTx) ListFormulas(ctx context.Context, generationID string, query indexstore.FormulaQuery) (indexstore.FormulaPage, error) {
	statement := `SELECT formula_id,record_json FROM formula_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.FormulaID != "" {
		statement += ` AND formula_id=?`
		args = append(args, query.FormulaID)
	}
	if query.Category != "" {
		statement += ` AND category=?`
		args = append(args, query.Category)
	}
	statement += ` ORDER BY formula_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return indexstore.FormulaPage{}, err
	}
	defer rows.Close()
	page := indexstore.FormulaPage{Formulas: []indexstore.FormulaRecord{}}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return page, err
		}
		rec, err := decodeRecord[indexstore.FormulaRecord](raw, "formula projection")
		if err != nil {
			return page, err
		}
		canonical, err := indexstore.CanonicalFormulaRecord(rec)
		if err != nil || canonical.Key != (indexstore.FormulaKey{Repository: query.Repository, FormulaID: id}) || canonical.ProjectionGeneration != generationID || canonical.ProjectionDigest != rec.ProjectionDigest {
			return page, fmt.Errorf("%w: formula projection is not canonical", indexstore.ErrIntegrityViolation)
		}
		canonical.RowRevision = rec.RowRevision
		page.Formulas = append(page.Formulas, canonical)
	}
	return page, rows.Err()
}

func (w *writeTx) ReplaceFormulaProjection(ctx context.Context, record indexstore.FormulaRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalFormulaRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	var current uint64
	err = w.q.QueryRowContext(ctx, `SELECT row_revision FROM formula_projections WHERE repository=? AND generation_id=? AND formula_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.FormulaID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: formula row revision is %d, expected %d", indexstore.ErrProjectionConflict, current, expected)
	}
	canonical.RowRevision = current + 1
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO formula_projections(repository,generation_id,formula_id,category,event_id,created_at,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,formula_id) DO UPDATE SET category=excluded.category,event_id=excluded.event_id,created_at=excluded.created_at,row_revision=excluded.row_revision,record_json=excluded.record_json`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.FormulaID, canonical.Formula.Category, canonical.EventID, canonical.CreatedAt, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}
