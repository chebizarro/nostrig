package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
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
			!equalNullableJSON(canonical.ReplayBasisJSON, record.ReplayBasisJSON) {
			return fmt.Errorf("%w: active task %s/%s projection digest mismatch (snapshot=%t replay=%t frontier=%t conflicts=%t dependencies=%t pending=%t comments=%t comment_revisions=%t query=%t projection=%t checkpoint_json=%t replay_json=%t)",
				indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID,
				canonical.SnapshotDigest == record.SnapshotDigest, canonical.ReplayBasisDigest == record.ReplayBasisDigest,
				canonical.FrontierDigest == record.FrontierDigest, canonical.ConflictsDigest == record.ConflictsDigest,
				canonical.DependenciesDigest == record.DependenciesDigest, canonical.PendingDigest == record.PendingDigest,
				canonical.CommentsDigest == record.CommentsDigest, canonical.CommentRevisionsDigest == record.CommentRevisionsDigest,
				canonical.QueryDigest == record.QueryDigest, canonical.ProjectionRevision == record.ProjectionRevision,
				bytes.Equal(canonical.CheckpointJSON, record.CheckpointJSON), equalNullableJSON(canonical.ReplayBasisJSON, record.ReplayBasisJSON))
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
	if err := validateDisplayAliasReservations(ctx, s.db); err != nil {
		return err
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

func equalNullableJSON(left, right []byte) bool {
	normalize := func(value []byte) []byte {
		value = bytes.TrimSpace(value)
		if len(value) == 0 || bytes.Equal(value, []byte("null")) {
			return nil
		}
		return value
	}
	return bytes.Equal(normalize(left), normalize(right))
}

func validateDisplayAliasReservations(ctx context.Context, db queryer) error {
	rows, err := db.QueryContext(ctx, `SELECT repository,team_id,task_id,parent_task_id,alias,alias_kind,ordinal,allocation_id,request_prefix,preferred_alias,created_at_ns,record_json FROM display_alias_reservations ORDER BY repository,task_id`)
	if err != nil {
		return err
	}
	reservations := make(map[string]indexstore.DisplayAliasReservation)
	for rows.Next() {
		var repository, teamID, taskID, parentID, alias, kind, allocationID, prefix, preferred string
		var ordinal uint64
		var createdAt int64
		var body []byte
		if err := rows.Scan(&repository, &teamID, &taskID, &parentID, &alias, &kind, &ordinal, &allocationID, &prefix, &preferred, &createdAt, &body); err != nil {
			rows.Close()
			return err
		}
		record, err := decodeRecord[indexstore.DisplayAliasReservation](body, "display alias reservation")
		if err != nil {
			rows.Close()
			return err
		}
		if record.Repository != repository || record.TeamID != teamID || record.TaskID != taskID || record.ParentTaskID != parentID ||
			record.Alias != alias || string(record.Kind) != kind || record.Ordinal != ordinal || record.AllocationID != allocationID ||
			record.RequestPrefix != prefix || record.PreferredAlias != preferred || record.CreatedAt.UnixNano() != createdAt ||
			record.Kind != indexstore.DisplayAliasFinal || allocationID == "" {
			rows.Close()
			return fmt.Errorf("%w: display alias reservation %s/%s row disagrees with record", indexstore.ErrIntegrityViolation, repository, taskID)
		}
		parsed, err := nip34.ParseDisplayAlias(alias)
		if err != nil || parentID == "" && (ordinal != 0 || len(parsed.Ordinals) != 0) || parentID != "" && (ordinal == 0 || len(parsed.Ordinals) == 0 || parsed.Ordinals[len(parsed.Ordinals)-1] != ordinal) {
			rows.Close()
			return fmt.Errorf("%w: invalid display alias reservation %s/%s", indexstore.ErrIntegrityViolation, repository, taskID)
		}
		reservations[repository+"\x00"+taskID] = record
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, record := range reservations {
		if record.ParentTaskID == "" {
			continue
		}
		parent, ok := reservations[record.Repository+"\x00"+record.ParentTaskID]
		parsed, _ := nip34.ParseDisplayAlias(record.Alias)
		if !ok || parsed.Parent() != parent.Alias {
			return fmt.Errorf("%w: display alias %s does not extend parent task %s", indexstore.ErrIntegrityViolation, record.Alias, record.ParentTaskID)
		}
	}
	var mismatches int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM display_alias_reservations r JOIN display_alias_counters c ON c.repository=r.repository AND c.parent_task_id=r.parent_task_id WHERE r.parent_task_id!='' AND r.ordinal>=c.next_ordinal) +
		(SELECT count(*) FROM task_projections p JOIN active_generations a ON a.repository=p.repository AND a.generation_id=p.generation_id WHERE p.display_alias!='' AND NOT EXISTS (SELECT 1 FROM display_alias_reservations r WHERE r.repository=p.repository AND r.task_id=p.task_id AND r.alias=p.display_alias))`).Scan(&mismatches); err != nil {
		return err
	}
	if mismatches != 0 {
		return fmt.Errorf("%w: display alias reservation, counter, or active projection mismatch", indexstore.ErrIntegrityViolation)
	}
	return nil
}
