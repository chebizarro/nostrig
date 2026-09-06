package indexstore

import (
	"encoding/json"
	"fmt"
	"strings"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	lexical "github.com/chebizarro/nostrig/internal/search"
)

type StringSetPredicate struct {
	All []string `json:"all,omitempty"`
	Any []string `json:"any,omitempty"`
}

type Int64Range struct {
	Min *int64 `json:"min,omitempty"`
	Max *int64 `json:"max,omitempty"`
}

type TaskSortField string

const (
	TaskSortTaskID    TaskSortField = "task_id"
	TaskSortTitle     TaskSortField = "title"
	TaskSortCreatedAt TaskSortField = "created_at"
	TaskSortUpdatedAt TaskSortField = "updated_at"
	TaskSortDueAt     TaskSortField = "due_at"
	TaskSortPriority  TaskSortField = "priority"
)

type SortDirection string

const (
	SortAscending  SortDirection = "asc"
	SortDescending SortDirection = "desc"
)

type TaskQuery struct {
	Repository string   `json:"repository"`
	TaskIDs    []string `json:"task_ids,omitempty"`
	// VisibilityRestricted applies a caller-specific task/project allowlist before
	// counts and pagination. It is derived authorization context, never persisted.
	VisibilityRestricted bool                      `json:"visibility_restricted,omitempty"`
	VisibleTaskIDs       []string                  `json:"visible_task_ids,omitempty"`
	VisibleProjectIDs    []string                  `json:"visible_project_ids,omitempty"`
	Statuses             []string                  `json:"statuses,omitempty"`
	StatusCategories     []protocol.StatusCategory `json:"status_categories,omitempty"`
	Assignees            []string                  `json:"assignees,omitempty"`
	Priorities           []int32                   `json:"priorities,omitempty"`
	IssueTypes           []string                  `json:"issue_types,omitempty"`
	Queues               []string                  `json:"queues,omitempty"`
	ParentIDs            []string                  `json:"parent_ids,omitempty"`
	// CycleIDs restricts to tasks whose scalar cycle_id names one of these
	// cycles. It is how a cycle's membership is enumerated at all: a cycle never
	// stores a member list, so the only place membership exists is here.
	CycleIDs []string `json:"cycle_ids,omitempty"`
	// ProjectIDs restricts to tasks whose project set contains one of these
	// project or initiative coordinates, and TeamIDs to tasks naming one of
	// these teams. Like CycleIDs they live inside the projected checkpoint
	// rather than in a column, so they are applied before pagination rather
	// than compiled into SQL; the answer is identical either way, and a saved
	// view that filters by project must not be told the predicate is
	// unsupported.
	ProjectIDs     []string           `json:"project_ids,omitempty"`
	TeamIDs        []string           `json:"team_ids,omitempty"`
	RootOnly       bool               `json:"root_only,omitempty"`
	Labels         StringSetPredicate `json:"labels,omitempty"`
	CreatedAt      Int64Range         `json:"created_at,omitempty"`
	UpdatedAt      Int64Range         `json:"updated_at,omitempty"`
	DueAt          Int64Range         `json:"due_at,omitempty"`
	IncludeDeleted bool               `json:"include_deleted,omitempty"`
	Sort           TaskSortField      `json:"sort,omitempty"`
	Direction      SortDirection      `json:"direction,omitempty"`
	Limit          int                `json:"limit,omitempty"`
	Cursor         string             `json:"cursor,omitempty"`
}

