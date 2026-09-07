package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) NotificationPreferences(ctx context.Context, key indexstore.NotificationPreferencesKey, generationID string) (indexstore.NotificationPreferencesRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM notification_preference_projections WHERE repository=? AND generation_id=? AND owner=?`,
		key.Repository, generationID, key.Owner).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.NotificationPreferencesRecord{}, false, nil
	}
	if err != nil {
		return indexstore.NotificationPreferencesRecord{}, false, err
	}
	record, err := decodeNotificationPreferences(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) NotificationPreferencesRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.NotificationPreferencesRecord, bool, error) {
	var owner string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT owner,record_json FROM notification_preference_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&owner, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.NotificationPreferencesRecord{}, false, nil
	}
	if err != nil {
		return indexstore.NotificationPreferencesRecord{}, false, err
	}
	key := indexstore.NotificationPreferencesKey{Repository: repository, Owner: owner}
	record, err := decodeNotificationPreferences(body, key, generationID)
	if err != nil {
		return indexstore.NotificationPreferencesRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.NotificationPreferencesRecord{}, false, fmt.Errorf("%w: notification preferences revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListNotificationPreferences(ctx context.Context, generationID string, query indexstore.NotificationPreferencesQuery) ([]indexstore.NotificationPreferencesRecord, error) {
	statement, args := notificationPreferencesSelector(`SELECT owner,record_json FROM notification_preference_projections`, generationID, query)
	statement += ` ORDER BY owner`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanNotificationPreferences(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListNotificationPreferencesRevisions(ctx context.Context, generationID string, query indexstore.NotificationPreferencesQuery) ([]indexstore.NotificationPreferencesRecord, error) {
	statement, args := notificationPreferencesSelector(`SELECT owner,record_json FROM notification_preference_revisions`, generationID, query)
	// The same (created_at, event_id) total order replaceable resolution uses,
	// so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanNotificationPreferences(ctx, generationID, query.Repository, statement, args)
}

func notificationPreferencesSelector(prefix, generationID string, query indexstore.NotificationPreferencesQuery) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Owner != "" {
		statement += ` AND owner=?`
		args = append(args, query.Owner)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	return statement, args
}

func (r *readTx) scanNotificationPreferences(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.NotificationPreferencesRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationPreferencesRecord{}
	for rows.Next() {
		var owner string
		var body []byte
		if err := rows.Scan(&owner, &body); err != nil {
			return nil, err
		}
		key := indexstore.NotificationPreferencesKey{Repository: repository, Owner: owner}
		record, err := decodeNotificationPreferences(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutNotificationPreferencesRevision(ctx context.Context, record indexstore.NotificationPreferencesRecord) error {
	canonical, err := indexstore.CanonicalNotificationPreferencesRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_preference_revisions(repository,generation_id,event_id,owner,action,enabled,route_count,mute_count,subscription_count,follow_count,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Owner,
		string(canonical.Preferences.Action), boolToInt(canonical.Preferences.Enabled),
		len(canonical.Preferences.Routes), len(canonical.Preferences.Mutes),
		len(canonical.Preferences.TaskSubscriptions), len(canonical.Preferences.ProjectFollows),
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Policy,
		canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceNotificationPreferencesProjection(ctx context.Context, record indexstore.NotificationPreferencesRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalNotificationPreferencesRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM notification_preference_projections WHERE repository=? AND generation_id=? AND owner=?`,
		"notification preferences", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Owner)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_preference_projections(repository,generation_id,owner,action,enabled,route_count,mute_count,subscription_count,follow_count,event_id,previous_event_id,author,created_at,completeness,reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,owner) DO UPDATE SET action=excluded.action,enabled=excluded.enabled,route_count=excluded.route_count,mute_count=excluded.mute_count,subscription_count=excluded.subscription_count,follow_count=excluded.follow_count,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Owner,
		string(canonical.Preferences.Action), boolToInt(canonical.Preferences.Enabled),
		len(canonical.Preferences.Routes), len(canonical.Preferences.Mutes),
		len(canonical.Preferences.TaskSubscriptions), len(canonical.Preferences.ProjectFollows),
		canonical.EventID, canonical.PreviousEventID, canonical.Author, canonical.CreatedAt,
		canonical.Completeness, string(canonical.Reason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeNotificationPreferences(body []byte, key indexstore.NotificationPreferencesKey, generationID string) (indexstore.NotificationPreferencesRecord, error) {
	record, err := decodeRecord[indexstore.NotificationPreferencesRecord](body, "notification preferences projection")
	if err != nil {
		return indexstore.NotificationPreferencesRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.NotificationPreferencesRecord{}, fmt.Errorf("%w: notification preferences identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalNotificationPreferencesRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.NotificationPreferencesRecord{}, fmt.Errorf("%w: notification preferences projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func (r *readTx) InboxState(ctx context.Context, key indexstore.InboxStateKey, generationID string) (indexstore.InboxStateRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM inbox_state_projections WHERE repository=? AND generation_id=? AND owner=? AND bucket=?`,
		key.Repository, generationID, key.Owner, key.Bucket).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.InboxStateRecord{}, false, nil
	}
	if err != nil {
		return indexstore.InboxStateRecord{}, false, err
	}
	record, err := decodeInboxState(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) InboxStateRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.InboxStateRecord, bool, error) {
	var owner, bucket string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT owner,bucket,record_json FROM inbox_state_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&owner, &bucket, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.InboxStateRecord{}, false, nil
	}
	if err != nil {
		return indexstore.InboxStateRecord{}, false, err
	}
	key := indexstore.InboxStateKey{Repository: repository, Owner: owner, Bucket: bucket}
	record, err := decodeInboxState(body, key, generationID)
	if err != nil {
		return indexstore.InboxStateRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.InboxStateRecord{}, false, fmt.Errorf("%w: inbox state revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListInboxStates(ctx context.Context, generationID string, query indexstore.InboxStateQuery) ([]indexstore.InboxStateRecord, error) {
	statement, args := inboxStateSelector(`SELECT owner,bucket,record_json FROM inbox_state_projections`, generationID, query)
	statement += ` ORDER BY owner, bucket`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanInboxStates(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListInboxStateRevisions(ctx context.Context, generationID string, query indexstore.InboxStateQuery) ([]indexstore.InboxStateRecord, error) {
	statement, args := inboxStateSelector(`SELECT owner,bucket,record_json FROM inbox_state_revisions`, generationID, query)
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanInboxStates(ctx, generationID, query.Repository, statement, args)
}

func inboxStateSelector(prefix, generationID string, query indexstore.InboxStateQuery) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Owner != "" {
		statement += ` AND owner=?`
		args = append(args, query.Owner)
	}
	if query.Bucket != "" {
		statement += ` AND bucket=?`
		args = append(args, query.Bucket)
	}
	if query.BucketKind != "" {
		statement += ` AND bucket_kind=?`
		args = append(args, string(query.BucketKind))
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	return statement, args
}

func (r *readTx) scanInboxStates(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.InboxStateRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.InboxStateRecord{}
	for rows.Next() {
		var owner, bucket string
		var body []byte
		if err := rows.Scan(&owner, &bucket, &body); err != nil {
			return nil, err
		}
		key := indexstore.InboxStateKey{Repository: repository, Owner: owner, Bucket: bucket}
		record, err := decodeInboxState(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutInboxStateRevision(ctx context.Context, record indexstore.InboxStateRecord) error {
	canonical, err := indexstore.CanonicalInboxStateRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO inbox_state_revisions(repository,generation_id,event_id,owner,bucket,bucket_kind,idempotency_key,action,read_at,snoozed_until,dismissed_at,cursor_occurred_at,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Owner,
		canonical.Key.Bucket, string(canonical.BucketKind), canonical.IdempotencyKey,
		string(canonical.State.Action), nullableInstant(canonical.State.ReadAt),
		nullableInstant(canonical.State.SnoozedUntil), nullableInstant(canonical.State.DismissedAt),
		cursorOccurredAt(canonical), canonical.PreviousEventID, canonical.Author, canonical.CreatedAt,
		canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceInboxStateProjection(ctx context.Context, record indexstore.InboxStateRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalInboxStateRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM inbox_state_projections WHERE repository=? AND generation_id=? AND owner=? AND bucket=?`,
		"inbox state", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		canonical.Key.Owner, canonical.Key.Bucket)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO inbox_state_projections(repository,generation_id,owner,bucket,bucket_kind,idempotency_key,action,read_at,snoozed_until,dismissed_at,cursor_occurred_at,event_id,previous_event_id,author,created_at,completeness,reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,owner,bucket) DO UPDATE SET bucket_kind=excluded.bucket_kind,idempotency_key=excluded.idempotency_key,action=excluded.action,read_at=excluded.read_at,snoozed_until=excluded.snoozed_until,dismissed_at=excluded.dismissed_at,cursor_occurred_at=excluded.cursor_occurred_at,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Owner, canonical.Key.Bucket,
		string(canonical.BucketKind), canonical.IdempotencyKey, string(canonical.State.Action),
		nullableInstant(canonical.State.ReadAt), nullableInstant(canonical.State.SnoozedUntil),
		nullableInstant(canonical.State.DismissedAt), cursorOccurredAt(canonical), canonical.EventID,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Completeness,
		string(canonical.Reason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeInboxState(body []byte, key indexstore.InboxStateKey, generationID string) (indexstore.InboxStateRecord, error) {
	record, err := decodeRecord[indexstore.InboxStateRecord](body, "inbox state projection")
	if err != nil {
		return indexstore.InboxStateRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.InboxStateRecord{}, fmt.Errorf("%w: inbox state identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalInboxStateRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.InboxStateRecord{}, fmt.Errorf("%w: inbox state projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func (r *readTx) NotificationDeliveryRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.NotificationDeliveryRecord, bool, error) {
	var recipient, idempotencyKey string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT recipient,idempotency_key,record_json FROM notification_delivery_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&recipient, &idempotencyKey, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.NotificationDeliveryRecord{}, false, nil
	}
	if err != nil {
		return indexstore.NotificationDeliveryRecord{}, false, err
	}
	key := indexstore.NotificationDeliveryKey{Repository: repository, Recipient: recipient, IdempotencyKey: idempotencyKey}
	record, err := decodeNotificationDelivery(body, key, generationID)
	if err != nil {
		return indexstore.NotificationDeliveryRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.NotificationDeliveryRecord{}, false, fmt.Errorf("%w: notification delivery revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListNotificationDeliveryRevisions(ctx context.Context, generationID string, query indexstore.NotificationDeliveryQuery) ([]indexstore.NotificationDeliveryRecord, error) {
	statement := `SELECT recipient,idempotency_key,record_json FROM notification_delivery_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Recipient != "" {
		statement += ` AND recipient=?`
		args = append(args, query.Recipient)
	}
	if query.IdempotencyKey != "" {
		statement += ` AND idempotency_key=?`
		args = append(args, query.IdempotencyKey)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationDeliveryRecord{}
	for rows.Next() {
		var recipient, idempotencyKey string
		var body []byte
		if err := rows.Scan(&recipient, &idempotencyKey, &body); err != nil {
			return nil, err
		}
		key := indexstore.NotificationDeliveryKey{Repository: query.Repository, Recipient: recipient, IdempotencyKey: idempotencyKey}
		record, err := decodeNotificationDelivery(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutNotificationDeliveryRevision(ctx context.Context, record indexstore.NotificationDeliveryRecord) error {
	canonical, err := indexstore.CanonicalNotificationDeliveryRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_delivery_revisions(repository,generation_id,event_id,recipient,idempotency_key,wrap_event_id,worker_identity,rule,rule_revision,channel,subject_type,subject,source_event_id,source_created_at,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Recipient,
		canonical.Key.IdempotencyKey, canonical.WrapEventID, canonical.Delivery.WorkerIdentity,
		string(canonical.Delivery.Rule), canonical.Delivery.RuleRevision, string(canonical.Delivery.Channel),
		string(canonical.Delivery.SubjectType), canonical.Delivery.Subject, canonical.Delivery.SourceEventID,
		canonical.Delivery.SourceCreatedAt, canonical.Author, canonical.CreatedAt, canonical.Policy,
		canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func decodeNotificationDelivery(body []byte, key indexstore.NotificationDeliveryKey, generationID string) (indexstore.NotificationDeliveryRecord, error) {
	record, err := decodeRecord[indexstore.NotificationDeliveryRecord](body, "notification delivery revision")
	if err != nil {
		return indexstore.NotificationDeliveryRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.NotificationDeliveryRecord{}, fmt.Errorf("%w: notification delivery identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalNotificationDeliveryRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.NotificationDeliveryRecord{}, fmt.Errorf("%w: notification delivery revision is not canonical", indexstore.ErrIntegrityViolation)
	}
	return canonical, nil
}

func (r *readTx) NotificationItem(ctx context.Context, key indexstore.NotificationDeliveryKey, generationID string) (indexstore.NotificationItemRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM notification_items WHERE repository=? AND generation_id=? AND recipient=? AND idempotency_key=?`,
		key.Repository, generationID, key.Recipient, key.IdempotencyKey).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.NotificationItemRecord{}, false, nil
	}
	if err != nil {
		return indexstore.NotificationItemRecord{}, false, err
	}
	record, err := decodeNotificationItem(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ListNotificationItems(ctx context.Context, generationID string, query indexstore.NotificationItemQuery) ([]indexstore.NotificationItemRecord, error) {
	statement := `SELECT recipient,idempotency_key,record_json FROM notification_items WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Recipient != "" {
		statement += ` AND recipient=?`
		args = append(args, query.Recipient)
	}
	if query.IdempotencyKey != "" {
		statement += ` AND idempotency_key=?`
		args = append(args, query.IdempotencyKey)
	}
	if query.Rule != "" {
		statement += ` AND rule=?`
		args = append(args, string(query.Rule))
	}
	if query.Channel != "" {
		statement += ` AND channel=?`
		args = append(args, string(query.Channel))
	}
	if query.SourceEventID != "" {
		statement += ` AND source_event_id=?`
		args = append(args, query.SourceEventID)
	}
	if query.Since != nil {
		// Strictly after the cursor, in the frozen five-component order. The
		// lexicographic comparison is written out rather than approximated by
		// occurred_at alone: two notifications can share an instant, and a
		// cursor that could not separate them would re-show or skip one at
		// every restart.
		statement += ` AND (occurred_at>? OR (occurred_at=? AND (source_event_id>? OR (source_event_id=? AND (rule_revision>? OR (rule_revision=? AND (channel>? OR (channel=? AND idempotency_key>?))))))))`
		args = append(args,
			query.Since.OccurredAt, query.Since.OccurredAt,
			query.Since.SourceEventID, query.Since.SourceEventID,
			query.Since.RuleRevision, query.Since.RuleRevision,
			string(query.Since.Channel), string(query.Since.Channel),
			query.Since.IdempotencyKey)
	}
	statement += ` ORDER BY occurred_at, source_event_id, rule_revision, channel, idempotency_key`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.NotificationItemRecord{}
	for rows.Next() {
		var recipient, idempotencyKey string
		var body []byte
		if err := rows.Scan(&recipient, &idempotencyKey, &body); err != nil {
			return nil, err
		}
		key := indexstore.NotificationDeliveryKey{Repository: query.Repository, Recipient: recipient, IdempotencyKey: idempotencyKey}
		record, err := decodeNotificationItem(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) ReplaceNotificationItemProjection(ctx context.Context, record indexstore.NotificationItemRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalNotificationItemRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM notification_items WHERE repository=? AND generation_id=? AND recipient=? AND idempotency_key=?`,
		"notification item", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		canonical.Key.Recipient, canonical.Key.IdempotencyKey)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO notification_items(repository,generation_id,recipient,idempotency_key,rule,rule_revision,channel,subject_type,subject,team,source_type,source_event_id,occurred_at,first_seen_at,completeness,reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,recipient,idempotency_key) DO UPDATE SET rule=excluded.rule,rule_revision=excluded.rule_revision,channel=excluded.channel,subject_type=excluded.subject_type,subject=excluded.subject,team=excluded.team,source_type=excluded.source_type,source_event_id=excluded.source_event_id,occurred_at=excluded.occurred_at,first_seen_at=excluded.first_seen_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Recipient,
		canonical.Key.IdempotencyKey, string(canonical.Delivery.Rule), canonical.Delivery.RuleRevision,
		string(canonical.Delivery.Channel), string(canonical.Delivery.SubjectType), canonical.Delivery.Subject,
		canonical.Delivery.Team, string(canonical.Delivery.SourceType), canonical.Delivery.SourceEventID,
		canonical.OccurredAt, canonical.FirstSeenAt, canonical.Completeness, string(canonical.Reason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeNotificationItem(body []byte, key indexstore.NotificationDeliveryKey, generationID string) (indexstore.NotificationItemRecord, error) {
	record, err := decodeRecord[indexstore.NotificationItemRecord](body, "notification item projection")
	if err != nil {
		return indexstore.NotificationItemRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.NotificationItemRecord{}, fmt.Errorf("%w: notification item identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalNotificationItemRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.NotificationItemRecord{}, fmt.Errorf("%w: notification item projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func nullableInstant(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func cursorOccurredAt(record indexstore.InboxStateRecord) any {
	if record.State.LastSeen == nil {
		return nil
	}
	return record.State.LastSeen.OccurredAt
}
