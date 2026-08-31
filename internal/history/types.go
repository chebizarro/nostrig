// Package history reconstructs deterministic task audit timelines and revision
// diffs from the accepted operation corpus. It creates no canonical events or
// persistent history projections.
package history

import (
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type RevisionSelectorKind string

const (
	RevisionActive     RevisionSelectorKind = "active"
	RevisionEvent      RevisionSelectorKind = "event"
	RevisionFrontier   RevisionSelectorKind = "frontier"
	RevisionProjection RevisionSelectorKind = "projection"
)

// RevisionSelector names reconstructable state. Frontier members are event IDs,
// not an opaque digest, so their causal closure can be verified exactly.
type RevisionSelector struct {
	Kind               RevisionSelectorKind `json:"kind"`
	EventID            string               `json:"event_id,omitempty"`
	Frontier           []string             `json:"frontier,omitempty"`
	ProjectionRevision string               `json:"projection_revision,omitempty"`
}

type HistoryEffect string

const (
	EffectChanged       HistoryEffect = "changed"
	EffectNoEffect      HistoryEffect = "no_effect"
	EffectConflictLoser HistoryEffect = "conflict_loser"
	EffectPending       HistoryEffect = "pending"
	EffectRejected      HistoryEffect = "rejected"
	EffectDenied        HistoryEffect = "denied"
	EffectUnresolved    HistoryEffect = "unresolved"
)

type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeRemoved  ChangeKind = "removed"
	ChangeModified ChangeKind = "modified"
)

// FieldChange records a winning-state transition caused by one audit entry.
type FieldChange struct {
	Path    string            `json:"path"`
	Kind    ChangeKind        `json:"kind"`
	Before  json.RawMessage   `json:"before,omitempty"`
	After   json.RawMessage   `json:"after,omitempty"`
	Added   []json.RawMessage `json:"added,omitempty"`
	Removed []json.RawMessage `json:"removed,omitempty"`
}

// ConflictAudit preserves the canonical winner and losing value introduced by
// an operation even when the winning state did not change.
type ConflictAudit struct {
	Kind          materializer.ConflictKind `json:"kind"`
	Field         string                    `json:"field"`
	WinnerEventID string                    `json:"winner_event_id"`
	LoserEventID  string                    `json:"loser_event_id"`
	WinnerValue   json.RawMessage           `json:"winner_value,omitempty"`
	LoserValue    json.RawMessage           `json:"loser_value,omitempty"`
}

type HistoryEntry struct {
	EventID       string                             `json:"event_id"`
	Actor         string                             `json:"actor"`
	OccurredAt    int64                              `json:"occurred_at"`
	Domain        protocol.OperationDomain           `json:"domain"`
	Operation     protocol.OperationName             `json:"operation"`
	Authorization indexstore.AuthorizationResolution `json:"authorization"`
	Disposition   indexstore.EventDisposition        `json:"disposition,omitempty"`
	Reason        indexstore.ReasonCode              `json:"reason,omitempty"`
	Effect        HistoryEffect                      `json:"effect"`
	Changes       []FieldChange                      `json:"changes"`
	Conflicts     []ConflictAudit                    `json:"conflicts"`
	Frontier      []string                           `json:"frontier"`
	StateDigest   string                             `json:"state_digest,omitempty"`
	Payload       json.RawMessage                    `json:"payload,omitempty"`
}

type HistoryQuery struct {
	Key             indexstore.TaskKey `json:"key,omitempty"`
	Limit           int                `json:"limit,omitempty"`
	Cursor          string             `json:"cursor,omitempty"`
	IncludePayload  bool               `json:"include_payload,omitempty"`
	AllowIncomplete bool               `json:"allow_incomplete,omitempty"`
}

type RevisionEvidence struct {
	GenerationID       string                  `json:"generation_id"`
	ProjectionRevision string                  `json:"projection_revision"`
	EventID            string                  `json:"event_id,omitempty"`
	Frontier           []string                `json:"frontier"`
	FrontierDigest     string                  `json:"frontier_digest"`
	StateDigest        string                  `json:"state_digest"`
	Completeness       indexstore.Completeness `json:"completeness"`
	ProvenanceBoundary string                  `json:"provenance_boundary,omitempty"`
	Exact              bool                    `json:"exact"`
}

type TaskRevision struct {
	Selector  RevisionSelector             `json:"selector"`
	State     protocol.TaskStateV3         `json:"state"`
	Comments  []materializer.CommentRecord `json:"comments"`
	Conflicts []materializer.Conflict      `json:"conflicts"`
	Evidence  RevisionEvidence             `json:"evidence"`
}

type HistoryResult struct {
	Key        indexstore.TaskKey `json:"key"`
	Evidence   RevisionEvidence   `json:"evidence"`
	Entries    []HistoryEntry     `json:"entries"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

type DiffRequest struct {
	From            RevisionSelector `json:"from"`
	To              RevisionSelector `json:"to"`
	AllowIncomplete bool             `json:"allow_incomplete,omitempty"`
}

type FieldDiff = FieldChange

type TaskDiff struct {
	Key   indexstore.TaskKey `json:"key"`
	From  TaskRevision       `json:"from"`
	To    TaskRevision       `json:"to"`
	Diffs []FieldDiff        `json:"diffs"`
}
