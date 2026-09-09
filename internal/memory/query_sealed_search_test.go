package memory

import (
	"context"
	"strings"
	"testing"

	"fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/epochcustody"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type sealedSearchReadTx struct {
	indexstore.ReadTx
	generation string
	records    []indexstore.MemoryRecord
	queries    []indexstore.MemoryQuery
}

func (tx *sealedSearchReadTx) ActiveGeneration(context.Context, string) (string, bool, error) {
	return tx.generation, true, nil
}

func (tx *sealedSearchReadTx) ListMemories(_ context.Context, _ string, query indexstore.MemoryQuery) ([]indexstore.MemoryRecord, error) {
	tx.queries = append(tx.queries, query)
	searchText := strings.ToLower(strings.TrimSpace(query.Search))
	result := make([]indexstore.MemoryRecord, 0, len(tx.records))
	for _, record := range tx.records {
		// Reproduce the real indexstore pushdown. A test that forgets to clear
		// Search or Tags for a key holder will lose the sealed record here, before open.
		if searchText != "" && !strings.Contains(record.NormalizedSearchText, searchText) {
			continue
		}
		tagOK := true
		for _, tag := range query.Tags {
			found := false
			for _, rt := range record.Snapshot.Tags {
				if strings.EqualFold(rt, tag) {
					found = true
					break
				}
			}
			if !found {
				tagOK = false
				break
			}
		}
		if !tagOK {
			continue
		}
		result = append(result, record)
	}
	return result, nil
}

type sealedSearchStore struct {
	indexstore.Store
	tx *sealedSearchReadTx
}

func (store sealedSearchStore) View(_ context.Context, fn func(indexstore.ReadTx) error) error {
	return fn(store.tx)
}

type allowAllMemoryReads struct{}

func (allowAllMemoryReads) CanReadMemory(context.Context, ReadPrincipal, indexstore.MemoryRecord) (bool, error) {
	return true, nil
}

func sealedSearchHolder(t *testing.T) (*epochcustody.Custodian, indexstore.MemoryRecord) {
	t.Helper()
	secret := nostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)
	custodian := newTestCustodian(t, root, secret)
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	material := [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}
	if _, err := custodian.Adopt(context.Background(), nip34.ReceivedEpochKey{
		Team: team, Epoch: 1, Rotation: strings.Repeat("ab", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       nip34.NewTeamEpochKey(material),
	}); err != nil {
		t.Fatal(err)
	}
	record := sealedMemoryRecord(t, team, 1, "northgate", "Acquire Northgate", "before the announcement", []string{"m-and-a"})
	record.NormalizedSearchText = strings.ToLower(record.Snapshot.Key)
	return custodian, record
}

func newSealedSearchService(records []indexstore.MemoryRecord, custodian *epochcustody.Custodian) (*QueryService, *sealedSearchReadTx) {
	tx := &sealedSearchReadTx{generation: "generation", records: records}
	return &QueryService{Store: sealedSearchStore{tx: tx}, Access: allowAllMemoryReads{}, Custodian: custodian}, tx
}

func TestListSearchIndexesOpenedSealedTitleBodyAndTagsForKeyHolder(t *testing.T) {
	custodian, sealed := sealedSearchHolder(t)
	for _, searchText := range []string{"acquire northgate", "announcement", "m-and-a"} {
		t.Run(searchText, func(t *testing.T) {
			service, tx := newSealedSearchService([]indexstore.MemoryRecord{sealed}, custodian)
			result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
				Repository: sealed.Key.Repository,
				Search:     searchText,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Memories) != 1 {
				t.Fatalf("search %q returned %d memories, want 1", searchText, len(result.Memories))
			}
			opened := result.Memories[0]
			if opened.Snapshot.Title != "Acquire Northgate" || opened.Snapshot.Body != "before the announcement" ||
				len(opened.Snapshot.Tags) != 1 || opened.Snapshot.Tags[0] != "m-and-a" {
				t.Fatalf("opened content = title %q body %q tags %v", opened.Snapshot.Title, opened.Snapshot.Body, opened.Snapshot.Tags)
			}
			if opened.NormalizedSearchText != "northgate" {
				t.Fatalf("shared normalized search text was overwritten with decrypted content: %q", opened.NormalizedSearchText)
			}
			if len(tx.queries) != 1 || tx.queries[0].Search != "" {
				t.Fatalf("key-holder store query retained shared search pushdown: %#v", tx.queries)
			}
		})
	}
}

