package cliapp

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/history"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// TimelineRequest reads one task's indexed audit timeline.
type TimelineRequest struct {
	Repository      string
	Identifier      string
	Limit           int
	Cursor          string
	AllowIncomplete bool
}

// TimelineResult carries the timeline with both the identifier metadata and the
// read evidence it was proven against.
type TimelineResult struct {
	Identifier   ResolvedTaskIdentifier
	ReadEvidence indexer.TaskReadEvidence
	Evidence     history.RevisionEvidence
	Entries      []history.HistoryEntry
	NextCursor   string
}

// DiffRequest compares two revisions, or the local revision against relays.
type DiffRequest struct {
	Repository      string
	Identifier      string
	Request         history.DiffRequest
	AllowIncomplete bool
}

// DiffResult carries the diff plus its identifier and read evidence.
type DiffResult struct {
	Identifier   ResolvedTaskIdentifier
	ReadEvidence indexer.TaskReadEvidence
	Diff         history.TaskDiff
}

// DuplicatesRequest lists the duplicate links recorded for one task.
type DuplicatesRequest struct {
	Repository      string
	Identifier      string
	Limit           int
	AllowIncomplete bool
}

// DuplicatesResult carries direct duplicate links for a resolved task.
type DuplicatesResult struct {
	Identifier ResolvedTaskIdentifier
	Result     indexer.TaskDuplicatesResult
}

// resolveForRead is the shared prelude for every identifier-scoped history
// read: resolve the identifier, then prove the task is readable, so a history
// command can never report on a task the caller cannot see.
func (r *Runtime) resolveForRead(ctx context.Context, store indexstore.Store, repository, identifier string, allowIncomplete bool) (ResolvedTaskIdentifier, indexer.TaskReadEvidence, error) {
	resolved, err := r.ResolveTaskIdentifier(ctx, store, ResolveTaskIdentifierRequest{
		Repository: repository, Identifier: identifier,
	})
	if err != nil {
		return ResolvedTaskIdentifier{}, indexer.TaskReadEvidence{}, err
	}
	show, found, err := indexer.ReadTaskShow(ctx, store, resolved.Key)
	if err != nil {
		return ResolvedTaskIdentifier{}, indexer.TaskReadEvidence{}, err
	}
	if !found {
		return ResolvedTaskIdentifier{}, indexer.TaskReadEvidence{}, NotFound("task_not_found",
			fmt.Errorf("task %s is not present in the active generation", resolved.Key.TaskID))
	}
	if err := QualifyEvidence(show.Evidence, allowIncomplete); err != nil {
		return ResolvedTaskIdentifier{}, indexer.TaskReadEvidence{}, err
	}
	return resolved, show.Evidence, nil
}

// Timeline reads the shared history service's task timeline.
func (r *Runtime) Timeline(ctx context.Context, store indexstore.Store, request TimelineRequest) (TimelineResult, error) {
	resolved, evidence, err := r.resolveForRead(ctx, store, request.Repository, request.Identifier, request.AllowIncomplete)
	if err != nil {
		return TimelineResult{}, err
	}
	service := history.Service{Store: store}
	page, err := service.Timeline(ctx, resolved.Key, history.HistoryQuery{
		Key: resolved.Key, Limit: request.Limit, Cursor: request.Cursor,
		AllowIncomplete: request.AllowIncomplete,
	})
	if err != nil {
		return TimelineResult{}, err
	}
	return TimelineResult{
		Identifier: resolved, ReadEvidence: evidence,
		Evidence: page.Evidence, Entries: page.Entries, NextCursor: page.NextCursor,
	}, nil
}

// Diff runs the shared history diff for one resolved task.
func (r *Runtime) Diff(ctx context.Context, store indexstore.Store, request DiffRequest) (DiffResult, error) {
	resolved, evidence, err := r.resolveForRead(ctx, store, request.Repository, request.Identifier, request.AllowIncomplete)
	if err != nil {
		return DiffResult{}, err
	}
	diff, err := (history.Service{Store: store}).Diff(ctx, resolved.Key, request.Request)
	if err != nil {
		return DiffResult{}, err
	}
	return DiffResult{Identifier: resolved, ReadEvidence: evidence, Diff: diff}, nil
}

// Duplicates lists the recorded duplicate links for one resolved task.
func (r *Runtime) Duplicates(ctx context.Context, store indexstore.Store, request DuplicatesRequest) (DuplicatesResult, error) {
	resolved, _, err := r.resolveForRead(ctx, store, request.Repository, request.Identifier, request.AllowIncomplete)
	if err != nil {
		return DuplicatesResult{}, err
	}
	result, err := indexer.ListTaskDuplicates(ctx, store, indexstore.DuplicateQuery{
		Repository: resolved.Key.Repository, TargetTaskID: resolved.Key.TaskID, Limit: request.Limit,
	})
	if err != nil {
		return DuplicatesResult{}, err
	}
	return DuplicatesResult{Identifier: resolved, Result: result}, nil
}

// FindDuplicates runs the shared deterministic lexical duplicate scorer. No
// semantic or embedding-based similarity is implied.
func (r *Runtime) FindDuplicates(ctx context.Context, store indexstore.Store, query indexer.FindDuplicatesQuery, allowIncomplete bool) (indexer.TaskFindDuplicatesResult, error) {
	result, err := indexer.FindTaskDuplicates(ctx, store, query)
	if err != nil {
		return indexer.TaskFindDuplicatesResult{}, err
	}
	if err := QualifyEvidence(result.Evidence, allowIncomplete); err != nil {
		return indexer.TaskFindDuplicatesResult{}, err
	}
	return result, nil
}
