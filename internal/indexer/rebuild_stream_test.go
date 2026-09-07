package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// streamingCorpus signs a deterministic corpus: many small tasks plus one
// deliberately deep task.
//
// The deep task is the interesting one. A streaming fold reads pages, and the
// way it breaks is a page boundary landing inside an entity's history: the
// entity gets folded twice, from two halves, and the projection is wrong in a
// way no small fixture would show.
func streamingCorpus(t *testing.T, tasks, deepOperations int) []*gonostr.Event {
	t.Helper()
	events := make([]*gonostr.Event, 0, tasks*2+deepOperations)
	createdAt := int64(10)
	for n := 0; n < tasks; n++ {
		taskID := fmt.Sprintf("stream-task-%04d", n)
		title := signedOperation(t, createdAt, taskID, protocol.OpFieldSet, "title", "seed")
		createdAt++
		lifecycle := signedLifecycle(t, createdAt, taskID, title.ID.Hex())
		createdAt++
		events = append(events, title, lifecycle)
	}
	// The deep task is built the same way a real one is -- a title, a lifecycle
	// transition, then a run of edits -- so it is a genuinely publishable task
	// whose history is long enough to straddle several pages.
	deepID := "stream-task-deep"
	title := signedOperation(t, createdAt, deepID, protocol.OpFieldSet, "title", "deep")
	createdAt++
	lifecycle := signedLifecycle(t, createdAt, deepID, title.ID.Hex())
	createdAt++
	events = append(events, title, lifecycle)
	parent := lifecycle.ID.Hex()
	for n := 2; n < deepOperations; n++ {
		event := signedOperation(t, createdAt, deepID, protocol.OpFieldSet, "title", fmt.Sprintf("deep-%d", n), parent)
		parent = event.ID.Hex()
		createdAt++
		events = append(events, event)
	}
	return events
}

// projectionBytes renders a repository's active projection with the generation
// identity normalized out.
//
// Two rebuilds of one corpus necessarily land in differently named generations,
// and the generation name is embedded in every projected record. Comparing the
// bytes with it replaced is comparing what the fold decided, which is the thing
// under test.
func projectionBytes(t *testing.T, store indexstore.Store, repository string) []byte {
	t.Helper()
	ctx := context.Background()
	var rendered []byte
	var generation string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		generation, _, err = tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		if err != nil {
			return err
		}
		rendered, err = json.Marshal(snapshot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if generation == "" {
		t.Fatal("no active generation")
	}
	return []byte(strings.ReplaceAll(string(rendered), generation, "<generation>"))
}

// TestRebuildStreamsCorpusFarAboveItsCeilingInBoundedMemory is the acceptance
// property for the streaming rebuild.
//
// The corpus is an order of magnitude above the configured ceiling -- which
// used to be a refusal -- and the page size is small enough that boundaries
// land inside entity groups. What the rebuild holds is asserted directly rather
// than inferred from a heap sample: PeakEntityInputs is the most inputs any one
// entity required, and it must stay at the size of the largest entity rather
// than growing with the corpus.
func TestRebuildStreamsCorpusFarAboveItsCeilingInBoundedMemory(t *testing.T) {
	ctx := context.Background()
	const (
		tasks          = 60
		deepOperations = 9
		ceiling        = 10
	)
	events := streamingCorpus(t, tasks, deepOperations)
	totalEvents := int64(len(events))
	if totalEvents < ceiling*10 {
		t.Fatalf("corpus of %d events is not 10x the ceiling of %d", totalEvents, ceiling)
	}

	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, func(options *Options) {
		options.MaxRebuildEvents = ceiling
		// Deliberately not a divisor of any group size, so boundaries fall
		// inside groups rather than tidily between them.
		options.ReplayPageSize = 7
	})
	ingestAll(t, engine, events)

	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v, want a corpus far above the ceiling to rebuild", result.Activated, err)
	}
	if len(result.CeilingAdvisories) != 1 || result.CeilingAdvisories[0].Measured != totalEvents {
		t.Fatalf("advisories=%+v, want one events advisory measuring %d", result.CeilingAdvisories, totalEvents)
	}

	// The bound: what the fold held is the largest single entity, not the
	// corpus. Asserted exactly, so the test cannot pass by the fold never
	// having held anything.
	if result.PeakEntityInputs != deepOperations {
		t.Fatalf("peak entity inputs=%d, want exactly the deepest entity's %d", result.PeakEntityInputs, deepOperations)
	}
	if int64(result.PeakEntityInputs) >= totalEvents/4 {
		t.Fatalf("peak entity inputs=%d is a fraction of the %d-event corpus, not a per-entity bound", result.PeakEntityInputs, totalEvents)
	}
	// This corpus is entirely task operations, so nothing should have been
	// retained for the entity-family folds.
	if result.RetainedEntityInputs != 0 {
		t.Fatalf("retained entity inputs=%d, want none for a corpus of pure task operations", result.RetainedEntityInputs)
	}

	// And the answer is the same one a rebuild that never saw a page boundary
	// in an awkward place produces.
	reference, referenceStore := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	ingestAll(t, reference, events)
	referenceResult, err := reference.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !referenceResult.Activated {
		t.Fatalf("reference rebuild activated=%v err=%v", referenceResult.Activated, err)
	}
	if referenceResult.InputSetDigest != result.InputSetDigest {
		t.Fatalf("input set digest depends on page size: %q vs %q", result.InputSetDigest, referenceResult.InputSetDigest)
	}
	streamed := projectionBytes(t, store, testRepository)
	referenced := projectionBytes(t, referenceStore, testRepository)
	if string(streamed) != string(referenced) {
		t.Fatalf("streamed and reference projections differ\nstreamed:  %s\nreference: %s", streamed, referenced)
	}
	if len(streamed) < 128 {
		t.Fatalf("projection comparison ran on nothing: %s", streamed)
	}
}

