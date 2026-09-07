package sqlcore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func decodeRecord[T any](body []byte, label string) (T, error) {
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		return value, fmt.Errorf("%w: decode %s: %v", indexstore.ErrCorruptCanonicalJSON, label, err)
	}
	return value, nil
}

func (r *readTx) ActiveGeneration(ctx context.Context, repository string) (string, bool, error) {
	var generation string
	err := r.q.QueryRowContext(ctx, `SELECT generation_id FROM active_generations WHERE repository=?`, repository).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return generation, err == nil, err
}

func (r *readTx) ValidEvent(ctx context.Context, eventID string) (indexstore.ValidEventRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM valid_events WHERE event_id=?`, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ValidEventRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ValidEventRecord{}, false, err
	}
	record, err := decodeRecord[indexstore.ValidEventRecord](body, "valid event")
	return record, err == nil, err
}

func (r *readTx) RejectedInput(ctx context.Context, rawDigest string) (indexstore.RejectedInputRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM rejected_inputs WHERE raw_digest=?`, rawDigest).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RejectedInputRecord{}, false, nil
	}
	if err != nil {
		return indexstore.RejectedInputRecord{}, false, err
	}
	record, err := decodeRecord[indexstore.RejectedInputRecord](body, "rejected input")
	return record, err == nil, err
}

func (r *readTx) AuthorizationEvidence(ctx context.Context, eventID string) ([]indexstore.AuthorizationEvidence, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM authorization_evidence WHERE event_id=? ORDER BY attempt_sequence`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.AuthorizationEvidence, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.AuthorizationEvidence](body, "authorization evidence")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) Quarantine(ctx context.Context, eventID string) (indexstore.QuarantineRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM event_quarantine WHERE event_id=?`, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.QuarantineRecord{}, false, nil
	}
	if err != nil {
		return indexstore.QuarantineRecord{}, false, err
	}
	record, err := decodeRecord[indexstore.QuarantineRecord](body, "quarantine")
	return record, err == nil, err
}

