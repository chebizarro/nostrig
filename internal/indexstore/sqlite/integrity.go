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
	active := make([]indexstore.TaskRecord, 0)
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
			canonical.CommentsDigest != record.CommentsDigest ||
			canonical.CommentRevisionsDigest != record.CommentRevisionsDigest ||
			canonical.QueryDigest != record.QueryDigest ||
			canonical.ProjectionRevision != record.ProjectionRevision ||
			!bytes.Equal(canonical.CheckpointJSON, record.CheckpointJSON) ||
			!bytes.Equal(canonical.ReplayBasisJSON, record.ReplayBasisJSON) {
			return fmt.Errorf("%w: active task %s/%s projection digest mismatch", indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID)
		}
		active = append(active, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, record := range active {
		if err := validateTaskQueryProjection(ctx, s.db, record, s.ftsAvailable); err != nil {
			return err
		}
		var projections []indexstore.CommentProjection
		if err := s.View(ctx, func(tx indexstore.ReadTx) error {
			var err error
			projections, err = tx.ListComments(ctx, record.Key, record.ProjectionGeneration, indexstore.CommentQuery{IncludeDeleted: true})
			return err
		}); err != nil {
			return err
		}
		children := indexstore.TaskRecord{Key: record.Key}
		for _, projection := range projections {
			children.Comments = append(children.Comments, projection.Current)
			children.CommentRevisions = append(children.CommentRevisions, projection.Revisions...)
		}
		canonicalChildren, err := indexstore.CanonicalTaskRecord(children)
		if err != nil {
			return fmt.Errorf("%w: canonicalize comment children: %v", indexstore.ErrIntegrityViolation, err)
		}
		if canonicalChildren.CommentsDigest != record.CommentsDigest || canonicalChildren.CommentRevisionsDigest != record.CommentRevisionsDigest {
			return fmt.Errorf("%w: active task %s/%s comment child rows mismatch", indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID)
		}
	}
	if s.ftsAvailable {
		var mismatches int
		if err := s.db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM task_search_documents d WHERE NOT EXISTS (
				SELECT 1 FROM task_search_fts f WHERE f.repository=d.repository AND f.generation_id=d.generation_id AND f.task_id=d.task_id
			)) +
			(SELECT count(*) FROM task_search_fts f WHERE NOT EXISTS (
				SELECT 1 FROM task_search_documents d WHERE d.repository=f.repository AND d.generation_id=f.generation_id AND d.task_id=f.task_id
			)) +
			(SELECT count(*) FROM (
				SELECT repository,generation_id,task_id FROM task_search_fts
				GROUP BY repository,generation_id,task_id HAVING count(*) != 1
			))`).Scan(&mismatches); err != nil {
			return err
		}
		if mismatches != 0 {
			return fmt.Errorf("%w: FTS and ordinary search document identities disagree", indexstore.ErrIntegrityViolation)
		}
	}
	return nil
}
