package protocol

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const MaxCommentEvidence = 32

// CommentAction is the closed correction vocabulary carried by comment/append.
type CommentAction string

const (
	CommentActionCreate CommentAction = "create"
	CommentActionEdit   CommentAction = "edit"
	CommentActionDelete CommentAction = "delete"
)

func (action CommentAction) Valid() bool {
	switch action {
	case CommentActionCreate, CommentActionEdit, CommentActionDelete:
		return true
	default:
		return false
	}
}

// CommentMode distinguishes ordinary threaded comments from immutable notes.
type CommentMode string

const (
	CommentModeComment CommentMode = "comment"
	CommentModeNote    CommentMode = "note"
)

func (mode CommentMode) Valid() bool {
	return mode == CommentModeComment || mode == CommentModeNote
}

// CommentFormat is the closed body-format vocabulary.
type CommentFormat string

const (
	CommentFormatPlain    CommentFormat = "plain"
	CommentFormatMarkdown CommentFormat = "markdown"
)

func (format CommentFormat) Valid() bool {
	return format == CommentFormatPlain || format == CommentFormatMarkdown
}

// CommentAppendPayload is the typed value for comment/append. Actor identity,
// operation identity, and operation time come exclusively from the outer event.
type CommentAppendPayload struct {
	Action            CommentAction  `json:"action"`
	Mode              CommentMode    `json:"mode"`
	CommentID         string         `json:"comment_id,omitempty"`
	ParentID          string         `json:"parent_id,omitempty"`
	Body              string         `json:"body,omitempty"`
	Format            CommentFormat  `json:"format,omitempty"`
	Evidence          []TaskArtifact `json:"evidence,omitempty"`
	AssertedAuthor    string         `json:"asserted_author,omitempty"`
	AssertedCreatedAt *int64         `json:"asserted_created_at,omitempty"`
}