// A page size of one puts a boundary between every pair of events, so every
// multi-event entity is split. The digest and the projection must not notice.
func TestStreamingRebuildIsIndependentOfPageSize(t *testing.T) {
	ctx := context.Background()
	events := streamingCorpus(t, 6, 5)

	digests := map[int]string{}
	renderings := map[int]string{}
	for _, pageSize := range []int{1, 2, 3, 512} {
		engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, func(options *Options) {
			options.ReplayPageSize = pageSize
		})
		ingestAll(t, engine, events)
		result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil || !result.Activated {
			t.Fatalf("page size %d: activated=%v err=%v", pageSize, result.Activated, err)
		}
		digests[pageSize] = result.InputSetDigest
		renderings[pageSize] = string(projectionBytes(t, store, testRepository))
	}
	first := 512
	for pageSize := range digests {
		if digests[pageSize] != digests[first] {
			t.Fatalf("page size %d produced digest %q, want %q", pageSize, digests[pageSize], digests[first])
		}
		if renderings[pageSize] != renderings[first] {
			t.Fatalf("page size %d produced a different projection", pageSize)
		}
	}
}

// The routing predicate and its complement are one decision. If an input were
// counted into a per-entity bucket and also handed to the entity-family folds,
// or into neither, a family would silently fold the wrong input set.
func TestEveryReplayInputRoutesToExactlyOneBucket(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "route-a")
	seedPublishableTask(t, engine, "route-b")

	var inputs []indexstore.ReplayInput
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		inputs, err = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: testRepository})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(inputs) == 0 {
		t.Fatal("no replay inputs to route")
	}
	counts := map[replayBucket]int{}
	for _, input := range inputs {
		bucket := routeReplayInput(input)
		switch bucket {
		case bucketEntity, bucketTask, bucketMemory:
		default:
			t.Fatalf("input %s routed to unknown bucket %v", input.Event.EventID, bucket)
		}
		counts[bucket]++
	}
	if total := counts[bucketEntity] + counts[bucketTask] + counts[bucketMemory]; total != len(inputs) {
		t.Fatalf("routed %d of %d inputs", total, len(inputs))
	}
	if counts[bucketTask] == 0 {
		t.Fatal("no task operations routed: the fixture proves nothing")
	}
}
