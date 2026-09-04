package graphql

import (
	"strconv"
	"strings"
)

// TaskFilterV1 is the closed task predicate the list and search fields share.
//
// It is deliberately narrow. A real filter language belongs to a saved view,
// whose AST is signed and evaluated by the landed compiler; adding an
// expressive filter here would be a second query semantics over the same tasks,
// and the two would eventually disagree. Every field below maps onto a
// predicate the store already applies before ordering and pagination.
type TaskFilterV1 struct {
	TaskIDs          *[]string
	Statuses         *[]string
	StatusCategories *[]string
	Assignees        *[]string
	Priorities       *[]int32
	IssueTypes       *[]string
	Queues           *[]string
	ParentIDs        *[]string
	CycleIDs         *[]string
	ProjectIDs       *[]string
	TeamIDs          *[]string
	Labels           *[]string
	RootOnly         *bool
	IncludeDeleted   *bool
	Sort             *string
	Direction        *string
}

// params renders the filter as the registry parameters the task read methods
// declare. An unset field contributes nothing, so an absent filter and an empty
// filter are the same query.
func (f *TaskFilterV1) params() (map[string]any, error) {
	params := map[string]any{}
	if f == nil {
		return params, nil
	}
	putStrings(params, "task_id", f.TaskIDs)
	putStrings(params, "status", f.Statuses)
	putStrings(params, "status_category", f.StatusCategories)
	putStrings(params, "assignee", f.Assignees)
	putStrings(params, "issue_type", f.IssueTypes)
	putStrings(params, "queue", f.Queues)
	putStrings(params, "parent", f.ParentIDs)
	putStrings(params, "cycle", f.CycleIDs)
	putStrings(params, "project", f.ProjectIDs)
	putStrings(params, "team", f.TeamIDs)
	putStrings(params, "label", f.Labels)
	if f.Priorities != nil && len(*f.Priorities) != 0 {
		values := make([]string, 0, len(*f.Priorities))
		for _, priority := range *f.Priorities {
			values = append(values, strconv.Itoa(int(priority)))
		}
		params["priority"] = values
	}
	if f.RootOnly != nil {
		params["root_only"] = *f.RootOnly
	}
	if f.IncludeDeleted != nil {
		params["include_deleted"] = *f.IncludeDeleted
	}
	if f.Sort != nil && strings.TrimSpace(*f.Sort) != "" {
		params["sort"] = strings.TrimSpace(*f.Sort)
	}
	if f.Direction != nil && strings.TrimSpace(*f.Direction) != "" {
		params["direction"] = strings.TrimSpace(*f.Direction)
	}
	return params, nil
}

// unscoped reports a query that names no team and no project.
//
// Such a query asks about the repository as a whole, so a grant narrowed to one
// team or project must not satisfy it. Answering it under a narrow grant would
// return rows from outside the grant's scope, which is the difference between a
// filter and an authorization boundary.
func (f *TaskFilterV1) unscoped() bool {
	if f == nil {
		return true
	}
	return !hasValues(f.TeamIDs) && !hasValues(f.ProjectIDs)
}

func hasValues(values *[]string) bool {
	if values == nil {
		return false
	}
	for _, value := range *values {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func putStrings(params map[string]any, key string, values *[]string) {
	if values == nil {
		return
	}
	cleaned := make([]string, 0, len(*values))
	for _, value := range *values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) != 0 {
		params[key] = cleaned
	}
}