// CanonicalCommentAppendPayload strictly decodes and validates a typed comment
// value, then returns its normalized representation and canonical JSON.
func CanonicalCommentAppendPayload(operation *Operation) (CommentAppendPayload, json.RawMessage, error) {
	if operation == nil || operation.Op != OpCommentAppend || operation.Domain != DomainComment {
		return CommentAppendPayload{}, nil, fmt.Errorf("comment payload requires comment/append operation")
	}
	if len(operation.Value) == 0 {
		return CommentAppendPayload{}, nil, fmt.Errorf("comment/append requires value")
	}
	var payload CommentAppendPayload
	if err := decodeStrict(string(operation.Value), &payload); err != nil {
		return CommentAppendPayload{}, nil, fmt.Errorf("decode comment payload: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(operation.Value, &fields); err != nil {
		return CommentAppendPayload{}, nil, fmt.Errorf("decode comment payload fields: %w", err)
	}
	has := func(name string) bool { _, ok := fields[name]; return ok }
	if !has("action") || !payload.Action.Valid() {
		return CommentAppendPayload{}, nil, fmt.Errorf("action must be create, edit, or delete")
	}
	if !has("mode") || !payload.Mode.Valid() {
		return CommentAppendPayload{}, nil, fmt.Errorf("mode must be comment or note")
	}

	switch payload.Action {
	case CommentActionCreate:
		if has("comment_id") {
			return CommentAppendPayload{}, nil, fmt.Errorf("create forbids comment_id")
		}
		if !has("body") || strings.TrimSpace(payload.Body) == "" || len(payload.Body) > MaxOperationBytes {
			return CommentAppendPayload{}, nil, fmt.Errorf("create requires a non-whitespace body within the operation limit")
		}
		if payload.Mode == CommentModeNote {
			if has("parent_id") {
				return CommentAppendPayload{}, nil, fmt.Errorf("note create forbids parent_id")
			}
		} else if has("parent_id") {
			if !lowerEventID(payload.ParentID) || !directCommentParent(operation.Parents, payload.ParentID) {
				return CommentAppendPayload{}, nil, fmt.Errorf("parent_id must be a lowercase event ID included directly in parents")
			}
		}
	case CommentActionEdit:
		if payload.Mode != CommentModeComment {
			return CommentAppendPayload{}, nil, fmt.Errorf("notes cannot be edited")
		}
		if !has("comment_id") || !lowerEventID(payload.CommentID) || !directCommentParent(operation.Parents, payload.CommentID) {
			return CommentAppendPayload{}, nil, fmt.Errorf("edit comment_id must be a lowercase event ID included directly in parents")
		}
		if has("parent_id") {
			return CommentAppendPayload{}, nil, fmt.Errorf("edit forbids parent_id")
		}
		if !has("body") || strings.TrimSpace(payload.Body) == "" || len(payload.Body) > MaxOperationBytes {
			return CommentAppendPayload{}, nil, fmt.Errorf("edit requires a non-whitespace body within the operation limit")
		}
	case CommentActionDelete:
		if payload.Mode != CommentModeComment {
			return CommentAppendPayload{}, nil, fmt.Errorf("notes cannot be deleted")
		}
		if !has("comment_id") || !lowerEventID(payload.CommentID) || !directCommentParent(operation.Parents, payload.CommentID) {
			return CommentAppendPayload{}, nil, fmt.Errorf("delete comment_id must be a lowercase event ID included directly in parents")
		}
		for _, field := range []string{"parent_id", "body", "format", "evidence", "asserted_author", "asserted_created_at"} {
			if has(field) {
				return CommentAppendPayload{}, nil, fmt.Errorf("delete forbids %s", field)
			}
		}
	}

	if payload.Action != CommentActionDelete {
		if has("format") {
			if !payload.Format.Valid() {
				return CommentAppendPayload{}, nil, fmt.Errorf("format must be plain or markdown")
			}
		} else {
			payload.Format = CommentFormatPlain
		}
		if len(payload.Evidence) > MaxCommentEvidence {
			return CommentAppendPayload{}, nil, fmt.Errorf("evidence exceeds %d artifacts", MaxCommentEvidence)
		}
		for i, artifact := range payload.Evidence {
			if err := validCommentArtifact(artifact); err != nil {
				return CommentAppendPayload{}, nil, fmt.Errorf("evidence %d: %w", i, err)
			}
		}
	}

	asserted := has("asserted_author") || has("asserted_created_at")
	if asserted {
		if payload.Action != CommentActionCreate || operation.Import == nil || operation.Import.SourceID == "" {
			return CommentAppendPayload{}, nil, fmt.Errorf("asserted identity is allowed only for imported creates with source_id")
		}
		if has("asserted_author") && strings.TrimSpace(payload.AssertedAuthor) == "" {
			return CommentAppendPayload{}, nil, fmt.Errorf("asserted_author cannot be empty")
		}
		if payload.AssertedCreatedAt != nil && *payload.AssertedCreatedAt <= 0 {
			return CommentAppendPayload{}, nil, fmt.Errorf("asserted_created_at must be positive")
		}
	}

	payload.Evidence = append([]TaskArtifact(nil), payload.Evidence...)
	canonical, err := json.Marshal(payload)
	if err != nil {
		return CommentAppendPayload{}, nil, fmt.Errorf("encode comment payload: %w", err)
	}
	return payload, canonical, nil
}

func directCommentParent(parents []string, target string) bool {
	for _, parent := range parents {
		if parent == target {
			return true
		}
	}
	return false
}

func lowerEventID(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validCommentArtifact(artifact TaskArtifact) error {
	if strings.TrimSpace(artifact.URL) == "" {
		return fmt.Errorf("url is required")
	}
	if len(artifact.SHA256) != 64 || artifact.SHA256 != strings.ToLower(artifact.SHA256) {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters")
	}
	if _, err := hex.DecodeString(artifact.SHA256); err != nil {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters")
	}
	return nil
}
