package indexer

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestMemoryIngestionActiveReadsSnapshotAndRebuildParity(t *testing.T) {
	ctx := context.Background()
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)
	operationEvent, payload := signedMemoryOperation(t, 10)
	result, err := indexer.Ingest(ctx, SourceEnvelope{Event: operationEvent, Stream: indexstore.RelayStreamOperations, ReceivedAt: time.Unix(10, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestApplied || result.Memory.MemoryID != payload.MemoryID {
		t.Fatalf("unexpected ingest result: %#v", result)
	}

	key := indexstore.MemoryKey{Repository: testRepository, MemoryID: payload.MemoryID}
	record, found, err := indexer.Memory(ctx, key)
	if err != nil || !found {
		t.Fatalf("memory read: found=%v err=%v", found, err)
	}
	if record.Snapshot.Key != payload.Key || record.Snapshot.Body != payload.Body || record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("unexpected memory: %#v", record)
	}
	listed, err := indexer.Memories(ctx, indexstore.MemoryQuery{Repository: testRepository, Scopes: []protocol.MemoryScope{protocol.MemoryScopePersonal}, Tags: []string{"go", "nostr"}, Search: "deterministic"})
	if err != nil || len(listed) != 1 {
		t.Fatalf("memory list: count=%d err=%v", len(listed), err)
	}
	recalled, found, err := indexer.RecallMemory(ctx, testRepository, payload.Key, payload.Scope, payload.ScopeRef, payload.Owner)
	if err != nil || !found || recalled.Key != key {
		t.Fatalf("memory recall: found=%v record=%#v err=%v", found, recalled, err)
	}

	snapshotEvent, err := manifestnostr.BuildMemorySnapshotEvent(record.Snapshot, time.Unix(20, 0))
	if err != nil {
		t.Fatal(err)
	}
	secret := [32]byte{1}
	if err := snapshotEvent.Sign(secret); err != nil {
		t.Fatal(err)
	}
	result, err = indexer.Ingest(ctx, SourceEnvelope{Event: snapshotEvent, Stream: indexstore.RelayStreamEntities, ReceivedAt: time.Unix(20, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if result.Disposition != indexstore.DispositionCheckpointRetained {
		t.Fatalf("snapshot disposition: %#v", result)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		candidates, readErr := tx.ListMemorySnapshotCandidates(ctx, key)
		if readErr != nil {
			return readErr
		}
		if len(candidates) != 1 || candidates[0].SeedQuality != indexstore.SeedQualityExactBasis {
			t.Fatalf("snapshot candidates: %#v", candidates)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rebuild, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatal(err)
	}
	if !rebuild.Activated || len(rebuild.MemoryComparisons) != 1 || !rebuild.MemoryComparisons[0].Equivalent {
		t.Fatalf("rebuild parity: %#v", rebuild)
	}
	rebuilt, found, err := indexer.Memory(ctx, key)
	if err != nil || !found || rebuilt.ProjectionDigest != record.ProjectionDigest {
		t.Fatalf("rebuilt memory: found=%v record=%#v err=%v", found, rebuilt, err)
	}
}

func signedMemoryOperation(t *testing.T, createdAt int64) (*gonostr.Event, protocol.MemoryAppendPayload) {
	t.Helper()
	secret := [32]byte{1}
	probe := &gonostr.Event{CreatedAt: 1, Kind: 1, Content: "probe"}
	if err := probe.Sign(secret); err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: testRepository, Policy: "30910:" + strings.Repeat("b", 64) + ":" + policyD, PolicyEventID: strings.Repeat("c", 64)}
	payload := protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: "architecture/reducer", Scope: protocol.MemoryScopePersonal, Owner: probe.PubKey.Hex(), Title: "Reducer architecture",
		Body: "Deterministic memory reducer", Tags: []string{"go", "nostr"}, Sensitivity: protocol.MemorySensitivityInternal}
	sort.Strings(payload.Tags)
	payload.MemoryID, err = protocol.MemoryID(testRepository, payload)
	if err != nil {
		t.Fatal(err)
	}
	operation.Value, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content), Tags: gonostr.Tags{
		{protocol.TagSchema, protocol.SchemaOperationV1}, {protocol.TagTopic, protocol.DomainMemory.Topic()},
		{protocol.TagOp, string(protocol.OpMemoryAppend)}, {protocol.TagAddress, testRepository}, {protocol.TagAddress, operation.Policy},
	}}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event, payload
}
