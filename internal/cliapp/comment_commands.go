package cliapp

import (
	"context"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// CommentsRequest lists the indexed comments for one task.
type CommentsRequest struct {
	Repository      string
	Identifier      string
	Limit           int
	IncludeDeleted  bool
	AllowIncomplete bool
}

// CommentView is one comment flattened to the fields a CLI renders. The full
// revision history stays in the projection and is never discarded, only
// summarized here.
type CommentView struct {
	CommentID string `json:"comment_id"`
	Mode      string `json:"mode,omitempty"`
	ParentID  string `json:"parent_id,omitempty"`
	Author    string `json:"author,omitempty"`
	CreatedAt int64  `json:"created_at"`
	Body      string `json:"body,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
	Revisions int    `json:"revisions"`
}

// CommentsResult couples the comments with the resolved identifier.
type CommentsResult struct {
	Identifier ResolvedTaskIdentifier
	Comments   []CommentView
}

// Comments reads one task's indexed comments through the shared identifier
// resolver, so a comment listing and a task read always describe the same task.
func (r *Runtime) Comments(ctx context.Context, store indexstore.Store, request CommentsRequest) (CommentsResult, error) {
	resolved, evidence, err := r.resolveForRead(ctx, store, request.Repository, request.Identifier, request.AllowIncomplete)
	if err != nil {
		return CommentsResult{}, err
	}
	_ = evidence

	var projections []indexstore.CommentProjection
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation := resolved.Generation
		found, viewErr := tx.ListComments(ctx, resolved.Key, generation, indexstore.CommentQuery{
			IncludeDeleted: request.IncludeDeleted,
		})
		if viewErr != nil {
			return viewErr
		}
		projections = found
		return nil
	})
	if err != nil {
		return CommentsResult{}, err
	}

	comments := make([]CommentView, 0, len(projections))
	for _, projection := range projections {
		current := projection.Current
		comments = append(comments, CommentView{
			CommentID: current.ID, Mode: string(current.Mode), ParentID: current.ParentID, Author: current.Creator,
			CreatedAt: current.CreatedAt, Body: current.Body, Deleted: current.Deleted,
			Revisions: len(projection.Revisions),
		})
		if request.Limit > 0 && len(comments) >= request.Limit {
			break
		}
	}
	return CommentsResult{Identifier: resolved, Comments: comments}, nil
}
