package indexstore

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// CommentRecord is the storage-friendly deterministic current view of one
// comment or note. CanonicalJSON is the canonical materializer record JSON.
type CommentRecord struct {
	Task              TaskKey                  `json:"task"`
	ID                string                   `json:"id"`
	Mode              protocol.CommentMode     `json:"mode"`
	ParentID          string                   `json:"parent_id,omitempty"`
	Creator           string                   `json:"creator"`
	CreatedAt         int64                    `json:"created_at"`
	CurrentRevisionID string                   `json:"current_revision_id"`
	Body              string                   `json:"body,omitempty"`
	Format            protocol.CommentFormat   `json:"format,omitempty"`
	Evidence          []protocol.TaskArtifact  `json:"evidence,omitempty"`
	Deleted           bool                     `json:"deleted,omitempty"`
	DeleteEventID     string                   `json:"delete_event_id,omitempty"`
	AssertedAuthor    string                   `json:"asserted_author,omitempty"`
	AssertedCreatedAt *int64                   `json:"asserted_created_at,omitempty"`
	Import            *protocol.ImportMetadata `json:"import,omitempty"`
	SortOrdinal       int64                    `json:"sort_ordinal"`
	CanonicalJSON     json.RawMessage          `json:"canonical_json"`
}

// CommentRevisionRecord is one accepted immutable comment revision.
type CommentRevisionRecord struct {
	Task              TaskKey                  `json:"task"`
	CommentID         string                   `json:"comment_id"`
	RevisionEventID   string                   `json:"revision_event_id"`
	Action            protocol.CommentAction   `json:"action"`
	Mode              protocol.CommentMode     `json:"mode"`
	Signer            string                   `json:"signer"`
	CreatedAt         int64                    `json:"created_at"`
	Body              string                   `json:"body,omitempty"`
	Format            protocol.CommentFormat   `json:"format,omitempty"`
	Evidence          []protocol.TaskArtifact  `json:"evidence,omitempty"`
	Moderated         bool                     `json:"moderated,omitempty"`
	AssertedAuthor    string                   `json:"asserted_author,omitempty"`
	AssertedCreatedAt *int64                   `json:"asserted_created_at,omitempty"`
	Import            *protocol.ImportMetadata `json:"import,omitempty"`
	RevisionOrdinal   int64                    `json:"revision_ordinal"`
	CanonicalJSON     json.RawMessage          `json:"canonical_json"`
}

// CommentProjection couples one current record to its complete ordered history.
type CommentProjection struct {
	Current   CommentRecord           `json:"current"`
	Revisions []CommentRevisionRecord `json:"revisions"`
}

// CommentQuery filters a task's current records without weakening history.
type CommentQuery struct {
	Mode           protocol.CommentMode `json:"mode,omitempty"`
	IncludeDeleted bool                 `json:"include_deleted,omitempty"`
}

// CommentQueryResult qualifies comment records with the active projection state.
type CommentQueryResult struct {
	Task                  TaskKey             `json:"task"`
	GenerationID          string              `json:"generation_id"`
	ProjectionRevision    string              `json:"projection_revision"`
	Completeness          Completeness        `json:"completeness"`
	MissingSeedProvenance bool                `json:"missing_seed_provenance"`
	Comments              []CommentProjection `json:"comments"`
}

// NewCommentRecord converts a materializer current view to its storage form.
func NewCommentRecord(task TaskKey, input materializer.CommentRecord) (CommentRecord, error) {
	record := CommentRecord{
		Task: task, ID: input.ID, Mode: input.Mode, ParentID: input.ParentID,
		Creator: input.Creator, CreatedAt: input.CreatedAt, CurrentRevisionID: input.CurrentRevisionID,
		Body: input.Body, Format: input.Format, Evidence: append([]protocol.TaskArtifact(nil), input.Evidence...),
		Deleted: input.Deleted, DeleteEventID: input.DeleteEventID, AssertedAuthor: input.AssertedAuthor,
		AssertedCreatedAt: cloneInt64(input.AssertedCreatedAt), Import: cloneImport(input.Import),
		SortOrdinal: input.SortOrdinal,
	}
	return CanonicalCommentRecord(record)
}

