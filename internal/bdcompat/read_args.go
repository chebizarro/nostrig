package bdcompat

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Default and maximum page sizes for bd read commands. bd users expect a
// bounded default rather than the entire repository.
const (
	DefaultListLimit = 50
	MaxListLimit     = 1000
)

// ListFilter is the bd-facing filter vocabulary. It is deliberately narrower
// than the native query: only concepts bd actually has are accepted, so an
// unsupported filter is a usage error instead of being silently dropped.
type ListFilter struct {
	Statuses       []string
	Priorities     []string
	Assignee       string
	IssueType      string
	Labels         []string
	Parent         string
	TaskIDs        []string
	Limit          int
	Cursor         string
	Sort           string
	Reverse        bool
	IncludeDeleted bool
}

// TaskQuery translates the bd filter vocabulary into the shared indexed query.
//
// bd statuses map onto Manifest raw statuses AND their lifecycle categories, so
// a repository using custom workflow states still answers `bd list --status
// open` correctly instead of returning nothing.
func (f ListFilter) TaskQuery(repository string) (indexstore.TaskQuery, error) {
	query := indexstore.TaskQuery{Repository: strings.TrimSpace(repository)}
	if query.Repository == "" {
		return indexstore.TaskQuery{}, cliapp.Usage("repository_required",
			fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}

	for _, raw := range f.Statuses {
		status, err := ParseStatus(raw)
		if err != nil {
			return indexstore.TaskQuery{}, err
		}
		statuses, categories := statusQueryTerms(status)
		query.Statuses = append(query.Statuses, statuses...)
		query.StatusCategories = append(query.StatusCategories, categories...)
	}
	query.Statuses = dedupeStrings(query.Statuses)
	query.StatusCategories = dedupeCategories(query.StatusCategories)

	for _, raw := range f.Priorities {
		normalized, err := ParsePriority(raw)
		if err != nil {
			return indexstore.TaskQuery{}, err
		}
		number, err := priorityNumber(normalized)
		if err != nil {
			return indexstore.TaskQuery{}, err
		}
		query.Priorities = append(query.Priorities, number)
	}

	if assignee := strings.TrimSpace(f.Assignee); assignee != "" {
		query.Assignees = []string{assignee}
	}
	if issueType := strings.TrimSpace(f.IssueType); issueType != "" {
		query.IssueTypes = []string{issueType}
	}
	if parent := strings.TrimSpace(f.Parent); parent != "" {
		query.ParentIDs = []string{parent}
	}
	if labels := cleanList(f.Labels); len(labels) > 0 {
		query.Labels = indexstore.StringSetPredicate{All: labels}
	}
	if ids := cleanList(f.TaskIDs); len(ids) > 0 {
		query.TaskIDs = ids
	}
	query.IncludeDeleted = f.IncludeDeleted

	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 0 || limit > MaxListLimit {
		return indexstore.TaskQuery{}, cliapp.Usage("limit_invalid",
			fmt.Errorf("--limit must be between 1 and %d", MaxListLimit))
	}
	query.Limit = limit
	query.Cursor = strings.TrimSpace(f.Cursor)

	sortField, err := parseSort(f.Sort)
	if err != nil {
		return indexstore.TaskQuery{}, err
	}
	query.Sort = sortField
	query.Direction = indexstore.SortAscending
	if f.Reverse {
		query.Direction = indexstore.SortDescending
	}
	return query, nil
}

// statusQueryTerms returns the raw statuses and lifecycle categories that a bd
// status selects. Blocked is intentionally raw-only: inferring it from a
// category would present ordinary in-progress work as blocked.
func statusQueryTerms(status Status) ([]string, []protocol.StatusCategory) {
	switch status {
	case StatusOpen:
		return []string{"open"}, []protocol.StatusCategory{
			protocol.StatusTriage, protocol.StatusBacklog, protocol.StatusUnstarted}
	case StatusInProgress:
		return []string{"in_progress"}, []protocol.StatusCategory{protocol.StatusStarted}
	case StatusBlocked:
		return []string{"blocked"}, nil
	case StatusDeferred:
		return []string{"deferred"}, nil
	case StatusClosed:
		return []string{"closed"}, []protocol.StatusCategory{
			protocol.StatusCompleted, protocol.StatusCanceled}
	default:
		return nil, nil
	}
}

func parseSort(value string) (indexstore.TaskSortField, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "updated", "updated_at":
		return indexstore.TaskSortUpdatedAt, nil
	case "created", "created_at":
		return indexstore.TaskSortCreatedAt, nil
	case "priority":
		return indexstore.TaskSortPriority, nil
	case "id", "task_id":
		return indexstore.TaskSortTaskID, nil
	default:
		return "", cliapp.Usage("sort_invalid", fmt.Errorf(
			"invalid --sort %q: expected created, updated, priority, or id", value))
	}
}

func priorityNumber(normalized string) (int32, error) {
	switch normalized {
	case "P0":
		return 0, nil
	case "P1":
		return 1, nil
	case "P2":
		return 2, nil
	case "P3":
		return 3, nil
	case "P4":
		return 4, nil
	default:
		return 0, cliapp.Usage("priority_invalid", fmt.Errorf("invalid priority %q", normalized))
	}
}

// ParseEvaluationTime resolves the single instant a report is anchored to.
// Every finding in one report is measured against exactly this value.
func ParseEvaluationTime(value string, now func() time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		if now == nil {
			return time.Now().UTC(), nil
		}
		return now().UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, cliapp.Usage("at_invalid",
			fmt.Errorf("invalid --at RFC3339 timestamp: %w", err))
	}
	return parsed.UTC(), nil
}

func cleanList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return dedupeStrings(out)
}

func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func dedupeCategories(values []protocol.StatusCategory) []protocol.StatusCategory {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[protocol.StatusCategory]struct{}, len(values))
	out := make([]protocol.StatusCategory, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
