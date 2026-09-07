package indexer

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
)

// A rebuild that exceeds its ceiling refuses with the ceiling stated, and the
// index is left in exactly one state: unchanged.
func TestRebuildExceedingItsCeilingRefusesAndLeavesNoHalfIndex(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		MaxRebuildEvents: 3,
		Materializer:     materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Four events: two per task, two tasks. Over the ceiling of three.
	seedPublishableTask(t, engine, "task-ceiling-a")
	seedPublishableTask(t, engine, "task-ceiling-b")

	generationsBefore := generationRowCount(t, path, testRepository)
	activeBefore := ""
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		activeBefore, found, err = tx.ActiveGeneration(ctx, testRepository)
		if err == nil && !found {
			activeBefore = ""
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if !IsRebuildCeilingExceeded(err) {
		t.Fatalf("err=%v, want a ceiling refusal", err)
	}
	if result.Activated {
		t.Fatal("a refused rebuild reported activation")
	}
	var ceiling *CeilingError
	if !errors.As(err, &ceiling) {
		t.Fatalf("err=%v, want a CeilingError", err)
	}
	if ceiling.Ceiling != "events" || ceiling.Limit != 3 || ceiling.Measured != 4 {
		t.Fatalf("ceiling=%+v, want the events ceiling with its limit and measurement", ceiling)
	}
	for _, want := range []string{"above the configured ceiling", "the index is unchanged", testRepository} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not state %q", err.Error(), want)
		}
	}

	// No half-index: no new generation was created at all.
	if after := generationRowCount(t, path, testRepository); after != generationsBefore {
		t.Fatalf("generations went from %d to %d: a refused rebuild created state", generationsBefore, after)
	}
	activeAfter := ""
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		activeAfter, found, err = tx.ActiveGeneration(ctx, testRepository)
		if err == nil && !found {
			activeAfter = ""
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if activeAfter != activeBefore {
		t.Fatalf("active generation moved from %q to %q during a refused rebuild", activeBefore, activeAfter)
	}
	// And the retained events are untouched: a ceiling bounds work, never history.
	if events := retainedEventIDs(t, ctx, store, testRepository); len(events) != 4 {
		t.Fatalf("retained events=%d, want the corpus intact at 4", len(events))
	}
}

// The byte ceiling refuses on the same terms as the count ceiling.
func TestRebuildByteCeilingRefusesWithItsOwnMeasurement(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, func(options *Options) {
		options.MaxRebuildBytes = 16
	})
	seedPublishableTask(t, engine, "task-bytes")

	_, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	var ceiling *CeilingError
	if !errors.As(err, &ceiling) || ceiling.Ceiling != "bytes" {
		t.Fatalf("err=%v, want a byte ceiling refusal", err)
	}
	if ceiling.Measured <= ceiling.Limit {
		t.Fatalf("ceiling=%+v, want a measurement above the limit", ceiling)
	}
}

// An unconfigured ceiling is unbounded. An operator who set none has not asked
// for their rebuilds to start failing.
func TestUnconfiguredCeilingDoesNotRefuse(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-unbounded-a")
	seedPublishableTask(t, engine, "task-unbounded-b")
	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v, want an unbounded rebuild to succeed", result.Activated, err)
	}
}

// The measurement pages the corpus rather than loading it, which is what lets a
// ceiling refuse a corpus too large to fold without folding it.
func TestCorpusMeasurementPagesAndCountsExactly(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	for _, taskID := range []string{"m1", "m2", "m3"} {
		seedPublishableTask(t, engine, taskID)
	}
	measurement, err := engine.measureCorpus(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if measurement.EventCount != 6 {
		t.Fatalf("event_count=%d, want 6", measurement.EventCount)
	}
	if measurement.RawBytes == 0 {
		t.Fatal("raw_bytes=0, want the measured corpus size")
	}
	// A repository with no history measures zero rather than failing.
	empty, err := engine.measureCorpus(ctx, tenantB)
	if err != nil {
		t.Fatal(err)
	}
	if empty.EventCount != 0 || empty.RawBytes != 0 {
		t.Fatalf("empty measurement=%+v, want zeroes", empty)
	}
}

// generationRowCount counts generation rows directly, because the assertion is
// about state the store may or may not choose to serve: a refused rebuild must
// create no row at all, not merely no readable one.
func generationRowCount(t *testing.T, path, repository string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM repository_generations WHERE repository=?`, repository).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
