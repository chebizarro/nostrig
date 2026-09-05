package developmentautomation

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const journalSchemaVersion = 8

//go:embed migrations/*.sql
var journalMigrations embed.FS

type SQLiteStore struct {
	db   *sql.DB
	path string
}

// OpenSQLite opens or creates the standalone automation sidecar. Existing
// corruption is returned as ErrIntegrity and the file is never removed or
// recreated. A newer user_version is always refused.
func OpenSQLite(ctx context.Context, path string) (*SQLiteStore, error) {
	path = strings.TrimSpace(path)
	if path == "" || path == ":memory:" {
		return nil, fmt.Errorf("%w: operational database path is required", ErrIntegrity)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: operational database is not a regular file", ErrIntegrity)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("%w: inspect operational database: %v", ErrIntegrity, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(filepath.Dir(path), 0o700)
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &SQLiteStore{db: db, path: path}
	if err := store.initialize(ctx); err != nil {
		db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return store, nil
}

// OpenSQLiteReadOnly opens an existing sidecar without creating, migrating, or
// changing journal pragmas. It is used by status inspection.
func OpenSQLiteReadOnly(ctx context.Context, path string) (*SQLiteStore, error) {
	path = strings.TrimSpace(path)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: operational database is not a regular file", ErrIntegrity)
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=foreign_keys(1)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &SQLiteStore{db: db, path: path}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		if err == nil {
			err = errors.New(integrity)
		}
		db.Close()
		return nil, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		return nil, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if version > journalSchemaVersion {
		db.Close()
		return nil, fmt.Errorf("%w: database version %d, supported %d", ErrTooNew, version, journalSchemaVersion)
	}
	if version < journalSchemaVersion {
		db.Close()
		return nil, fmt.Errorf("%w: database migration required", ErrIntegrity)
	}
	return store, nil
}

func (s *SQLiteStore) initialize(ctx context.Context) error {
	var integrity string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		if err == nil {
			err = errors.New(integrity)
		}
		return fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if version > journalSchemaVersion {
		return fmt.Errorf("%w: database version %d, supported %d", ErrTooNew, version, journalSchemaVersion)
	}
	for next := version + 1; next <= journalSchemaVersion; next++ {
		name := fmt.Sprintf("migrations/%04d.sql", next)
		migration, err := fs.ReadFile(journalMigrations, name)
		if err != nil {
			return fmt.Errorf("%w: missing migration %s", ErrIntegrity, name)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, string(migration)); err == nil {
			_, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", next))
		}
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply automation migration %d: %w", next, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
func (s *SQLiteStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

func (s *SQLiteStore) PutObserved(ctx context.Context, action PlannedAction, at time.Time) (ActionRecord, bool, error) {
	raw, err := json.Marshal(action)
	if err != nil {
		return ActionRecord{}, false, err
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionRecord{}, false, err
	}
	defer tx.Rollback()
	var existing []byte
	err = tx.QueryRowContext(ctx, "SELECT action_json FROM automation_actions WHERE action_key=?", action.ActionKey).Scan(&existing)
	if err == nil {
		if string(existing) != string(raw) {
			return ActionRecord{}, false, fmt.Errorf("%w: %s", ErrDuplicateKey, action.ActionKey)
		}
		if err := tx.Commit(); err != nil {
			return ActionRecord{}, false, err
		}
		record, err := s.GetAction(ctx, action.ActionKey)
		return record, true, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ActionRecord{}, false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO automation_actions(action_key,state,action_json,created_at,updated_at) VALUES(?,?,?,?,?)`, action.ActionKey, ActionObserved, raw, stamp, stamp)
	if err != nil {
		return ActionRecord{}, false, err
	}
	if action.Source.Binding != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO origin_links(source_binding,external_id,revision,action_key,created_at) VALUES(?,?,?,?,?)`, action.Source.Binding, action.Source.ExternalID, action.Source.Revision, action.ActionKey, stamp)
		if err != nil {
			return ActionRecord{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ActionRecord{}, false, err
	}
	record, err := s.GetAction(ctx, action.ActionKey)
	return record, false, err
}

func (s *SQLiteStore) RecordSigned(ctx context.Context, key string, artifact PreparedArtifact, at time.Time) (ActionRecord, error) {
	if len(artifact.InnerEventJSON) == 0 || len(artifact.GiftWrapEventJSON) == 0 || artifact.RequestEventID == "" || artifact.PublishedEventID == "" {
		return ActionRecord{}, fmt.Errorf("%w: incomplete signed artifact", ErrIntegrity)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionRecord{}, err
	}
	defer tx.Rollback()
	var inner, wrap []byte
	err = tx.QueryRowContext(ctx, "SELECT inner_event_json,gift_wrap_event_json FROM automation_actions WHERE action_key=?", key).Scan(&inner, &wrap)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ActionRecord{}, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ActionRecord{}, ErrNotFound
	}
	if inner != nil && (string(inner) != string(artifact.InnerEventJSON) || string(wrap) != string(artifact.GiftWrapEventJSON)) {
		return ActionRecord{}, fmt.Errorf("%w: signed artifact bytes changed", ErrIntegrity)
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_actions SET state=?,inner_event_json=?,gift_wrap_event_json=?,request_event_id=?,published_event_id=?,recipient=?,correlation_id=?,safe_error=NULL,updated_at=? WHERE action_key=? AND state NOT IN ('materialized','rejected','suppressed')`, ActionSigned, artifact.InnerEventJSON, artifact.GiftWrapEventJSON, artifact.RequestEventID, artifact.PublishedEventID, artifact.Recipient, artifact.CorrelationID, at.UTC().Format(time.RFC3339Nano), key)
	if err != nil {
		return ActionRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return ActionRecord{}, err
	}
	return s.GetAction(ctx, key)
}

func (s *SQLiteStore) RecordSubmission(ctx context.Context, key string, submission Submission, at time.Time) (ActionRecord, error) {
	operationIDs := canonicalOperationIDs(submission.OperationIDs)
	var operationIDsJSON []byte
	if len(operationIDs) != 0 {
		operationIDsJSON, _ = json.Marshal(operationIDs)
		var existing []byte
		if err := s.db.QueryRowContext(ctx, `SELECT ack_operation_ids FROM automation_actions WHERE action_key=?`, key).Scan(&existing); errors.Is(err, sql.ErrNoRows) {
			return ActionRecord{}, ErrNotFound
		} else if err != nil {
			return ActionRecord{}, err
		} else if existing != nil && string(existing) != string(operationIDsJSON) {
			return ActionRecord{}, fmt.Errorf("%w: ACK changed operation ID set", ErrIntegrity)
		}
	}
	if submission.ResultingOperationID != "" {
		var existing sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT resulting_operation_id FROM automation_actions WHERE action_key=?`, key).Scan(&existing); errors.Is(err, sql.ErrNoRows) {
			return ActionRecord{}, ErrNotFound
		} else if err != nil {
			return ActionRecord{}, err
		} else if existing.Valid && existing.String != "" && existing.String != submission.ResultingOperationID {
			return ActionRecord{}, fmt.Errorf("%w: ACK changed resulting operation ID", ErrIntegrity)
		}
	}
	state := ActionBlocked
	switch {
	case submission.Rejected:
		state = ActionRejected
	case submission.Conflict:
		state = ActionConflicted
	case submission.Accepted > 0 || submission.Ambiguous || submission.Acknowledged:
		state = ActionPublished
	}
	var safe []byte
	if submission.SafeError != nil {
		safe, _ = json.Marshal(submission.SafeError)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE automation_actions SET state=CASE WHEN state IN ('materialized','rejected','suppressed') THEN state ELSE ? END,ack_event_id=CASE WHEN ?<>'' THEN ? ELSE ack_event_id END,resulting_operation_id=CASE WHEN ?<>'' THEN ? ELSE resulting_operation_id END,ack_operation_ids=CASE WHEN ? IS NOT NULL THEN ? ELSE ack_operation_ids END,safe_error=CASE WHEN state='materialized' THEN safe_error ELSE ? END,updated_at=? WHERE action_key=?`, state, submission.AckEventID, submission.AckEventID, submission.ResultingOperationID, submission.ResultingOperationID, nullableBytes(operationIDsJSON), nullableBytes(operationIDsJSON), nullableBytes(safe), at.UTC().Format(time.RFC3339Nano), key)
	if err != nil {
		return ActionRecord{}, err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		if _, err := s.GetAction(ctx, key); err != nil {
			return ActionRecord{}, err
		}
	}
	return s.GetAction(ctx, key)
}

func (s *SQLiteStore) MarkMaterialized(ctx context.Context, key, eventID string, at time.Time) (ActionRecord, error) {
	var raw []byte
	if err := s.db.QueryRowContext(ctx, "SELECT action_json FROM automation_actions WHERE action_key=?", key).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return ActionRecord{}, ErrNotFound
	} else if err != nil {
		return ActionRecord{}, err
	}
	var action PlannedAction
	if err := json.Unmarshal(raw, &action); err != nil {
		return ActionRecord{}, fmt.Errorf("%w: decode action: %v", ErrIntegrity, err)
	}
	var resulting sql.NullString
	var ackOperationIDs []byte
	if err := s.db.QueryRowContext(ctx, "SELECT resulting_operation_id,ack_operation_ids FROM automation_actions WHERE action_key=?", key).Scan(&resulting, &ackOperationIDs); err != nil {
		return ActionRecord{}, err
	}
	expected := strings.TrimSpace(action.ExpectedOperationID)
	if expected == "" {
		expected = strings.TrimSpace(resulting.String)
	}
	if expected == "" {
		var candidates []string
		if json.Unmarshal(ackOperationIDs, &candidates) == nil && contains(candidates, eventID) {
			expected = eventID
		}
	}
	if expected == "" || eventID != expected || action.ExpectedOperationID != "" && resulting.String != "" && action.ExpectedOperationID != resulting.String {
		return ActionRecord{}, fmt.Errorf("%w: materialized ID is not the exact expected operation", ErrIntegrity)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE automation_actions SET state=?,resulting_operation_id=?,materialized_event_id=?,safe_error=NULL,updated_at=? WHERE action_key=?`, ActionMaterialized, eventID, eventID, at.UTC().Format(time.RFC3339Nano), key)
	if err != nil {
		return ActionRecord{}, err
	}
	return s.GetAction(ctx, key)
}

func (s *SQLiteStore) GetAction(ctx context.Context, key string) (ActionRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT state,action_json,inner_event_json,gift_wrap_event_json,request_event_id,published_event_id,recipient,correlation_id,ack_event_id,ack_operation_ids,resulting_operation_id,materialized_event_id,safe_error,created_at,updated_at FROM automation_actions WHERE action_key=?`, key)
	return scanAction(row)
}

func (s *SQLiteStore) ListActions(ctx context.Context) ([]ActionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT state,action_json,inner_event_json,gift_wrap_event_json,request_event_id,published_event_id,recipient,correlation_id,ack_event_id,ack_operation_ids,resulting_operation_id,materialized_event_id,safe_error,created_at,updated_at FROM automation_actions ORDER BY created_at,action_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActionRecord
	for rows.Next() {
		record, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scanAction(row scanner) (ActionRecord, error) {
	var record ActionRecord
	var state string
	var action, inner, wrap, ackOperationIDs, safe []byte
	var requestID, publishedID, recipient, correlation, ackID, resultingID, materializedID sql.NullString
	var created, updated string
	if err := row.Scan(&state, &action, &inner, &wrap, &requestID, &publishedID, &recipient, &correlation, &ackID, &ackOperationIDs, &resultingID, &materializedID, &safe, &created, &updated); errors.Is(err, sql.ErrNoRows) {
		return ActionRecord{}, ErrNotFound
	} else if err != nil {
		return ActionRecord{}, err
	}
	record.State = ActionState(state)
	if !record.State.Valid() {
		return ActionRecord{}, fmt.Errorf("%w: unknown action state %q", ErrIntegrity, state)
	}
	if err := json.Unmarshal(action, &record.Action); err != nil {
		return ActionRecord{}, fmt.Errorf("%w: decode action: %v", ErrIntegrity, err)
	}
	if inner != nil {
		record.Artifact = &PreparedArtifact{CLIOperation: record.Action.CLIOperation, InnerEventJSON: append([]byte(nil), inner...), GiftWrapEventJSON: append([]byte(nil), wrap...), RequestEventID: requestID.String, PublishedEventID: publishedID.String, Recipient: recipient.String, CorrelationID: correlation.String}
	}
	record.AckEventID, record.ResultingOperationID, record.MaterializedEventID = ackID.String, resultingID.String, materializedID.String
	if ackOperationIDs != nil && json.Unmarshal(ackOperationIDs, &record.ACKOperationIDs) != nil {
		return ActionRecord{}, fmt.Errorf("%w: decode ACK operation IDs", ErrIntegrity)
	}
	if safe != nil {
		var value SafeError
		if err := json.Unmarshal(safe, &value); err != nil {
			return ActionRecord{}, fmt.Errorf("%w: decode safe error: %v", ErrIntegrity, err)
		}
		record.SafeError = &value
	}
	var err error
	record.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return ActionRecord{}, fmt.Errorf("%w: created_at: %v", ErrIntegrity, err)
	}
	record.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return ActionRecord{}, fmt.Errorf("%w: updated_at: %v", ErrIntegrity, err)
	}
	return record, nil
}

func nullableBytes(value []byte) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

func canonicalOperationIDs(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func (s *SQLiteStore) SourceCursor(ctx context.Context, binding string) (string, error) {
	var cursor string
	err := s.db.QueryRowContext(ctx, `SELECT cursor FROM source_cursors WHERE source_binding=?`, binding).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return cursor, err
}

// CommitObservationBatch atomically folds a complete multi-source traversal and
// advances every cursor. Callers must not invoke it after a partial traversal.
func (s *SQLiteStore) CommitObservationBatch(ctx context.Context, cursors map[string]string, observations []Observation, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stamp := at.UTC().Format(time.RFC3339Nano)
	for _, incoming := range observations {
		if incoming.LogicalKey == "" {
			return errors.New("observation logical key is required")
		}
		merged := incoming
		var existingRaw []byte
		err := tx.QueryRowContext(ctx, `SELECT observation_json FROM logical_observations WHERE logical_key=?`, string(incoming.LogicalKey)).Scan(&existingRaw)
		if err == nil {
			var existing Observation
			if err := json.Unmarshal(existingRaw, &existing); err != nil {
				return fmt.Errorf("%w: decode observation: %v", ErrIntegrity, err)
			}
			merged, err = mergeObservations(existing, incoming)
			if err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		raw, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO logical_observations(logical_key,revision,observation_json,planned,created_at,updated_at) VALUES(?,?,?,0,?,?) ON CONFLICT(logical_key) DO UPDATE SET planned=CASE WHEN logical_observations.revision=excluded.revision THEN logical_observations.planned ELSE 0 END,planned_rule_revision=CASE WHEN logical_observations.revision=excluded.revision THEN logical_observations.planned_rule_revision ELSE NULL END,revision=excluded.revision,observation_json=excluded.observation_json,updated_at=excluded.updated_at`, string(merged.LogicalKey), merged.Reference.Revision, raw, stamp, stamp)
		if err != nil {
			return err
		}
		for _, origin := range merged.Origins {
			if origin.Source == "" || origin.ExternalID == "" || origin.Revision == "" {
				continue
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO source_origin_links(source_binding,external_id,revision,logical_key,created_at) VALUES(?,?,?,?,?) ON CONFLICT(source_binding,external_id,revision) DO NOTHING`, origin.Source, origin.ExternalID, origin.Revision, string(merged.LogicalKey), stamp)
			if err != nil {
				return err
			}
			var linked string
			if err := tx.QueryRowContext(ctx, `SELECT logical_key FROM source_origin_links WHERE source_binding=? AND external_id=? AND revision=?`, origin.Source, origin.ExternalID, origin.Revision).Scan(&linked); err != nil {
				return err
			}
			if linked != string(merged.LogicalKey) {
				return fmt.Errorf("%w: origin revision already links a different logical record", ErrDuplicateKey)
			}
		}
	}
	for binding, cursor := range cursors {
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_cursors(source_binding,cursor,updated_at) VALUES(?,?,?) ON CONFLICT(source_binding) DO UPDATE SET cursor=excluded.cursor,updated_at=excluded.updated_at`, binding, cursor, stamp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLiteStore) PendingObservations(ctx context.Context) ([]Observation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT observation_json FROM logical_observations WHERE planned=0 ORDER BY created_at,logical_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value Observation
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("%w: decode observation: %v", ErrIntegrity, err)
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
func (s *SQLiteStore) MarkObservationPlanned(ctx context.Context, key LogicalKey) error {
	return s.MarkObservationPlannedForRule(ctx, key, "")
}

func (s *SQLiteStore) PendingObservationsForRule(ctx context.Context, revision string) ([]Observation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT observation_json FROM logical_observations WHERE planned=0 OR planned_rule_revision IS NULL OR planned_rule_revision<>? ORDER BY created_at,logical_key`, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value Observation
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("%w: decode observation: %v", ErrIntegrity, err)
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) MarkObservationPlannedForRule(ctx context.Context, key LogicalKey, revision string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE logical_observations SET planned=1,planned_rule_revision=? WHERE logical_key=?`, revision, string(key))
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *SQLiteStore) AllObservations(ctx context.Context) ([]Observation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT observation_json FROM logical_observations ORDER BY created_at,logical_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var observation Observation
		if err := json.Unmarshal(raw, &observation); err != nil {
			return nil, fmt.Errorf("%w: decode observation: %v", ErrIntegrity, err)
		}
		out = append(out, observation)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) PlannerCheckpointMatches(ctx context.Context, key LogicalKey, plannerID, ruleRevision, inputDigest string) (bool, error) {
	var rule, digest string
	err := s.db.QueryRowContext(ctx, `SELECT rule_revision,input_digest FROM observation_planner_checkpoints WHERE logical_key=? AND planner_id=?`, string(key), plannerID).Scan(&rule, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && rule == ruleRevision && digest == inputDigest, err
}

func (s *SQLiteStore) RecordPlannerCheckpoint(ctx context.Context, key LogicalKey, plannerID, ruleRevision, inputDigest string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO observation_planner_checkpoints(logical_key,planner_id,rule_revision,input_digest,planned_at) VALUES(?,?,?,?,?) ON CONFLICT(logical_key,planner_id) DO UPDATE SET rule_revision=excluded.rule_revision,input_digest=excluded.input_digest,planned_at=excluded.planned_at`, string(key), plannerID, ruleRevision, inputDigest, at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) MaterializedPlannerCheckpointMatches(ctx context.Context, actionKey, plannerID, ruleRevision, inputDigest, materializedEventID string) (bool, error) {
	var rule, digest, eventID string
	err := s.db.QueryRowContext(ctx, `SELECT rule_revision,input_digest,materialized_event_id FROM materialized_planner_checkpoints WHERE action_key=? AND planner_id=?`, actionKey, plannerID).Scan(&rule, &digest, &eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && rule == ruleRevision && digest == inputDigest && eventID == materializedEventID, err
}

func (s *SQLiteStore) RecordMaterializedPlannerCheckpoint(ctx context.Context, actionKey, plannerID, ruleRevision, inputDigest, materializedEventID string, at time.Time) error {
	if actionKey == "" || plannerID == "" || ruleRevision == "" || inputDigest == "" || materializedEventID == "" {
		return errors.New("materialized planner checkpoint fields are required")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO materialized_planner_checkpoints(action_key,planner_id,rule_revision,input_digest,materialized_event_id,planned_at) VALUES(?,?,?,?,?,?) ON CONFLICT(action_key,planner_id) DO UPDATE SET rule_revision=excluded.rule_revision,input_digest=excluded.input_digest,materialized_event_id=excluded.materialized_event_id,planned_at=excluded.planned_at`, actionKey, plannerID, ruleRevision, inputDigest, materializedEventID, at.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) PutForgeWrite(ctx context.Context, record ForgeWriteRecord, at time.Time) (ForgeWriteRecord, bool, error) {
	if record.WriteKey == "" || record.ManifestActionKey == "" || record.MaterializedEventID == "" || record.RepositoryBinding == "" || record.Provider == "" || record.Kind == "" || record.Write.IdempotencyKey == "" {
		return ForgeWriteRecord{}, false, errors.New("forge write journal fields are required")
	}
	raw, err := json.Marshal(record.Write)
	if err != nil {
		return ForgeWriteRecord{}, false, err
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO forge_write_actions(write_key,manifest_action_key,materialized_event_id,repository_binding,provider,write_kind,write_json,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, record.WriteKey, record.ManifestActionKey, record.MaterializedEventID, record.RepositoryBinding, record.Provider, record.Kind, raw, ForgeWritePending, stamp, stamp)
	if err != nil {
		return ForgeWriteRecord{}, false, err
	}
	created, _ := result.RowsAffected()
	stored, err := s.ForgeWrite(ctx, record.WriteKey)
	if err != nil {
		return ForgeWriteRecord{}, false, err
	}
	storedRaw, _ := json.Marshal(stored.Write)
	if stored.ManifestActionKey != record.ManifestActionKey || stored.MaterializedEventID != record.MaterializedEventID || stored.RepositoryBinding != record.RepositoryBinding || stored.Provider != record.Provider || stored.Kind != record.Kind || !bytes.Equal(storedRaw, raw) {
		return ForgeWriteRecord{}, false, fmt.Errorf("%w: forge write key collision", ErrIntegrity)
	}
	return stored, created == 1, nil
}

func (s *SQLiteStore) ForgeWrite(ctx context.Context, key string) (ForgeWriteRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT write_key,manifest_action_key,materialized_event_id,repository_binding,provider,write_kind,write_json,state,receipt_json,safe_error_code,safe_error_message,attempts,created_at,updated_at FROM forge_write_actions WHERE write_key=?`, key)
	return scanForgeWrite(row)
}

func (s *SQLiteStore) PendingForgeWrites(ctx context.Context) ([]ForgeWriteRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT write_key,manifest_action_key,materialized_event_id,repository_binding,provider,write_kind,write_json,state,receipt_json,safe_error_code,safe_error_message,attempts,created_at,updated_at FROM forge_write_actions WHERE state IN (?,?) ORDER BY created_at,write_key`, ForgeWritePending, ForgeWriteRetryable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ForgeWriteRecord
	for rows.Next() {
		record, err := scanForgeWrite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) ForgeWrites(ctx context.Context) ([]ForgeWriteRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT write_key,manifest_action_key,materialized_event_id,repository_binding,provider,write_kind,write_json,state,receipt_json,safe_error_code,safe_error_message,attempts,created_at,updated_at FROM forge_write_actions ORDER BY created_at,write_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ForgeWriteRecord
	for rows.Next() {
		record, err := scanForgeWrite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

type forgeWriteScanner interface{ Scan(...any) error }

func scanForgeWrite(scanner forgeWriteScanner) (ForgeWriteRecord, error) {
	var record ForgeWriteRecord
	var raw, receipt []byte
	var state string
	var safeCode, safeMessage sql.NullString
	var created, updated string
	if err := scanner.Scan(&record.WriteKey, &record.ManifestActionKey, &record.MaterializedEventID, &record.RepositoryBinding, &record.Provider, &record.Kind, &raw, &state, &receipt, &safeCode, &safeMessage, &record.Attempts, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ForgeWriteRecord{}, ErrNotFound
		}
		return ForgeWriteRecord{}, err
	}
	if json.Unmarshal(raw, &record.Write) != nil {
		return ForgeWriteRecord{}, fmt.Errorf("%w: decode forge write", ErrIntegrity)
	}
	record.State = ForgeWriteState(state)
	if len(receipt) != 0 {
		var value ForgeWriteReceipt
		if json.Unmarshal(receipt, &value) != nil {
			return ForgeWriteRecord{}, fmt.Errorf("%w: decode forge receipt", ErrIntegrity)
		}
		record.Receipt = &value
	}
	if safeCode.Valid || safeMessage.Valid {
		record.SafeError = &SafeError{Code: safeCode.String, Message: safeMessage.String}
	}
	var err error
	if record.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return ForgeWriteRecord{}, fmt.Errorf("%w: forge write created time", ErrIntegrity)
	}
	if record.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return ForgeWriteRecord{}, fmt.Errorf("%w: forge write updated time", ErrIntegrity)
	}
	return record, nil
}

func (s *SQLiteStore) MarkForgeWriteApplied(ctx context.Context, key string, receipt ForgeWriteReceipt, at time.Time) error {
	if receipt.ProviderID == "" || receipt.ProviderRevision == "" {
		return errors.New("forge write receipt is incomplete")
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE forge_write_actions SET state=?,receipt_json=?,safe_error_code=NULL,safe_error_message=NULL,attempts=attempts+1,updated_at=? WHERE write_key=? AND state IN (?,?)`, ForgeWriteApplied, raw, at.UTC().Format(time.RFC3339Nano), key, ForgeWritePending, ForgeWriteRetryable)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) MarkForgeWriteRetryable(ctx context.Context, key string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE forge_write_actions SET state=?,receipt_json=NULL,safe_error_code=?,safe_error_message=?,attempts=attempts+1,updated_at=? WHERE write_key=? AND state IN (?,?)`, ForgeWriteRetryable, "forge_write_failed", "forge side effect failed; retry pending", at.UTC().Format(time.RFC3339Nano), key, ForgeWritePending, ForgeWriteRetryable)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) ObservationCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_observations`).Scan(&count)
	return count, err
}

func (s *SQLiteStore) SetSourceCursor(ctx context.Context, binding, cursor string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO source_cursors(source_binding,cursor,updated_at) VALUES(?,?,?) ON CONFLICT(source_binding) DO UPDATE SET cursor=excluded.cursor,updated_at=excluded.updated_at`, binding, cursor, at.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) RecordRebase(ctx context.Context, key string, previous, replacement PlannedAction, at time.Time) error {
	oldRaw, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	newRaw, err := json.Marshal(replacement)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO automation_rebases(action_key,ordinal,previous_action_json,replacement_action_json,created_at) SELECT ?,COALESCE(MAX(ordinal),0)+1,?,?,? FROM automation_rebases WHERE action_key=?`, key, oldRaw, newRaw, at.UTC().Format(time.RFC3339Nano), key)
	return err
}
