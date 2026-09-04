package notificationworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TimerJobState is the durable lifecycle of one SLA deadline.
type TimerJobState string

const (
	TimerJobScheduled         TimerJobState = "scheduled"
	TimerJobBlocked           TimerJobState = "blocked"
	TimerJobReady             TimerJobState = "ready"
	TimerJobDelivered         TimerJobState = "delivered"
	TimerJobSettledNoDelivery TimerJobState = "settled-no-delivery"
	TimerJobCancelled         TimerJobState = "cancelled"
)

func (s TimerJobState) valid() bool {
	switch s {
	case TimerJobScheduled, TimerJobBlocked, TimerJobReady, TimerJobDelivered, TimerJobSettledNoDelivery, TimerJobCancelled:
		return true
	default:
		return false
	}
}

// TimerJob is one claimed durable timer. Evaluation is populated exactly when
// the complete candidate set has been frozen before publication.
type TimerJob struct {
	Source     protocol.NotificationTimerSourceV1
	Generation string
	State      TimerJobState
	Evaluation []notification.Candidate
	LeaseOwner string
	LeaseUntil int64
	Attempts   int
}

// TimerReconcileResult reports how a complete source snapshot changed the queue.
type TimerReconcileResult struct {
	Scheduled int
	Cancelled int
}

// TimerStore is the durability boundary of the due-time scheduler.
type TimerStore interface {
	Reconcile(ctx context.Context, repository, generation string, sources []protocol.NotificationTimerSourceV1, at int64) (TimerReconcileResult, error)
	ClaimDue(ctx context.Context, repository, leaseOwner string, at int64, lease time.Duration, limit int) ([]TimerJob, error)
	FreezeEvaluation(ctx context.Context, timerID, leaseOwner string, candidates []notification.Candidate, at int64) error
	Release(ctx context.Context, timerID, leaseOwner string, state TimerJobState, lastError string, at int64) error
	Close() error
}

// SQLiteTimerStore is a worker-owned sidecar. It deliberately does not add a
// migration or interface to the projection index: timers are durable operational
// state, while intake projections remain rebuildable signed-state material.
type SQLiteTimerStore struct{ db *sql.DB }

// OpenSQLiteTimerStore opens (or creates) the independent timer sidecar.
func OpenSQLiteTimerStore(ctx context.Context, path string) (*SQLiteTimerStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("notification timer database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create notification timer database directory: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29&_pragma=foreign_keys%28ON%29"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open notification timer database: %w", err)
	}
	db.SetMaxOpenConns(4)
	store := &SQLiteTimerStore{db: db}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *SQLiteTimerStore) migrate(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("notification timer store is closed")
	}
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS notification_timer_schema (
  version INTEGER PRIMARY KEY CHECK(version = 1),
  installed_at INTEGER NOT NULL
);
INSERT OR IGNORE INTO notification_timer_schema(version, installed_at) VALUES (1, unixepoch());
CREATE TABLE IF NOT EXISTS notification_timer_jobs (
  timer_id TEXT PRIMARY KEY,
  repository TEXT NOT NULL,
  generation_id TEXT NOT NULL,
  due_at INTEGER NOT NULL,
  source_json BLOB NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('scheduled','blocked','ready','delivered','settled-no-delivery','cancelled')),
  evaluation_json BLOB,
  evaluation_at INTEGER NOT NULL DEFAULT 0,
  lease_owner TEXT NOT NULL DEFAULT '',
  lease_until INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS notification_timer_due
  ON notification_timer_jobs(repository, state, due_at, timer_id);
`)
	if err != nil {
		return fmt.Errorf("migrate notification timer database: %w", err)
	}
	return nil
}

func (s *SQLiteTimerStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Reconcile applies a complete deterministic timer-source snapshot. Missing
// unfinished timers are cancelled; ready and terminal audit rows are retained.
func (s *SQLiteTimerStore) Reconcile(ctx context.Context, repository, generation string, sources []protocol.NotificationTimerSourceV1, at int64) (TimerReconcileResult, error) {
	if s == nil || s.db == nil || repository == "" || generation == "" || at <= 0 {
		return TimerReconcileResult{}, fmt.Errorf("notification timer reconciliation is incomplete")
	}
	canonical := make([]protocol.NotificationTimerSourceV1, len(sources))
	seen := make(map[string]struct{}, len(sources))
	for index, source := range sources {
		value, err := protocol.CanonicalNotificationTimerSourceV1(source)
		if err != nil {
			return TimerReconcileResult{}, err
		}
		if value.Repository != repository {
			return TimerReconcileResult{}, fmt.Errorf("timer %s belongs to another repository", value.TimerID)
		}
		if _, duplicate := seen[value.TimerID]; duplicate {
			return TimerReconcileResult{}, fmt.Errorf("timer snapshot repeats %s", value.TimerID)
		}
		seen[value.TimerID] = struct{}{}
		canonical[index] = value
	}
	sort.Slice(canonical, func(i, j int) bool { return canonical[i].TimerID < canonical[j].TimerID })

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TimerReconcileResult{}, err
	}
	defer tx.Rollback()
	result := TimerReconcileResult{}
	for _, source := range canonical {
		encoded, err := json.Marshal(source)
		if err != nil {
			return TimerReconcileResult{}, err
		}
		var existing []byte
		var existingState string
		err = tx.QueryRowContext(ctx, `SELECT source_json,state FROM notification_timer_jobs WHERE timer_id=?`, source.TimerID).Scan(&existing, &existingState)
		switch {
		case err == sql.ErrNoRows:
			_, err = tx.ExecContext(ctx, `INSERT INTO notification_timer_jobs
