package sqlcore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (r *readTx) Memory(ctx context.Context, key indexstore.MemoryKey, generationID string) (indexstore.MemoryRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM memory_projections WHERE repository=? AND generation_id=? AND memory_id=?`, key.Repository, generationID, key.MemoryID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.MemoryRecord{}, false, nil
	}
	if err != nil {
		return indexstore.MemoryRecord{}, false, err
	}
	record, err := decodeMemoryRecord(body, key, generationID)
	if err == nil {
		err = verifyMemoryStorage(ctx, r.q, record)
	}
	return record, err == nil, err
}

func decodeMemoryRecord(body []byte, key indexstore.MemoryKey, generationID string) (indexstore.MemoryRecord, error) {
	record, err := decodeRecord[indexstore.MemoryRecord](body, "memory projection")
	if err != nil {
		return indexstore.MemoryRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.MemoryRecord{}, fmt.Errorf("%w: memory projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalMemoryRecord(record)
	if err != nil {
		return indexstore.MemoryRecord{}, fmt.Errorf("%w: canonicalize memory projection: %v", indexstore.ErrIntegrityViolation, err)
	}
	if canonical.SnapshotDigest != record.SnapshotDigest || canonical.ReplayBasisDigest != record.ReplayBasisDigest ||
		canonical.FrontierDigest != record.FrontierDigest || canonical.PendingDigest != record.PendingDigest ||
		canonical.ProjectionDigest != record.ProjectionDigest {
		return indexstore.MemoryRecord{}, fmt.Errorf("%w: memory projection digests disagree", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func (r *readTx) ListMemories(ctx context.Context, generationID string, query indexstore.MemoryQuery) ([]indexstore.MemoryRecord, error) {
	statement := `SELECT p.memory_id, p.record_json FROM memory_projections p WHERE p.repository=? AND p.generation_id=?`
	args := []any{query.Repository, generationID}
	appendIn := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		statement += ` AND ` + column + ` IN (` + strings.TrimRight(strings.Repeat("?,", len(values)), ",") + `)`
		for _, value := range values {
			args = append(args, value)
		}
	}
	appendIn("p.memory_id", indexstore.SortedUniqueStrings(query.MemoryIDs))
	if query.Key != "" {
		statement += ` AND p.memory_key=?`
		args = append(args, query.Key)
	}
	scopeValues := make([]string, len(query.Scopes))
	for index, scope := range query.Scopes {
		scopeValues[index] = string(scope)
	}
	appendIn("p.scope", indexstore.SortedUniqueStrings(scopeValues))
	if query.ScopeRef != "" {
		statement += ` AND p.scope_ref=?`
		args = append(args, query.ScopeRef)
	}
	if query.Owner != "" {
		statement += ` AND p.owner=?`
		args = append(args, query.Owner)
	}
	if !query.IncludeDeleted {
		statement += ` AND p.deleted=0`
	}
	search := strings.ToLower(strings.TrimSpace(query.Search))
	if search != "" {
		statement += ` AND instr(p.normalized_search_text, ?) > 0`
		args = append(args, search)
	}
	for _, tag := range indexstore.SortedUniqueStrings(query.Tags) {
		statement += ` AND EXISTS (SELECT 1 FROM memory_tags mt WHERE mt.repository=p.repository AND mt.generation_id=p.generation_id AND mt.memory_id=p.memory_id AND mt.tag=?)`
		args = append(args, tag)
	}
	statement += ` ORDER BY p.memory_key, p.memory_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := makeSet(query.MemoryIDs)
	tags := makeSet(query.Tags)
	scopes := make(map[string]struct{}, len(query.Scopes))
	for _, scope := range query.Scopes {
		scopes[string(scope)] = struct{}{}
	}
	result := []indexstore.MemoryRecord{}
	for rows.Next() {
		var memoryID string
		var body []byte
		if err := rows.Scan(&memoryID, &body); err != nil {
			return nil, err
		}
		record, err := decodeMemoryRecord(body, indexstore.MemoryKey{Repository: query.Repository, MemoryID: memoryID}, generationID)
		if err != nil {
			return nil, err
		}
		if len(ids) != 0 {
			if _, ok := ids[memoryID]; !ok {
				continue
			}
		}
		if query.Key != "" && record.Snapshot.Key != query.Key {
			continue
		}
		if len(scopes) != 0 {
			if _, ok := scopes[string(record.Snapshot.Scope)]; !ok {
				continue
			}
		}
		if query.ScopeRef != "" && record.Snapshot.ScopeRef != query.ScopeRef {
			continue
		}
		if query.Owner != "" && record.Snapshot.Owner != query.Owner {
			continue
		}
		if record.Snapshot.Deleted && !query.IncludeDeleted {
			continue
		}
		if search != "" && !strings.Contains(record.NormalizedSearchText, search) {
			continue
		}
		if !containsAll(record.Snapshot.Tags, tags) {
			continue
		}
		result = append(result, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, record := range result {
		if err := verifyMemoryStorage(ctx, r.q, record); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func verifyMemoryStorage(ctx context.Context, q queryer, record indexstore.MemoryRecord) error {
	var memoryKey, scope, scopeRef, owner, title, body, winner, sensitivity string
	var createdAt, updatedAt int64
	var deleted, missing bool
	var expires sql.NullInt64
	var snapshotDigest, replayDigest, frontierDigest, pendingDigest, completeness, normalized, projectionDigest string
	var rowRevision uint64
	err := q.QueryRowContext(ctx, `SELECT memory_key,scope,scope_ref,owner,title,body,created_at,updated_at,winner_event_id,deleted,expires_at,sensitivity,snapshot_digest,replay_basis_digest,frontier_digest,pending_digest,state_completeness,missing_seed_provenance,normalized_search_text,projection_digest,row_revision FROM memory_projections WHERE repository=? AND generation_id=? AND memory_id=?`, record.Key.Repository, record.ProjectionGeneration, record.Key.MemoryID).Scan(&memoryKey, &scope, &scopeRef, &owner, &title, &body, &createdAt, &updatedAt, &winner, &deleted, &expires, &sensitivity, &snapshotDigest, &replayDigest, &frontierDigest, &pendingDigest, &completeness, &missing, &normalized, &projectionDigest, &rowRevision)
	if err != nil {
		return err
	}
	expiresValue := int64(0)
	if record.Snapshot.ExpiresAt != nil {
		expiresValue = *record.Snapshot.ExpiresAt
	}
	if memoryKey != record.Snapshot.Key || scope != string(record.Snapshot.Scope) || scopeRef != record.Snapshot.ScopeRef || owner != record.Snapshot.Owner || title != record.Snapshot.Title || body != record.Snapshot.Body || createdAt != record.Snapshot.CreatedAt || updatedAt != record.Snapshot.UpdatedAt || winner != record.Snapshot.WinnerEventID || deleted != record.Snapshot.Deleted || expires.Valid != (record.Snapshot.ExpiresAt != nil) || expires.Valid && expires.Int64 != expiresValue || sensitivity != string(record.Snapshot.Sensitivity) || snapshotDigest != record.SnapshotDigest || replayDigest != record.ReplayBasisDigest || frontierDigest != record.FrontierDigest || pendingDigest != record.PendingDigest || completeness != string(record.Completeness) || missing != record.MissingSeedProvenance || normalized != record.NormalizedSearchText || projectionDigest != record.ProjectionDigest || rowRevision != record.RowRevision {
		return fmt.Errorf("%w: flattened memory columns disagree with canonical record", indexstore.ErrIntegrityViolation)
	}
	readStrings := func(statement string) ([]string, error) {
		rows, err := q.QueryContext(ctx, statement, record.Key.Repository, record.ProjectionGeneration, record.Key.MemoryID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		values := []string{}
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		return values, rows.Err()
	}
	tags, err := readStrings(`SELECT tag FROM memory_tags WHERE repository=? AND generation_id=? AND memory_id=? ORDER BY tag`)
	if err != nil {
		return err
	}
	frontier, err := readStrings(`SELECT event_id FROM memory_projection_frontier WHERE repository=? AND generation_id=? AND memory_id=? ORDER BY event_id`)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(tags, record.Snapshot.Tags) || !reflect.DeepEqual(frontier, record.Frontier) {
		return fmt.Errorf("%w: memory child indexes disagree with canonical record", indexstore.ErrIntegrityViolation)
	}
	rows, err := q.QueryContext(ctx, `SELECT record_json FROM memory_pending_operations WHERE repository=? AND generation_id=? AND memory_id=? ORDER BY event_id`, record.Key.Repository, record.ProjectionGeneration, record.Key.MemoryID)
	if err != nil {
		return err
	}
	pending := []indexstore.MemoryPendingRecord{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		item, err := decodeRecord[indexstore.MemoryPendingRecord](raw, "memory pending operation")
		if err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for index := range pending {
		parents, err := q.QueryContext(ctx, `SELECT parent_event_id FROM memory_pending_parents WHERE repository=? AND generation_id=? AND child_event_id=? ORDER BY parent_event_id`, record.Key.Repository, record.ProjectionGeneration, pending[index].EventID)
		if err != nil {
			return err
		}
		values := []string{}
		for parents.Next() {
			var value string
			if err := parents.Scan(&value); err != nil {
				parents.Close()
				return err
			}
			values = append(values, value)
		}
		if err := parents.Err(); err != nil {
			parents.Close()
			return err
		}
		parents.Close()
		pending[index].MissingParents = values
	}
	if !reflect.DeepEqual(pending, record.Pending) {
		return fmt.Errorf("%w: memory pending children disagree with canonical record", indexstore.ErrIntegrityViolation)
	}
	return nil
}

func (r *readTx) ListMemorySnapshotCandidates(ctx context.Context, key indexstore.MemoryKey) ([]indexstore.MemorySnapshotCandidate, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM memory_snapshot_candidates WHERE repository=? AND memory_id=? ORDER BY created_at, event_id`, key.Repository, key.MemoryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []indexstore.MemorySnapshotCandidate{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.MemorySnapshotCandidate](body, "memory snapshot candidate")
		if err != nil {
			return nil, err
		}
		result = append(result, record)
	}
	return result, rows.Err()
}

func makeSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func containsAll(values []string, required map[string]struct{}) bool {
	if len(required) == 0 {
		return true
	}
	found := makeSet(values)
	for value := range required {
		if _, ok := found[value]; !ok {
			return false
		}
	}
	return true
}

func (w *writeTx) PutMemorySnapshotCandidate(ctx context.Context, record indexstore.MemorySnapshotCandidate) error {
	if record.SeedQuality != indexstore.SeedQualityExactBasis && record.SeedQuality != indexstore.SeedQualityCheckpointOnly {
		return fmt.Errorf("%w: unsupported memory snapshot seed quality %q", indexstore.ErrIntegrityViolation, record.SeedQuality)
	}
	var err error
	if record.SnapshotJSON, err = indexstore.CanonicalJSON(record.SnapshotJSON); err != nil {
		return err
	}
	if len(record.ReplayBasisJSON) != 0 {
		if record.ReplayBasisJSON, err = indexstore.CanonicalJSON(record.ReplayBasisJSON); err != nil {
			return err
		}
	}
	var snapshot protocol.MemorySnapshotV1
	if err := json.Unmarshal(record.SnapshotJSON, &snapshot); err != nil {
		return err
	}
	if _, err := protocol.BuildMemorySnapshotEntity(snapshot); err != nil {
		return err
	}
	if snapshot.MemoryID != record.Memory.MemoryID || snapshot.Repository != record.Memory.Repository ||
		snapshot.StateDigest != record.StateDigest || snapshot.FrontierDigest != record.FrontierDigest ||
		indexstore.DigestBytes(record.SnapshotJSON) != record.SnapshotDigest {
		return fmt.Errorf("%w: memory snapshot candidate digests or identity disagree", indexstore.ErrIntegrityViolation)
	}
	if len(record.ReplayBasisJSON) != 0 && indexstore.DigestBytes(record.ReplayBasisJSON) != record.ReplayBasisDigest {
		return fmt.Errorf("%w: memory snapshot replay basis digest disagrees", indexstore.ErrCorruptReplayBasis)
	}
	if record.SeedQuality == indexstore.SeedQualityExactBasis && len(record.ReplayBasisJSON) == 0 {
		return fmt.Errorf("%w: exact memory snapshot requires replay basis", indexstore.ErrCorruptReplayBasis)
	}
	if record.SeedQuality == indexstore.SeedQualityCheckpointOnly && len(record.ReplayBasisJSON) != 0 {
		return fmt.Errorf("%w: checkpoint-only memory snapshot cannot carry replay basis", indexstore.ErrCorruptReplayBasis)
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO memory_snapshot_candidates(
		event_id, repository, memory_id, created_at, signer, snapshot_digest, seed_quality,
		replay_basis_digest, state_digest, frontier_digest, selection_reason, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(event_id) DO UPDATE SET seed_quality=excluded.seed_quality,
		replay_basis_digest=excluded.replay_basis_digest, selection_reason=excluded.selection_reason,
		record_json=excluded.record_json`, record.EventID, record.Memory.Repository, record.Memory.MemoryID,
		record.CreatedAt, record.PubKey, record.SnapshotDigest, record.SeedQuality, record.ReplayBasisDigest,
		record.StateDigest, record.FrontierDigest, record.SelectionReason, body)
	if err != nil {
		return mapSQLError(err)
	}
	if len(record.ReplayBasisJSON) != 0 {
		_, err = w.q.ExecContext(ctx, `INSERT INTO memory_snapshot_replay_bases(snapshot_event_id, replay_basis_json, replay_basis_digest)
			VALUES (?, ?, ?) ON CONFLICT(snapshot_event_id) DO UPDATE SET replay_basis_json=excluded.replay_basis_json,
			replay_basis_digest=excluded.replay_basis_digest`, record.EventID, record.ReplayBasisJSON, record.ReplayBasisDigest)
	}
	return mapSQLError(err)
}

func (w *writeTx) PutMemoryDerivedMetadata(ctx context.Context, record indexstore.MemoryDerivedMetadata) error {
	if record.SourceProjectionDigest == "" || record.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: derived metadata requires source projection digest and update time", indexstore.ErrIntegrityViolation)
	}
	_, err := w.q.ExecContext(ctx, `INSERT INTO memory_derived_metadata(
		repository, generation_id, memory_id, embedding_model, embedding_version,
		embedding_ref, source_projection_digest, updated_at_ns
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, generation_id, memory_id) DO UPDATE SET
		embedding_model=excluded.embedding_model, embedding_version=excluded.embedding_version,
		embedding_ref=excluded.embedding_ref, source_projection_digest=excluded.source_projection_digest,
		updated_at_ns=excluded.updated_at_ns`, record.Memory.Repository, record.GenerationID,
		record.Memory.MemoryID, record.EmbeddingModel, record.EmbeddingVersion, record.EmbeddingRef,
		record.SourceProjectionDigest, record.UpdatedAt.UnixNano())
	return mapSQLError(err)
}

func (w *writeTx) ReplaceMemoryProjection(ctx context.Context, record indexstore.MemoryRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalMemoryRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	var current uint64
	err = w.q.QueryRowContext(ctx, `SELECT row_revision FROM memory_projections WHERE repository=? AND generation_id=? AND memory_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: memory %s row revision is %d, expected %d", indexstore.ErrProjectionConflict, canonical.Key.MemoryID, current, expected)
	}
	canonical.RowRevision = current + 1
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	frontierJSON, err := marshalRecord(canonical.Frontier)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO memory_projections(
		repository, generation_id, memory_id, memory_key, scope, scope_ref, owner,
		title, body, created_at, updated_at, winner_event_id, deleted, expires_at, sensitivity,
		snapshot_json, snapshot_digest, replay_basis_json, replay_basis_digest, frontier_json,
		frontier_digest, pending_digest, state_completeness, missing_seed_provenance,
		normalized_search_text, projection_digest, row_revision, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, generation_id, memory_id) DO UPDATE SET
		memory_key=excluded.memory_key, scope=excluded.scope, scope_ref=excluded.scope_ref,
		owner=excluded.owner, title=excluded.title, body=excluded.body,
		created_at=excluded.created_at, updated_at=excluded.updated_at,
		winner_event_id=excluded.winner_event_id, deleted=excluded.deleted, expires_at=excluded.expires_at,
		sensitivity=excluded.sensitivity, snapshot_json=excluded.snapshot_json,
		snapshot_digest=excluded.snapshot_digest, replay_basis_json=excluded.replay_basis_json,
		replay_basis_digest=excluded.replay_basis_digest, frontier_json=excluded.frontier_json,
		frontier_digest=excluded.frontier_digest,
		pending_digest=excluded.pending_digest, state_completeness=excluded.state_completeness,
		missing_seed_provenance=excluded.missing_seed_provenance,
		normalized_search_text=excluded.normalized_search_text, projection_digest=excluded.projection_digest,
		row_revision=excluded.row_revision, record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID,
		canonical.Snapshot.Key, canonical.Snapshot.Scope, canonical.Snapshot.ScopeRef, canonical.Snapshot.Owner,
		canonical.Snapshot.Title, canonical.Snapshot.Body, canonical.Snapshot.CreatedAt, canonical.Snapshot.UpdatedAt,
		canonical.Snapshot.WinnerEventID, canonical.Snapshot.Deleted, canonical.Snapshot.ExpiresAt, canonical.Snapshot.Sensitivity,
		canonical.SnapshotJSON, canonical.SnapshotDigest, nullableBytes(canonical.ReplayBasisJSON),
		canonical.ReplayBasisDigest, frontierJSON, canonical.FrontierDigest, canonical.PendingDigest,
		canonical.Completeness, canonical.MissingSeedProvenance, canonical.NormalizedSearchText,
		canonical.ProjectionDigest, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	for _, table := range []string{"memory_tags", "memory_projection_frontier", "memory_pending_operations"} {
		if _, err := w.q.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE repository=? AND generation_id=? AND memory_id=?`, table), canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, tag := range canonical.Snapshot.Tags {
		if _, err := w.q.ExecContext(ctx, `INSERT INTO memory_tags(repository, generation_id, memory_id, tag) VALUES (?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID, tag); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, eventID := range canonical.Frontier {
		if _, err := w.q.ExecContext(ctx, `INSERT INTO memory_projection_frontier(repository, generation_id, memory_id, event_id) VALUES (?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID, eventID); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, pending := range canonical.Pending {
		recordJSON, err := marshalRecord(pending)
		if err != nil {
			return 0, err
		}
		if _, err = w.q.ExecContext(ctx, `INSERT INTO memory_pending_operations(repository, generation_id, memory_id, event_id, reason, record_json) VALUES (?, ?, ?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.MemoryID, pending.EventID, pending.Reason, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
		for _, parentID := range pending.MissingParents {
			if _, err = w.q.ExecContext(ctx, `INSERT INTO memory_pending_parents(repository, generation_id, child_event_id, parent_event_id) VALUES (?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration, pending.EventID, parentID); err != nil {
				return 0, mapSQLError(err)
			}
		}
	}
	return canonical.RowRevision, nil
}
