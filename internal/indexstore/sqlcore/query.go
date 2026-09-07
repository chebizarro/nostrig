package sqlcore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	defaultTaskQueryLimit = 100
	maxTaskQueryLimit     = 500
)

type taskQueryCursor struct {
	Version     string                   `json:"version"`
	Generation  string                   `json:"generation"`
	QueryDigest string                   `json:"query_digest"`
	Sort        indexstore.TaskSortField `json:"sort"`
	Direction   indexstore.SortDirection `json:"direction"`
	Null        bool                     `json:"null"`
	Value       json.RawMessage          `json:"value,omitempty"`
	TaskID      string                   `json:"task_id"`
}

type taskQueryRow struct {
	record   indexstore.TaskRecord
	document indexstore.TaskQueryDocument
}

func (r *readTx) QueryTasks(ctx context.Context, generationID string, query indexstore.TaskQuery) (indexstore.TaskPage, error) {
	normalized, digest, err := normalizeTaskQuery(query)
	if err != nil {
		return indexstore.TaskPage{}, err
	}
	where, args := compileTaskPredicates(generationID, normalized)
	rows, err := r.q.QueryContext(ctx, `SELECT p.record_json FROM task_projections p WHERE `+where, args...)
	if err != nil {
		return indexstore.TaskPage{}, err
	}
	items := make([]taskQueryRow, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return indexstore.TaskPage{}, err
		}
		record, document, err := decodeQueryTask(body, normalized.Repository, generationID)
		if err != nil {
			rows.Close()
			return indexstore.TaskPage{}, err
		}
		// The cycle, project, and team predicates are applied here rather than
		// in SQL because they live inside the projected checkpoint rather than
		// in a column. Filtering before sorting and pagination is what keeps a
		// limited page from being drawn only from rows the predicate discards.
		match, err := taskMatchesScopes(record, normalized)
		if err != nil {
			rows.Close()
			return indexstore.TaskPage{}, err
		}
		if !match {
			continue
		}
		items = append(items, taskQueryRow{record: record, document: document})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.TaskPage{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.TaskPage{}, err
	}
	for _, item := range items {
		if err := validateTaskQueryProjection(ctx, r.q, item.record, false); err != nil {
			return indexstore.TaskPage{}, err
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return lessTaskQueryRow(items[i], items[j], normalized.Sort, normalized.Direction)
	})
	start := 0
	if normalized.Cursor != "" {
		cursor, err := decodeTaskQueryCursor(normalized.Cursor)
		if err != nil || cursor.Version != "v1" || cursor.Generation != generationID || cursor.QueryDigest != digest ||
			cursor.Sort != normalized.Sort || cursor.Direction != normalized.Direction {
			return indexstore.TaskPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
		found := false
		for i := range items {
			if items[i].record.Key.TaskID != cursor.TaskID {
				continue
			}
			null, value, err := taskSortCursorValue(items[i], normalized.Sort)
			if err != nil || null != cursor.Null || string(value) != string(cursor.Value) {
				return indexstore.TaskPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
			}
			start, found = i+1, true
			break
		}
		if !found {
			return indexstore.TaskPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
	}
	end := start + normalized.Limit
	if end > len(items) {
		end = len(items)
	}
	output := indexstore.TaskPage{Tasks: make([]indexstore.TaskRecord, 0, end-start)}
	for _, item := range items[start:end] {
		output.Tasks = append(output.Tasks, item.record)
	}
	if end < len(items) {
		null, value, err := taskSortCursorValue(items[end-1], normalized.Sort)
		if err != nil {
			return indexstore.TaskPage{}, err
		}
		output.NextCursor, err = encodeTaskQueryCursor(taskQueryCursor{Version: "v1", Generation: generationID, QueryDigest: digest,
			Sort: normalized.Sort, Direction: normalized.Direction, Null: null, Value: value, TaskID: items[end-1].record.Key.TaskID})
		if err != nil {
			return indexstore.TaskPage{}, err
		}
	}
	return output, nil
}

func (r *readTx) CountTasks(ctx context.Context, generationID string, query indexstore.TaskQuery) (uint64, error) {
	normalized, _, err := normalizeTaskQuery(query)
	if err != nil {
		return 0, err
	}
	where, args := compileTaskPredicates(generationID, normalized)
	if taskQueryNeedsScopeScan(normalized) {
		// A count that ignored the scope predicates would disagree with the
		// listing it is supposed to describe, so it walks the same rows.
		rows, err := r.q.QueryContext(ctx, `SELECT p.record_json FROM task_projections p WHERE `+where, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		var counted uint64
		for rows.Next() {
			var body []byte
			if err := rows.Scan(&body); err != nil {
				return 0, err
			}
			record, _, err := decodeQueryTask(body, normalized.Repository, generationID)
			if err != nil {
				return 0, err
			}
			match, err := taskMatchesScopes(record, normalized)
			if err != nil {
				return 0, err
			}
			if match {
				counted++
			}
		}
		return counted, rows.Err()
	}
	var count uint64
	if err := r.q.QueryRowContext(ctx, `SELECT count(*) FROM task_projections p WHERE `+where, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// taskMatchesScopes reports whether a projected task satisfies the cycle,
// project, and team predicates. They are answered together because all three
// live inside the projected checkpoint rather than in a column, and decoding it
// once per row is the whole cost.
//
// An empty predicate matches everything. A task with no checkpoint body matches
// no scope predicate: absence of evidence is not membership.
func taskMatchesScopes(record indexstore.TaskRecord, query indexstore.TaskQuery) (bool, error) {
	needsCheckpoint := len(query.CycleIDs) != 0 || len(query.ProjectIDs) != 0 || len(query.TeamIDs) != 0 ||
		(query.VisibilityRestricted && len(query.VisibleProjectIDs) != 0 && !containsValue(query.VisibleTaskIDs, record.Key.TaskID))
	if query.VisibilityRestricted && !containsValue(query.VisibleTaskIDs, record.Key.TaskID) && len(query.VisibleProjectIDs) == 0 {
		return false, nil
	}
	if !needsCheckpoint {
		return true, nil
	}
	var checkpoint struct {
		Task struct {
			CycleID    string   `json:"cycle_id"`
			TeamID     string   `json:"team_id"`
			ProjectIDs []string `json:"project_ids"`
		} `json:"task"`
	}
	if len(record.CheckpointJSON) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
		return false, fmt.Errorf("%w: decode task %s scopes: %v", indexstore.ErrCorruptCanonicalJSON, record.Key.TaskID, err)
	}
	if len(query.CycleIDs) != 0 && !containsValue(query.CycleIDs, checkpoint.Task.CycleID) {
		return false, nil
	}
	if len(query.TeamIDs) != 0 && !containsValue(query.TeamIDs, checkpoint.Task.TeamID) {
		return false, nil
	}
	if len(query.ProjectIDs) != 0 && !containsAnyValue(query.ProjectIDs, checkpoint.Task.ProjectIDs) {
		return false, nil
	}
	if query.VisibilityRestricted && !containsValue(query.VisibleTaskIDs, record.Key.TaskID) &&
		!containsAnyValue(query.VisibleProjectIDs, checkpoint.Task.ProjectIDs) {
		return false, nil
	}
	return true, nil
}

func containsAnyValue(allowed, candidates []string) bool {
	for _, candidate := range candidates {
		if containsValue(allowed, candidate) {
			return true
		}
	}
	return false
}

func containsValue(values []string, candidate string) bool {
	if candidate == "" {
		return false
	}
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

// taskQueryNeedsScopeScan reports whether a query carries a predicate the SQL
// WHERE clause cannot express, so a count has to walk the same rows a listing
// would rather than trusting count(*).
func taskQueryNeedsScopeScan(query indexstore.TaskQuery) bool {
	return query.VisibilityRestricted || len(query.CycleIDs) != 0 || len(query.ProjectIDs) != 0 || len(query.TeamIDs) != 0
}

func normalizeTaskQuery(input indexstore.TaskQuery) (indexstore.TaskQuery, string, error) {
	query := input
	query.Repository = strings.TrimSpace(query.Repository)
	if query.Repository == "" {
		return query, "", fmt.Errorf("task query repository is required")
	}
	query.TaskIDs = canonicalStrings(query.TaskIDs, false)
	query.VisibleTaskIDs = canonicalStrings(query.VisibleTaskIDs, false)
	query.VisibleProjectIDs = canonicalStrings(query.VisibleProjectIDs, false)
	query.Statuses = canonicalStrings(query.Statuses, true)
	query.Assignees = canonicalStrings(query.Assignees, false)
	query.IssueTypes = canonicalStrings(query.IssueTypes, false)
	query.Queues = canonicalStrings(query.Queues, false)
	query.ParentIDs = canonicalStrings(query.ParentIDs, false)
	query.CycleIDs = canonicalStrings(query.CycleIDs, false)
	query.ProjectIDs = canonicalStrings(query.ProjectIDs, false)
	query.TeamIDs = canonicalStrings(query.TeamIDs, false)
	query.Labels.All = canonicalStrings(query.Labels.All, false)
	query.Labels.Any = canonicalStrings(query.Labels.Any, false)
	query.Priorities = canonicalPriorities(query.Priorities)
	categories := append([]protocol.StatusCategory(nil), query.StatusCategories...)
	sort.Slice(categories, func(i, j int) bool { return categories[i] < categories[j] })
	write := 0
	for _, category := range categories {
		if !category.Valid() {
			return query, "", fmt.Errorf("invalid status category %q", category)
		}
		if write == 0 || categories[write-1] != category {
			categories[write] = category
			write++
		}
	}
	query.StatusCategories = categories[:write]
	for name, value := range map[string]indexstore.Int64Range{"created_at": query.CreatedAt, "updated_at": query.UpdatedAt, "due_at": query.DueAt} {
		if value.Min != nil && value.Max != nil && *value.Min > *value.Max {
			return query, "", fmt.Errorf("%s minimum exceeds maximum", name)
		}
	}
	if query.Sort == "" {
		query.Sort = indexstore.TaskSortTaskID
	}
	switch query.Sort {
	case indexstore.TaskSortTaskID, indexstore.TaskSortTitle, indexstore.TaskSortCreatedAt, indexstore.TaskSortUpdatedAt, indexstore.TaskSortDueAt, indexstore.TaskSortPriority:
	default:
		return query, "", fmt.Errorf("unsupported task sort %q", query.Sort)
	}
	if query.Direction == "" {
		query.Direction = indexstore.SortAscending
	}
	if query.Direction != indexstore.SortAscending && query.Direction != indexstore.SortDescending {
		return query, "", fmt.Errorf("unsupported sort direction %q", query.Direction)
	}
	if query.Limit == 0 {
		query.Limit = defaultTaskQueryLimit
	}
	if query.Limit < 1 || query.Limit > maxTaskQueryLimit {
		return query, "", fmt.Errorf("task query limit must be between 1 and %d", maxTaskQueryLimit)
	}
	identity := query
	identity.Limit, identity.Cursor = 0, ""
	body, err := json.Marshal(identity)
	if err != nil {
		return query, "", err
	}
	return query, indexstore.DigestBytes(body), nil
}

func compileTaskPredicates(generationID string, query indexstore.TaskQuery) (string, []any) {
	parts := []string{"p.repository=?", "p.generation_id=?"}
	args := []any{query.Repository, generationID}
	appendIn := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		parts = append(parts, column+` IN (`+placeholders(len(values))+`)`)
		for _, value := range values {
			args = append(args, value)
		}
	}
	appendIn("p.task_id", query.TaskIDs)
	appendIn("p.status", query.Statuses)
	if len(query.StatusCategories) != 0 {
		values := make([]string, len(query.StatusCategories))
		for i, value := range query.StatusCategories {
			values[i] = string(value)
		}
		appendIn("p.status_category", values)
	}
	appendIn("p.assignee", query.Assignees)
	if len(query.Priorities) != 0 {
		parts = append(parts, `p.priority IN (`+placeholders(len(query.Priorities))+`)`)
		for _, value := range query.Priorities {
			args = append(args, value)
		}
	}
	appendIn("p.issue_type", query.IssueTypes)
	appendIn("p.queue", query.Queues)
	appendIn("p.parent_id", query.ParentIDs)
	if query.RootOnly {
		parts = append(parts, `p.parent_id=''`)
	}
	if !query.IncludeDeleted {
		parts = append(parts, `p.deleted=0`)
	}
	appendRange := func(column string, value indexstore.Int64Range) {
		if value.Min != nil {
			parts = append(parts, column+`>=?`)
			args = append(args, *value.Min)
		}
		if value.Max != nil {
			parts = append(parts, column+`<=?`)
			args = append(args, *value.Max)
		}
	}
	appendRange("p.created_at", query.CreatedAt)
	appendRange("p.updated_at", query.UpdatedAt)
	appendRange("p.due_at", query.DueAt)
	for _, label := range query.Labels.All {
		parts = append(parts, `EXISTS (SELECT 1 FROM task_projection_labels la WHERE la.repository=p.repository AND la.generation_id=p.generation_id AND la.task_id=p.task_id AND la.label=?)`)
		args = append(args, label)
	}
	if len(query.Labels.Any) != 0 {
		parts = append(parts, `EXISTS (SELECT 1 FROM task_projection_labels ly WHERE ly.repository=p.repository AND ly.generation_id=p.generation_id AND ly.task_id=p.task_id AND ly.label IN (`+placeholders(len(query.Labels.Any))+`))`)
		for _, label := range query.Labels.Any {
			args = append(args, label)
		}
	}
	return strings.Join(parts, " AND "), args
}

func decodeQueryTask(body []byte, repository, generationID string) (indexstore.TaskRecord, indexstore.TaskQueryDocument, error) {
	record, err := decodeRecord[indexstore.TaskRecord](body, "query task projection")
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, err
	}
	if record.Key.Repository != repository || record.ProjectionGeneration != generationID {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, fmt.Errorf("%w: query task identity mismatch", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, fmt.Errorf("%w: canonicalize query task: %v", indexstore.ErrIntegrityViolation, err)
	}
	if canonical.QueryDigest != record.QueryDigest || canonical.ProjectionRevision != record.ProjectionRevision {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, fmt.Errorf("%w: query task digest mismatch", indexstore.ErrIntegrityViolation)
	}
	document, _, digest, err := indexstore.CanonicalTaskQueryDocument(canonical)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, err
	}
	if digest != canonical.QueryDigest {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, fmt.Errorf("%w: derived query document mismatch", indexstore.ErrIntegrityViolation)
	}
	return canonical, document, nil
}

func lessTaskQueryRow(left, right taskQueryRow, field indexstore.TaskSortField, direction indexstore.SortDirection) bool {
	leftNull, leftValue := taskSortValue(left, field)
	rightNull, rightValue := taskSortValue(right, field)
	if leftNull != rightNull {
		return !leftNull
	}
	if !leftNull && leftValue != rightValue {
		if direction == indexstore.SortDescending {
			return leftValue > rightValue
		}
		return leftValue < rightValue
	}
	return left.record.Key.TaskID < right.record.Key.TaskID
}

func taskSortValue(row taskQueryRow, field indexstore.TaskSortField) (bool, string) {
	switch field {
	case indexstore.TaskSortTitle:
		return false, row.document.Title
	case indexstore.TaskSortCreatedAt:
		if row.document.CreatedAt == nil {
			return true, ""
		}
		return false, sortableInt64(*row.document.CreatedAt)
	case indexstore.TaskSortUpdatedAt:
		if row.document.UpdatedAt == nil {
			return true, ""
		}
		return false, sortableInt64(*row.document.UpdatedAt)
	case indexstore.TaskSortDueAt:
		if row.document.DueAt == nil {
			return true, ""
		}
		return false, sortableInt64(*row.document.DueAt)
	case indexstore.TaskSortPriority:
		if row.document.Priority == nil {
			return true, ""
		}
		return false, sortableInt64(int64(*row.document.Priority))
	default:
		return false, row.record.Key.TaskID
	}
}

func sortableInt64(value int64) string {
	return fmt.Sprintf("%016x", uint64(value)^(uint64(1)<<63))
}

func taskSortCursorValue(row taskQueryRow, field indexstore.TaskSortField) (bool, json.RawMessage, error) {
	null, value := taskSortValue(row, field)
	if null {
		return true, nil, nil
	}
	raw, err := json.Marshal(value)
	return false, raw, err
}

func encodeTaskQueryCursor(cursor taskQueryCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
func decodeTaskQueryCursor(value string) (taskQueryCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return taskQueryCursor{}, err
	}
	var cursor taskQueryCursor
	err = json.Unmarshal(raw, &cursor)
	return cursor, err
}
func placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}
func canonicalStrings(input []string, lower bool) []string {
	values := append([]string(nil), input...)
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
		if lower {
			values[i] = strings.ToLower(values[i])
		}
	}
	sort.Strings(values)
	output := values[:0]
	for _, value := range values {
		if value != "" && (len(output) == 0 || output[len(output)-1] != value) {
			output = append(output, value)
		}
	}
	return output
}
func canonicalPriorities(input []int32) []int32 {
	values := append([]int32(nil), input...)
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	output := values[:0]
	for _, value := range values {
		if len(output) == 0 || output[len(output)-1] != value {
			output = append(output, value)
		}
	}
	return output
}