// NewCommentRevisionRecord converts a materializer revision to its storage form.
func NewCommentRevisionRecord(task TaskKey, input materializer.CommentRevision) (CommentRevisionRecord, error) {
	record := CommentRevisionRecord{
		Task: task, CommentID: input.CommentID, RevisionEventID: input.RevisionEventID,
		Action: input.Action, Mode: input.Mode, Signer: input.Signer, CreatedAt: input.CreatedAt,
		Body: input.Body, Format: input.Format, Evidence: append([]protocol.TaskArtifact(nil), input.Evidence...),
		Moderated: input.Moderated, AssertedAuthor: input.AssertedAuthor,
		AssertedCreatedAt: cloneInt64(input.AssertedCreatedAt), Import: cloneImport(input.Import),
		RevisionOrdinal: input.RevisionOrdinal,
	}
	return CanonicalCommentRevisionRecord(record)
}

// CanonicalCommentRecord validates, defensively copies, and canonicalizes a current record.
func CanonicalCommentRecord(input CommentRecord) (CommentRecord, error) {
	output := input
	output.Evidence = append([]protocol.TaskArtifact(nil), input.Evidence...)
	output.AssertedCreatedAt = cloneInt64(input.AssertedCreatedAt)
	output.Import = cloneImport(input.Import)
	view := materializer.CommentRecord{
		ID: output.ID, Mode: output.Mode, ParentID: output.ParentID, Creator: output.Creator,
		CreatedAt: output.CreatedAt, CurrentRevisionID: output.CurrentRevisionID, Body: output.Body,
		Format: output.Format, Evidence: output.Evidence, Deleted: output.Deleted,
		DeleteEventID: output.DeleteEventID, AssertedAuthor: output.AssertedAuthor,
		AssertedCreatedAt: output.AssertedCreatedAt, Import: output.Import, SortOrdinal: output.SortOrdinal,
	}
	derived, err := marshalCanonical(view)
	if err != nil {
		return CommentRecord{}, err
	}
	if len(input.CanonicalJSON) != 0 {
		provided, err := CanonicalJSON(input.CanonicalJSON)
		if err != nil {
			return CommentRecord{}, err
		}
		if !bytes.Equal(provided, derived) {
			return CommentRecord{}, fmt.Errorf("current comment canonical JSON disagrees with flattened record")
		}
	}
	output.CanonicalJSON = derived
	return output, nil
}

// CanonicalCommentRevisionRecord validates, defensively copies, and canonicalizes a revision.
func CanonicalCommentRevisionRecord(input CommentRevisionRecord) (CommentRevisionRecord, error) {
	output := input
	output.Evidence = append([]protocol.TaskArtifact(nil), input.Evidence...)
	output.AssertedCreatedAt = cloneInt64(input.AssertedCreatedAt)
	output.Import = cloneImport(input.Import)
	view := materializer.CommentRevision{
		CommentID: output.CommentID, RevisionEventID: output.RevisionEventID, Action: output.Action,
		Mode: output.Mode, Signer: output.Signer, CreatedAt: output.CreatedAt, Body: output.Body,
		Format: output.Format, Evidence: output.Evidence, Moderated: output.Moderated,
		AssertedAuthor: output.AssertedAuthor, AssertedCreatedAt: output.AssertedCreatedAt,
		Import: output.Import, RevisionOrdinal: output.RevisionOrdinal,
	}
	derived, err := marshalCanonical(view)
	if err != nil {
		return CommentRevisionRecord{}, err
	}
	if len(input.CanonicalJSON) != 0 {
		provided, err := CanonicalJSON(input.CanonicalJSON)
		if err != nil {
			return CommentRevisionRecord{}, err
		}
		if !bytes.Equal(provided, derived) {
			return CommentRevisionRecord{}, fmt.Errorf("comment revision canonical JSON disagrees with flattened record")
		}
	}
	output.CanonicalJSON = derived
	return output, nil
}

func marshalCanonical(value any) (json.RawMessage, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return CanonicalJSON(body)
}

func cloneInt64(input *int64) *int64 {
	if input == nil {
		return nil
	}
	value := *input
	return &value
}

func cloneImport(input *protocol.ImportMetadata) *protocol.ImportMetadata {
	if input == nil {
		return nil
	}
	value := *input
	return &value
}
