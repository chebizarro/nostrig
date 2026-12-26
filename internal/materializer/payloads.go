package materializer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CheckpointAppendPayload appends a bounded checkpoint/audit record.
type CheckpointAppendPayload struct {
	ID     string `json:"id"`
	Status string `json:"status,omitempty"`
	// Actor is who recorded the checkpoint. It is carried rather than derived
	// from the signer because under dual-write the signer is the coordinator,
	// while the checkpoint belongs to the agent that reported it -- the same
	// reason created_by is carried (nostrig-qcb, nostrig-i6q). It is optional:
	// a checkpoint from before this field defaults to its signer.
	Actor    string                  `json:"actor,omitempty"`
	Summary  string                  `json:"summary"`
	Evidence []protocol.TaskArtifact `json:"evidence,omitempty"`
	// AssertedCreatedAt preserves the source timestamp of an imported legacy
	// checkpoint. It is accepted only on operations carrying import metadata.
	AssertedCreatedAt *int64 `json:"asserted_created_at,omitempty"`
}

// LifecycleAction identifies one closed lifecycle transition variant.
type LifecycleAction string

const (
	LifecycleActionTransition     LifecycleAction = "transition"
	LifecycleActionDefer          LifecycleAction = "defer"
	LifecycleActionUndefer        LifecycleAction = "undefer"
	LifecycleActionReopen         LifecycleAction = "reopen"
	LifecycleActionArchive        LifecycleAction = "archive"
	LifecycleActionUnarchive      LifecycleAction = "unarchive"
	LifecycleActionDuplicateMerge LifecycleAction = "duplicate-merge"
	LifecycleActionSupersede      LifecycleAction = "supersede"
)

// LifecycleTransitionPayload atomically updates lifecycle fields. Action is
// optional for compatibility with the original transition payload.
type LifecycleTransitionPayload struct {
	Action          LifecycleAction         `json:"action,omitempty"`
	Status          string                  `json:"status,omitempty"`
	StatusCategory  protocol.StatusCategory `json:"status_category,omitempty"`
	WorkflowStateID string                  `json:"workflow_state_id,omitempty"`
	Reason          string                  `json:"reason,omitempty"`
	// CloseReason is why a task reached a terminal state, which is a different
	// statement from why it is in its current status. The V2 document has
	// always carried both; a terminal transition that carried only one made
	// every close with a reason disagree with its own projection
	// (nostrig-i6q). An omitted value keeps the older behaviour of reusing
	// Reason, so existing history reduces unchanged.
	CloseReason   string `json:"close_reason,omitempty"`
	DeferUntil    *int64 `json:"defer_until,omitempty"`
	RelatedTaskID string `json:"related_task_id,omitempty"`
	// Asserted lifecycle instants preserve the chronology of a deterministic
	// legacy seed. They are accepted only on imported operations.
	AssertedStartedAt  *int64 `json:"asserted_started_at,omitempty"`
	AssertedClaimedAt  *int64 `json:"asserted_claimed_at,omitempty"`
	AssertedBlockedAt  *int64 `json:"asserted_blocked_at,omitempty"`
	AssertedReviewedAt *int64 `json:"asserted_reviewed_at,omitempty"`
	AssertedClosedAt   *int64 `json:"asserted_closed_at,omitempty"`
}

// ClaimRequestPayload records a worker's non-authoritative claim request.
type ClaimRequestPayload struct {
	Worker  string `json:"worker"`
	LeaseID string `json:"lease_id,omitempty"`
}

// ClaimGrantPayload records an authority-approved, causally linked claim lease.
type ClaimGrantPayload struct {
	Worker         string   `json:"worker"`
	LeaseID        string   `json:"lease_id"`
	ExpiresAt      int64    `json:"expires_at"`
	RequestEventID string   `json:"request_event_id"`
	Frontier       []string `json:"frontier"`
	Soft           bool     `json:"soft,omitempty"`
}

// ClaimReleasePayload releases the causally current claim lease.
type ClaimReleasePayload struct {
	Worker  string `json:"worker"`
	LeaseID string `json:"lease_id"`
	Reason  string `json:"reason,omitempty"`
}

// ReviewRequestPayload opens or replaces the task's review requirements.
type ReviewRequestPayload struct {
	Reviewer           string   `json:"reviewer,omitempty"`
	Requirements       []string `json:"requirements"`
	AssertedReviewedAt *int64   `json:"asserted_reviewed_at,omitempty"`
}

