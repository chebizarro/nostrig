package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Operation is the content schema for kind 1900 durable operations. The outer
// Nostr event ID is the operation ID; actor identity comes only from its signer.
type Operation struct {
	Schema         string          `json:"schema"`
	Domain         OperationDomain `json:"domain"`
	Op             OperationName   `json:"op"`
	Repository     string          `json:"repository"`
	Targets        []string        `json:"targets,omitempty"`
	TaskID         string          `json:"task_id,omitempty"`
	Policy         string          `json:"policy"`
	PolicyEventID  string          `json:"policy_event_id"`
	Parents        []string        `json:"parents,omitempty"`
	BaseCheckpoint string          `json:"base_checkpoint,omitempty"`
	Grant          string          `json:"grant,omitempty"`
	// Workflow and WorkflowEventID pin the exact workflow-configuration
	// revision a task operation was prepared under. They are set together or
	// not at all: a coordinate without its revision would name a moving target,
	// and a revision without its coordinate would name nothing.
	Workflow        string          `json:"workflow,omitempty"`
	WorkflowEventID string          `json:"workflow_event_id,omitempty"`
	Field           string          `json:"field,omitempty"`
	ElementID       string          `json:"element_id,omitempty"`
	ObservedAdds    []string        `json:"observed_adds,omitempty"`
	EdgeID          string          `json:"edge_id,omitempty"`
	Edge            *DependencyEdge `json:"edge,omitempty"`
	Value           json.RawMessage `json:"value,omitempty"`
	Import          *ImportMetadata `json:"import,omitempty"`
}

