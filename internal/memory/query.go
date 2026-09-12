package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/chebizarro/nostrig/internal/epochcustody"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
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
	Store     indexstore.Store
	Access    AccessPolicy
	Now       func() time.Time
	Custodian *epochcustody.Custodian
}

type MemoryQueryResult struct {
	Repository    string                    `json:"repository"`
	GenerationID  string                    `json:"generation_id"`
	Memories      []indexstore.MemoryRecord `json:"memories"`
	OmittedSealed int                       `json:"omitted_sealed,omitempty"`
}

type MemoryLookup struct {
	Repository     string               `json:"repository"`
	Key            string               `json:"key"`
	Scope          protocol.MemoryScope `json:"scope"`
	ScopeRef       string               `json:"scope_ref,omitempty"`
	Owner          string               `json:"owner"`
	IncludeDeleted bool                 `json:"include_deleted,omitempty"`
}

// PrimeRequest selects and packs authorized memories. Exactly one budget must
// be positive. At is captured by the caller when a larger request needs one
// stable evaluation instant; a zero value uses QueryService.Now.
type PrimeRequest struct {
	Repository string                 `json:"repository"`
	Query      string                 `json:"query,omitempty"`
	Scopes     []protocol.MemoryScope `json:"scopes,omitempty"`
	ScopeRef   string                 `json:"scope_ref,omitempty"`
	Owner      string                 `json:"owner,omitempty"`
	Tags       []string               `json:"tags,omitempty"`
	MaxBytes   int                    `json:"max_bytes,omitempty"`
	MaxTokens  int                    `json:"max_tokens,omitempty"`
	At         time.Time              `json:"at,omitempty"`
}

type PrimeEntry struct {
	MemoryID string `json:"memory_id"`
	Key      string `json:"key"`
	Title    string `json:"title,omitempty"`
	Body     string `json:"body,omitempty"`
	Bytes    int    `json:"bytes"`
	Tokens   int    `json:"tokens"`
}

type PrimeResult struct {
	Repository     string       `json:"repository"`
	GenerationID   string       `json:"generation_id"`
	EvaluationTime time.Time    `json:"evaluation_time"`
	BudgetKind     string       `json:"budget_kind"`
	Budget         int          `json:"budget"`
	Used           int          `json:"used"`
	Entries        []PrimeEntry `json:"entries"`
	Text           string       `json:"text"`
	OmittedSealed  int          `json:"omitted_sealed,omitempty"`
}

func (s *QueryService) List(ctx context.Context, principal ReadPrincipal, query indexstore.MemoryQuery) (MemoryQueryResult, error) {
	return s.listAt(ctx, principal, query, s.now(), false)
}