// ReviewDecisionPayload records an authority-approved review decision.
type ReviewDecisionPayload struct {
	Reviewer           string `json:"reviewer"`
	Reason             string `json:"reason,omitempty"`
	AssertedReviewedAt *int64 `json:"asserted_reviewed_at,omitempty"`
}

// EvidenceAttachPayload attaches one immutable task artifact.
type EvidenceAttachPayload protocol.TaskArtifact

// ExecutionPayload creates or updates a stable execution-attempt record.
type ExecutionPayload struct {
	ID                string                  `json:"id"`
	Agent             string                  `json:"agent,omitempty"`
	AgentSession      string                  `json:"agent_session,omitempty"`
	Status            string                  `json:"status,omitempty"`
	Branch            string                  `json:"branch,omitempty"`
	Commits           []string                `json:"commits,omitempty"`
	Patches           []protocol.TaskArtifact `json:"patches,omitempty"`
	PullRequests      []string                `json:"pull_requests,omitempty"`
	Evidence          []protocol.TaskArtifact `json:"evidence,omitempty"`
	StatusReason      string                  `json:"status_reason,omitempty"`
	AssertedStartedAt *int64                  `json:"asserted_started_at,omitempty"`
	AssertedEndedAt   *int64                  `json:"asserted_ended_at,omitempty"`
}

// AgentSessionPayload is one agent session's identity and state.
//
// A session references a transcript rather than embedding one: the transcript
// is an artifact like any other, and this protocol does not host logs.
type AgentSessionPayload struct {
	ID                string                 `json:"id"`
	Agent             string                 `json:"agent,omitempty"`
	Status            string                 `json:"status,omitempty"`
	Transcript        *protocol.TaskArtifact `json:"transcript,omitempty"`
	AssertedStartedAt *int64                 `json:"asserted_started_at,omitempty"`
	AssertedEndedAt   *int64                 `json:"asserted_ended_at,omitempty"`
}

// QualityGatePayload carries either a quality requirement or its answer.
//
// A requirement states that closing this task must satisfy a quality gate that
// nothing has answered yet; an answer states what a named source decided. They
// are separate operations over one payload because they differ in exactly one
// way that matters: an answer has a source, and a requirement cannot have one.
type QualityGatePayload struct {
	State    string                  `json:"state"`
	Source   string                  `json:"source,omitempty"`
	Reason   string                  `json:"reason,omitempty"`
	Evidence []protocol.TaskArtifact `json:"evidence,omitempty"`
}

// DeleteSoftPayload marks a task deleted with an optional recovery deadline.
type DeleteSoftPayload struct {
	Reason       string `json:"reason,omitempty"`
	RecoverUntil *int64 `json:"recover_until,omitempty"`
}

// DeleteRestorePayload restores a causally deleted task.
type DeleteRestorePayload struct {
	Reason string `json:"reason,omitempty"`
}

// PurgeMarkerPayload appends an authority-approved purge audit marker.
type PurgeMarkerPayload struct {
	Reason string `json:"reason"`
}

func decodePayload(raw json.RawMessage, destination any) error {
	if len(raw) == 0 {
		return fmt.Errorf("payload is required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

func canonicalPayload(raw json.RawMessage, destination any) (json.RawMessage, error) {
	if err := decodePayload(raw, destination); err != nil {
		return nil, err
	}
	return json.Marshal(destination)
}

func validateArtifacts(artifacts []protocol.TaskArtifact) error {
	for i, artifact := range artifacts {
		if err := validateArtifact(artifact); err != nil {
			return fmt.Errorf("artifact %d: %w", i, err)
		}
	}
	return nil
}

func validateUniqueStrings(values []string, required bool) error {
	if required && len(values) == 0 {
		return fmt.Errorf("at least one value is required")
	}
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("values must be non-empty")
		}
		if _, duplicate := seen[value]; duplicate {
			return fmt.Errorf("values must be unique")
		}
		seen[value] = struct{}{}
	}
	return nil
}

func validateEventIDs(values []string, required bool) error {
	if err := validateUniqueStrings(values, required); err != nil {
		return err
	}
	if !sort.StringsAreSorted(values) {
		return fmt.Errorf("event IDs must be sorted")
	}
	for _, value := range values {
		if len(value) != 64 || strings.ToLower(value) != value {
			return fmt.Errorf("event IDs must be lowercase 32-byte hex")
		}
		if _, err := hex.DecodeString(value); err != nil {
			return fmt.Errorf("event IDs must be lowercase 32-byte hex")
		}
	}
	return nil
}
