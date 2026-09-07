package sqlcore

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// replaceTaskQueryProjection refreshes all disposable predicate/search state for
// one already-canonical task. Callers run it in the same transaction as the
// main task projection replacement or migration backfill.
func replaceTaskQueryProjection(ctx context.Context, q queryer, record indexstore.TaskRecord, ftsAvailable bool) error {
	return replaceTaskQueryProjectionColumns(ctx, q, record, ftsAvailable, true, true)
}

// replaceTaskQueryProjectionV5 exists only so migration 0005 can still be
// applied before migration 0006 adds the duplicate_of column.
func replaceTaskQueryProjectionV5(ctx context.Context, q queryer, record indexstore.TaskRecord, ftsAvailable bool) error {
	return replaceTaskQueryProjectionColumns(ctx, q, record, ftsAvailable, false, false)
}

// replaceTaskQueryProjectionV6 is used while migration 0006 is applied before
// migration 0007 creates the display-alias columns and tables.
func replaceTaskQueryProjectionV6(ctx context.Context, q queryer, record indexstore.TaskRecord, ftsAvailable bool) error {
	return replaceTaskQueryProjectionColumns(ctx, q, record, ftsAvailable, true, false)
}

func replaceTaskQueryProjectionColumns(ctx context.Context, q queryer, record indexstore.TaskRecord, ftsAvailable, includeDuplicate, includeHierarchy bool) error {
	document, documentJSON, digest, err := indexstore.CanonicalTaskQueryDocument(record)
	if err != nil {
		return err
	}
	if digest != record.QueryDigest {
		return fmt.Errorf("%w: task query digest disagrees with canonical projection", indexstore.ErrIntegrityViolation)
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	var result sql.Result
	if includeHierarchy {
		result, err = q.ExecContext(ctx, `UPDATE task_projections SET
			title=?, status=?, status_category=?, assignee=?, priority=?, issue_type=?, parent_id=?, display_alias=?, queue=?, duplicate_of=?,
			created_at=?, updated_at=?, due_at=?, deleted=?, query_digest=?, record_json=?
			WHERE repository=? AND generation_id=? AND task_id=?`,
			document.Title, document.Status, document.StatusCategory, document.Assignee, nullableInt32(document.Priority),
			document.IssueType, document.ParentID, document.DisplayAlias, document.Queue, document.DuplicateOf,
			nullableInt64(document.CreatedAt), nullableInt64(document.UpdatedAt), nullableInt64(document.DueAt), document.Deleted, digest, body,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID)
	} else if includeDuplicate {
		result, err = q.ExecContext(ctx, `UPDATE task_projections SET
			title=?, status=?, status_category=?, assignee=?, priority=?, issue_type=?, parent_id=?, queue=?, duplicate_of=?,
			created_at=?, updated_at=?, due_at=?, deleted=?, query_digest=?, record_json=?
			WHERE repository=? AND generation_id=? AND task_id=?`,
			document.Title, document.Status, document.StatusCategory, document.Assignee, nullableInt32(document.Priority),
			document.IssueType, document.ParentID, document.Queue, document.DuplicateOf, nullableInt64(document.CreatedAt), nullableInt64(document.UpdatedAt),
			nullableInt64(document.DueAt), document.Deleted, digest, body,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID)
	} else {
		result, err = q.ExecContext(ctx, `UPDATE task_projections SET
			title=?, status=?, status_category=?, assignee=?, priority=?, issue_type=?, parent_id=?, queue=?,
			created_at=?, updated_at=?, due_at=?, deleted=?, query_digest=?, record_json=?
			WHERE repository=? AND generation_id=? AND task_id=?`,
			document.Title, document.Status, document.StatusCategory, document.Assignee, nullableInt32(document.Priority),
			document.IssueType, document.ParentID, document.Queue, nullableInt64(document.CreatedAt), nullableInt64(document.UpdatedAt),
			nullableInt64(document.DueAt), document.Deleted, digest, body,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID)
	}
	if err != nil {
		return mapSQLError(err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("%w: task projection missing during query refresh", indexstore.ErrIntegrityViolation)
	}
	if includeHierarchy {
		if _, err := q.ExecContext(ctx, `DELETE FROM task_projection_aliases WHERE repository=? AND generation_id=? AND task_id=?`,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID); err != nil {
			return mapSQLError(err)
		}
		for _, alias := range document.Aliases {
			if _, err := q.ExecContext(ctx, `INSERT INTO task_projection_aliases(repository, generation_id, task_id, alias, is_display) VALUES (?, ?, ?, ?, ?)`,
				record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, alias, alias == document.DisplayAlias); err != nil {
				return mapSQLError(err)
			}
		}
		if err := synchronizeProjectedDisplayAliases(ctx, q, record.Key.Repository, record.ProjectionGeneration); err != nil {
			return err
		}
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM task_projection_labels WHERE repository=? AND generation_id=? AND task_id=?`,
		record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID); err != nil {
		return mapSQLError(err)
	}
	for _, label := range document.Labels {
		if _, err := q.ExecContext(ctx, `INSERT INTO task_projection_labels(repository, generation_id, task_id, label) VALUES (?, ?, ?, ?)`,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, label); err != nil {
			return mapSQLError(err)
		}
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO task_search_documents(
		repository, generation_id, task_id, document_json, hashed_tokens, query_digest
	) VALUES (?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, generation_id, task_id) DO UPDATE SET
		document_json=excluded.document_json, hashed_tokens=excluded.hashed_tokens, query_digest=excluded.query_digest`,
		record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, documentJSON,
		document.Search.HashedStream, digest); err != nil {
		return mapSQLError(err)
	}
	if ftsAvailable {
		if _, err := q.ExecContext(ctx, `DELETE FROM task_search_fts WHERE repository=? AND generation_id=? AND task_id=?`,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO task_search_fts(repository, generation_id, task_id, hashed_tokens) VALUES (?, ?, ?, ?)`,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID,
			strings.Join(document.Search.HashedTerms, " ")); err != nil {
			return err
		}
	}
	return nil
}

func validateTaskQueryProjection(ctx context.Context, q queryer, record indexstore.TaskRecord, ftsAvailable bool) error {
	document, documentJSON, digest, err := indexstore.CanonicalTaskQueryDocument(record)
	if err != nil {
		return err
	}
	var title, status, category, assignee, issueType, parentID, displayAlias, queue, duplicateOf, storedDigest string
	var priority, createdAt, updatedAt, dueAt sql.NullInt64
	var deleted bool
	if err := q.QueryRowContext(ctx, `SELECT title, status, status_category, assignee, priority, issue_type, parent_id, display_alias, queue, duplicate_of,
		created_at, updated_at, due_at, deleted, query_digest FROM task_projections
		WHERE repository=? AND generation_id=? AND task_id=?`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID).
		Scan(&title, &status, &category, &assignee, &priority, &issueType, &parentID, &displayAlias, &queue, &duplicateOf, &createdAt, &updatedAt, &dueAt, &deleted, &storedDigest); err != nil {
		return err
	}
	if title != document.Title || status != document.Status || category != string(document.StatusCategory) || assignee != document.Assignee ||
		!equalNullableInt32(priority, document.Priority) || issueType != document.IssueType || parentID != document.ParentID || displayAlias != document.DisplayAlias || queue != document.Queue || duplicateOf != document.DuplicateOf ||
		!equalNullableInt64(createdAt, document.CreatedAt) || !equalNullableInt64(updatedAt, document.UpdatedAt) || !equalNullableInt64(dueAt, document.DueAt) ||
		deleted != document.Deleted || storedDigest != digest || record.QueryDigest != digest {
		return fmt.Errorf("%w: flattened task query columns disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	rows, err := q.QueryContext(ctx, `SELECT alias, is_display FROM task_projection_aliases WHERE repository=? AND generation_id=? AND task_id=? ORDER BY alias`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID)
	if err != nil {
		return err
	}
	aliases := make([]string, 0)
	for rows.Next() {
		var alias string
		var isDisplay bool
		if err := rows.Scan(&alias, &isDisplay); err != nil {
			rows.Close()
			return err
		}
		if isDisplay != (alias == document.DisplayAlias) {
			rows.Close()
			return fmt.Errorf("%w: task alias display marker disagrees for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(aliases) != len(document.Aliases) {
		return fmt.Errorf("%w: task alias rows disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	for i := range aliases {
		if aliases[i] != document.Aliases[i] {
			return fmt.Errorf("%w: task alias rows disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
	}
	rows, err = q.QueryContext(ctx, `SELECT label FROM task_projection_labels WHERE repository=? AND generation_id=? AND task_id=? ORDER BY label`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID)
	if err != nil {
		return err
	}
	labels := make([]string, 0)
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			rows.Close()
			return err
		}
		labels = append(labels, label)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(labels) != len(document.Labels) {
		return fmt.Errorf("%w: task label rows disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	for i := range labels {
		if labels[i] != document.Labels[i] {
			return fmt.Errorf("%w: task label rows disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
	}
	var storedJSON []byte
	var hashedTokens, searchDigest string
	if err := q.QueryRowContext(ctx, `SELECT document_json, hashed_tokens, query_digest FROM task_search_documents
		WHERE repository=? AND generation_id=? AND task_id=?`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID).Scan(&storedJSON, &hashedTokens, &searchDigest); err != nil {
		return err
	}
	canonicalStored, err := indexstore.CanonicalJSON(storedJSON)
	if err != nil || !bytes.Equal(canonicalStored, documentJSON) || hashedTokens != document.Search.HashedStream || searchDigest != digest {
		return fmt.Errorf("%w: task search document disagrees for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	if ftsAvailable {
		var ftsTokens string
		if err := q.QueryRowContext(ctx, `SELECT hashed_tokens FROM task_search_fts WHERE repository=? AND generation_id=? AND task_id=?`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID).Scan(&ftsTokens); err != nil {
			return err
		}
		if ftsTokens != strings.Join(document.Search.HashedTerms, " ") {
			return fmt.Errorf("%w: FTS document disagrees for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
	}
	return nil
}

func equalNullableInt32(stored sql.NullInt64, value *int32) bool {
	if value == nil {
		return !stored.Valid
	}
	return stored.Valid && stored.Int64 == int64(*value)
}
func equalNullableInt64(stored sql.NullInt64, value *int64) bool {
	if value == nil {
		return !stored.Valid
	}
	return stored.Valid && stored.Int64 == *value
}

func nullableInt32(value *int32) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
