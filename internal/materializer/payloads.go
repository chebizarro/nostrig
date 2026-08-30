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
	ID       string                  `json:"id"`
	Status   string                  `json:"status,omitempty"`
	Summary  string                  `json:"summary"`
	Evidence []protocol.TaskArtifact `json:"evidence,omitempty"`
}

// CommentAppendPayload appends a comment. Actor and timestamp come from the
// outer signed event.
type CommentAppendPayload struct {
	Body     string `json:"body"`
	ParentID string `json:"parent_id,omitempty"`
	Format   string `json:"format,omitempty"`
}

// LifecycleTransitionPayload atomically updates lifecycle fields.
type LifecycleTransitionPayload struct {
	Status          string                  `json:"status"`
	StatusCategory  protocol.StatusCategory `json:"status_category"`
	WorkflowStateID string                  `json:"workflow_state_id,omitempty"`
	Reason          string                  `json:"reason,omitempty"`
}

type ClaimRequestPayload struct {
	Worker  string `json:"worker"`
	LeaseID string `json:"lease_id,omitempty"`
}

type ClaimGrantPayload struct {
	Worker         string   `json:"worker"`
	LeaseID        string   `json:"lease_id"`
	ExpiresAt      int64    `json:"expires_at"`
	RequestEventID string   `json:"request_event_id"`
	Frontier       []string `json:"frontier"`
}

type ClaimReleasePayload struct {
	Worker  string `json:"worker"`
	LeaseID string `json:"lease_id"`
	Reason  string `json:"reason,omitempty"`
}

type ReviewRequestPayload struct {
	Reviewer     string   `json:"reviewer,omitempty"`
	Requirements []string `json:"requirements"`
}

type ReviewDecisionPayload struct {
	Reviewer string `json:"reviewer"`
	Reason   string `json:"reason,omitempty"`
}

type EvidenceAttachPayload protocol.TaskArtifact

type ExecutionPayload struct {
	ID           string                  `json:"id"`
	Agent        string                  `json:"agent,omitempty"`
	AgentSession string                  `json:"agent_session,omitempty"`
	Status       string                  `json:"status,omitempty"`
	Branch       string                  `json:"branch,omitempty"`
	Commits      []string                `json:"commits,omitempty"`
	Patches      []protocol.TaskArtifact `json:"patches,omitempty"`
	PullRequests []string                `json:"pull_requests,omitempty"`
	Evidence     []protocol.TaskArtifact `json:"evidence,omitempty"`
	StatusReason string                  `json:"status_reason,omitempty"`
}

type DeleteSoftPayload struct {
	Reason       string `json:"reason,omitempty"`
	RecoverUntil *int64 `json:"recover_until,omitempty"`
}

type DeleteRestorePayload struct {
	Reason string `json:"reason,omitempty"`
}

type PurgeMarkerPayload struct {
	Reason string `json:"reason"`
}

type GateRespondPayload struct {
	State    string                  `json:"state"`
	Source   string                  `json:"source"`
	Reason   string                  `json:"reason,omitempty"`
	Evidence []protocol.TaskArtifact `json:"evidence,omitempty"`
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
