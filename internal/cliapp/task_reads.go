package cliapp

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Completeness enforcement is shared so native and compatibility callers agree
// on exactly when unproven evidence may be rendered.
//
// Evidence that is not authoritative is an incomplete outcome unless the caller
// explicitly asked for qualified output. Rendering it silently would let an
// agent act on a partial index as if it were the whole repository.
func QualifyEvidence(evidence indexer.TaskReadEvidence, allowIncomplete bool) error {
	if evidence.Authoritative || allowIncomplete {
		return nil
	}
	return Incomplete("evidence_incomplete",
		"rerun with --allow-incomplete for explicitly qualified output, or sync the index",
		fmt.Errorf("%w: task evidence is not authoritative (coverage %s, completeness %s)",
			indexstore.ErrHistoryIncomplete, evidence.CoverageState, evidence.Completeness))
}

// ShowRequest reads exactly one task through a resolved identifier.
type ShowRequest struct {
	Repository      string
	Identifier      string
	AllowIncomplete bool
}

// ShowResult couples the indexed read with the identifier metadata a
// Beads-facing renderer needs to print a display alias.
type ShowResult struct {
	Identifier ResolvedTaskIdentifier
	Show       indexer.TaskShowResult
}

// Show resolves the identifier and reads the task in the same store handle.
func (r *Runtime) Show(ctx context.Context, store indexstore.Store, request ShowRequest) (ShowResult, error) {
	resolved, err := r.ResolveTaskIdentifier(ctx, store, ResolveTaskIdentifierRequest{
		Repository: request.Repository, Identifier: request.Identifier,
	})
	if err != nil {
		return ShowResult{}, err
	}
	show, found, err := indexer.ReadTaskShow(ctx, store, resolved.Key)
	if err != nil {
		return ShowResult{}, err
	}
	if !found {
		return ShowResult{}, NotFound("task_not_found", fmt.Errorf("task %s is not present in the active generation", resolved.Key.TaskID))
	}
	if err := QualifyEvidence(show.Evidence, request.AllowIncomplete); err != nil {
		return ShowResult{}, err
	}
	return ShowResult{Identifier: resolved, Show: show}, nil
}

// ListRequest is a filtered task query.
type ListRequest struct {
	Query           indexstore.TaskQuery
	AllowIncomplete bool
}

// List runs the shared indexed task query.
func (r *Runtime) List(ctx context.Context, store indexstore.Store, request ListRequest) (indexer.TaskQueryResult, error) {
	result, err := indexer.ReadTasks(ctx, store, request.Query)
	if err != nil {
		return indexer.TaskQueryResult{}, err
	}
	if err := QualifyEvidence(result.Evidence, request.AllowIncomplete); err != nil {
		return indexer.TaskQueryResult{}, err
	}
	return result, nil
}

// CountResult carries the count with the evidence it was proven against, so a
// bare number can never be quoted without its provenance.
type CountResult struct {
	Count    uint64
	Evidence indexer.TaskReadEvidence
}

// Count reuses the list query's counting path.
func (r *Runtime) Count(ctx context.Context, store indexstore.Store, request ListRequest) (CountResult, error) {
	count, err := indexer.CountTasks(ctx, store, request.Query)
	if err != nil {
		return CountResult{}, err
	}
	// CountTasks returns only the total, so evidence is proven by reading the
	// same filter through the query path bounded to a single row.
	probe := request
	probe.Query.Limit = 1
	probe.Query.Cursor = ""
	evidence, err := indexer.ReadTasks(ctx, store, probe.Query)
	if err != nil {
		return CountResult{}, err
	}
	if err := QualifyEvidence(evidence.Evidence, request.AllowIncomplete); err != nil {
		return CountResult{}, err
	}
	return CountResult{Count: count.Count, Evidence: evidence.Evidence}, nil
}

// SearchRequest is a lexical task search. No semantic search is implied.
type SearchRequest struct {
	Query           indexstore.SearchQuery
	AllowIncomplete bool
}

// Search runs the shared lexical search.
func (r *Runtime) Search(ctx context.Context, store indexstore.Store, request SearchRequest) (indexer.TaskSearchResult, error) {
	if strings.TrimSpace(request.Query.Text) == "" {
		return indexer.TaskSearchResult{}, Usage("search_text_required", fmt.Errorf("a search query is required"))
	}
	result, err := indexer.SearchTasks(ctx, store, request.Query)
	if err != nil {
		return indexer.TaskSearchResult{}, err
	}
	if err := QualifyEvidence(result.Evidence, request.AllowIncomplete); err != nil {
		return indexer.TaskSearchResult{}, err
	}
	return result, nil
}