func (s *QueryService) listAt(ctx context.Context, principal ReadPrincipal, query indexstore.MemoryQuery, at time.Time, strict bool) (MemoryQueryResult, error) {
	if s == nil || s.Store == nil {
		return MemoryQueryResult{}, fmt.Errorf("memory query store is unavailable")
	}
	if s.Access == nil {
		return MemoryQueryResult{}, fmt.Errorf("memory access policy is unavailable")
	}
	result := MemoryQueryResult{Repository: query.Repository, Memories: []indexstore.MemoryRecord{}}
	searchText := strings.ToLower(strings.TrimSpace(query.Search))
	localTags := append([]string(nil), query.Tags...)
	storeQuery := query
	if searchText != "" && s.Custodian != nil {
		// The shared projection deliberately indexes only a sealed memory's key.
		// A key holder must therefore fetch the authorized candidate set and
		// apply the decrypted match locally after openSealedForKeyHolder. Never
		// write the caller-local corpus back to NormalizedSearchText.
		storeQuery.Search = ""
	}
	if len(localTags) > 0 && s.Custodian != nil {
		// Tag filters also run against the shared memory_tags table, which
		// holds encrypted values for sealed memories. Clear the pushdown
		// and apply the filter locally after decryption.
		storeQuery.Tags = nil
	}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, query.Repository)
		if err != nil || !found {
			return err
		}
		result.GenerationID = generation
		records, err := tx.ListMemories(ctx, generation, storeQuery)
		if err != nil {
			return err
		}
		now := at.UTC().Unix()
		for _, record := range records {
			if record.Snapshot.Deleted && !query.IncludeDeleted {
				continue
			}
			if record.Snapshot.ExpiresAt != nil && *record.Snapshot.ExpiresAt <= now {
				continue
			}
			// Clearing the shared search predicate widens only sealed candidates.
			// Preserve the old pre-authorization filtering order for plaintext.
			if searchText != "" && storeQuery.Search == "" && record.Snapshot.Sealed == nil && !memoryMatchesSearch(record, searchText) {
				continue
			}
			allowed, err := s.Access.CanReadMemory(ctx, principal, record)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			if record.Snapshot.Sensitivity.RequiresSealing() && record.Snapshot.Sealed != nil {
				opened, include, err := openSealedForKeyHolder(ctx, s.Custodian, record)
				if err != nil {
					result.OmittedSealed++
					continue
				}
				if !include {
					result.OmittedSealed++
					continue
				}
				record = opened
			}
			if searchText != "" && !memoryMatchesSearch(record, searchText) {
				continue
			}
			if len(localTags) > 0 && !memoryMatchesTags(record, localTags) {
				continue
			}
			switch record.Completeness {
			case indexstore.CompletenessComplete, indexstore.CompletenessPendingParents, indexstore.CompletenessBoundedIncomplete:
				result.Memories = append(result.Memories, record)
			default:
				if strict {
					return fmt.Errorf("memory %s has incomplete state %q", record.Key.MemoryID, record.Completeness)
				}
			}
		}
		return nil
	})
	return result, err
}

// memoryMatchesSearch builds the caller-local memory search corpus. Sealed
// records reach this function only after openSealedForKeyHolder has returned an
// opened in-memory copy. The derived plaintext is intentionally never assigned
// to MemoryRecord.NormalizedSearchText, which belongs to the shared projection.
func memoryMatchesSearch(record indexstore.MemoryRecord, normalizedQuery string) bool {
	corpus := strings.ToLower(strings.Join([]string{
		record.Snapshot.Key,
		record.Snapshot.Title,
		record.Snapshot.Body,
		strings.Join(record.Snapshot.Tags, " "),
	}, " "))
	return strings.Contains(corpus, normalizedQuery)
}

func memoryMatchesTags(record indexstore.MemoryRecord, tags []string) bool {
	if len(tags) == 0 {
		return true
	}
	recordTags := make(map[string]bool, len(record.Snapshot.Tags))
	for _, t := range record.Snapshot.Tags {
		recordTags[strings.ToLower(t)] = true
	}
	for _, want := range tags {
		if !recordTags[strings.ToLower(want)] {
			return false
		}
	}
	return true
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

// NormalizeQueryTokens returns sorted, unique lowercase maximal Unicode
// non-whitespace spans. It is exported so rank vectors can be tested without a
// store backend.
func NormalizeQueryTokens(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(query)), unicode.IsSpace)
	if len(fields) == 0 {
		return nil
	}
	sort.Strings(fields)
	out := fields[:0]
	for _, field := range fields {
		if field == "" || len(out) > 0 && out[len(out)-1] == field {
			continue
		}
		out = append(out, field)
	}
	return append([]string(nil), out...)
}

type PrimeRank struct {
	Exact        bool
	KeyMatches   int
	TitleMatches int
	TagMatches   int
	BodyMatches  int
	UpdatedAt    int64
	Key          string
	MemoryID     string
}

