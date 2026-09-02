package materializer

import (
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskCoordinate identifies the single task owned by a TaskMaterializer.
type TaskCoordinate struct {
	Repository string `json:"repository"`
	TaskID     string `json:"task_id"`
}

// Config contains immutable values that participate in snapshots.
type Config struct {
	ProtocolVersion     string `json:"protocol_version"`
	MaterializerVersion string `json:"materializer_version"`
}

// ReplayBasisVersion is the current stable serialization format emitted by
// ExportReplayBasis.
const ReplayBasisVersion = "manifest.replay-basis.v1"

// ReplayBasis is a canonical, locally persisted exact-replay companion for a
// TaskCheckpointV3. Slices are sorted and maps are deliberately excluded from
// its public wire shape.
type ReplayBasis struct {
	Version               string           `json:"version"`
	Coordinate            TaskCoordinate   `json:"coordinate"`
	CheckpointFrontier    []string         `json:"checkpoint_frontier"`
	CheckpointDigest      string           `json:"checkpoint_digest"`
	CompatibilityRevision string           `json:"compatibility_revision"`
	Nodes                 []ReplayNode     `json:"nodes,omitempty"`
	Pending               []ReplayPending  `json:"pending,omitempty"`
	Rejected              []ReplayRejected `json:"rejected,omitempty"`
	Digest                string           `json:"digest"`
}

// ReplayNode is one applied operation and its original canonical fingerprint.
type ReplayNode struct {
	Context     OperationContext `json:"context"`
	Fingerprint string           `json:"fingerprint"`
}

// ReplayPending retains an event quarantined on missing causal references.
type ReplayPending struct {
	Event         json.RawMessage       `json:"event"`
	Context       OperationContext      `json:"context"`
	Authorization AuthorizationDecision `json:"authorization"`
	Fingerprint   string                `json:"fingerprint"`
}

// ReplayRejected retains terminal rejection identity/collision information.
type ReplayRejected struct {
	EventID     string    `json:"event_id"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Rejection   Rejection `json:"rejection"`
}

// ApplyStatus is the closed outcome vocabulary for Apply.
type ApplyStatus string

const (
	StatusApplied       ApplyStatus = "applied"
	StatusPendingParent ApplyStatus = "pending-parent"
	StatusRejected      ApplyStatus = "rejected"
)

// ApplyResult reports the direct result and any pending descendants released by
// the call. All slices are caller-owned.
type ApplyResult struct {
	Status         ApplyStatus     `json:"status"`
	EventID        string          `json:"event_id,omitempty"`
	Duplicate      bool            `json:"duplicate,omitempty"`
	MissingParents []string        `json:"missing_parents,omitempty"`
	Frontier       []string        `json:"frontier"`
	Cascade        []CascadeResult `json:"cascade,omitempty"`
	Rejection      *Rejection      `json:"rejection,omitempty"`
}

// CascadeResult reports a pending descendant that became applied or terminally
// rejected while processing another event.
type CascadeResult struct {
	Status    ApplyStatus `json:"status"`
	EventID   string      `json:"event_id"`
	Rejection *Rejection  `json:"rejection,omitempty"`
}

// AuthorizationOutcome is a caller-resolved immutable policy result.
type AuthorizationOutcome string

const (
	AuthorizationAllow      AuthorizationOutcome = "allow"
	AuthorizationDeny       AuthorizationOutcome = "deny"
	AuthorizationUnresolved AuthorizationOutcome = "unresolved"
)

// AuthorityCapability is a fixed minimum authority enforced in addition to the
// caller's repository policy decision.
type AuthorityCapability string

const (
	CapabilityMutation            AuthorityCapability = "mutation"
	CapabilityCoordination        AuthorityCapability = "coordination"
	CapabilityProtectedTransition AuthorityCapability = "protected-transition"
	CapabilityReview              AuthorityCapability = "review"
	CapabilityGate                AuthorityCapability = "gate"
	CapabilityPurge               AuthorityCapability = "purge"
	CapabilityCommentModeration   AuthorityCapability = "comment-moderation"
)

// AuthorizationDecision is resolved outside the materializer. Capabilities
// must be sorted, unique, and drawn from the closed vocabulary above.
type AuthorizationDecision struct {
	Outcome             AuthorizationOutcome  `json:"outcome"`
	Capabilities        []AuthorityCapability `json:"capabilities,omitempty"`
	ProtectedTransition bool                  `json:"protected_transition,omitempty"`
	Reason              string                `json:"reason,omitempty"`
}

// OperationContext preserves metadata supplied only by the signed outer event.
type OperationContext struct {
	EventID   string             `json:"event_id"`
	Signer    string             `json:"signer"`
	CreatedAt int64              `json:"created_at"`
	Operation protocol.Operation `json:"operation"`
}

// PendingOperation is a defensive view of a quarantined operation.
type PendingOperation struct {
	Context        OperationContext `json:"context"`
	Parents        []string         `json:"parents"`
	MissingParents []string         `json:"missing_parents"`
}

// Completeness describes whether known causal inputs have been applied.
type Completeness string

const (
	CompletenessComplete          Completeness = "complete"
	CompletenessPendingParents    Completeness = "pending_parents"
	CompletenessStale             Completeness = "stale"
	CompletenessBoundedIncomplete Completeness = "bounded_incomplete"
)

// StateInfo is a compact materializer health view.
type StateInfo struct {
	Completeness  Completeness `json:"completeness"`
	AppliedCount  int          `json:"applied_count"`
	PendingCount  int          `json:"pending_count"`
	RejectedCount int          `json:"rejected_count"`
}

// ConflictKind distinguishes scalar, set-element, and stable-edge conflicts.
type ConflictKind string

const (
	ConflictScalar         ConflictKind = "scalar"
	ConflictSetElement     ConflictKind = "set-element"
	ConflictDependencyEdge ConflictKind = "dependency-edge"
)

// VersionRef identifies one immutable operation version.
type VersionRef struct {
	EventID   string                 `json:"event_id"`
	Signer    string                 `json:"signer"`
	CreatedAt int64                  `json:"created_at"`
	Operation protocol.OperationName `json:"operation"`
}

// Conflict is a deterministic unresolved conflict. JSON values are canonical
// and caller-owned.
type Conflict struct {
	Kind        ConflictKind    `json:"kind"`
	Field       string          `json:"field"`
	Winner      VersionRef      `json:"winner"`
	Loser       VersionRef      `json:"loser"`
	WinnerValue json.RawMessage `json:"winner_value,omitempty"`
	LoserValue  json.RawMessage `json:"loser_value,omitempty"`
}

// StreamKind identifies one immutable task-affecting append stream.
type StreamKind string

const (
	StreamCheckpoint StreamKind = "checkpoint"
	StreamComment    StreamKind = "comment"
	StreamNote       StreamKind = "note"
	StreamLifecycle  StreamKind = "lifecycle"
	StreamClaim      StreamKind = "claim"
	StreamReview     StreamKind = "review"
	StreamEvidence   StreamKind = "evidence"
	StreamExecution  StreamKind = "execution"
	StreamSession    StreamKind = "session"
	StreamQuality    StreamKind = "quality"
	StreamDelete     StreamKind = "delete"
	StreamGate       StreamKind = "gate"
)

// AppendEntry is an immutable, defensively copied stream entry. Value is
// canonical JSON and ordering is a deterministic causal linear extension.
type AppendEntry struct {
	Stream  StreamKind      `json:"stream"`
	Version VersionRef      `json:"version"`
	Parents []string        `json:"parents,omitempty"`
	Value   json.RawMessage `json:"value"`
}
