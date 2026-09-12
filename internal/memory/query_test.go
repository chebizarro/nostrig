package memory

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestPackPrimeDeterministicAndAtomicBudgets(t *testing.T) {
	at := time.Unix(1_800_000_000, 987).UTC()
	large := primeRecord("alpha", "Alpha", strings.Repeat("large ", 20), 20, "a")
	small := primeRecord("beta", "Beta", "small", 10, "b")
	records := []indexstore.MemoryRecord{large, small}
	_, smallText := RenderPrimeEntry(small)
	request := PrimeRequest{Repository: "repo", Query: "alpha beta", MaxBytes: len(smallText), At: at}
	first, err := PackPrime(context.Background(), records, request, "generation", at, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != 1 || first.Entries[0].Key != "beta" || first.Text != smallText || first.Used != len(smallText) {
		t.Fatalf("atomic byte packing=%#v", first)
	}
	slices.Reverse(records)
	second, err := PackPrime(context.Background(), records, request, "generation", at, nil)
	if err != nil {
		t.Fatal(err)
	}
	left, _ := json.Marshal(first)
	right, _ := json.Marshal(second)
	if string(left) != string(right) {
		t.Fatalf("row order changed output:\n%s\n%s", left, right)
	}
	if !first.EvaluationTime.Equal(at.Truncate(time.Second)) {
		t.Fatalf("evaluation time=%s", first.EvaluationTime)
	}
}

func TestPackPrimeTokenBoundaryAndRanking(t *testing.T) {
	key := primeRecord("exact", "title", "one two", 1, "c")
	title := primeRecord("other", "exact", "body", 99, "d")
	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{title, key}, PrimeRequest{Repository: "repo", Query: "exact", MaxTokens: 4}, "g", time.Unix(20, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.Entries[0].Key != "exact" || result.Used != 4 {
		t.Fatalf("token boundary/rank=%#v", result)
	}
	if got := NormalizeQueryTokens(" Beta\talpha beta "); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("tokens=%v", got)
	}
}

func TestPackPrimeFailsClosed(t *testing.T) {
	incomplete := primeRecord("incomplete", "", "body", 1, "e")
	incomplete.Completeness = indexstore.CompletenessBoundedIncomplete
	if _, err := PackPrime(context.Background(), []indexstore.MemoryRecord{incomplete}, PrimeRequest{Repository: "repo", MaxBytes: 100}, "g", time.Unix(1, 0), nil); err == nil {
		t.Fatal("incomplete memory was packed")
	}
	unsupported := primeRecord("private", "", "body", 1, "f")
	unsupported.Snapshot.Sensitivity = protocol.MemorySensitivityPrivate
	unsupported.Snapshot.Sealed = &protocol.SealedContentV1{
		Schema:     protocol.SchemaSealedContentV1,
		Team:       "30910:0000000000000000000000000000000000000000000000000000000000000000:team:test",
		Epoch:      1,
		Ciphertext: "inZTaUltjQ3BSfcLnEyLsFTsl4RfKKE7MfbSbvbjNIRIS4WdCzEJxPDd2OqQfAVLRRtHAPpVb097FUyurX9RwAAABDFgc=",
	}
	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{unsupported}, PrimeRequest{Repository: "repo", MaxBytes: 100}, "g", time.Unix(1, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("private memory was not omitted: %d", result.OmittedSealed)
	}
	if len(result.Entries) != 0 {
		t.Fatal("private memory should not be in entries")
	}
}

func primeRecord(key, title, body string, updated int64, idByte string) indexstore.MemoryRecord {
	return indexstore.MemoryRecord{
		Key:          indexstore.MemoryKey{Repository: "repo", MemoryID: "mem-" + strings.Repeat(idByte, 64)},
		Snapshot:     protocol.MemorySnapshotV1{Key: key, Title: title, Body: body, UpdatedAt: updated, Sensitivity: protocol.MemorySensitivityInternal},
		Completeness: indexstore.CompletenessComplete,
	}
}