type TaskPage struct {
	Tasks      []TaskRecord `json:"tasks"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

type TaskCountResult struct {
	Count uint64 `json:"count"`
}

type SearchQuery struct {
	Text   string    `json:"text"`
	Filter TaskQuery `json:"filter"`
	Limit  int       `json:"limit,omitempty"`
	Cursor string    `json:"cursor,omitempty"`
}

type SearchHit struct {
	Task          TaskRecord          `json:"task"`
	Score         int64               `json:"score"`
	MatchedFields []lexical.FieldName `json:"matched_fields"`
	Snippet       string              `json:"snippet"`
}

type SearchPage struct {
	Terms      []string    `json:"terms"`
	Hits       []SearchHit `json:"hits"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

type DuplicateQuery struct {
	Repository     string `json:"repository"`
	TargetTaskID   string `json:"target_task_id"`
	IncludeDeleted bool   `json:"include_deleted,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
}

type DuplicateLinkRecord struct {
	Source      TaskRecord `json:"source"`
	DuplicateOf string     `json:"duplicate_of"`
}

type DuplicatePage struct {
	Target     TaskRecord            `json:"target"`
	Links      []DuplicateLinkRecord `json:"links"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

type DuplicateCandidateQuery struct {
	Repository     string `json:"repository"`
	IncludeDeleted bool   `json:"include_deleted,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
}

type DuplicateCandidate struct {
	Task     TaskRecord        `json:"task"`
	Document TaskQueryDocument `json:"document"`
}

type DuplicateCandidatePage struct {
	Candidates []DuplicateCandidate `json:"candidates"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

// TaskQueryDocument is the canonical derived predicate and search view for one
// task projection. It is disposable index state, not protocol truth.
type TaskQueryDocument struct {
	Key            TaskKey                 `json:"key"`
	Title          string                  `json:"title,omitempty"`
	Status         string                  `json:"status,omitempty"`
	StatusCategory protocol.StatusCategory `json:"status_category,omitempty"`
	Assignee       string                  `json:"assignee,omitempty"`
	Priority       *int32                  `json:"priority,omitempty"`
	IssueType      string                  `json:"issue_type,omitempty"`
	ParentID       string                  `json:"parent_id,omitempty"`
	DisplayAlias   string                  `json:"display_alias,omitempty"`
	Aliases        []string                `json:"aliases"`
	Queue          string                  `json:"queue,omitempty"`
	DuplicateOf    string                  `json:"duplicate_of"`
	Labels         []string                `json:"labels"`
	CreatedAt      *int64                  `json:"created_at,omitempty"`
	UpdatedAt      *int64                  `json:"updated_at,omitempty"`
	DueAt          *int64                  `json:"due_at,omitempty"`
	Deleted        bool                    `json:"deleted"`
	Search         lexical.Document        `json:"search"`
}

// BuildTaskQueryDocument derives flattened predicates and lexical content from
// the canonical checkpoint plus current, non-deleted comment/note bodies.
func BuildTaskQueryDocument(record TaskRecord) (TaskQueryDocument, error) {
	var envelope struct {
		Schema string          `json:"schema"`
		Task   json.RawMessage `json:"task"`
	}
	if len(record.CheckpointJSON) != 0 {
		if err := json.Unmarshal(record.CheckpointJSON, &envelope); err != nil {
			return TaskQueryDocument{}, fmt.Errorf("decode task checkpoint for query document: %w", err)
		}
	}
	state := protocol.TaskStateV3{ID: record.Key.TaskID, Repository: record.Key.Repository}
	// Preserve compatibility with older synthetic/index fixtures that predate
	// typed V3 checkpoint bodies. Production V3 checkpoints are verified below.
	if envelope.Schema == protocol.SchemaTaskCheckpointV3 {
		if err := json.Unmarshal(envelope.Task, &state); err != nil {
			return TaskQueryDocument{}, fmt.Errorf("decode typed task checkpoint state: %w", err)
		}
		if state.ID != record.Key.TaskID || state.Repository != "" && state.Repository != record.Key.Repository {
			return TaskQueryDocument{}, fmt.Errorf("typed checkpoint task coordinate does not match projection")
		}
	}
	commentBodies := make([]string, 0, len(record.Comments))
	for _, comment := range record.Comments {
		if !comment.Deleted && comment.Body != "" {
			commentBodies = append(commentBodies, comment.Body)
		}
	}
	searchDocument, err := lexical.Build(state.Title, state.Description, state.Design, state.Notes, commentBodies)
	if err != nil {
		return TaskQueryDocument{}, err
	}
	labels := SortedUniqueStrings(state.Labels)
	aliases := SortedUniqueStrings(state.Aliases)
	for _, alias := range aliases {
		if alias == "" || strings.TrimSpace(alias) != alias || len(alias) > 256 || strings.ContainsAny(alias, "\x00\r\n") {
			return TaskQueryDocument{}, fmt.Errorf("invalid task alias %q", alias)
		}
	}
	displayAlias := ""
	if state.Metadata != nil {
		displayAlias = state.Metadata[protocol.DisplayAliasMetadataKey]
	}
	if displayAlias != "" {
		if _, err := nip34.ParseDisplayAlias(displayAlias); err != nil {
			return TaskQueryDocument{}, fmt.Errorf("invalid certified display alias: %w", err)
		}
		found := false
		for _, alias := range aliases {
			if alias == displayAlias {
				found = true
				break
			}
		}
		if !found {
			return TaskQueryDocument{}, fmt.Errorf("certified display alias is absent from aliases")
		}
	}
	document := TaskQueryDocument{
		Key: record.Key, Title: state.Title, Status: strings.ToLower(strings.TrimSpace(state.Status)),
		StatusCategory: state.StatusCategory, Assignee: state.Assignee, Priority: cloneInt32(state.Priority),
		IssueType: state.IssueType, ParentID: state.ParentID, DisplayAlias: displayAlias, Aliases: aliases,
		Queue: state.Queue, DuplicateOf: state.DuplicateOf, Labels: labels,
		CreatedAt: cloneQueryInt64(state.CreatedAt), UpdatedAt: cloneQueryInt64(state.UpdatedAt), DueAt: cloneQueryInt64(state.DueAt),
		Deleted: state.DeletedAt != nil, Search: searchDocument,
	}
	return document, nil
}

func CanonicalTaskQueryDocument(record TaskRecord) (TaskQueryDocument, json.RawMessage, string, error) {
	document, err := BuildTaskQueryDocument(record)
	if err != nil {
		return TaskQueryDocument{}, nil, "", err
	}
	document.Labels = SortedUniqueStrings(document.Labels)
	document.Aliases = SortedUniqueStrings(document.Aliases)
	body, err := json.Marshal(document)
	if err != nil {
		return TaskQueryDocument{}, nil, "", err
	}
	canonical, err := CanonicalJSON(body)
	if err != nil {
		return TaskQueryDocument{}, nil, "", err
	}
	return document, canonical, DigestBytes(canonical), nil
}

func cloneInt32(input *int32) *int32 {
	if input == nil {
		return nil
	}
	value := *input
	return &value
}

func cloneQueryInt64(input *int64) *int64 {
	if input == nil {
		return nil
	}
	value := *input
	return &value
}