// DependencyEdge is the stable edge record used by dependency/add.
type DependencyEdge struct {
	ID       string          `json:"id"`
	Source   string          `json:"source"`
	Target   string          `json:"target"`
	Type     string          `json:"type"`
	GateMode string          `json:"gate_mode,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// ImportMetadata links an imported operation to its deterministic source batch.
type ImportMetadata struct {
	BatchID  string `json:"batch_id"`
	Source   string `json:"source"`
	SourceID string `json:"source_id,omitempty"`
}

// CollaborationEntity is the content schema for kind 30910 entities. Closed
// typed entity data such as memory snapshots is defined beside its domain
// validator rather than weakening this generic envelope.
type CollaborationEntity struct {
	Schema string          `json:"schema"`
	Type   EntityType      `json:"type"`
	Scope  string          `json:"scope"`
	ID     string          `json:"id"`
	Data   json.RawMessage `json:"data"`
}

// TaskCheckpointV3 is the content schema for kind 30911 checkpoints.
type TaskCheckpointV3 struct {
	Schema                string          `json:"schema"`
	Repository            string          `json:"repository"`
	Policy                string          `json:"policy"`
	PolicyEventID         string          `json:"policy_event_id"`
	ProtocolVersion       string          `json:"protocol_version"`
	MaterializerVersion   string          `json:"materializer_version"`
	Frontier              []string        `json:"frontier"`
	FrontierDigest        string          `json:"frontier_digest"`
	CompatibilityRevision string          `json:"compatibility_revision"`
	Task                  TaskStateV3     `json:"task"`
	Conflicts             []FieldConflict `json:"conflicts,omitempty"`
}

// SealedTaskContent maps a task field name to the ciphertext its value was
// sealed to under the team epoch key. Only the fields TaskFieldSealable admits
// may appear; see docs/designs/task-content-encryption.md.
type SealedTaskContent = map[string]*SealedContentV1

// TaskStateV3 is the complete task materialization embedded in a checkpoint.
type TaskStateV3 struct {
	ID                  string                 `json:"id"`
	Title               string                 `json:"title"`
	Description         string                 `json:"description,omitempty"`
	Status              string                 `json:"status"`
	StatusCategory      StatusCategory         `json:"status_category"`
	Priority            *int32                 `json:"priority,omitempty"`
	IssueType           string                 `json:"issue_type,omitempty"`
	Assignee            string                 `json:"assignee,omitempty"`
	Owner               string                 `json:"owner,omitempty"`
	CreatedAt           *int64                 `json:"created_at,omitempty"`
	CreatedBy           string                 `json:"created_by,omitempty"`
	UpdatedAt           *int64                 `json:"updated_at,omitempty"`
	StartedAt           *int64                 `json:"started_at,omitempty"`
	ClaimedAt           *int64                 `json:"claimed_at,omitempty"`
	AssigneeSoft        bool                   `json:"assignee_soft,omitempty"`
	BlockedAt           *int64                 `json:"blocked_at,omitempty"`
	ReviewedAt          *int64                 `json:"reviewed_at,omitempty"`
	ClosedAt            *int64                 `json:"closed_at,omitempty"`
	CloseReason         string                 `json:"close_reason,omitempty"`
	StatusReason        string                 `json:"status_reason,omitempty"`
	BlockerDescription  string                 `json:"blocker_description,omitempty"`
	AcceptanceCriteria  string                 `json:"acceptance_criteria,omitempty"`
	Notes               string                 `json:"notes,omitempty"`
	TeamID              string                 `json:"team_id,omitempty"`
	WorkflowStateID     string                 `json:"workflow_state_id,omitempty"`
	EstimatePoints      *int32                 `json:"estimate_points,omitempty"`
	DueAt               *int64                 `json:"due_at,omitempty"`
	DeferUntil          *int64                 `json:"defer_until,omitempty"`
	ArchivedAt          *int64                 `json:"archived_at,omitempty"`
	DeletedAt           *int64                 `json:"deleted_at,omitempty"`
	RecoverUntil        *int64                 `json:"recover_until,omitempty"`
	PurgedAt            *int64                 `json:"purged_at,omitempty"`
	ExpiresAt           *int64                 `json:"expires_at,omitempty"`
	Design              string                 `json:"design,omitempty"`
	Skills              []string               `json:"skills,omitempty"`
	SpecIDs             []string               `json:"spec_ids,omitempty"`
	ParentID            string                 `json:"parent_id,omitempty"`
	ProjectIDs          []string               `json:"project_ids,omitempty"`
	CycleID             string                 `json:"cycle_id,omitempty"`
	LabelIDs            []string               `json:"label_ids,omitempty"`
	Labels              []string               `json:"labels,omitempty"`
	DependsOn           []string               `json:"depends_on,omitempty"`
	Dependencies        []TaskDependency       `json:"dependencies,omitempty"`
	DependencyCount     *int32                 `json:"dependency_count,omitempty"`
	DependentCount      *int32                 `json:"dependent_count,omitempty"`
	CommentCount        *int32                 `json:"comment_count,omitempty"`
	Checkpoints         []TaskCheckpointRecord `json:"checkpoints,omitempty"`
	Branch              string                 `json:"branch,omitempty"`
	Commits             []string               `json:"commits,omitempty"`
	Patches             []TaskArtifact         `json:"patches,omitempty"`
	PullRequests        []string               `json:"pull_requests,omitempty"`
	Evidence            []TaskArtifact         `json:"evidence,omitempty"`
	Review              *TaskReview            `json:"review,omitempty"`
	QualityGate         *TaskQualityGate       `json:"quality_gate,omitempty"`
	Project             string                 `json:"project,omitempty"`
	Epic                string                 `json:"epic,omitempty"`
	Queue               string                 `json:"queue,omitempty"`
	Repository          string                 `json:"repository,omitempty"`
	ExecutionAttempts   []TaskExecution        `json:"execution_attempts,omitempty"`
	AgentSessions       []TaskAgentSession     `json:"agent_sessions,omitempty"`
	Metadata            map[string]string      `json:"metadata,omitempty"`
	DuplicateOf         string                 `json:"duplicate_of,omitempty"`
	SupersededBy        string                 `json:"superseded_by,omitempty"`
	Pinned              bool                   `json:"pinned,omitempty"`
	Hooked              bool                   `json:"hooked,omitempty"`
	TemplateID          string                 `json:"template_id,omitempty"`
	RecurrenceRule      string                 `json:"recurrence_rule,omitempty"`
	NextOccurrence      *int64                 `json:"next_occurrence,omitempty"`
	CustomerRequestRefs []string               `json:"customer_request_refs,omitempty"`
	IntakeRequestRefs   []string               `json:"intake_request_refs,omitempty"`
	Aliases             []string               `json:"aliases,omitempty"`

	// SealedContent holds the ciphertext for prose fields sealed under the
	// team epoch key, keyed by field name. A field appears here XOR in its
	// plaintext member above -- never both, because a stale plaintext beside a
	// current ciphertext would be the leak the sealing existed to prevent.
	//
	// It is omitempty and nil for every task that seals nothing, so a task that
	// existed before this field did serialises byte-identically and its digests
	// are unchanged.
	SealedContent SealedTaskContent `json:"sealed_content,omitempty"`
}

// TaskDependency is the checkpoint projection of a stable dependency edge.
type TaskDependency struct {
	EdgeID    string          `json:"edge_id"`
	Source    string          `json:"source"`
	Target    string          `json:"target"`
	Type      string          `json:"type"`
	GateMode  string          `json:"gate_mode,omitempty"`
	CreatedAt *int64          `json:"created_at,omitempty"`
	CreatedBy string          `json:"created_by,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

// TaskArtifact describes immutable evidence or a source-control artifact.
type TaskArtifact struct {
	Kind      string `json:"kind,omitempty"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"media_type,omitempty"`
	SizeBytes uint64 `json:"size_bytes,omitempty"`
	Name      string `json:"name,omitempty"`
	Reference string `json:"reference,omitempty"`
	// ExpiresAt is the author's optional retention opt-in in Unix seconds. When
	// set, the artifact is eligible for retention sweep after this time.
	ExpiresAt *int64 `json:"expires_at,omitempty"`
	// Envelope is the public attachment binding (bc4z). Present only for
	// Blossom-transported attachments. It carries the plaintext digest, epoch,
	// and sealed expiry so the sweeper can plan without decrypting a single
	// ciphertext. The sweeper reads epoch for the audit trail only (§4.2 of
	// the blob-retention design), never for a decision.
	Envelope *AttachmentEnvelopeV1 `json:"envelope,omitempty"`
}

// TaskCheckpointRecord retains bounded legacy checkpoint records from V2.
type TaskCheckpointRecord struct {
	ID        string         `json:"id"`
	Actor     string         `json:"actor,omitempty"`
	Status    string         `json:"status,omitempty"`
	Summary   string         `json:"summary"`
	CreatedAt *int64         `json:"created_at,omitempty"`
	Evidence  []TaskArtifact `json:"evidence,omitempty"`
}

type TaskReview struct {
	Required     bool     `json:"required,omitempty"`
	Requirements []string `json:"requirements,omitempty"`
	Reviewer     string   `json:"reviewer,omitempty"`
	State        string   `json:"state,omitempty"`
}

type TaskQualityGate struct {
	Required  bool           `json:"required,omitempty"`
	State     string         `json:"state,omitempty"`
	Source    string         `json:"source,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	CheckedAt *int64         `json:"checked_at,omitempty"`
	Evidence  []TaskArtifact `json:"evidence,omitempty"`
}

type TaskExecution struct {
	ID           string         `json:"id"`
	Agent        string         `json:"agent,omitempty"`
	AgentSession string         `json:"agent_session,omitempty"`
	Status       string         `json:"status,omitempty"`
	StartedAt    *int64         `json:"started_at,omitempty"`
	EndedAt      *int64         `json:"ended_at,omitempty"`
	Branch       string         `json:"branch,omitempty"`
	Commits      []string       `json:"commits,omitempty"`
	Patches      []TaskArtifact `json:"patches,omitempty"`
	PullRequests []string       `json:"pull_requests,omitempty"`
	Evidence     []TaskArtifact `json:"evidence,omitempty"`
	StatusReason string         `json:"status_reason,omitempty"`
}

type TaskAgentSession struct {
	ID         string        `json:"id"`
	Agent      string        `json:"agent,omitempty"`
	Status     string        `json:"status,omitempty"`
	StartedAt  *int64        `json:"started_at,omitempty"`
	EndedAt    *int64        `json:"ended_at,omitempty"`
	Transcript *TaskArtifact `json:"transcript,omitempty"`
}

// FieldConflict preserves a deterministic merge loser for audit and restore.
type FieldConflict struct {
	Field         string          `json:"field"`
	WinnerEventID string          `json:"winner_event_id"`
	LoserEventID  string          `json:"loser_event_id"`
	WinnerValue   json.RawMessage `json:"winner_value,omitempty"`
	LoserValue    json.RawMessage `json:"loser_value,omitempty"`
}

// Presence is the content schema for kind 20900 ephemeral hints.
type Presence struct {
	Schema     string            `json:"schema"`
	Op         PresenceOperation `json:"op"`
	Scope      string            `json:"scope"`
	Target     string            `json:"target,omitempty"`
	Recipients []string          `json:"recipients,omitempty"`
	Frontier   []string          `json:"frontier,omitempty"`
	ExpiresAt  int64             `json:"expires_at"`
}

// FrontierDigest returns the protocol digest for a sorted causal frontier:
// SHA-256 of each lowercase event ID followed by a single LF byte.
func FrontierDigest(frontier []string) string {
	h := sha256.New()
	for _, id := range frontier {
		h.Write([]byte(strings.ToLower(id)))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
