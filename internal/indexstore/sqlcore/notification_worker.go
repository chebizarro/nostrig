package sqlcore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) ListNotificationSources(ctx context.Context, generationID string, query indexstore.NotificationSourceQuery) ([]indexstore.NotificationSourceRecord, error) {
	statement := `SELECT record_json FROM notification_sources WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	// Arrival order and semantic order are different questions, so they are
	// different scans rather than one with a flag: a run finds new work by
	// arrival and derives it in semantic order.
	if query.AfterSequence > 0 {
		statement += ` AND input_sequence>? ORDER BY input_sequence`
		args = append(args, query.AfterSequence)
	} else {
		if query.From != nil {
			statement += ` AND (created_at>? OR (created_at=? AND event_id>=?))`
			args = append(args, query.From.CreatedAt, query.From.CreatedAt, query.From.EventID)
		}
		statement += ` ORDER BY created_at, event_id`
	}
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationSourceRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.NotificationSourceRecord](body, "notification source")
		if err != nil {
			return nil, err
		}
		if record.Repository != query.Repository || record.ProjectionGeneration != generationID {
			return nil, fmt.Errorf("%w: notification source identity disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		canonical, err := indexstore.CanonicalNotificationSourceRecord(record)
		if err != nil {
			return nil, fmt.Errorf("%w: notification source is not canonical: %v", indexstore.ErrIntegrityViolation, err)
		}
		output = append(output, canonical)
	}
	return output, rows.Err()
}

func (w *writeTx) PutNotificationSource(ctx context.Context, record indexstore.NotificationSourceRecord) error {
	canonical, err := indexstore.CanonicalNotificationSourceRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	// Idempotent on the event ID. Re-observing one source event is one source,
	// and the arrival sequence of the first observation is the one that counts:
	// moving it forward would make the event look newer than it is and hide it
	// from a rewind.
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_sources(repository,generation_id,event_id,source_type,created_at,input_sequence,task_id,subject,team,actor,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO NOTHING`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.EventID, string(canonical.SourceType),
		canonical.CreatedAt, int64(canonical.InputSequence), canonical.TaskID, canonical.Subject,
		canonical.Team, canonical.Actor, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (r *readTx) NotificationWorkerCursor(ctx context.Context, repository, generationID, workerIdentity string) (indexstore.NotificationWorkerCursor, bool, error) {
	var cursor indexstore.NotificationWorkerCursor
	var inspected, evaluatedAt, dirtyAt, updatedAt, revision int64
	var evaluatedEvent, dirtyEvent string
	err := r.q.QueryRowContext(ctx, `SELECT inspected_sequence,evaluated_created_at,evaluated_event_id,dirty_created_at,dirty_event_id,row_revision,updated_at
		FROM notification_worker_cursors WHERE repository=? AND generation_id=? AND worker_identity=?`,
		repository, generationID, workerIdentity).
		Scan(&inspected, &evaluatedAt, &evaluatedEvent, &dirtyAt, &dirtyEvent, &revision, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.NotificationWorkerCursor{}, false, nil
	}
	if err != nil {
		return indexstore.NotificationWorkerCursor{}, false, err
	}
	cursor = indexstore.NotificationWorkerCursor{
		Repository: repository, ProjectionGeneration: generationID, WorkerIdentity: workerIdentity,
		InspectedSequence: uint64(inspected),
		Evaluated:         indexstore.NotificationSourceCursor{CreatedAt: evaluatedAt, EventID: evaluatedEvent},
		Dirty:             indexstore.NotificationSourceCursor{CreatedAt: dirtyAt, EventID: dirtyEvent},
		RowRevision:       uint64(revision), UpdatedAt: updatedAt,
	}
	return cursor, true, nil
}

func (w *writeTx) ReplaceNotificationWorkerCursor(ctx context.Context, cursor indexstore.NotificationWorkerCursor, expected uint64) (uint64, error) {
	if cursor.Repository == "" || cursor.ProjectionGeneration == "" || strings.TrimSpace(cursor.WorkerIdentity) == "" {
		return 0, fmt.Errorf("%w: notification worker cursor identity is incomplete", indexstore.ErrCorruptCanonicalJSON)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM notification_worker_cursors WHERE repository=? AND generation_id=? AND worker_identity=?`,
		"notification worker cursor", expected, cursor.Repository, cursor.ProjectionGeneration, cursor.WorkerIdentity)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_worker_cursors(repository,generation_id,worker_identity,inspected_sequence,evaluated_created_at,evaluated_event_id,dirty_created_at,dirty_event_id,row_revision,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,worker_identity) DO UPDATE SET inspected_sequence=excluded.inspected_sequence,evaluated_created_at=excluded.evaluated_created_at,evaluated_event_id=excluded.evaluated_event_id,dirty_created_at=excluded.dirty_created_at,dirty_event_id=excluded.dirty_event_id,row_revision=excluded.row_revision,updated_at=excluded.updated_at`,
		cursor.Repository, cursor.ProjectionGeneration, cursor.WorkerIdentity, int64(cursor.InspectedSequence),
		cursor.Evaluated.CreatedAt, cursor.Evaluated.EventID, cursor.Dirty.CreatedAt, cursor.Dirty.EventID,
		revision, cursor.UpdatedAt)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return revision, nil
}

func (r *readTx) ListNotificationPendingDerivations(ctx context.Context, generationID string, query indexstore.NotificationPendingQuery) ([]indexstore.NotificationPendingDerivation, error) {
	statement := `SELECT worker_identity,source_event_id,source_created_at,reasons,attempts,first_seen_at,updated_at
		FROM notification_pending_derivations WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.WorkerIdentity != "" {
		statement += ` AND worker_identity=?`
		args = append(args, query.WorkerIdentity)
	}
	statement += ` ORDER BY source_created_at, source_event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationPendingDerivation{}
	for rows.Next() {
		record := indexstore.NotificationPendingDerivation{
			Repository: query.Repository, ProjectionGeneration: generationID,
		}
		var reasons string
		var attempts int64
		if err := rows.Scan(&record.WorkerIdentity, &record.SourceEventID, &record.SourceCreatedAt,
			&reasons, &attempts, &record.FirstSeenAt, &record.UpdatedAt); err != nil {
			return nil, err
		}
		record.Attempts = uint64(attempts)
		if reasons != "" {
			if err := json.Unmarshal([]byte(reasons), &record.Reasons); err != nil {
				return nil, fmt.Errorf("%w: decode pending reasons: %v", indexstore.ErrCorruptCanonicalJSON, err)
			}
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutNotificationPendingDerivation(ctx context.Context, record indexstore.NotificationPendingDerivation) error {
	if record.Repository == "" || record.ProjectionGeneration == "" || record.SourceEventID == "" {
		return fmt.Errorf("%w: pending derivation identity is incomplete", indexstore.ErrCorruptCanonicalJSON)
	}
	reasons, err := json.Marshal(indexstore.SortedReasons(record.Reasons))
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_pending_derivations(repository,generation_id,worker_identity,source_event_id,source_created_at,reasons,attempts,first_seen_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,worker_identity,source_event_id) DO UPDATE SET reasons=excluded.reasons,attempts=notification_pending_derivations.attempts+1,updated_at=excluded.updated_at`,
		record.Repository, record.ProjectionGeneration, record.WorkerIdentity, record.SourceEventID,
		record.SourceCreatedAt, string(reasons), int64(record.Attempts), record.FirstSeenAt, record.UpdatedAt)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ClearNotificationPendingDerivation(ctx context.Context, repository, generationID, workerIdentity, sourceEventID string) error {
	_, err := w.q.ExecContext(ctx, `DELETE FROM notification_pending_derivations
		WHERE repository=? AND generation_id=? AND worker_identity=? AND source_event_id=?`,
		repository, generationID, workerIdentity, sourceEventID)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (r *readTx) ListNotificationAdapterJobs(ctx context.Context, generationID string, query indexstore.NotificationAdapterQuery) ([]indexstore.NotificationAdapterJob, error) {
	statement := `SELECT record_json FROM notification_adapter_outbox WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.State != "" {
		statement += ` AND state=?`
		args = append(args, string(query.State))
	}
	if query.DueAt > 0 {
		statement += ` AND next_attempt_at<=?`
		args = append(args, query.DueAt)
	}
	statement += ` ORDER BY next_attempt_at, recipient, idempotency_key, channel, target_ref`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationAdapterJob{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.NotificationAdapterJob](body, "notification adapter job")
		if err != nil {
			return nil, err
		}
		canonical, err := indexstore.CanonicalNotificationAdapterJob(record)
		if err != nil {
			return nil, fmt.Errorf("%w: adapter job is not canonical: %v", indexstore.ErrIntegrityViolation, err)
		}
		output = append(output, canonical)
	}
	return output, rows.Err()
}

func (w *writeTx) PutNotificationAdapterJob(ctx context.Context, job indexstore.NotificationAdapterJob) error {
	canonical, err := indexstore.CanonicalNotificationAdapterJob(job)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	// Creation is idempotent and update is explicit: a completion hook that ran
	// twice must not reset a job that has already been attempted, or a crash
	// during delivery would restart the retry budget every time.
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_adapter_outbox(repository,generation_id,recipient,idempotency_key,channel,target_ref,state,attempts,next_attempt_at,last_error,created_at,updated_at,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,recipient,idempotency_key,channel,target_ref) DO UPDATE SET
			state=excluded.state,attempts=excluded.attempts,next_attempt_at=excluded.next_attempt_at,
			last_error=excluded.last_error,updated_at=excluded.updated_at,record_json=excluded.record_json
		WHERE excluded.attempts>=notification_adapter_outbox.attempts`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.Recipient, canonical.IdempotencyKey,
		string(canonical.Channel), canonical.TargetRef, string(canonical.State), int64(canonical.Attempts),
		canonical.NextAttemptAt, canonical.LastError, canonical.CreatedAt, canonical.UpdatedAt, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}
