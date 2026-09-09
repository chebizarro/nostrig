package memory

import (
	"context"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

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
		// Search for a key holder will lose the sealed record here, before open.
		if searchText != "" && !strings.Contains(record.NormalizedSearchText, searchText) {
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
	secret := gonostr.Generate()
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
	nonHolderSecret := gonostr.Generate()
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
