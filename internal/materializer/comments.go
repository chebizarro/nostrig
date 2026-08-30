package materializer

import (
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CommentRecord is the deterministic current view of one immutable comment or
// note create stream. Deleted records expose no current content.
type CommentRecord struct {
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
}

// CommentRevision is one accepted immutable create, edit, or delete operation.
type CommentRevision struct {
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
}

type commentRevisionState struct {
	payload   protocol.CommentAppendPayload
	version   VersionRef
	moderated bool
	imported  *protocol.ImportMetadata
}

type commentState struct {
	id                string
	mode              protocol.CommentMode
	parentID          string
	creator           string
	createdAt         int64
	assertedAuthor    string
	assertedCreatedAt *int64
	imported          *protocol.ImportMetadata
	revisions         map[string]commentRevisionState
}

func cloneComments(input map[string]*commentState) map[string]*commentState {
	output := make(map[string]*commentState, len(input))
	for id, comment := range input {
		if comment == nil {
			continue
		}
		cloned := *comment
		cloned.assertedCreatedAt = cloneInt64(comment.assertedCreatedAt)
		cloned.imported = cloneImportMetadata(comment.imported)
		cloned.revisions = make(map[string]commentRevisionState, len(comment.revisions))
		for revisionID, revision := range comment.revisions {
			revision.payload = cloneCommentPayload(revision.payload)
			revision.imported = cloneImportMetadata(revision.imported)
			cloned.revisions[revisionID] = revision
		}
		output[id] = &cloned
	}
	return output
}

func cloneCommentPayload(payload protocol.CommentAppendPayload) protocol.CommentAppendPayload {
	payload.Evidence = cloneArtifacts(payload.Evidence)
	payload.AssertedCreatedAt = cloneInt64(payload.AssertedCreatedAt)
	return payload
}

func cloneImportMetadata(input *protocol.ImportMetadata) *protocol.ImportMetadata {
	if input == nil {
		return nil
	}
	output := *input
	return &output
}

func reduceComment(node *operationNode, state *reducerState) *Rejection {
	payload, canonical, err := protocol.CanonicalCommentAppendPayload(&node.context.Operation)
	if err != nil {
		return rejectionForPayload(node, err, "invalid typed comment")
	}

	switch payload.Action {
	case protocol.CommentActionCreate:
		if state.comments[node.context.EventID] != nil {
			rejection := reject(CodeInvalidValue, false, "comment create ID %s already exists", node.context.EventID)
			return &rejection
		}
		if payload.ParentID != "" {
			parent := state.comments[payload.ParentID]
			if parent == nil || parent.mode != protocol.CommentModeComment {
				rejection := reject(CodeInvalidCausalReference, false, "comment parent %s is not a comment create", payload.ParentID)
				return &rejection
			}
			if _, causal := node.ancestors[payload.ParentID]; !causal {
				rejection := reject(CodeInvalidCausalReference, false, "comment create does not descend from parent %s", payload.ParentID)
				return &rejection
			}
		}
		if imported := node.context.Operation.Import; imported != nil && imported.SourceID != "" {
			for _, existing := range state.comments {
				if existing.imported != nil && existing.imported.Source == imported.Source && existing.imported.SourceID == imported.SourceID {
					rejection := reject(CodeInvalidValue, false, "duplicate imported comment identity %s/%s", imported.Source, imported.SourceID)
					return &rejection
				}
			}
		}
		comment := &commentState{
			id: node.context.EventID, mode: payload.Mode, parentID: payload.ParentID,
			creator: node.context.Signer, createdAt: node.context.CreatedAt,
			assertedAuthor: payload.AssertedAuthor, assertedCreatedAt: cloneInt64(payload.AssertedCreatedAt),
			imported: cloneImportMetadata(node.context.Operation.Import), revisions: make(map[string]commentRevisionState),
		}
		comment.revisions[node.context.EventID] = commentRevisionState{
			payload: cloneCommentPayload(payload), version: versionRef(node.context),
			imported: cloneImportMetadata(node.context.Operation.Import),
		}
		state.comments[comment.id] = comment

	case protocol.CommentActionEdit, protocol.CommentActionDelete:
		comment := state.comments[payload.CommentID]
		if comment == nil || comment.mode != protocol.CommentModeComment {
			rejection := reject(CodeInvalidCausalReference, false, "comment target %s is not an editable comment create", payload.CommentID)
			return &rejection
		}
		if _, causal := node.ancestors[payload.CommentID]; !causal {
			rejection := reject(CodeInvalidCausalReference, false, "comment revision does not descend from create %s", payload.CommentID)
			return &rejection
		}
		moderated := node.context.Signer != comment.creator
		if moderated && !node.trustedReplay && !nodeHasCapability(node, CapabilityCommentModeration) {
			rejection := reject(CodeAuthorityMissing, false, "comment revision by non-creator requires capability %q", CapabilityCommentModeration)
			return &rejection
		}
		if payload.Action == protocol.CommentActionEdit && comment.hasCausalDelete(node) {
			rejection := reject(CodeIllegalTransition, false, "comment edit cannot causally follow a delete")
			return &rejection
		}
		comment.revisions[node.context.EventID] = commentRevisionState{
			payload: cloneCommentPayload(payload), version: versionRef(node.context), moderated: moderated,
		}
	}

	addStreamEntry(state.streams, StreamComment, node, canonical)
	return nil
}

func nodeHasCapability(node *operationNode, capability AuthorityCapability) bool {
	for _, available := range node.authority.Capabilities {
		if available == capability {
			return true
		}
	}
	return false
}

func (comment *commentState) hasCausalDelete(node *operationNode) bool {
	for revisionID, revision := range comment.revisions {
		if revision.payload.Action != protocol.CommentActionDelete {
			continue
		}
		if _, causal := node.ancestors[revisionID]; causal {
			return true
		}
	}
	return false
}

func (comment *commentState) deleted() bool {
	for _, revision := range comment.revisions {
		if revision.payload.Action == protocol.CommentActionDelete {
			return true
		}
	}
	return false
}

func liveCommentCount(comments map[string]*commentState) int32 {
	var count int32
	for _, comment := range comments {
		if comment != nil && comment.mode == protocol.CommentModeComment && !comment.deleted() {
			count++
		}
	}
	return count
}

func projectCommentCount(task *protocol.TaskStateV3, comments map[string]*commentState, legacyBaseline int32) error {
	live := int64(liveCommentCount(comments))
	total := int64(legacyBaseline) + live
	if total < 0 || total > int64(^uint32(0)>>1) {
		return fmt.Errorf("comment count exceeds signed 32-bit range")
	}
	if total == 0 {
		task.CommentCount = nil
		return nil
	}
	count := int32(total)
	task.CommentCount = &count
	return nil
}

// Comments returns all current comment and note records in deterministic create
// order. The returned records and nested values are caller-owned.
func (m *TaskMaterializer) Comments() []CommentRecord {
	if m == nil || len(m.comments) == 0 {
		return nil
	}
	ids := make([]string, 0, len(m.comments))
	for id := range m.comments {
		ids = append(ids, id)
	}
	ids = orderedCommentIDs(ids, m.nodes)
	output := make([]CommentRecord, 0, len(ids))
	for ordinal, id := range ids {
		output = append(output, m.commentRecord(id, int64(ordinal)))
	}
	return output
}

// Comment returns one current record and its stable global sort ordinal.
func (m *TaskMaterializer) Comment(id string) (CommentRecord, bool) {
	if m == nil || m.comments[id] == nil {
		return CommentRecord{}, false
	}
	for _, record := range m.Comments() {
		if record.ID == id {
			return record, true
		}
	}
	return CommentRecord{}, false
}

// CommentHistory returns every accepted immutable revision in deterministic
// causal order. The returned values are defensive copies.
func (m *TaskMaterializer) CommentHistory(id string) []CommentRevision {
	if m == nil || m.comments[id] == nil {
		return nil
	}
	comment := m.comments[id]
	ids := make([]string, 0, len(comment.revisions))
	for revisionID := range comment.revisions {
		ids = append(ids, revisionID)
	}
	ids = orderedCommentIDs(ids, m.nodes)
	output := make([]CommentRevision, 0, len(ids))
	for ordinal, revisionID := range ids {
		revision := comment.revisions[revisionID]
		output = append(output, CommentRevision{
			CommentID: id, RevisionEventID: revisionID, Action: revision.payload.Action, Mode: revision.payload.Mode,
			Signer: revision.version.Signer, CreatedAt: revision.version.CreatedAt,
			Body: revision.payload.Body, Format: revision.payload.Format, Evidence: cloneArtifacts(revision.payload.Evidence),
			Moderated: revision.moderated, AssertedAuthor: revision.payload.AssertedAuthor,
			AssertedCreatedAt: cloneInt64(revision.payload.AssertedCreatedAt), Import: cloneImportMetadata(revision.imported),
			RevisionOrdinal: int64(ordinal),
		})
	}
	return output
}

func (m *TaskMaterializer) commentRecord(id string, ordinal int64) CommentRecord {
	comment := m.comments[id]
	contentIDs := make([]string, 0, len(comment.revisions))
	deleteIDs := make([]string, 0)
	for revisionID, revision := range comment.revisions {
		if revision.payload.Action == protocol.CommentActionDelete {
			deleteIDs = append(deleteIDs, revisionID)
		} else {
			contentIDs = append(contentIDs, revisionID)
		}
	}
	contentID := causalWinner(contentIDs, m.nodes)
	content := comment.revisions[contentID]
	deleteID := causalWinner(deleteIDs, m.nodes)
	record := CommentRecord{
		ID: comment.id, Mode: comment.mode, ParentID: comment.parentID, Creator: comment.creator, CreatedAt: comment.createdAt,
		CurrentRevisionID: contentID, Body: content.payload.Body, Format: content.payload.Format,
		Evidence: cloneArtifacts(content.payload.Evidence), Deleted: len(deleteIDs) != 0, DeleteEventID: deleteID,
		AssertedAuthor: comment.assertedAuthor, AssertedCreatedAt: cloneInt64(comment.assertedCreatedAt),
		Import: cloneImportMetadata(comment.imported), SortOrdinal: ordinal,
	}
	if record.Deleted {
		record.Body = ""
		record.Format = ""
		record.Evidence = nil
	}
	return record
}

func causalWinner(ids []string, nodes map[string]*operationNode) string {
	if len(ids) == 0 {
		return ""
	}
	maximal := make([]string, 0, len(ids))
	for _, candidateID := range ids {
		dominated := false
		for _, otherID := range ids {
			if candidateID == otherID {
				continue
			}
			if other := nodes[otherID]; other != nil {
				if _, causal := other.ancestors[candidateID]; causal {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			maximal = append(maximal, candidateID)
		}
	}
	sort.Slice(maximal, func(i, j int) bool {
		return compareVersion(versionRef(nodes[maximal[i]].context), versionRef(nodes[maximal[j]].context)) > 0
	})
	return maximal[0]
}

func orderedCommentIDs(ids []string, nodes map[string]*operationNode) []string {
	if len(ids) == 0 {
		return nil
	}
	indegree := make(map[string]int, len(ids))
	children := make(map[string][]string, len(ids))
	for _, id := range ids {
		indegree[id] = 0
	}
	for _, descendantID := range ids {
		descendant := nodes[descendantID]
		if descendant == nil {
			continue
		}
		for _, ancestorID := range ids {
			if ancestorID == descendantID {
				continue
			}
			if _, causal := descendant.ancestors[ancestorID]; causal {
				children[ancestorID] = append(children[ancestorID], descendantID)
				indegree[descendantID]++
			}
		}
	}
	ready := make([]string, 0)
	for id, degree := range indegree {
		if degree == 0 {
			ready = append(ready, id)
		}
	}
	sortCommentIDs(ready, nodes)
	output := make([]string, 0, len(ids))
	for len(ready) != 0 {
		id := ready[0]
		ready = ready[1:]
		output = append(output, id)
		for _, childID := range children[id] {
			indegree[childID]--
			if indegree[childID] == 0 {
				ready = append(ready, childID)
			}
		}
		sortCommentIDs(ready, nodes)
	}
	return output
}

func sortCommentIDs(ids []string, nodes map[string]*operationNode) {
	sort.Slice(ids, func(i, j int) bool {
		return compareVersion(versionRef(nodes[ids[i]].context), versionRef(nodes[ids[j]].context)) < 0
	})
}