func (r *readTx) Task(ctx context.Context, key indexstore.TaskKey, generation string) (indexstore.TaskRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM task_projections
		WHERE repository=? AND generation_id=? AND task_id=?`, key.Repository, generation, key.TaskID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.TaskRecord{}, false, nil
	}
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	record, err := decodeRecord[indexstore.TaskRecord](body, "task projection")
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	if err := verifyTaskRecordCanonical(record); err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	return record, true, nil
}

// verifyTaskRecordCanonical refuses a served task row whose derived digests
// disagree with its own content.
//
// It exists because the repository-wide snapshot read had this check and the
// single-record read -- the one that answers a task show, an API query, and
// every evidence qualification -- did not. A row corrupted by anything that
// bypassed the writer (bit rot, a damaged restore, a manual edit, a future
// writer with a bug) was therefore refused when a rebuild compared generations
// and served as authoritative when a caller asked for the task. That asymmetry
// is exactly the silent-drift class: the cheaper and more frequent read was the
// one that trusted the row.
//
// The cost is one recanonicalization per served task, which is what the
// snapshot read already pays per task. A digest that is cheap to recompute and
// never checked is not an integrity guarantee, it is a comment.
func verifyTaskRecordCanonical(record indexstore.TaskRecord) error {
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		return fmt.Errorf("%w: canonicalize task %s: %v", indexstore.ErrIntegrityViolation, record.Key.TaskID, err)
	}
	if canonical.SnapshotDigest != record.SnapshotDigest || canonical.ReplayBasisDigest != record.ReplayBasisDigest ||
		canonical.FrontierDigest != record.FrontierDigest || canonical.ConflictsDigest != record.ConflictsDigest ||
		canonical.DependenciesDigest != record.DependenciesDigest || canonical.PendingDigest != record.PendingDigest ||
		canonical.CommentsDigest != record.CommentsDigest || canonical.CommentRevisionsDigest != record.CommentRevisionsDigest ||
		canonical.QueryDigest != record.QueryDigest || canonical.ProjectionRevision != record.ProjectionRevision ||
		canonical.PendingCount != record.PendingCount {
		return fmt.Errorf("%w: task projection digests disagree for %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	return nil
}

func (r *readTx) ListComments(ctx context.Context, key indexstore.TaskKey, generation string, query indexstore.CommentQuery) ([]indexstore.CommentProjection, error) {
	if query.Mode != "" && query.Mode != protocol.CommentModeComment && query.Mode != protocol.CommentModeNote {
		return nil, fmt.Errorf("unsupported comment mode %q", query.Mode)
	}
	rows, err := r.q.QueryContext(ctx, `SELECT comment_id, mode, parent_id, creator, created_at,
		current_revision_id, deleted, sort_ordinal, canonical_json, record_json
		FROM task_comments
		WHERE repository=? AND generation_id=? AND task_id=?
		AND (?='' OR mode=?) AND (?=1 OR deleted=0)
		ORDER BY sort_ordinal, comment_id`, key.Repository, generation, key.TaskID,
		query.Mode, query.Mode, query.IncludeDeleted)
	if err != nil {
		return nil, err
	}
	output := make([]indexstore.CommentProjection, 0)
	for rows.Next() {
		var id, mode, parent, creator, currentRevision string
		var createdAt, ordinal int64
		var deleted bool
		var canonicalJSON, body []byte
		if err := rows.Scan(&id, &mode, &parent, &creator, &createdAt, &currentRevision,
			&deleted, &ordinal, &canonicalJSON, &body); err != nil {
			rows.Close()
			return nil, err
		}
		record, err := decodeRecord[indexstore.CommentRecord](body, "comment")
		if err != nil {
			rows.Close()
			return nil, err
		}
		canonical, err := indexstore.CanonicalCommentRecord(record)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: canonicalize comment %s: %v", indexstore.ErrIntegrityViolation, id, err)
		}
		storedCanonical, err := indexstore.CanonicalJSON(canonicalJSON)
		if err != nil || !bytes.Equal(storedCanonical, canonical.CanonicalJSON) || canonical.Task != key ||
			canonical.ID != id || string(canonical.Mode) != mode || canonical.ParentID != parent ||
			canonical.Creator != creator || canonical.CreatedAt != createdAt ||
			canonical.CurrentRevisionID != currentRevision || canonical.Deleted != deleted ||
			canonical.SortOrdinal != ordinal {
			rows.Close()
			return nil, fmt.Errorf("%w: comment row disagrees with canonical record for %s", indexstore.ErrIntegrityViolation, id)
		}
		output = append(output, indexstore.CommentProjection{Current: canonical, Revisions: []indexstore.CommentRevisionRecord{}})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range output {
		commentID := output[i].Current.ID
		revisionRows, err := r.q.QueryContext(ctx, `SELECT revision_event_id, action, actor, created_at,
			revision_ordinal, moderated, canonical_json, record_json
			FROM task_comment_revisions
			WHERE repository=? AND generation_id=? AND task_id=? AND comment_id=?
			ORDER BY revision_ordinal, revision_event_id`, key.Repository, generation, key.TaskID, commentID)
		if err != nil {
			return nil, err
		}
		for revisionRows.Next() {
			var revisionID, action, actor string
			var createdAt, ordinal int64
			var moderated bool
			var canonicalJSON, body []byte
			if err := revisionRows.Scan(&revisionID, &action, &actor, &createdAt, &ordinal,
				&moderated, &canonicalJSON, &body); err != nil {
				revisionRows.Close()
				return nil, err
			}
			record, err := decodeRecord[indexstore.CommentRevisionRecord](body, "comment revision")
			if err != nil {
				revisionRows.Close()
				return nil, err
			}
			canonical, err := indexstore.CanonicalCommentRevisionRecord(record)
			if err != nil {
				revisionRows.Close()
				return nil, fmt.Errorf("%w: canonicalize comment revision %s: %v", indexstore.ErrIntegrityViolation, revisionID, err)
			}
			storedCanonical, err := indexstore.CanonicalJSON(canonicalJSON)
			if err != nil || !bytes.Equal(storedCanonical, canonical.CanonicalJSON) || canonical.Task != key ||
				canonical.CommentID != commentID || canonical.RevisionEventID != revisionID ||
				string(canonical.Action) != action || canonical.Signer != actor ||
				canonical.CreatedAt != createdAt || canonical.RevisionOrdinal != ordinal ||
				canonical.Moderated != moderated {
				revisionRows.Close()
				return nil, fmt.Errorf("%w: comment revision row disagrees with canonical record for %s", indexstore.ErrIntegrityViolation, revisionID)
			}
			output[i].Revisions = append(output[i].Revisions, canonical)
		}
		if err := revisionRows.Err(); err != nil {
			revisionRows.Close()
			return nil, err
		}
		if err := revisionRows.Close(); err != nil {
			return nil, err
		}
	}
	return output, nil
}

func (r *readTx) RepositoryProjectionSnapshot(ctx context.Context, repository, generationID string) (indexstore.RepositoryProjectionSnapshot, error) {
	result := indexstore.RepositoryProjectionSnapshot{
		Repository: repository, GenerationID: generationID,
		Tasks: []indexstore.TaskRecord{}, Memories: []indexstore.MemoryRecord{}, Formulas: []indexstore.FormulaRecord{}, MoleculeRuns: []indexstore.MoleculeRunRecord{}, GateStates: []indexstore.GateStateRecord{}, Dependencies: []indexstore.DependencyRecord{},
		Organizations: []indexstore.OrganizationRecord{}, Teams: []indexstore.TeamRecord{}, RoleGrants: []indexstore.RoleGrantRecord{}, TeamSecurity: []indexstore.TeamSecurityRecord{},
	}
	rows, err := r.q.QueryContext(ctx, `SELECT task_id, record_json FROM task_projections
		WHERE repository=? AND generation_id=? ORDER BY task_id`, repository, generationID)
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	embedded := make(map[string][]byte)
	for rows.Next() {
		var taskID string
		var body []byte
		if err := rows.Scan(&taskID, &body); err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		record, err := decodeRecord[indexstore.TaskRecord](body, "repository task projection")
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		if record.Key.Repository != repository || record.Key.TaskID != taskID || record.ProjectionGeneration != generationID {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: task projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		canonical, err := indexstore.CanonicalTaskRecord(record)
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: canonicalize task %s: %v", indexstore.ErrIntegrityViolation, taskID, err)
		}
		// The same guard the single-record read applies. Sharing it is what keeps
		// the two reads from disagreeing about whether a row is trustworthy.
		if err := verifyTaskRecordCanonical(record); err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		for _, dependency := range canonical.Dependencies {
			key := dependencyKey(dependency.Source.TaskID, dependency.EdgeID)
			if _, duplicate := embedded[key]; duplicate {
				rows.Close()
				return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: duplicate embedded dependency %s", indexstore.ErrIntegrityViolation, dependency.EdgeID)
			}
			encoded, err := json.Marshal(dependency)
			if err != nil {
				rows.Close()
				return indexstore.RepositoryProjectionSnapshot{}, err
			}
			embedded[key] = encoded
		}
		result.Tasks = append(result.Tasks, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}

	rows, err = r.q.QueryContext(ctx, `SELECT source_task_id, edge_id, target_task_id,
		dependency_type, edge_json, record_json FROM task_dependencies
		WHERE repository=? AND generation_id=? ORDER BY source_task_id, edge_id`, repository, generationID)
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	for rows.Next() {
		var sourceTaskID, edgeID, targetTaskID, dependencyType string
		var edgeJSON, body []byte
		if err := rows.Scan(&sourceTaskID, &edgeID, &targetTaskID, &dependencyType, &edgeJSON, &body); err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		record, err := decodeRecord[indexstore.DependencyRecord](body, "repository dependency")
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		canonicalEdge, err := indexstore.CanonicalJSON(edgeJSON)
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: dependency edge JSON: %v", indexstore.ErrIntegrityViolation, err)
		}
		canonicalRecordEdge, err := indexstore.CanonicalJSON(record.CanonicalJSON)
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: dependency record JSON: %v", indexstore.ErrIntegrityViolation, err)
		}
		if !bytes.Equal(canonicalEdge, canonicalRecordEdge) || record.Source.Repository != repository ||
			record.Source.TaskID != sourceTaskID || record.EdgeID != edgeID ||
			record.TargetTaskID != targetTaskID || record.Type != dependencyType {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: dependency row disagrees with canonical record for %s", indexstore.ErrIntegrityViolation, edgeID)
		}
		var edge protocol.TaskDependency
		if err := json.Unmarshal(canonicalEdge, &edge); err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: decode dependency edge %s: %v", indexstore.ErrIntegrityViolation, edgeID, err)
		}
		if edge.EdgeID != edgeID || edge.Source != sourceTaskID || edge.Target != targetTaskID || edge.Type != dependencyType {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: flattened dependency columns disagree with edge JSON for %s", indexstore.ErrIntegrityViolation, edgeID)
		}
		record.CanonicalJSON = canonicalRecordEdge
		encoded, err := json.Marshal(record)
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		key := dependencyKey(sourceTaskID, edgeID)
		embeddedJSON, ok := embedded[key]
		if !ok || !bytes.Equal(encoded, embeddedJSON) {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: dependency child row disagrees with task projection for %s", indexstore.ErrIntegrityViolation, edgeID)
		}
		delete(embedded, key)
		result.Dependencies = append(result.Dependencies, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if len(embedded) != 0 {
		return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: task projection dependency has no child row", indexstore.ErrIntegrityViolation)
	}
	result.Memories, err = r.ListMemories(ctx, generationID, indexstore.MemoryQuery{Repository: repository, IncludeDeleted: true})
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	formulaPage, err := r.ListFormulas(ctx, generationID, indexstore.FormulaQuery{Repository: repository})
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	result.Formulas = formulaPage.Formulas
	moleculePage, err := r.ListMoleculeRuns(ctx, generationID, indexstore.MoleculeRunQuery{Repository: repository})
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	result.MoleculeRuns = moleculePage.Runs
	rows, err = r.q.QueryContext(ctx, `SELECT source_task_id,gate_id,record_json FROM gate_state_projections WHERE repository=? AND generation_id=? ORDER BY source_task_id,gate_id`, repository, generationID)
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	for rows.Next() {
		var taskID, gateID string
		var raw []byte
		if err := rows.Scan(&taskID, &gateID, &raw); err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		record, err := decodeRecord[indexstore.GateStateRecord](raw, "repository gate state")
		if err != nil {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, err
		}
		key := indexstore.GateKey{Repository: repository, SourceTaskID: taskID, GateID: gateID}
		if record.Key != key || record.ProjectionGeneration != generationID {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: gate projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		canonical := indexstore.CanonicalGateStateRecord(record)
		if canonical.ProjectionDigest != record.ProjectionDigest {
			rows.Close()
			return indexstore.RepositoryProjectionSnapshot{}, fmt.Errorf("%w: gate projection is not canonical", indexstore.ErrIntegrityViolation)
		}
		canonical.RowRevision = record.RowRevision
		result.GateStates = append(result.GateStates, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	// Team-policy projections join the repository snapshot so a rebuild
	// comparison cannot declare two generations equivalent while their
	// organization, team, grant, or security state differs.
	teamPolicy, err := r.TeamPolicySnapshot(ctx, repository, generationID, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	result.Organizations = teamPolicy.Organizations
	result.Teams = teamPolicy.Teams
	result.RoleGrants = teamPolicy.RoleGrants
	result.TeamSecurity = teamPolicy.TeamSecurity
	// Project projections join for the same reason: a rebuild that re-derived a
	// different current project or a different folded health must not be able to
	// compare equal to the generation it replaces.
	if result.Projects, err = r.ListProjects(ctx, generationID, indexstore.ProjectQuery{Repository: repository, IncludeArchived: true}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if result.ProjectHealth, err = r.listProjectHealthProjections(ctx, repository, generationID); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	// Cycles join for the same reason, and closed cycles are included: a rebuild
	// that lost a closed cycle's signed velocity facts must not compare equal to
	// the generation that still had them.
	if result.Cycles, err = r.ListCycles(ctx, generationID, indexstore.CycleQuery{Repository: repository, IncludeClosed: true}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	// Saved views and per-user intents join for the same reason, and tombstones
	// are included: a rebuild that lost a deletion would resurrect a view every
	// reader had been told was spent, and would compare equal while doing it.
	if result.SavedViews, err = r.ListSavedViews(ctx, generationID, indexstore.SavedViewQuery{Repository: repository, IncludeDeleted: true}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	if result.ViewUserIntents, err = r.ListViewUserIntents(ctx, generationID, indexstore.ViewUserIntentQuery{Repository: repository}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	// Dashboards join for the same reason saved views did, tombstones included:
	// a rebuild that lost a deletion would resurrect a dashboard every reader
	// had been told was spent, and would compare equal while doing it.
	if result.Dashboards, err = r.ListDashboards(ctx, generationID, indexstore.DashboardQuery{Repository: repository, IncludeDeleted: true}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	// App registrations join with tombstones for the same reason: a rebuild
	// that dropped a revocation would resurrect a revoked app and still compare
	// equal to the generation it replaces.
	if result.AppRegistrations, err = r.ListAppRegistrations(ctx, generationID, indexstore.AppRegistrationQuery{Repository: repository, IncludeRevoked: true}); err != nil {
		return indexstore.RepositoryProjectionSnapshot{}, err
	}
	return result, nil
}

// listProjectHealthProjections returns every folded health row for a
// generation, ordered by project coordinate so a snapshot comparison is stable.
func (r *readTx) listProjectHealthProjections(ctx context.Context, repository, generationID string) ([]indexstore.ProjectHealthProjectionRecord, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT project,record_json FROM project_health_projections WHERE repository=? AND generation_id=? ORDER BY project`,
		repository, generationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.ProjectHealthProjectionRecord{}
	for rows.Next() {
		var coordinate string
		var body []byte
		if err := rows.Scan(&coordinate, &body); err != nil {
			return nil, err
		}
		record, err := decodeProjectHealthProjection(body, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func dependencyKey(sourceTaskID, edgeID string) string { return sourceTaskID + "\x00" + edgeID }

func (r *readTx) ListReplayInputs(ctx context.Context, query indexstore.ReplayQuery) ([]indexstore.ReplayInput, error) {
	statement := `SELECT v.record_json, a.record_json, d.record_json
		FROM valid_events v
		JOIN authorization_evidence a ON a.event_id=v.event_id AND a.effective=1
		LEFT JOIN active_generations g ON g.repository=v.repository
		LEFT JOIN event_generation_dispositions d
			ON d.repository=v.repository AND d.generation_id=g.generation_id AND d.event_id=v.event_id
		WHERE v.repository=?`
	args := []any{query.Repository}
	if query.Task != nil {
		statement += ` AND v.task_id=?`
		args = append(args, query.Task.TaskID)
	}
	if query.Memory != nil {
		statement += ` AND v.memory_id=?`
		args = append(args, query.Memory.MemoryID)
	}
	if query.TeamCoordinate != "" {
		statement += ` AND v.team_coordinate=?`
		args = append(args, query.TeamCoordinate)
	}
	if query.OrganizationCoordinate != "" {
		statement += ` AND v.organization_coordinate=?`
		args = append(args, query.OrganizationCoordinate)
	}
	if len(query.OperationSelectors) != 0 {
		placeholders := make([]string, 0, len(query.OperationSelectors))
		for _, selector := range query.OperationSelectors {
			placeholders = append(placeholders, "?")
			args = append(args, selector)
		}
		statement += ` AND v.operation_selector IN (` + strings.Join(placeholders, ",") + `)`
	}
	if query.AfterInputSequence != 0 {
		statement += ` AND v.input_sequence>?`
		args = append(args, query.AfterInputSequence)
	}
	if query.ThroughInputSequence != 0 {
		statement += ` AND v.input_sequence<=?`
		args = append(args, query.ThroughInputSequence)
	}
	if !query.Order.Valid() {
		return nil, fmt.Errorf("unsupported replay order %q", query.Order)
	}
	group, grouped := query.Order.GroupColumn()
	// The cursor is one position in the requested order, not three filters. A
	// page boundary that fell inside a group resumes inside that group, so a
	// streaming fold never sees a group split across two pages it treats as two
	// groups.
	if grouped {
		if query.AfterGroup != "" || query.AfterCreatedAt != 0 || query.AfterEventID != "" {
			statement += ` AND (v.` + group + `>? OR (v.` + group + `=? AND (v.created_at>? OR (v.created_at=? AND v.event_id>?))))`
			args = append(args, query.AfterGroup, query.AfterGroup, query.AfterCreatedAt, query.AfterCreatedAt, query.AfterEventID)
		}
		statement += ` ORDER BY v.` + group + `, v.created_at, v.event_id`
	} else {
		if query.AfterCreatedAt != 0 || query.AfterEventID != "" {
			statement += ` AND (v.created_at>? OR (v.created_at=? AND v.event_id>?))`
			args = append(args, query.AfterCreatedAt, query.AfterCreatedAt, query.AfterEventID)
		}
		statement += ` ORDER BY v.created_at, v.event_id`
	}
	if query.Limit > 0 {
		statement += ` LIMIT ?`
		args = append(args, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.ReplayInput, 0)
	for rows.Next() {
		var eventBody, authorizationBody []byte
		var dispositionBody []byte
		if err := rows.Scan(&eventBody, &authorizationBody, &dispositionBody); err != nil {
			return nil, err
		}
		event, err := decodeRecord[indexstore.ValidEventRecord](eventBody, "replay event")
		if err != nil {
			return nil, err
		}
		authorization, err := decodeRecord[indexstore.AuthorizationEvidence](authorizationBody, "replay authorization")
		if err != nil {
			return nil, err
		}
		input := indexstore.ReplayInput{Event: event, Authorization: authorization}
		if len(dispositionBody) != 0 {
			disposition, err := decodeRecord[indexstore.DispositionRecord](dispositionBody, "replay disposition")
			if err != nil {
				return nil, err
			}
			input.Disposition = &disposition
		}
		output = append(output, input)
	}
	return output, rows.Err()
}

// validEventPage renders the shared page predicate and arguments for one
// durable-history scan. Both retained-history reads use it so an event and its
// relay observations can never be selected by two different definitions of the
// same page.
func validEventPage(repository string, query indexstore.ValidEventQuery) (string, []any) {
	clause := ` WHERE repository=?`
	args := []any{repository}
	if query.AfterEventID != "" || query.AfterCreatedAt != 0 {
		clause += ` AND (created_at>? OR (created_at=? AND event_id>?))`
		args = append(args, query.AfterCreatedAt, query.AfterCreatedAt, query.AfterEventID)
	}
	if query.ThroughInputSequence != 0 {
		clause += ` AND input_sequence<=?`
		args = append(args, query.ThroughInputSequence)
	}
	clause += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		clause += ` LIMIT ?`
		args = append(args, query.Limit)
	}
	return clause, args
}

func (r *readTx) ListValidEvents(ctx context.Context, repository string, query indexstore.ValidEventQuery) ([]indexstore.ValidEventRecord, error) {
	clause, args := validEventPage(repository, query)
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM valid_events`+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.ValidEventRecord, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.ValidEventRecord](body, "valid event")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) ListValidEventObservations(ctx context.Context, repository string, query indexstore.ValidEventQuery) ([]indexstore.ValidEventObservation, error) {
	clause, args := validEventPage(repository, query)
	statement := `SELECT o.event_id, o.relay_url, o.raw_digest, o.stream, o.filter_digest,
			o.scan_generation, o.first_seen_ns, o.last_seen_ns, o.observation_count
		FROM event_relay_observations o
		JOIN (SELECT event_id, created_at FROM valid_events` + clause + `) p ON p.event_id=o.event_id
		ORDER BY p.created_at, o.event_id, o.relay_url, o.raw_digest`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.ValidEventObservation, 0)
	for rows.Next() {
		var record indexstore.ValidEventObservation
		var firstSeen, lastSeen int64
		if err := rows.Scan(&record.EventID, &record.Relay, &record.RawDigest, &record.Stream,
			&record.FilterDigest, &record.ScanGeneration, &firstSeen, &lastSeen, &record.ObservationCount); err != nil {
			return nil, err
		}
		record.FirstSeenAt = time.Unix(0, firstSeen).UTC()
		record.LastSeenAt = time.Unix(0, lastSeen).UTC()
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) ListCheckpointCandidates(ctx context.Context, key indexstore.TaskKey) ([]indexstore.CheckpointCandidate, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM checkpoint_candidates
		WHERE repository=? AND task_id=? ORDER BY created_at, event_id`, key.Repository, key.TaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.CheckpointCandidate, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.CheckpointCandidate](body, "checkpoint candidate")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) Pending(ctx context.Context, key indexstore.TaskKey, generation string) ([]indexstore.PendingRecord, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM pending_operations
		WHERE repository=? AND generation_id=? AND task_id=? ORDER BY event_id`, key.Repository, generation, key.TaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.PendingRecord, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.PendingRecord](body, "pending operation")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) Coverage(ctx context.Context, repository string) ([]indexstore.Coverage, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM coverage
		WHERE repository=? ORDER BY relay_url, stream, filter_digest`, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.Coverage, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.Coverage](body, "coverage")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) OpenGaps(ctx context.Context, repository string) ([]indexstore.CoverageGap, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM coverage_gaps
		WHERE repository=? AND closed_at_ns IS NULL ORDER BY relay_url, stream, opened_at_ns, gap_id`, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := make([]indexstore.CoverageGap, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeRecord[indexstore.CoverageGap](body, "coverage gap")
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) Cursor(ctx context.Context, key indexstore.CursorKey) (indexstore.RelayCursor, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM relay_cursors
		WHERE repository=? AND relay_url=? AND stream=? AND filter_digest=?`,
		key.Repository, key.Relay, key.Stream, key.FilterDigest).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.RelayCursor{}, false, nil
	}
	if err != nil {
		return indexstore.RelayCursor{}, false, err
	}
	record, err := decodeRecord[indexstore.RelayCursor](body, "relay cursor")
	return record, err == nil, err
}

func (r *readTx) Generation(ctx context.Context, repository, generationID string) (indexstore.GenerationRecord, bool, error) {
	return generationRecord(ctx, r.q, repository, generationID)
}