// RankMemory calculates the frozen lexical prime rank tuple.
func RankMemory(record indexstore.MemoryRecord, query string) PrimeRank {
	normalized := strings.ToLower(strings.TrimSpace(query))
	tokens := NormalizeQueryTokens(query)
	contains := func(text string) int {
		text = strings.ToLower(text)
		count := 0
		for _, token := range tokens {
			if strings.Contains(text, token) {
				count++
			}
		}
		return count
	}
	tagText := strings.Join(record.Snapshot.Tags, " ")
	return PrimeRank{
		Exact:      normalized != "" && (normalized == strings.ToLower(record.Snapshot.Key) || normalized == strings.ToLower(record.Key.MemoryID)),
		KeyMatches: contains(record.Snapshot.Key), TitleMatches: contains(record.Snapshot.Title),
		TagMatches: contains(tagText), BodyMatches: contains(record.Snapshot.Body),
		UpdatedAt: record.Snapshot.UpdatedAt, Key: record.Snapshot.Key, MemoryID: record.Key.MemoryID,
	}
}

func (rank PrimeRank) matched() bool {
	return rank.Exact || rank.KeyMatches+rank.TitleMatches+rank.TagMatches+rank.BodyMatches > 0
}

func betterPrimeRank(left, right PrimeRank) bool {
	if left.Exact != right.Exact {
		return left.Exact
	}
	if left.KeyMatches != right.KeyMatches {
		return left.KeyMatches > right.KeyMatches
	}
	if left.TitleMatches != right.TitleMatches {
		return left.TitleMatches > right.TitleMatches
	}
	if left.TagMatches != right.TagMatches {
		return left.TagMatches > right.TagMatches
	}
	if left.BodyMatches != right.BodyMatches {
		return left.BodyMatches > right.BodyMatches
	}
	if left.UpdatedAt != right.UpdatedAt {
		return left.UpdatedAt > right.UpdatedAt
	}
	if left.Key != right.Key {
		return left.Key < right.Key
	}
	return left.MemoryID < right.MemoryID
}

// RenderPrimeEntry returns the atomic text representation and both frozen budget
// units. Tokens are maximal non-whitespace UTF-8 text spans.
func RenderPrimeEntry(record indexstore.MemoryRecord) (PrimeEntry, string) {
	text := record.Snapshot.Key
	if record.Snapshot.Title != "" {
		text += "\t" + record.Snapshot.Title
	}
	text += "\n" + record.Snapshot.Body + "\n"
	return PrimeEntry{MemoryID: record.Key.MemoryID, Key: record.Snapshot.Key, Title: record.Snapshot.Title,
		Body: record.Snapshot.Body, Bytes: len([]byte(text)), Tokens: len(strings.Fields(text))}, text
}

func (s *QueryService) Prime(ctx context.Context, principal ReadPrincipal, request PrimeRequest) (PrimeResult, error) {
	if (request.MaxBytes > 0) == (request.MaxTokens > 0) {
		return PrimeResult{}, fmt.Errorf("exactly one of max_bytes or max_tokens is required")
	}
	at := request.At.UTC()
	if at.IsZero() {
		at = s.now()
	}
	at = at.Truncate(time.Second)
	query := indexstore.MemoryQuery{Repository: request.Repository, Scopes: append([]protocol.MemoryScope(nil), request.Scopes...),
		ScopeRef: request.ScopeRef, Owner: strings.ToLower(strings.TrimSpace(request.Owner)), Tags: append([]string(nil), request.Tags...)}
	result, err := s.listAt(ctx, principal, query, at, true)
	if err != nil {
		return PrimeResult{}, err
	}
	prime, err := PackPrime(ctx, result.Memories, request, result.GenerationID, at, s.Custodian)
	if err != nil {
		return PrimeResult{}, err
	}
	prime.OmittedSealed += result.OmittedSealed
	return prime, nil
}

