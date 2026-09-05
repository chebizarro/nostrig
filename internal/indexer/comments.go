package indexer

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func projectComments(key indexstore.TaskKey, engine *materializer.TaskMaterializer) ([]indexstore.CommentRecord, []indexstore.CommentRevisionRecord, error) {
	views := engine.Comments()
	comments := make([]indexstore.CommentRecord, 0, len(views))
	revisions := make([]indexstore.CommentRevisionRecord, 0)
	for _, view := range views {
		record, err := indexstore.NewCommentRecord(key, view)
		if err != nil {
			return nil, nil, err
		}
		comments = append(comments, record)
		for _, revision := range engine.CommentHistory(view.ID) {
			record, err := indexstore.NewCommentRevisionRecord(key, revision)
			if err != nil {
				return nil, nil, err
			}
			revisions = append(revisions, record)
		}
	}
	return comments, revisions, nil
}

// ValidateTaskComments verifies that comment child rows exactly match the canonical task projection.
// Callers that need several projections from one generation may use this inside an existing ReadTx.
func ValidateTaskComments(ctx context.Context, tx indexstore.ReadTx, key indexstore.TaskKey, generation string, task indexstore.TaskRecord) (indexstore.TaskRecord, []indexstore.CommentProjection, error) {
	return validatedTaskComments(ctx, tx, key, generation, task)
}

func validatedTaskComments(ctx context.Context, tx indexstore.ReadTx, key indexstore.TaskKey, generation string, task indexstore.TaskRecord) (indexstore.TaskRecord, []indexstore.CommentProjection, error) {
	canonical, err := canonicalReadTask(task)
	if err != nil {
		return indexstore.TaskRecord{}, nil, err
	}
	all, err := tx.ListComments(ctx, key, generation, indexstore.CommentQuery{IncludeDeleted: true})
	if err != nil {
		return indexstore.TaskRecord{}, nil, err
	}
	children := indexstore.TaskRecord{Key: key}
	for _, projection := range all {
		children.Comments = append(children.Comments, projection.Current)
		children.CommentRevisions = append(children.CommentRevisions, projection.Revisions...)
	}
	canonicalChildren, err := indexstore.CanonicalTaskRecord(children)
	if err != nil {
		return indexstore.TaskRecord{}, nil, fmt.Errorf("%w: canonicalize comment child rows: %v", indexstore.ErrIntegrityViolation, err)
	}
	if canonicalChildren.CommentsDigest != canonical.CommentsDigest ||
		canonicalChildren.CommentRevisionsDigest != canonical.CommentRevisionsDigest {
		return indexstore.TaskRecord{}, nil, fmt.Errorf("%w: comment child rows disagree with task projection", indexstore.ErrIntegrityViolation)
	}
	return canonical, all, nil
}

// ReadComments resolves and verifies one active generation in a single store snapshot.
func ReadComments(ctx context.Context, store indexstore.Store, key indexstore.TaskKey, query indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
	if query.Mode != "" && query.Mode != protocol.CommentModeComment && query.Mode != protocol.CommentModeNote {
		return indexstore.CommentQueryResult{}, false, fmt.Errorf("unsupported comment mode %q", query.Mode)
	}
	result := indexstore.CommentQueryResult{Task: key, Comments: []indexstore.CommentProjection{}}
	found := false
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		task, ok, err := tx.Task(ctx, key, generation)
		if err != nil || !ok {
			return err
		}
		canonical, all, err := validatedTaskComments(ctx, tx, key, generation, task)
		if err != nil {
			return err
		}
		for _, projection := range all {
			if query.Mode != "" && projection.Current.Mode != query.Mode {
				continue
			}
			if !query.IncludeDeleted && projection.Current.Deleted {
				continue
			}
			result.Comments = append(result.Comments, projection)
		}
		result.GenerationID = generation
		result.ProjectionRevision = canonical.ProjectionRevision
		result.Completeness = canonical.MaterializerCompleteness
		result.MissingSeedProvenance = canonical.MissingSeedProvenance
		found = true
		return nil
	})
	return result, found, err
}

// Comments reads comments from the repository's active generation.
func (i *Indexer) Comments(ctx context.Context, key indexstore.TaskKey, query indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
	return ReadComments(ctx, i.store, key, query)
}
