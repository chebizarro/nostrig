package sqlcore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// maxHygieneActivityLimit bounds one repository-wide activity scan. Hygiene is
// a read-only report surface, so an oversized corpus is reported as a limit
// rather than silently truncated into a partial answer.
const maxHygieneActivityLimit = 1_000_000

// ListTaskActivity returns one activity row per task projection in exactly one
// generation. The backend deliberately does not fold in checkpoint timestamps
// or decide staleness: it reports only the latest accepted operation timestamp
// so the application service owns every semantic rule.
//
// An operation counts only when its effective authorization attempt resolved to
// allowed and the requested generation recorded it as applied. A later, merely
// attempted allow never counts: the partial unique index guarantees at most one
// effective attempt per event, and only that frozen decision is authoritative.
//
// Row identity and projection revision are checked against the canonical
// record_json. Recomputing every task digest is deliberately left to
// RepositoryProjectionSnapshot so a repository-wide activity scan does not
// canonicalize the same projections twice.
// No-effect and conflict-losing operations are therefore included whenever the
// materializer accepted them, while denied, unresolved, quarantined-only,
// rejected, and pending-parent events are excluded.
func (r *readTx) ListTaskActivity(ctx context.Context, repository, generationID string, limit int) ([]indexstore.TaskActivityRecord, error) {
	repository, generationID = strings.TrimSpace(repository), strings.TrimSpace(generationID)
	if repository == "" || generationID == "" {
		return nil, fmt.Errorf("task activity repository and generation are required")
	}
	if limit < 1 || limit > maxHygieneActivityLimit {
		return nil, fmt.Errorf("task activity limit must be between 1 and %d", maxHygieneActivityLimit)
	}
	rows, err := r.q.QueryContext(ctx, `SELECT p.task_id, p.projection_revision, p.record_json,
		(SELECT MAX(v.created_at) FROM valid_events v
			WHERE v.repository=p.repository AND v.task_id=p.task_id AND v.kind=?
			AND EXISTS (SELECT 1 FROM authorization_evidence a
				WHERE a.event_id=v.event_id AND a.effective=1 AND a.resolution=?)
			AND EXISTS (SELECT 1 FROM event_generation_dispositions d
				WHERE d.repository=p.repository AND d.generation_id=p.generation_id
				AND d.event_id=v.event_id AND d.disposition=?))
		FROM task_projections p
		WHERE p.repository=? AND p.generation_id=?
		ORDER BY p.task_id
		LIMIT ?`,
		protocol.KindOperation, string(indexstore.AuthorizationAllowed), string(indexstore.DispositionApplied),
		repository, generationID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	output := make([]indexstore.TaskActivityRecord, 0)
	for rows.Next() {
		var taskID, projectionRevision string
		var body []byte
		var latest sql.NullInt64
		if err := rows.Scan(&taskID, &projectionRevision, &body, &latest); err != nil {
			return nil, err
		}
		if len(output) == limit {
			return nil, fmt.Errorf("%w: repository %s exceeds %d task projections", indexstore.ErrHygieneScanLimit, repository, limit)
		}
		record, err := decodeRecord[indexstore.TaskRecord](body, "task activity projection")
		if err != nil {
			return nil, err
		}
		if record.Key.Repository != repository || record.Key.TaskID != taskID ||
			record.ProjectionGeneration != generationID || record.ProjectionRevision != projectionRevision {
			return nil, fmt.Errorf("%w: task activity row identity disagrees with canonical record for %s", indexstore.ErrIntegrityViolation, taskID)
		}
		activity := indexstore.TaskActivityRecord{
			TaskKey:            indexstore.TaskKey{Repository: repository, TaskID: taskID},
			ProjectionRevision: projectionRevision,
		}
		if latest.Valid {
			value := latest.Int64
			activity.LatestAppliedOperationAt = &value
		}
		output = append(output, activity)
	}
	return output, rows.Err()
}
