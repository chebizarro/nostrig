package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// A project's health is an append-only stream, not a field. A field would make
// the newest entity revision authoritative, so two people writing an update at
// the same time would silently lose one of them; an operation stream keeps both
// and lets a deterministic causal fold say which one is current and why.
const SchemaProjectHealthAppendV1 = "manifest.project-health-append.v1"

// MaxProjectHealthNarrativeBytes bounds the required narrative. A health update
// with no explanation is a colour change nobody can act on, so the narrative is
// required; it is bounded because a health stream is read in full.
const MaxProjectHealthNarrativeBytes = 8 << 10

// ProjectHealthAppendV1 is the typed value of a project-health/append
// operation.
//
// Author identity, operation identity, and causal parents all come from the
// outer event; nothing here restates them. ProjectEventID pins the exact
// project revision the author was looking at, so a replayed update is judged
// against the revision it actually described rather than whichever revision is
// current when it is read.
type ProjectHealthAppendV1 struct {
	Schema         string        `json:"schema"`
	Project        string        `json:"project"`
	ProjectEventID string        `json:"project_event_id"`
	Health         ProjectHealth `json:"health"`
	Narrative      string        `json:"narrative"`
	RecordedAt     int64         `json:"recorded_at"`
	// PreviousFrontierDigest is the digest of the causal parents this update
	// claims to succeed. It is redundant with the parents themselves on purpose:
	// it makes a truncated or reordered parent list a refusal rather than a
	// silently different position in the stream.
	PreviousFrontierDigest string `json:"previous_frontier_digest"`
}

// CanonicalProjectHealthAppend validates a project-health/append envelope
// together with its typed value and returns the canonical value bytes.
func CanonicalProjectHealthAppend(operation *Operation, createdAt int64) (ProjectHealthAppendV1, json.RawMessage, error) {
	if operation == nil {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("operation is nil")
	}
	if operation.Domain != DomainProjectHealth || operation.Op != OpProjectHealthAppend {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("operation %q is not a project-health append", operation.Op)
	}
	if createdAt <= 0 {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project health updates require a positive created_at")
	}
	// A health update is about a project, never about a task. Admitting a task
	// selector would create a second, unreduced meaning for fields the task
	// materializer owns.
	if operation.TaskID != "" || operation.BaseCheckpoint != "" || operation.Field != "" ||
		operation.ElementID != "" || len(operation.ObservedAdds) != 0 || operation.EdgeID != "" ||
		operation.Edge != nil {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project-health/append forbids task-only selectors")
	}
	if len(operation.Targets) != 1 {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project-health/append requires exactly one project target")
	}
	target := operation.Targets[0]
	_, _, targetRepository, _, err := ParseProjectCoordinate(target)
	if err != nil {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project target: %w", err)
	}
	if targetRepository != operation.Repository {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project-health/append repository must be the project's anchor repository")
	}
	if len(operation.Value) == 0 {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project-health/append requires value")
	}

	var payload ProjectHealthAppendV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("decode project health payload: %w", err)
	}
	if payload.Schema != SchemaProjectHealthAppendV1 {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project health schema must be %s", SchemaProjectHealthAppendV1)
	}
	if payload.Project != target {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project must equal the single operation target")
	}
	if !lowerHexID(payload.ProjectEventID) {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("project_event_id must be a lowercase event ID")
	}
	if !payload.Health.Valid() {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("health must be one of on-track, at-risk, or off-track")
	}
	if !projectHealthNarrative(payload.Narrative) {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("narrative must be canonical non-empty UTF-8 no longer than %d bytes", MaxProjectHealthNarrativeBytes)
	}
	if payload.RecordedAt != createdAt {
		// The signed instant is the only timestamp a verifier can trust. A
		// separate recorded_at that could disagree with it would let an author
		// backdate a health call without touching the signature.
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("recorded_at must equal the outer event created_at")
	}
	if payload.PreviousFrontierDigest != FrontierDigest(operation.Parents) {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("previous_frontier_digest does not match parents")
	}

	canonical, err := json.Marshal(payload)
	if err != nil {
		return ProjectHealthAppendV1{}, nil, fmt.Errorf("encode project health payload: %w", err)
	}
	return payload, canonical, nil
}

// DecodeProjectHealthAppend strictly decodes the typed value of one
// project-health operation. createdAt is the outer event's signed instant.
func DecodeProjectHealthAppend(operation Operation, createdAt int64) (ProjectHealthAppendV1, error) {
	local := operation
	payload, _, err := CanonicalProjectHealthAppend(&local, createdAt)
	return payload, err
}

func projectHealthNarrative(value string) bool {
	if value == "" || len(value) > MaxProjectHealthNarrativeBytes {
		return false
	}
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsRune(value, '\x00')
}