// PackPrime deterministically ranks and atomically packs an already authorized
// candidate set. Its result is independent of input row order.
func PackPrime(ctx context.Context, records []indexstore.MemoryRecord, request PrimeRequest, generationID string, at time.Time, custodian *epochcustody.Custodian) (PrimeResult, error) {
	if (request.MaxBytes > 0) == (request.MaxTokens > 0) {
		return PrimeResult{}, fmt.Errorf("exactly one of max_bytes or max_tokens is required")
	}
	omittedSealed := 0
	opened := make([]indexstore.MemoryRecord, 0, len(records))
	for _, record := range records {
		if record.Snapshot.Sensitivity.RequiresSealing() && record.Snapshot.Sealed != nil {
			decrypted, include, err := openSealedForKeyHolder(ctx, custodian, record)
			if err != nil || !include {
				omittedSealed++
				continue
			}
			record = decrypted
		}
		if record.Completeness != indexstore.CompletenessComplete || record.MissingSeedProvenance {
			return PrimeResult{}, fmt.Errorf("memory %s is incomplete", record.Key.MemoryID)
		}
		opened = append(opened, record)
	}
	records = opened
	type candidate struct {
		record indexstore.MemoryRecord
		rank   PrimeRank
	}
	candidates := make([]candidate, 0, len(records))
	for _, record := range records {
		rank := RankMemory(record, request.Query)
		if strings.TrimSpace(request.Query) != "" && !rank.matched() {
			continue
		}
		candidates = append(candidates, candidate{record: record, rank: rank})
	}
	sort.Slice(candidates, func(i, j int) bool { return betterPrimeRank(candidates[i].rank, candidates[j].rank) })
	prime := PrimeResult{Repository: request.Repository, GenerationID: generationID, EvaluationTime: at.UTC().Truncate(time.Second), Entries: []PrimeEntry{}}
	if request.MaxBytes > 0 {
		prime.BudgetKind, prime.Budget = "bytes", request.MaxBytes
	} else {
		prime.BudgetKind, prime.Budget = "tokens", request.MaxTokens
	}
	var text strings.Builder
	for _, candidate := range candidates {
		entry, rendered := RenderPrimeEntry(candidate.record)
		cost := entry.Bytes
		if prime.BudgetKind == "tokens" {
			cost = entry.Tokens
		}
		if prime.Used+cost > prime.Budget {
			continue
		}
		prime.Entries = append(prime.Entries, entry)
		prime.Used += cost
		text.WriteString(rendered)
	}
	prime.OmittedSealed = omittedSealed
	prime.Text = text.String()
	return prime, nil
}

// openSealedForKeyHolder attempts to transparently open a sealed memory for a
// key holder. When the custodian resolves the epoch key the memory was sealed
// under, the returned record carries decrypted title, body, and tags in an
// in-memory copy; the sealed block is cleared.
//
// Returns (opened, true, nil) when the caller holds the key.
// Returns (empty, false, nil) when the caller does not hold the key, there is
// no custodian, or the record is not sealed.
// Returns (empty, false, error) on a decrypt/integrity failure that should be
// logged but must not abort the enclosing call.
func openSealedForKeyHolder(ctx context.Context, custodian *epochcustody.Custodian, record indexstore.MemoryRecord) (indexstore.MemoryRecord, bool, error) {
	if !record.Snapshot.Sensitivity.RequiresSealing() || record.Snapshot.Sealed == nil {
		return record, true, nil
	}
	if custodian == nil {
		return indexstore.MemoryRecord{}, false, nil
	}
	binding := nip34.MemoryContentBinding{
		Repository: record.Key.Repository,
		MemoryID:   record.Key.MemoryID,
		Team:       record.Snapshot.Sealed.Team,
		Epoch:      record.Snapshot.Sealed.Epoch,
	}
	key, err := custodian.Resolve(ctx, binding.Team, binding.Epoch)
	if err != nil {
		return indexstore.MemoryRecord{}, false, nil
	}
	content, err := nip34.OpenMemoryContent(key, record.Snapshot.Sealed, binding)
	if err != nil {
		return indexstore.MemoryRecord{}, false, fmt.Errorf("open sealed memory %s: %w", record.Key.MemoryID, err)
	}
	opened := record
	opened.Snapshot.Title = content.Title
	opened.Snapshot.Body = content.Body
	opened.Snapshot.Tags = append([]string(nil), content.Tags...)
	opened.Snapshot.Sealed = nil
	return opened, true, nil
}

func (s *QueryService) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now().UTC().Truncate(time.Second)
	}
	return time.Now().UTC().Truncate(time.Second)
}
