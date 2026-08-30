package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// CheckIntegrity runs SQLite integrity/FK checks and validates active projection digests.
func (s *Store) CheckIntegrity(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	if rows.Next() {
		var table, parent string
		var rowID, foreignKey any
		_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
		rows.Close()
		return fmt.Errorf("%w: foreign key check failed for table %s parent %s", indexstore.ErrIntegrityViolation, table, parent)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = s.db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			return err
		}
		if !strings.EqualFold(result, "ok") {
			rows.Close()
			return fmt.Errorf("%w: sqlite integrity_check: %s", indexstore.ErrIntegrityViolation, result)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = s.db.QueryContext(ctx, `SELECT p.record_json
		FROM task_projections p
		JOIN active_generations a
		  ON a.repository=p.repository AND a.generation_id=p.generation_id
		ORDER BY p.repository, p.task_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return err
		}
		record, err := decodeRecord[indexstore.TaskRecord](body, "active task projection")
		if err != nil {
			return err
		}
		canonical, err := indexstore.CanonicalTaskRecord(record)
		if err != nil {
			return fmt.Errorf("%w: canonicalize active task %s/%s: %v", indexstore.ErrCorruptCanonicalJSON, record.Key.Repository, record.Key.TaskID, err)
		}
		if canonical.SnapshotDigest != record.SnapshotDigest ||
			canonical.ReplayBasisDigest != record.ReplayBasisDigest ||
			canonical.FrontierDigest != record.FrontierDigest ||
			canonical.ConflictsDigest != record.ConflictsDigest ||
			canonical.DependenciesDigest != record.DependenciesDigest ||
			canonical.PendingDigest != record.PendingDigest ||
			canonical.ProjectionRevision != record.ProjectionRevision ||
			!bytes.Equal(canonical.CheckpointJSON, record.CheckpointJSON) ||
			!bytes.Equal(canonical.ReplayBasisJSON, record.ReplayBasisJSON) {
			return fmt.Errorf("%w: active task %s/%s projection digest mismatch", indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID)
		}
	}
	return rows.Err()
}
