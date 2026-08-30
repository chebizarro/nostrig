package indexer

import (
	"bytes"
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestProjectionBytesStableAcrossInputPermutations(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	first, _ := newTestIndexer(t, authorizer, nil, nil)
	second, _ := newTestIndexer(t, authorizer, nil, nil)
	title := signedOperation(t, 10, "task-permutation", protocol.OpFieldSet, "title", "seed")
	lifecycle := signedLifecycle(t, 20, "task-permutation", title.ID.Hex())
	left := signedOperation(t, 30, "task-permutation", protocol.OpFieldSet, "description", "left", lifecycle.ID.Hex())
	right := signedOperation(t, 30, "task-permutation", protocol.OpFieldSet, "description", "right", lifecycle.ID.Hex())
	orders := [][]SourceEnvelope{
		{envelope(t, title, "wss://relay.example"), envelope(t, lifecycle, "wss://relay.example"), envelope(t, left, "wss://relay.example"), envelope(t, right, "wss://relay.example")},
		{envelope(t, right, "wss://relay.example"), envelope(t, left, "wss://relay.example"), envelope(t, lifecycle, "wss://relay.example"), envelope(t, title, "wss://relay.example")},
	}
	for index, indexer := range []*Indexer{first, second} {
		for _, source := range orders[index] {
			if _, err := indexer.Ingest(context.Background(), source); err != nil {
				t.Fatal(err)
			}
		}
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-permutation"}
	a, found, err := first.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("first task found=%v err=%v", found, err)
	}
	b, found, err := second.Task(context.Background(), key)
	if err != nil || !found {
		t.Fatalf("second task found=%v err=%v", found, err)
	}
	if a.ProjectionRevision != b.ProjectionRevision || !bytes.Equal(a.CheckpointJSON, b.CheckpointJSON) || !bytes.Equal(a.ReplayBasisJSON, b.ReplayBasisJSON) {
		t.Fatalf("projection differs across permutations: %s != %s", a.ProjectionRevision, b.ProjectionRevision)
	}
}