func TestListSearchDoesNotIndexSealedPlaintextWhenCustodianLacksKey(t *testing.T) {
	_, sealed := sealedSearchHolder(t)
	nonHolderSecret := nostr.Generate()
	nonHolderRoot := t.TempDir()
	mustWriteCustodyFile(t, nonHolderRoot)
	nonHolder := newTestCustodian(t, nonHolderRoot, nonHolderSecret)
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{sealed}, nonHolder)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: sealed.Key.Repository,
		Search:     "announcement",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 0 {
		t.Fatalf("non-holder search returned sealed plaintext: %#v", result.Memories)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("omitted sealed = %d, want 1", result.OmittedSealed)
	}
	if len(tx.queries) != 1 || tx.queries[0].Search != "" {
		t.Fatalf("custodian search did not use the caller-local candidate path: %#v", tx.queries)
	}
}

func TestListSearchIndexesUnsealedMemoryAsBefore(t *testing.T) {
	plain := plaintextMemoryRecord("runbook", "Restore service", "rotate the token")
	plain.Snapshot.Tags = []string{"operations"}
	plain.NormalizedSearchText = strings.ToLower(strings.Join([]string{
		plain.Snapshot.Key, plain.Snapshot.Title, plain.Snapshot.Body, strings.Join(plain.Snapshot.Tags, " "),
	}, " "))
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{plain}, nil)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: plain.Key.Repository,
		Search:     "rotate the token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 1 || result.Memories[0].Key != plain.Key {
		t.Fatalf("plaintext search = %#v, want %s", result.Memories, plain.Key.MemoryID)
	}
	if len(tx.queries) != 1 || tx.queries[0].Search != "rotate the token" {
		t.Fatalf("plaintext search no longer used the existing index: %#v", tx.queries)
	}
}
// ── Tag-filter tests for sealed memories ──────────────────────────────────

func TestListTagFilter_SealedKeyHolderMatchingTag_Included(t *testing.T) {
	custodian, sealed := sealedSearchHolder(t)
	team := sealed.Snapshot.Sealed.Team
	record := sealedMemoryRecord(t, team, 1, "urgent-key", "Urgent Memory", "details", []string{"urgent"})
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{record}, custodian)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: record.Key.Repository,
		Tags:       []string{"urgent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 1 {
		t.Fatalf("key holder with matching tag filter: got %d memories, want 1", len(result.Memories))
	}
	opened := result.Memories[0]
	if opened.Snapshot.Title != "Urgent Memory" || len(opened.Snapshot.Tags) != 1 || opened.Snapshot.Tags[0] != "urgent" {
		t.Fatalf("decrypted content = title %q tags %v", opened.Snapshot.Title, opened.Snapshot.Tags)
	}
	if len(tx.queries) != 1 || len(tx.queries[0].Tags) != 0 {
		t.Fatalf("key-holder store query retained shared tag pushdown: %#v", tx.queries[0].Tags)
	}
}

