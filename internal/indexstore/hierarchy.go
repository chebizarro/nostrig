package indexstore

import "time"

const (
	DefaultHierarchyMaxDepth = 16
	MaxHierarchyDepth        = 16
	MaxHierarchyNodes        = 10_000
)

// DisplayAliasKind distinguishes certified aliases from compatibility aliases.
// Only final aliases are stored in durable reservations.
type DisplayAliasKind string

const (
	DisplayAliasFinal       DisplayAliasKind = "final"
	DisplayAliasImported    DisplayAliasKind = "imported"
	DisplayAliasProvisional DisplayAliasKind = "provisional"
)

// DisplayAliasReservation is the coordinator's durable, non-generation-scoped
// proof that one final display alias belongs to one canonical task.
type DisplayAliasReservation struct {
	Repository     string           `json:"repository"`
	TeamID         string           `json:"team_id,omitempty"`
	TaskID         string           `json:"task_id"`
	ParentTaskID   string           `json:"parent_task_id,omitempty"`
	Alias          string           `json:"alias"`
	Kind           DisplayAliasKind `json:"kind"`
	Ordinal        uint64           `json:"ordinal,omitempty"`
	AllocationID   string           `json:"allocation_id"`
	RequestPrefix  string           `json:"request_prefix,omitempty"`
	PreferredAlias string           `json:"preferred_alias,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
}

// DisplayAliasRequest is an idempotent coordinator reservation request. The
// expected generation pins validation to the caller's hierarchy snapshot.
type DisplayAliasRequest struct {
	Repository         string `json:"repository"`
	ExpectedGeneration string `json:"expected_generation"`
	TeamID             string `json:"team_id,omitempty"`
	TaskID             string `json:"task_id"`
	ParentTaskID       string `json:"parent_task_id,omitempty"`
	Prefix             string `json:"prefix,omitempty"`
	PreferredAlias     string `json:"preferred_alias,omitempty"`
	AllocationID       string `json:"allocation_id"`
}

// HierarchyQuery selects direct children or bounded descendants beneath one
// canonical root. Pagination is breadth-first by (depth, task_id).
type HierarchyQuery struct {
	Repository      string `json:"repository"`
	RootTaskID      string `json:"root_task_id"`
	Recursive       bool   `json:"recursive,omitempty"`
	IncludeDeleted  bool   `json:"include_deleted,omitempty"`
	MaxDepth        int    `json:"max_depth,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
	AllowIncomplete bool   `json:"allow_incomplete,omitempty"`
}

// HierarchyNode couples one canonical projection with its authoritative scalar
// parent and derived display alias.
type HierarchyNode struct {
	Task         TaskRecord `json:"task"`
	ParentID     string     `json:"parent_id"`
	DisplayAlias string     `json:"display_alias,omitempty"`
	Depth        int        `json:"depth"`
	Path         []string   `json:"path"`
}

// HierarchyProof binds the complete reachable scope, not merely one page.
type HierarchyProof struct {
	TaskCount             uint64       `json:"task_count"`
	Completeness          Completeness `json:"completeness"`
	MissingSeedProvenance bool         `json:"missing_seed_provenance"`
	PendingCount          uint64       `json:"pending_count"`
	HierarchyDigest       string       `json:"hierarchy_digest"`
}

// HierarchyPage returns the canonical root, a page of descendants, and proof
// over the entire bounded scope.
type HierarchyPage struct {
	Root       TaskRecord      `json:"root"`
	Nodes      []HierarchyNode `json:"nodes"`
	Proof      HierarchyProof  `json:"proof"`
	NextCursor string          `json:"next_cursor,omitempty"`
}
