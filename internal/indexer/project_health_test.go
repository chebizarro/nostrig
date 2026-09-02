package indexer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func readProjectHealth(t *testing.T, store indexstore.Store, repository, coordinate string) indexstore.ProjectHealthProjectionRecord {
	t.Helper()
	ctx := context.Background()
	var record indexstore.ProjectHealthProjectionRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		record, found, err = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("no health projection for %s", coordinate)
	}
	return record
}

// A health chain reduces to its causal head and records the whole fold: the
// winner alone could not tell a reader that two updates were applied in a
// particular order.
func TestProjectHealthFoldsIntoTheProjection(t *testing.T) {
	scenario := newProjectScenario(t)
	scenario.build(t)
	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "health.db"))
	ingestAll(t, idx, scenario.events)

	record := readProjectHealth(t, store, scenario.repository, scenario.coordinate)
	if record.Health != protocol.ProjectHealthOffTrack {
		t.Fatalf("health = %q, want the causal head", record.Health)
	}
	if record.Seed != protocol.ProjectHealthOnTrack {
		t.Fatalf("seed = %q, want the entity's signed initial health", record.Seed)
	}
	if len(record.History) != 2 || record.History[0] != scenario.healthIDs[0] || record.History[1] != scenario.healthIDs[1] {
		t.Fatalf("history = %v, want %v", record.History, scenario.healthIDs)
	}
	if len(record.Frontier) != 1 || record.Frontier[0] != scenario.healthIDs[1] {
		t.Fatalf("frontier = %v", record.Frontier)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("completeness = %q reason = %q", record.Completeness, record.Reason)
	}
	if record.FrontierDigest != protocol.FrontierDigest(record.Frontier) {
		t.Fatalf("frontier digest disagrees with frontier")
	}
}

// A health update whose causal parent has not arrived is retained as pending
// and qualifies the projection, and the parent's arrival releases it.
func TestProjectHealthRetainsPendingUpdatesUntilTheirParentArrives(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	root := scenario.signProject(t, scenario.project("", "Roadmap", 100), scenario.owner, scenario.at)
	scenario.rootID = root.ID.Hex()
	first := scenario.signHealth(t, protocol.ProjectHealthAtRisk, "slipped", scenario.at.Add(time.Minute))
	second := scenario.signHealth(t, protocol.ProjectHealthOffTrack, "withdrew", scenario.at.Add(2*time.Minute), first.ID.Hex())

	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "pending-health.db"))
	ingestAll(t, idx, []*gonostr.Event{root, second})

	pending := readProjectHealth(t, store, scenario.repository, scenario.coordinate)
	if pending.Completeness != indexstore.CompletenessPendingParents {
		t.Fatalf("completeness = %q, want pending", pending.Completeness)
	}
	if pending.Health != protocol.ProjectHealthOnTrack || pending.CurrentEventID != "" {
		// Nothing applied, so the effective health is still the signed seed.
		t.Fatalf("pending projection = %#v", pending)
	}
	if len(pending.PendingEventIDs) != 1 || pending.PendingEventIDs[0] != second.ID.Hex() {
		t.Fatalf("pending = %v", pending.PendingEventIDs)
	}

	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: first}); err != nil {
		t.Fatal(err)
	}
	released := readProjectHealth(t, store, scenario.repository, scenario.coordinate)
	if released.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("released completeness = %q reason = %q", released.Completeness, released.Reason)
	}
	if released.Health != protocol.ProjectHealthOffTrack || released.CurrentEventID != second.ID.Hex() {
		t.Fatalf("released projection = %#v", released)
	}
	if len(released.PendingEventIDs) != 0 {
		t.Fatalf("pending survived its parent's arrival: %v", released.PendingEventIDs)
	}
}

// Health updates that arrive before the project entity still reduce among
// themselves, and the entity's arrival supplies the seed the fold falls back
// to. Without the refresh the seed would stay at whatever the fold guessed.
func TestProjectEntityArrivalRefreshesTheHealthSeed(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	seeded := scenario.project("", "Roadmap", 100)
	seeded.Health = protocol.ProjectHealthAtRisk
	root := scenario.signProject(t, seeded, scenario.owner, scenario.at)
	scenario.rootID = root.ID.Hex()
	// The update names a parent that does not exist, so nothing applies and the
	// effective health is the seed alone.
	orphan := scenario.signHealth(t, protocol.ProjectHealthOffTrack, "unreachable", scenario.at.Add(time.Minute), hexKey(0xfe))

	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "seed.db"))
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: orphan}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: root}); err != nil {
		t.Fatal(err)
	}
	record := readProjectHealth(t, store, scenario.repository, scenario.coordinate)
	if record.Seed != protocol.ProjectHealthAtRisk || record.Health != protocol.ProjectHealthAtRisk {
		t.Fatalf("projection = %#v, want the entity's signed seed", record)
	}
	if record.Completeness != indexstore.CompletenessPendingParents {
		t.Fatalf("a pending update left the projection settled: %q", record.Completeness)
	}
}

// Ingesting the same health update twice is idempotent: one signed statement is
// one entry in the history, however many times a relay serves it.
func TestProjectHealthIngestIsIdempotent(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	scenario.build(t)
	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "idempotent.db"))
	ingestAll(t, idx, scenario.events)
	before := readProjectHealth(t, store, scenario.repository, scenario.coordinate)

	for _, event := range scenario.events {
		if _, err := idx.Ingest(ctx, SourceEnvelope{Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	after := readProjectHealth(t, store, scenario.repository, scenario.coordinate)
	if after.ProjectionDigest != before.ProjectionDigest || after.RowRevision != before.RowRevision {
		t.Fatalf("re-ingest changed the projection:\n got %#v\nwant %#v", after, before)
	}
}