func TestListTagFilter_SealedKeyHolderOtherTag_Excluded(t *testing.T) {
	custodian, sealed := sealedSearchHolder(t)
	team := sealed.Snapshot.Sealed.Team
	record := sealedMemoryRecord(t, team, 1, "urgent-key", "Urgent Memory", "details", []string{"urgent"})
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{record}, custodian)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: record.Key.Repository,
		Tags:       []string{"other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 0 {
		t.Fatalf("key holder with non-matching tag filter: got %d memories, want 0", len(result.Memories))
	}
	if len(tx.queries) != 1 || len(tx.queries[0].Tags) != 0 {
		t.Fatalf("key-holder store query retained shared tag pushdown: %#v", tx.queries[0].Tags)
	}
}

func TestListTagFilter_NonHolder_TagFilterSealedOmitted(t *testing.T) {
	secret := nostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	record := sealedMemoryRecord(t, team, 1, "sealed-key", "Secret", "body", []string{"urgent"})
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{record}, nil)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: record.Key.Repository,
		Tags:       []string{"urgent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Non-holder has no custodian, so the store-level tag pushdown is retained.
	// Sealed tags are encrypted in the shared store, so the store-level
	// filter excludes the record before it ever reaches openSealedForKeyHolder.
	// This matches the existing pre-fix behavior — sealed memories are invisible
	// to non-holders regardless of tag filter.
	if len(result.Memories) != 0 {
		t.Fatalf("non-holder with tag filter: got %d memories, want 0", len(result.Memories))
	}
	if len(tx.queries) != 1 || len(tx.queries[0].Tags) == 0 {
		t.Fatalf("non-holder should retain store-level tag pushdown: %#v", tx.queries[0].Tags)
	}
}

func TestListTagFilter_UnsealedMemory_ExistingSharedPathUnchanged(t *testing.T) {
	plain := plaintextMemoryRecord("runbook", "Restore service", "rotate the token")
	plain.Snapshot.Tags = []string{"operations"}
	plain.NormalizedSearchText = strings.ToLower(strings.Join([]string{
		plain.Snapshot.Key, plain.Snapshot.Title, plain.Snapshot.Body, strings.Join(plain.Snapshot.Tags, " "),
	}, " "))
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{plain}, nil)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: plain.Key.Repository,
		Tags:       []string{"operations"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 1 || result.Memories[0].Key != plain.Key {
		t.Fatalf("unsealed tag filter: got %d memories, want 1", len(result.Memories))
	}
	if len(tx.queries) != 1 || len(tx.queries[0].Tags) == 0 {
		t.Fatalf("unsealed query lost its store-level tag pushdown: %#v", tx.queries[0].Tags)
	}
}

func TestListTagFilter_ScratchAndRevert(t *testing.T) {
	custodian, sealed := sealedSearchHolder(t)
	team := sealed.Snapshot.Sealed.Team
	record := sealedMemoryRecord(t, team, 1, "urgent-key", "Urgent", "body", []string{"urgent"})

	// With fix: store-level tag pushdown cleared; local filter matches decrypted tags.
	service, tx := newSealedSearchService([]indexstore.MemoryRecord{record}, custodian)
	result, err := service.List(context.Background(), ReadPrincipal{}, indexstore.MemoryQuery{
		Repository: record.Key.Repository,
		Tags:       []string{"urgent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 1 {
		t.Fatalf("scratch: with fix, sealed + matching tag should return 1, got %d", len(result.Memories))
	}
	if len(tx.queries) != 1 || len(tx.queries[0].Tags) != 0 {
		t.Fatalf("scratch: store query Tags should be cleared for custodial search: %#v", tx.queries[0].Tags)
	}

	// Revert: simulate the pre-fix path by calling ListMemories directly
	// with Tags pushdown present. The mock drops sealed records when
	// tag pushdown is active (encrypted tags won't match the shared store).
	// This proves the clearing guard is load-bearing.
	noFixRecords, err := tx.ListMemories(context.Background(), "generation", indexstore.MemoryQuery{
		Tags: []string{"urgent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(noFixRecords) > 0 {
		t.Fatalf("revert: with tag pushdown present, sealed record should be excluded, got %d", len(noFixRecords))
	}
}

