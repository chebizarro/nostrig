package indexer

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
)

// A rebuild that exceeds its ceiling refuses with the ceiling stated, and the
// index is left in exactly one state: unchanged.
func TestRebuildAboveItsCeilingStreamsAndReportsTheAdvisory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var logged bytes.Buffer
	engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		MaxRebuildEvents: 3,
		Logger:           slog.New(slog.NewTextHandler(&logged, nil)),
		Materializer:     materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Four events: two per task, two tasks. Above the ceiling of three.
	seedPublishableTask(t, engine, "task-ceiling-a")
	seedPublishableTask(t, engine, "task-ceiling-b")

	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	// The ceiling no longer refuses: the fold streams, so a corpus above a local
	// advisory bound is a fact to report rather than a reason to deny an
	// operator the operation that repairs their index.
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v, want a corpus above the ceiling to rebuild anyway", result.Activated, err)
	}
	if len(result.CeilingAdvisories) != 1 {
		t.Fatalf("advisories=%+v, want exactly the events ceiling", result.CeilingAdvisories)
	}
	advisory := result.CeilingAdvisories[0]
	if advisory.Ceiling != "events" || advisory.Limit != 3 || advisory.Measured != 4 {
		t.Fatalf("advisory=%+v, want the events ceiling with its limit and measurement", advisory)
	}
	// The advisory must name the ceiling, the measurement, and what it did.
	for _, want := range []string{"above the advisory ceiling", "streaming", testRepository} {
		if !strings.Contains(advisory.Statement(), want) {
			t.Fatalf("advisory %q does not state %q", advisory.Statement(), want)
		}
	}
	// It is also stated to the operator's log, not only to the caller.
	for _, want := range []string{"advisory ceiling", "streaming"} {
		if !strings.Contains(logged.String(), want) {
			t.Fatalf("log %q does not state %q", logged.String(), want)
		}
	}
	// A generation was built and activated, and history is untouched: a ceiling
	// bounds nothing about history, and never did.
	if generationRowCount(t, path, testRepository) == 0 {
		t.Fatal("no generation row: the rebuild did not run")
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
	if activeAfter != result.Generation {
		t.Fatalf("active generation is %q, want the rebuilt %q", activeAfter, result.Generation)
	}
	if events := retainedEventIDs(t, ctx, store, testRepository); len(events) != 4 {
		t.Fatalf("retained events=%d, want the corpus intact at 4", len(events))
	}
}

// The byte ceiling advises on the same terms as the count ceiling.
func TestRebuildByteCeilingAdvisesWithItsOwnMeasurement(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, func(options *Options) {
		options.MaxRebuildBytes = 16
	})
	seedPublishableTask(t, engine, "task-bytes")

	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v, want the rebuild to proceed", result.Activated, err)
	}
	if len(result.CeilingAdvisories) != 1 || result.CeilingAdvisories[0].Ceiling != "bytes" {
		t.Fatalf("advisories=%+v, want a byte advisory", result.CeilingAdvisories)
	}
	if advisory := result.CeilingAdvisories[0]; advisory.Measured <= advisory.Limit {
		t.Fatalf("advisory=%+v, want a measurement above the limit", advisory)
	}
}

// An unconfigured ceiling is unbounded, and reports nothing. An operator who
// set none has not asked to be warned.
func TestUnconfiguredCeilingReportsNoAdvisory(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-unbounded-a")
	seedPublishableTask(t, engine, "task-unbounded-b")
	result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("activated=%v err=%v, want an unbounded rebuild to succeed", result.Activated, err)
	}
	if len(result.CeilingAdvisories) != 0 {
		t.Fatalf("advisories=%+v, want none when no ceiling is configured", result.CeilingAdvisories)
	}
}

// The measurement pages the corpus rather than loading it, so reporting on a
// corpus larger than memory does not itself require holding it.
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
// about state the store may or may not choose to serve.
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
