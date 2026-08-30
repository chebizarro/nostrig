package memory

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ReadPrincipal is the caller identity supplied by a trusted runtime boundary.
type ReadPrincipal struct {
	PubKey string   `json:"pubkey"`
	Roles  []string `json:"roles,omitempty"`
}

// AccessPolicy decides semantic visibility after store-level candidate filtering.
type AccessPolicy interface {
	CanReadMemory(context.Context, ReadPrincipal, indexstore.MemoryRecord) (bool, error)
}

// QueryService performs caller-aware reads against one active generation snapshot.
type QueryService struct {
	Store  indexstore.Store
	Access AccessPolicy
	Now    func() time.Time
}

type MemoryQueryResult struct {
	Repository   string                    `json:"repository"`
	GenerationID string                    `json:"generation_id"`
	Memories     []indexstore.MemoryRecord `json:"memories"`
}

type MemoryLookup struct {
	Repository     string               `json:"repository"`
	Key            string               `json:"key"`
	Scope          protocol.MemoryScope `json:"scope"`
	ScopeRef       string               `json:"scope_ref,omitempty"`
	Owner          string               `json:"owner"`
	IncludeDeleted bool                 `json:"include_deleted,omitempty"`
}

type PrimeRequest struct {
	Query indexstore.MemoryQuery `json:"query"`
	Limit int                    `json:"limit,omitempty"`
}

type PrimeResult struct{ MemoryQueryResult }

func (s *QueryService) List(ctx context.Context, principal ReadPrincipal, query indexstore.MemoryQuery) (MemoryQueryResult, error) {
	if s == nil || s.Store == nil {
		return MemoryQueryResult{}, fmt.Errorf("memory query store is unavailable")
	}
	if s.Access == nil {
		return MemoryQueryResult{}, fmt.Errorf("memory access policy is unavailable")
	}
	result := MemoryQueryResult{Repository: query.Repository, Memories: []indexstore.MemoryRecord{}}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, query.Repository)
		if err != nil || !found {
			return err
		}
		result.GenerationID = generation
		records, err := tx.ListMemories(ctx, generation, query)
		if err != nil {
			return err
		}
		now := s.now().Unix()
		for _, record := range records {
			if !memoryReadableAt(record, query.IncludeDeleted, now) {
				continue
			}
			allowed, err := s.Access.CanReadMemory(ctx, principal, record)
			if err != nil {
				return err
			}
			if allowed {
				result.Memories = append(result.Memories, record)
			}
		}
		return nil
	})
	return result, err
}

func (s *QueryService) Recall(ctx context.Context, principal ReadPrincipal, lookup MemoryLookup) (MemoryQueryResult, error) {
	result, err := s.List(ctx, principal, indexstore.MemoryQuery{Repository: lookup.Repository, Key: lookup.Key,
		Scopes: []protocol.MemoryScope{lookup.Scope}, ScopeRef: lookup.ScopeRef, Owner: lookup.Owner,
		IncludeDeleted: lookup.IncludeDeleted})
	if err != nil {
		return MemoryQueryResult{}, err
	}
	if len(result.Memories) > 1 {
		return MemoryQueryResult{}, fmt.Errorf("%w: memory lookup resolved to %d records", indexstore.ErrIntegrityViolation, len(result.Memories))
	}
	return result, nil
}

func (s *QueryService) Prime(ctx context.Context, principal ReadPrincipal, request PrimeRequest) (PrimeResult, error) {
	result, err := s.List(ctx, principal, request.Query)
	if err != nil {
		return PrimeResult{}, err
	}
	// Backend-independent deterministic ranking: newest state first, then identity.
	sort.SliceStable(result.Memories, func(i, j int) bool {
		if result.Memories[i].Snapshot.UpdatedAt != result.Memories[j].Snapshot.UpdatedAt {
			return result.Memories[i].Snapshot.UpdatedAt > result.Memories[j].Snapshot.UpdatedAt
		}
		return result.Memories[i].Key.MemoryID < result.Memories[j].Key.MemoryID
	})
	if request.Limit > 0 && len(result.Memories) > request.Limit {
		result.Memories = result.Memories[:request.Limit]
	}
	return PrimeResult{MemoryQueryResult: result}, nil
}

func (s *QueryService) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func memoryReadableAt(record indexstore.MemoryRecord, includeDeleted bool, now int64) bool {
	if record.Snapshot.Deleted && !includeDeleted {
		return false
	}
	if record.Snapshot.ExpiresAt != nil && *record.Snapshot.ExpiresAt <= now {
		return false
	}
	if !record.Snapshot.Sensitivity.SupportedPlaintext() {
		return false
	}
	switch record.Completeness {
	case indexstore.CompletenessComplete, indexstore.CompletenessPendingParents, indexstore.CompletenessBoundedIncomplete:
		return true
	default:
		return false
	}
}
