package indexer

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestConcurrentSameTaskMatchesSequentialReplay(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	concurrent, _ := newTestIndexer(t, authorizer, nil, nil)
	sequential, _ := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()
	title := signedOperation(t, 10, "task-concurrent", protocol.OpFieldSet, "title", "seed")
	lifecycle := signedLifecycle(t, 20, "task-concurrent", title.ID.Hex())
	for _, indexer := range []*Indexer{concurrent, sequential} {
		for _, event := range []SourceEnvelope{envelope(t, title, "wss://relay.example"), envelope(t, lifecycle, "wss://relay.example")} {
			if _, err := indexer.Ingest(ctx, event); err != nil {
				t.Fatal(err)
			}
		}
	}
	events := make([]SourceEnvelope, 24)
	for index := range events {
		event := signedOperation(t, int64(30+index%3), "task-concurrent", protocol.OpFieldSet, "description", fmt.Sprintf("value-%02d", index), lifecycle.ID.Hex())
		events[index] = envelope(t, event, "wss://relay.example")
	}
	var wait sync.WaitGroup
	errorsSeen := make(chan error, len(events))
	for _, event := range events {
		wait.Add(1)
		go func(source SourceEnvelope) {
			defer wait.Done()
			_, err := concurrent.Ingest(ctx, source)
			errorsSeen <- err
		}(event)
	}
	wait.Wait()
	close(errorsSeen)
	for err := range errorsSeen {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, event := range events {
		if _, err := sequential.Ingest(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-concurrent"}
	concurrentTask, found, err := concurrent.Task(ctx, key)
	if err != nil || !found {
		t.Fatalf("concurrent task found=%v err=%v", found, err)
	}
	sequentialTask, found, err := sequential.Task(ctx, key)
	if err != nil || !found {
		t.Fatalf("sequential task found=%v err=%v", found, err)
	}
	if concurrentTask.ProjectionRevision != sequentialTask.ProjectionRevision {
		t.Fatalf("projection revisions differ: %s != %s", concurrentTask.ProjectionRevision, sequentialTask.ProjectionRevision)
	}
}
