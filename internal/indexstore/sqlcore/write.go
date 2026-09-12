package sqlcore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func marshalRecord(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal index record: %w", err)
	}
	return body, nil
}

func (w *writeTx) PutRejectedInput(ctx context.Context, record indexstore.RejectedInputRecord) (bool, error) {
	body, err := marshalRecord(record)
	if err != nil {
		return false, err
	}
	result, err := w.q.ExecContext(ctx, `INSERT OR IGNORE INTO rejected_inputs(
		raw_digest, raw, raw_prefix, raw_length, truncated, claimed_id, reject_stage,
		reason, encoding, first_seen_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.RawDigest, record.Raw, record.RawPrefix, record.RawLength, record.Truncated,
		record.ClaimedID, record.Stage, record.Reason, record.Encoding, record.FirstSeen.UnixNano(), body)
	if err != nil {
		return false, mapSQLError(err)
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func (w *writeTx) ObserveRejectedInput(ctx context.Context, observation indexstore.RejectedInputObservation) error {
	count := observation.ObservationCount
	if count == 0 {
		count = 1
	}
	_, err := w.q.ExecContext(ctx, `INSERT INTO rejected_relay_observations(
		raw_digest, relay_url, stream, filter_digest, scan_generation,
		first_seen_ns, last_seen_ns, observation_count
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(raw_digest, relay_url) DO UPDATE SET
		stream=excluded.stream,
		filter_digest=excluded.filter_digest,
		scan_generation=excluded.scan_generation,
		first_seen_ns=MIN(rejected_relay_observations.first_seen_ns, excluded.first_seen_ns),
		last_seen_ns=MAX(rejected_relay_observations.last_seen_ns, excluded.last_seen_ns),
		observation_count=rejected_relay_observations.observation_count + excluded.observation_count`,
		observation.RawDigest, observation.Relay, observation.Stream, observation.FilterDigest,
		observation.ScanGeneration, observation.FirstSeenAt.UnixNano(), observation.LastSeenAt.UnixNano(), count)
	return mapSQLError(err)
}

func (w *writeTx) PutValidEvent(ctx context.Context, record indexstore.ValidEventRecord) (bool, error) {
	body, err := marshalRecord(record)
	if err != nil {
		return false, err
	}
	result, err := w.q.ExecContext(ctx, `INSERT OR IGNORE INTO valid_events(
		event_id, kind, pubkey, created_at, repository, task_id, memory_id, entity_type, operation_selector,
		organization_coordinate, team_coordinate, grant_principal,
		raw, raw_digest, encoding, input_sequence, first_seen_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.EventID, record.Kind, record.PubKey, record.CreatedAt, record.Repository,
		record.TaskID, record.MemoryID, record.EntityType, record.OperationSelector,
		record.OrganizationCoordinate, record.TeamCoordinate, record.GrantPrincipal,
		record.Raw, record.RawDigest, record.Encoding,
		record.InputSequence, record.FirstSeenAt.UnixNano(), body)
	if err != nil {
		return false, mapSQLError(err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	inserted := rows == 1
	if !inserted {
		var digest string
		if err := w.q.QueryRowContext(ctx, `SELECT raw_digest FROM valid_events WHERE event_id=?`, record.EventID).Scan(&digest); err != nil {
			return false, err
		}
		if digest != record.RawDigest {
			return false, fmt.Errorf("%w: verified event ID %s has raw digests %s and %s", indexstore.ErrIntegrityViolation, record.EventID, digest, record.RawDigest)
		}
	}
	if record.Import != nil {
		if err := w.putImportContribution(ctx, record); err != nil {
			return false, err
		}
	}
	return inserted, nil
}

func (w *writeTx) putImportContribution(ctx context.Context, record indexstore.ValidEventRecord) error {
	metadata := record.Import
	if metadata == nil || strings.TrimSpace(metadata.BatchID) == "" || strings.TrimSpace(metadata.Source) == "" || strings.TrimSpace(metadata.SourceID) == "" {
		return fmt.Errorf("%w: incomplete import metadata on valid event %s", indexstore.ErrIntegrityViolation, record.EventID)
	}
	contribution := indexstore.ImportContributionRecord{
		Repository: record.Repository, BatchID: metadata.BatchID, Source: metadata.Source, SourceID: metadata.SourceID,
		EventID: record.EventID, Domain: record.OperationDomain, Operation: record.OperationSelector,
		TaskID: record.TaskID, MemoryID: record.MemoryID, Actor: record.PubKey, CreatedAt: record.CreatedAt, InputSequence: record.InputSequence,
	}
	body, err := marshalRecord(contribution)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT OR IGNORE INTO import_contributions(
		event_id, repository, batch_id, source, source_id, domain, operation_selector,
		task_id, memory_id, actor, created_at, input_sequence, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, contribution.EventID, contribution.Repository,
		contribution.BatchID, contribution.Source, contribution.SourceID, contribution.Domain, contribution.Operation,
		contribution.TaskID, contribution.MemoryID, contribution.Actor, contribution.CreatedAt, contribution.InputSequence, body)
	return mapSQLError(err)
}

func (w *writeTx) ObserveValidEvent(ctx context.Context, observation indexstore.ValidEventObservation) error {
	count := observation.ObservationCount
	if count == 0 {
		count = 1
	}
	_, err := w.q.ExecContext(ctx, `INSERT INTO event_relay_observations(
		event_id, relay_url, raw_digest, stream, filter_digest, scan_generation,
		first_seen_ns, last_seen_ns, observation_count
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(event_id, relay_url, raw_digest) DO UPDATE SET
		stream=excluded.stream,
		filter_digest=excluded.filter_digest,
		scan_generation=excluded.scan_generation,
		first_seen_ns=MIN(event_relay_observations.first_seen_ns, excluded.first_seen_ns),
		last_seen_ns=MAX(event_relay_observations.last_seen_ns, excluded.last_seen_ns),
		observation_count=event_relay_observations.observation_count + excluded.observation_count`,
		observation.EventID, observation.Relay, observation.RawDigest, observation.Stream,
		observation.FilterDigest, observation.ScanGeneration, observation.FirstSeenAt.UnixNano(),
		observation.LastSeenAt.UnixNano(), count)
	return mapSQLError(err)
}

func (w *writeTx) PutAuthorizationEvidence(ctx context.Context, record indexstore.AuthorizationEvidence) error {
	if record.DecisionDigest == "" {
		_, digest, err := indexstore.CanonicalAuthorizationDecision(record.Decision)
		if err != nil {
			return err
		}
		record.DecisionDigest = digest
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	result, err := w.q.ExecContext(ctx, `INSERT OR IGNORE INTO authorization_evidence(
		event_id, attempt_sequence, resolution, decision_digest, capability_reference,
		policy_revision, reason, effective, decided_at_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.EventID, record.AttemptSequence, record.Resolution, record.DecisionDigest,
		record.CapabilityReference, record.PolicyRevision, record.Reason, record.Effective,
		record.DecidedAt.UnixNano(), body)
	if err != nil {
		return mapSQLError(err)
	}
	rows, err := result.RowsAffected()
	if err != nil || rows == 1 {
		return err
	}
	var digest string
	if err := w.q.QueryRowContext(ctx, `SELECT decision_digest FROM authorization_evidence WHERE event_id=? AND attempt_sequence=?`, record.EventID, record.AttemptSequence).Scan(&digest); err != nil {
		return err
	}
	if digest != record.DecisionDigest {
		return fmt.Errorf("%w: authorization attempt identity reused with different evidence", indexstore.ErrIntegrityViolation)
	}
	return nil
}

func (w *writeTx) SetDisposition(ctx context.Context, record indexstore.DispositionRecord) error {
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO event_generation_dispositions(
		repository, generation_id, event_id, task_id, memory_id, disposition, reason, applied_at_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, generation_id, event_id) DO UPDATE SET
		task_id=excluded.task_id, memory_id=excluded.memory_id, disposition=excluded.disposition, reason=excluded.reason,
		applied_at_ns=excluded.applied_at_ns, record_json=excluded.record_json`,
		record.Repository, record.GenerationID, record.EventID, record.Task.TaskID, record.Memory.MemoryID,
		record.Disposition, record.Reason, record.AppliedAt.UnixNano(), body)
	return mapSQLError(err)
}

func (w *writeTx) SetQuarantine(ctx context.Context, record indexstore.QuarantineRecord) error {
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO event_quarantine(
		event_id, reason, attempt_count, retry_after_ns, updated_at_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?)
	ON CONFLICT(event_id) DO UPDATE SET
		reason=excluded.reason, attempt_count=excluded.attempt_count,
		retry_after_ns=excluded.retry_after_ns, updated_at_ns=excluded.updated_at_ns,
		record_json=excluded.record_json`, record.EventID, record.Reason, record.AttemptCount,
		record.RetryAfter.UnixNano(), record.UpdatedAt.UnixNano(), body)
	return mapSQLError(err)
}

func (w *writeTx) ClearQuarantine(ctx context.Context, eventID string) error {
	_, err := w.q.ExecContext(ctx, `DELETE FROM event_quarantine WHERE event_id=?`, eventID)
	return err
}

func (w *writeTx) PutCheckpointCandidate(ctx context.Context, record indexstore.CheckpointCandidate) error {
	if record.SeedQuality != indexstore.SeedQualityExactBasis && record.SeedQuality != indexstore.SeedQualityCheckpointOnly {
		return fmt.Errorf("%w: unsupported checkpoint seed quality %q", indexstore.ErrIntegrityViolation, record.SeedQuality)
	}
	if record.SeedQuality == indexstore.SeedQualityExactBasis && (len(record.ReplayBasisJSON) == 0 || record.ReplayBasisDigest == "") {
		return fmt.Errorf("%w: exact checkpoint seed requires its replay basis", indexstore.ErrCorruptReplayBasis)
	}
	if record.SeedQuality == indexstore.SeedQualityCheckpointOnly && len(record.ReplayBasisJSON) != 0 {
		return fmt.Errorf("%w: checkpoint-only seed cannot carry an exact replay basis", indexstore.ErrCorruptReplayBasis)
	}
	var err error
	if record.CheckpointJSON, err = indexstore.CanonicalJSON(record.CheckpointJSON); err != nil {
		return fmt.Errorf("checkpoint candidate JSON: %w", err)
	}
	if len(record.ReplayBasisJSON) != 0 {
		if record.ReplayBasisJSON, err = indexstore.CanonicalJSON(record.ReplayBasisJSON); err != nil {
			return fmt.Errorf("checkpoint replay basis JSON: %w", err)
		}
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO checkpoint_candidates(
		event_id, repository, task_id, created_at, checkpoint_digest, seed_quality,
		replay_basis_digest, protocol_version, materializer_version,
		compatibility_revision, selection_reason, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(event_id) DO UPDATE SET
		seed_quality=excluded.seed_quality,
		replay_basis_digest=excluded.replay_basis_digest,
		selection_reason=excluded.selection_reason,
		record_json=excluded.record_json`,
		record.EventID, record.Task.Repository, record.Task.TaskID, record.CreatedAt,
		record.CheckpointDigest, record.SeedQuality, record.ReplayBasisDigest,
		record.ProtocolVersion, record.MaterializerVersion, record.CompatibilityRevision,
		record.SelectionReason, body)
	if err != nil {
		return mapSQLError(err)
	}
	if len(record.ReplayBasisJSON) != 0 {
		_, err = w.q.ExecContext(ctx, `INSERT INTO checkpoint_replay_bases(
			checkpoint_event_id, replay_basis_json, replay_basis_digest, provenance
		) VALUES (?, ?, ?, 'exact_basis')
		ON CONFLICT(checkpoint_event_id) DO UPDATE SET
			replay_basis_json=excluded.replay_basis_json,
			replay_basis_digest=excluded.replay_basis_digest`,
			record.EventID, record.ReplayBasisJSON, record.ReplayBasisDigest)
		if err != nil {
			return mapSQLError(err)
		}
	}
	return nil
}

func (w *writeTx) ReplaceTaskProjection(ctx context.Context, record indexstore.TaskRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	var current uint64
	err = w.q.QueryRowContext(ctx, `SELECT row_revision FROM task_projections
		WHERE repository=? AND generation_id=? AND task_id=?`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	} else if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, fmt.Errorf("%w: task %s/%s row revision is %d, expected %d",
			indexstore.ErrProjectionConflict, canonical.Key.Repository, canonical.Key.TaskID, current, expected)
	}
	canonical.RowRevision = current + 1
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO task_projections(
		repository, generation_id, task_id, checkpoint_json, snapshot_digest,
		replay_basis_json, replay_basis_digest, frontier_digest, conflicts_digest,
		dependencies_digest, pending_digest, comments_digest, comment_revisions_digest,
		pending_count, state_completeness, missing_seed_provenance, protocol_version,
		materializer_version, projection_revision, row_revision, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, generation_id, task_id) DO UPDATE SET
		checkpoint_json=excluded.checkpoint_json, snapshot_digest=excluded.snapshot_digest,
		replay_basis_json=excluded.replay_basis_json, replay_basis_digest=excluded.replay_basis_digest,
		frontier_digest=excluded.frontier_digest, conflicts_digest=excluded.conflicts_digest,
		dependencies_digest=excluded.dependencies_digest, pending_digest=excluded.pending_digest,
		comments_digest=excluded.comments_digest, comment_revisions_digest=excluded.comment_revisions_digest,
		pending_count=excluded.pending_count, state_completeness=excluded.state_completeness,
		missing_seed_provenance=excluded.missing_seed_provenance,
		protocol_version=excluded.protocol_version, materializer_version=excluded.materializer_version,
		projection_revision=excluded.projection_revision, row_revision=excluded.row_revision,
		record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID,
		canonical.CheckpointJSON, canonical.SnapshotDigest, nullableBytes(canonical.ReplayBasisJSON),
		canonical.ReplayBasisDigest, canonical.FrontierDigest, canonical.ConflictsDigest,
		canonical.DependenciesDigest, canonical.PendingDigest, canonical.CommentsDigest,
		canonical.CommentRevisionsDigest, canonical.PendingCount, canonical.MaterializerCompleteness,
		canonical.MissingSeedProvenance,
		canonical.ProtocolVersion, canonical.MaterializerVersion, canonical.ProjectionRevision,
		canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	for _, table := range []string{"frontier_members", "task_conflicts", "task_dependencies", "pending_operations", "task_comments"} {
		column := "task_id"
		if table == "task_dependencies" {
			column = "source_task_id"
		}
		if _, err := w.q.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE repository=? AND generation_id=? AND %s=?`, table, column),
			canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, eventID := range canonical.Frontier {
		if _, err := w.q.ExecContext(ctx, `INSERT INTO frontier_members(repository, generation_id, task_id, event_id) VALUES (?, ?, ?, ?)`,
			canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID, eventID); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for i, conflict := range canonical.Conflicts {
		recordJSON, err := marshalRecord(conflict)
		if err != nil {
			return 0, err
		}
		sortKey := fmt.Sprintf("%08d:%s", i, indexstore.DigestBytes(recordJSON))
		if _, err := w.q.ExecContext(ctx, `INSERT INTO task_conflicts(
			repository, generation_id, task_id, sort_key, conflict_kind, field_name,
			element_id, winner_event_id, loser_event_id, conflict_json, record_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, canonical.Key.Repository,
			canonical.ProjectionGeneration, canonical.Key.TaskID, sortKey, conflict.Kind,
			conflict.Field, conflict.ElementID, conflict.WinnerEventID, conflict.LoserEventID,
			conflict.CanonicalJSON, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, dependency := range canonical.Dependencies {
		recordJSON, err := marshalRecord(dependency)
		if err != nil {
			return 0, err
		}
		if dependency.Source != canonical.Key {
			return 0, fmt.Errorf("%w: dependency source does not match task projection", indexstore.ErrIntegrityViolation)
		}
		if _, err := w.q.ExecContext(ctx, `INSERT INTO task_dependencies(
			repository, generation_id, source_task_id, edge_id, target_task_id,
			dependency_type, edge_json, record_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, canonical.Key.Repository,
			canonical.ProjectionGeneration, canonical.Key.TaskID, dependency.EdgeID,
			dependency.TargetTaskID, dependency.Type, dependency.CanonicalJSON, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, comment := range canonical.Comments {
		recordJSON, err := marshalRecord(comment)
		if err != nil {
			return 0, err
		}
		if _, err := w.q.ExecContext(ctx, `INSERT INTO task_comments(
			repository, generation_id, task_id, comment_id, mode, parent_id, creator,
			created_at, current_revision_id, deleted, sort_ordinal, canonical_json, record_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID,
			comment.ID, comment.Mode, comment.ParentID, comment.Creator, comment.CreatedAt,
			comment.CurrentRevisionID, comment.Deleted, comment.SortOrdinal,
			comment.CanonicalJSON, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, revision := range canonical.CommentRevisions {
		recordJSON, err := marshalRecord(revision)
		if err != nil {
			return 0, err
		}
		if _, err := w.q.ExecContext(ctx, `INSERT INTO task_comment_revisions(
			repository, generation_id, task_id, comment_id, revision_event_id, action,
			actor, created_at, revision_ordinal, moderated, canonical_json, record_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.TaskID,
			revision.CommentID, revision.RevisionEventID, revision.Action, revision.Signer,
			revision.CreatedAt, revision.RevisionOrdinal, revision.Moderated,
			revision.CanonicalJSON, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
	}
	for _, pending := range canonical.Pending {
		recordJSON, err := marshalRecord(pending)
		if err != nil {
			return 0, err
		}
		if pending.Task != canonical.Key {
			return 0, fmt.Errorf("%w: pending operation task does not match projection", indexstore.ErrIntegrityViolation)
		}
		if _, err := w.q.ExecContext(ctx, `INSERT INTO pending_operations(
			repository, generation_id, task_id, event_id, reason, record_json
		) VALUES (?, ?, ?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration,
			canonical.Key.TaskID, pending.EventID, pending.Reason, recordJSON); err != nil {
			return 0, mapSQLError(err)
		}
		for _, parentID := range pending.MissingParents {
			if _, err := w.q.ExecContext(ctx, `INSERT INTO pending_missing_parents(
				repository, generation_id, child_event_id, parent_event_id
			) VALUES (?, ?, ?, ?)`, canonical.Key.Repository, canonical.ProjectionGeneration,
				pending.EventID, parentID); err != nil {
				return 0, mapSQLError(err)
			}
		}
	}
	if err := replaceTaskQueryProjection(ctx, w.q, canonical, w.ftsAvailable); err != nil {
		return 0, err
	}
	return canonical.RowRevision, nil
}

func nullableBytes(input []byte) any {
	if len(input) == 0 {
		return nil
	}
	return input
}

func (w *writeTx) PutCoverage(ctx context.Context, record indexstore.Coverage) error {
	record.OpenGapIDs = indexstore.SortedUniqueStrings(record.OpenGapIDs)
	record.Cursor.BoundaryIDs = indexstore.SortedUniqueStrings(record.Cursor.BoundaryIDs)
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO coverage(
		repository, relay_url, stream, filter_digest, network_state, semantic_state,
		reason, scan_generation, lower_bound, upper_bound, observed_at_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, relay_url, stream, filter_digest) DO UPDATE SET
		network_state=excluded.network_state, semantic_state=excluded.semantic_state,
		reason=excluded.reason, scan_generation=excluded.scan_generation,
		lower_bound=excluded.lower_bound, upper_bound=excluded.upper_bound,
		observed_at_ns=excluded.observed_at_ns, record_json=excluded.record_json`,
		record.Key.Repository, record.Key.Relay, record.Key.Stream, record.Key.FilterDigest,
		record.NetworkState, record.SemanticState, record.Reason, record.ScanGeneration,
		record.LowerBound, record.UpperBound, record.ObservedAt.UnixNano(), body)
	return mapSQLError(err)
}

func (w *writeTx) OpenGap(ctx context.Context, record indexstore.CoverageGap) error {
	var err error
	if len(record.DetailsJSON) == 0 {
		record.DetailsJSON = json.RawMessage(`{}`)
	} else if record.DetailsJSON, err = indexstore.CanonicalJSON(record.DetailsJSON); err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO coverage_gaps(
		gap_id, repository, relay_url, stream, filter_digest, reason, details_json,
		scan_generation, opened_at_ns, closed_at_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(gap_id) DO UPDATE SET
		reason=excluded.reason, details_json=excluded.details_json,
		scan_generation=excluded.scan_generation, opened_at_ns=excluded.opened_at_ns,
		closed_at_ns=excluded.closed_at_ns, record_json=excluded.record_json`,
		record.ID, record.Key.Repository, record.Key.Relay, record.Key.Stream,
		record.Key.FilterDigest, record.Reason, record.DetailsJSON, record.ScanGeneration,
		record.OpenedAt.UnixNano(), nullableTime(record.ClosedAt), body)
	return mapSQLError(err)
}

func (w *writeTx) CloseGap(ctx context.Context, gapID string, closedAt time.Time) error {
	var body []byte
	if err := w.q.QueryRowContext(ctx, `SELECT record_json FROM coverage_gaps WHERE gap_id=?`, gapID).Scan(&body); err != nil {
		return err
	}
	var record indexstore.CoverageGap
	if err := json.Unmarshal(body, &record); err != nil {
		return fmt.Errorf("%w: decode coverage gap %s: %v", indexstore.ErrCorruptCanonicalJSON, gapID, err)
	}
	closed := closedAt.UTC()
	record.ClosedAt = &closed
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `UPDATE coverage_gaps SET closed_at_ns=?, record_json=? WHERE gap_id=?`, closed.UnixNano(), body, gapID)
	return err
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}

func (w *writeTx) PutCursor(ctx context.Context, record indexstore.RelayCursor) error {
	record.BoundaryIDs = indexstore.SortedUniqueStrings(record.BoundaryIDs)
	boundaryJSON, err := marshalRecord(record.BoundaryIDs)
	if err != nil {
		return err
	}
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO relay_cursors(
		repository, relay_url, stream, filter_digest, boundary_second, boundary_ids_json,
		scan_generation, lower_bound, upper_bound, last_success_ns, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(repository, relay_url, stream, filter_digest) DO UPDATE SET
		boundary_second=excluded.boundary_second, boundary_ids_json=excluded.boundary_ids_json,
		scan_generation=excluded.scan_generation, lower_bound=excluded.lower_bound,
		upper_bound=excluded.upper_bound, last_success_ns=excluded.last_success_ns,
		record_json=excluded.record_json`, record.Key.Repository, record.Key.Relay,
		record.Key.Stream, record.Key.FilterDigest, record.BoundarySecond, boundaryJSON,
		record.ScanGeneration, record.LowerBound, record.UpperBound,
		record.LastSuccessAt.UnixNano(), body)
	return mapSQLError(err)
}

func (w *writeTx) CreateGeneration(ctx context.Context, record indexstore.GenerationRecord) error {
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO repository_generations(
		repository, generation_id, status, rebuild_mode, input_set_digest, started_at_ns,
		completed_at_ns, failure_reason, comparison_json, record_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, record.Repository, record.GenerationID,
		record.Status, record.Mode, record.InputSetDigest, record.StartedAt.UnixNano(),
		nullableTime(record.CompletedAt), record.FailureReason, nullableBytes(record.ComparisonJSON), body)
	return mapSQLError(err)
}

func (w *writeTx) ResetGeneration(ctx context.Context, repository, generationID string) error {
	var active string
	err := w.q.QueryRowContext(ctx, `SELECT generation_id FROM active_generations WHERE repository=?`, repository).Scan(&active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if active == generationID {
		return fmt.Errorf("%w: cannot reset active generation %s/%s", indexstore.ErrGenerationChanged, repository, generationID)
	}
	if w.ftsAvailable {
		if _, err := w.q.ExecContext(ctx, `DELETE FROM task_search_fts WHERE repository=? AND generation_id=?`, repository, generationID); err != nil {
			return err
		}
	}
	for _, table := range generationScopedProjectionTables() {
		column := "generation_id"
		if table == "rebuild_runs" {
			column = "staging_generation"
		}
		if _, err := w.q.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE repository=? AND %s=?`, table, column), repository, generationID); err != nil {
			return mapSQLError(err)
		}
	}
	return nil
}

// generationScopedProjectionTables is every table a generation reset must
// clear. A table left out would survive a reset and let a rebuilt generation
// inherit rows it never re-derived -- silently, because the rows would look
// exactly like ones this generation had produced.
//
// The list is explicit rather than discovered so that adding a projection forces
// a deliberate decision about disposability; TestEveryGenerationScopedTableIsReset
// proves the two stay in step, and is what caught the project family's four
// tables missing from it.
func generationScopedProjectionTables() []string {
	return []string{
		"rebuild_runs", "event_generation_dispositions", "task_projections", "memory_projections",
		"formula_projections", "molecule_run_projections", "gate_state_projections",
		"organization_projections", "team_projections", "role_grant_projections", "team_security_projections",
		"workflow_configuration_revisions", "workflow_configuration_projections",
		"template_revisions", "template_projections",
		"project_revisions", "project_projections", "project_health_updates", "project_health_projections",
		"customer_request_links", "customer_revisions", "customer_projections",
		"conversation_origin_revisions", "conversation_origin_projections", "conversation_projections",
		"sla_policy_revisions", "sla_policy_projections",
		"abuse_budget_revisions", "abuse_budget_projections",
		"retention_policy_revisions", "retention_policy_projections",
		"policy_revisions", "policy_projections",
		"identity_authority_revisions", "identity_authority_projections", "identity_binding_revisions", "identity_binding_projections",
		"routing_rule_revisions", "routing_rule_projections",
		"cycle_revisions", "cycle_projections",
		"saved_view_revisions", "saved_view_projections",
		"dashboard_revisions", "dashboard_projections",
		"app_registration_revisions", "app_registration_projections",
		"view_user_intent_revisions", "view_user_intent_projections",
		"notification_preference_revisions", "notification_preference_projections",
		"inbox_state_revisions", "inbox_state_projections",
		"notification_delivery_revisions", "notification_items",
		"notification_sources", "notification_worker_cursors",
		"notification_pending_derivations", "notification_adapter_outbox",
		"intake_policy_snapshots", "intake_request_revisions",
		"intake_configuration_revisions", "intake_configuration_projections",
		"intake_decisions", "intake_triage_projections",
	}
}

func (w *writeTx) MarkGenerationFailed(ctx context.Context, repository, generationID, reason string) error {
	var active string
	err := w.q.QueryRowContext(ctx, `SELECT generation_id FROM active_generations WHERE repository=?`, repository).Scan(&active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if active == generationID {
		return fmt.Errorf("%w: cannot fail active generation %s/%s", indexstore.ErrGenerationChanged, repository, generationID)
	}
	record, found, err := generationRecord(ctx, w.q, repository, generationID)
	if err != nil {
		return err
	}
	if !found {
		return sql.ErrNoRows
	}
	record.Status = indexstore.GenerationFailed
	record.FailureReason = reason
	now := time.Now().UTC()
	record.CompletedAt = &now
	return updateGeneration(ctx, w.q, record)
}

func (w *writeTx) FinalizeGeneration(ctx context.Context, record indexstore.GenerationRecord) error {
	current, found, err := generationRecord(ctx, w.q, record.Repository, record.GenerationID)
	if err != nil {
		return err
	}
	if !found {
		return sql.ErrNoRows
	}
	if current.Status != indexstore.GenerationStaging {
		return fmt.Errorf("%w: generation %s/%s is not staging", indexstore.ErrGenerationChanged, record.Repository, record.GenerationID)
	}
	record.Status = indexstore.GenerationStaging
	record.StartedAt = current.StartedAt
	return updateGeneration(ctx, w.q, record)
}

func (w *writeTx) ActivateGeneration(ctx context.Context, repository, newGeneration, expectedActive string) error {
	var current string
	err := w.q.QueryRowContext(ctx, `SELECT generation_id FROM active_generations WHERE repository=?`, repository).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = ""
	} else if err != nil {
		return err
	}
	if current != expectedActive {
		return fmt.Errorf("%w: active generation is %q, expected %q", indexstore.ErrGenerationChanged, current, expectedActive)
	}
	newRecord, found, err := generationRecord(ctx, w.q, repository, newGeneration)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: generation %s/%s does not exist", indexstore.ErrIntegrityViolation, repository, newGeneration)
	}
	if newRecord.Status == indexstore.GenerationFailed {
		return fmt.Errorf("%w: failed generation %s/%s cannot be activated", indexstore.ErrIntegrityViolation, repository, newGeneration)
	}
	if current != "" && current != newGeneration {
		oldRecord, found, err := generationRecord(ctx, w.q, repository, current)
		if err != nil {
			return err
		}
		if found {
			oldRecord.Status = indexstore.GenerationStaging
			if err := updateGeneration(ctx, w.q, oldRecord); err != nil {
				return err
			}
		}
	}
	newRecord.Status = indexstore.GenerationActive
	if err := updateGeneration(ctx, w.q, newRecord); err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO active_generations(repository, generation_id) VALUES (?, ?)
		ON CONFLICT(repository) DO UPDATE SET generation_id=excluded.generation_id`, repository, newGeneration)
	return mapSQLError(err)
}

func generationRecord(ctx context.Context, q queryer, repository, generationID string) (indexstore.GenerationRecord, bool, error) {
	var body []byte
	err := q.QueryRowContext(ctx, `SELECT record_json FROM repository_generations WHERE repository=? AND generation_id=?`, repository, generationID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.GenerationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.GenerationRecord{}, false, err
	}
	var record indexstore.GenerationRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return indexstore.GenerationRecord{}, false, fmt.Errorf("%w: decode generation: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	return record, true, nil
}

func updateGeneration(ctx context.Context, q queryer, record indexstore.GenerationRecord) error {
	body, err := marshalRecord(record)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE repository_generations SET
		status=?, rebuild_mode=?, input_set_digest=?, completed_at_ns=?, failure_reason=?,
		comparison_json=?, record_json=? WHERE repository=? AND generation_id=?`,
		record.Status, record.Mode, record.InputSetDigest, nullableTime(record.CompletedAt),
		record.FailureReason, nullableBytes(record.ComparisonJSON), body,
		record.Repository, record.GenerationID)
	return mapSQLError(err)
}

// GenerationScopedProjectionTables is every table a generation reset must
// clear. It is exported so a backend's tests can assert the disposable set
// stays complete as families are added.
func GenerationScopedProjectionTables() []string { return generationScopedProjectionTables() }