(timer_id,repository,generation_id,due_at,source_json,state,created_at,updated_at)
VALUES(?,?,?,?,?,'scheduled',?,?)`, source.TimerID, repository, generation, source.DeadlineAt+1, encoded, at, at)
			if err != nil {
				return TimerReconcileResult{}, err
			}
			result.Scheduled++
		case err != nil:
			return TimerReconcileResult{}, err
		case string(existing) != string(encoded):
			return TimerReconcileResult{}, fmt.Errorf("timer %s changed immutable source definition", source.TimerID)
		default:
			if _, err = tx.ExecContext(ctx, `UPDATE notification_timer_jobs
SET generation_id=?,state=CASE WHEN state='cancelled' THEN 'scheduled' ELSE state END,updated_at=? WHERE timer_id=?`, generation, at, source.TimerID); err != nil {
				return TimerReconcileResult{}, err
			}
			if existingState == string(TimerJobCancelled) {
				result.Scheduled++
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT timer_id FROM notification_timer_jobs
WHERE repository=? AND state IN ('scheduled','blocked') ORDER BY timer_id`, repository)
	if err != nil {
		return TimerReconcileResult{}, err
	}
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return TimerReconcileResult{}, err
		}
		if _, ok := seen[id]; !ok {
			stale = append(stale, id)
		}
	}
	if err := rows.Close(); err != nil {
		return TimerReconcileResult{}, err
	}
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_timer_jobs
SET state='cancelled',lease_owner='',lease_until=0,updated_at=? WHERE timer_id=?`, at, id); err != nil {
			return TimerReconcileResult{}, err
		}
		result.Cancelled++
	}
	if err := tx.Commit(); err != nil {
		return TimerReconcileResult{}, err
	}
	return result, nil
}

// ClaimDue leases due or already-frozen work in stable due/id order. Conditional
// updates make concurrent processes compete for each row instead of both owning it.
func (s *SQLiteTimerStore) ClaimDue(ctx context.Context, repository, leaseOwner string, at int64, lease time.Duration, limit int) ([]TimerJob, error) {
	if s == nil || s.db == nil || repository == "" || strings.TrimSpace(leaseOwner) == "" || at <= 0 || lease <= 0 || limit <= 0 {
		return nil, fmt.Errorf("notification timer claim is incomplete")
	}
	leaseSeconds := int64(lease / time.Second)
	if leaseSeconds < 1 {
		leaseSeconds = 1
	}
	// One UPDATE...RETURNING statement owns both selection and lease acquisition.
	// A read-then-update transaction lets two deferred SQLite transactions each
	// hold a shared lock and then deadlock while upgrading it.
	rows, err := s.db.QueryContext(ctx, `UPDATE notification_timer_jobs
SET lease_owner=?,lease_until=?,attempts=attempts+1,updated_at=?
WHERE timer_id IN (
	SELECT timer_id FROM notification_timer_jobs
	WHERE repository=? AND state IN ('scheduled','blocked','ready') AND due_at<=? AND lease_until<=?
	ORDER BY due_at,timer_id LIMIT ?
)
AND lease_until<=?
RETURNING generation_id,state,source_json,evaluation_json,attempts`,
		leaseOwner, at+leaseSeconds, at, repository, at, at, limit, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []TimerJob
	for rows.Next() {
		var generation, state string
		var encodedSource, encodedEvaluation []byte
		var attempts int
		if err := rows.Scan(&generation, &state, &encodedSource, &encodedEvaluation, &attempts); err != nil {
			return nil, err
		}
		var source protocol.NotificationTimerSourceV1
		if err := json.Unmarshal(encodedSource, &source); err != nil {
			return nil, fmt.Errorf("decode timer source: %w", err)
		}
		job := TimerJob{Source: source, Generation: generation, State: TimerJobState(state), LeaseOwner: leaseOwner, LeaseUntil: at + leaseSeconds, Attempts: attempts}
		if len(encodedEvaluation) != 0 {
			if err := json.Unmarshal(encodedEvaluation, &job.Evaluation); err != nil {
				return nil, fmt.Errorf("decode timer evaluation %s: %w", source.TimerID, err)
			}
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].Source.DeadlineAt != jobs[j].Source.DeadlineAt {
			return jobs[i].Source.DeadlineAt < jobs[j].Source.DeadlineAt
		}
		return jobs[i].Source.TimerID < jobs[j].Source.TimerID
	})
	return jobs, nil
}

// FreezeEvaluation durably records the complete candidate set before any
// publication. A retry therefore republishes the same set even if preferences
// change after a partial attempt.
func (s *SQLiteTimerStore) FreezeEvaluation(ctx context.Context, timerID, leaseOwner string, candidates []notification.Candidate, at int64) error {
	encoded, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE notification_timer_jobs
SET state='ready',evaluation_json=?,evaluation_at=?,last_error='',updated_at=?
WHERE timer_id=? AND lease_owner=? AND state IN ('scheduled','blocked')`, encoded, at, at, timerID, leaseOwner)
	if err != nil {
		return err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return fmt.Errorf("timer %s is not leased for evaluation", timerID)
	}
	return nil
}

// Release completes or releases one leased job.
func (s *SQLiteTimerStore) Release(ctx context.Context, timerID, leaseOwner string, state TimerJobState, lastError string, at int64) error {
	if !state.valid() {
		return fmt.Errorf("timer release state %q is invalid", state)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE notification_timer_jobs
SET state=?,lease_owner='',lease_until=0,last_error=?,updated_at=? WHERE timer_id=? AND lease_owner=?`,
		string(state), lastError, at, timerID, leaseOwner)
	if err != nil {
		return err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return fmt.Errorf("timer %s is not leased by %s", timerID, leaseOwner)
	}
	return nil
}
