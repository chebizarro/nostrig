package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type viewFixture struct {
	owner      string
	rival      string
	repository string
	policy     string
	generation string
}

func newViewFixture(t *testing.T) viewFixture {
	t.Helper()
	f := viewFixture{owner: strings.Repeat("a", 64), rival: strings.Repeat("b", 64), generation: "gen-1"}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	return f
}

func (f viewFixture) view(t *testing.T, owner, id string, delete bool) protocol.SavedViewV1 {
	t.Helper()
	coordinate, err := protocol.SavedViewCoordinate(owner, protocol.ViewScopePersonal, f.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: f.repository, ID: id,
		ViewCoordinate: coordinate, Action: protocol.SavedViewActionCreate, Owner: owner,
		Visibility: protocol.ViewVisibilityPersonal,
		Policy:     f.policy, PolicyEventID: strings.Repeat("c", 64),
		Name: "View " + id, TimeZone: "UTC",
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityCompact,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
	if delete {
		payload.Action = protocol.SavedViewActionDelete
		payload.PreviousEventID = strings.Repeat("9", 64)
		payload.Display = nil
	}
	return payload
}

func (f viewFixture) record(t *testing.T, payload protocol.SavedViewV1, eventID string) indexstore.SavedViewRecord {
	t.Helper()
	key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, ProjectionGeneration: f.generation, View: payload, EventID: eventID,
		Author: payload.Owner, CreatedAt: 1_700_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f viewFixture) intent(t *testing.T, owner, viewCoordinate, eventID string) indexstore.ViewUserIntentRecord {
	t.Helper()
	intentID, err := protocol.ViewUserIntentID(viewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: f.repository, Owner: owner,
		ViewCoordinate: viewCoordinate, IntentID: intentID, Action: protocol.ViewIntentFavorite,
		Policy: f.policy, PolicyEventID: strings.Repeat("c", 64), Favorite: true,
	}
	record, err := indexstore.CanonicalViewUserIntentRecord(indexstore.ViewUserIntentRecord{
		Key:                  indexstore.ViewUserIntentKey{Repository: f.repository, Owner: owner, IntentID: intentID},
		ProjectionGeneration: f.generation, Intent: payload, EventID: eventID,
		Author: owner, CreatedAt: 1_700_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f viewFixture) generationRecord() indexstore.GenerationRecord {
	return indexstore.GenerationRecord{
		Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
		StartedAt: time.Unix(100, 0).UTC(),
	}
}

// Migration 14 creates the view tables empty. They are disposable projections,
// so it performs no backfill: an existing index gains view state by rebuilding,
// not by translation, and a workspace that migrated without rebuilding must be
// able to tell those apart.
func TestMigrationThirteenToFourteenCreatesEmptyViewTables(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:13]); err != nil {
		t.Fatal(err)
	}
	if version, err := schemaVersion(ctx, db); err != nil || version != 13 {
		t.Fatalf("pre-view schema: version=%d err=%v", version, err)
	}
	tables := []string{
		"saved_view_revisions", "saved_view_projections",
		"view_user_intent_revisions", "view_user_intent_projections",
	}
	for _, table := range tables {
		var name string
		if err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err == nil {
			t.Fatalf("table %s exists before migration 14", table)
		}
	}
	// The task tables are untouched by this migration: a saved view is a new
	// family, not a change to how a task is indexed.
	var taskColumns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('task_query_documents')`).Scan(&taskColumns); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if version, err := store.SchemaVersion(ctx); err != nil || version != latestSchemaVersion(t) {
		t.Fatalf("upgraded schema: version=%d err=%v", version, err)
	}
	for _, table := range tables {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("query %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("migration backfilled %d rows into %s", count, table)
		}
	}
	var upgradedColumns int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('task_query_documents')`).Scan(&upgradedColumns); err != nil {
		t.Fatal(err)
	}
	if upgradedColumns != taskColumns {
		t.Fatalf("migration 14 changed the task query document shape: %d columns became %d", taskColumns, upgradedColumns)
	}
}

// View rows are generation-scoped and disposable, so resetting a generation
// cannot leave a view behind to be inherited by the generation that replaces
// it, and a row can never be written against a generation that does not exist.
func TestSavedViewRowsAreGenerationScopedAndDisposable(t *testing.T) {
	ctx := context.Background()
	f := newViewFixture(t)
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	view := f.view(t, f.owner, "my-work", false)
	record := f.record(t, view, strings.Repeat("1", 64))
	intent := f.intent(t, f.rival, view.ViewCoordinate, strings.Repeat("2", 64))

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, f.generationRecord()); err != nil {
			return err
		}
		if err := tx.PutSavedViewRevision(ctx, record); err != nil {
			return err
		}
		if _, err := tx.ReplaceSavedViewProjection(ctx, record, 0); err != nil {
			return err
		}
		if err := tx.PutViewUserIntentRevision(ctx, intent); err != nil {
			return err
		}
		_, err := tx.ReplaceViewUserIntentProjection(ctx, intent, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A row whose generation does not exist is refused by the foreign key, which
	// is what stops a projection from outliving the evidence it came from.
	orphan := record
	orphan.ProjectionGeneration = "gen-does-not-exist"
	canonicalOrphan, err := indexstore.CanonicalSavedViewRecord(orphan)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutSavedViewRevision(ctx, canonicalOrphan)
	}); err == nil {
		t.Fatal("a view revision was stored against a generation that does not exist")
	}

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.ResetGeneration(ctx, f.repository, f.generation)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		if _, found, err := tx.SavedView(ctx, record.Key, f.generation); err != nil || found {
			t.Fatalf("view survived a generation reset: found=%t err=%v", found, err)
		}
		if _, found, err := tx.SavedViewRevision(ctx, f.repository, f.generation, record.EventID); err != nil || found {
			t.Fatalf("view revision survived a generation reset: found=%t err=%v", found, err)
		}
		if _, found, err := tx.ViewUserIntent(ctx, intent.Key, f.generation); err != nil || found {
			t.Fatalf("intent survived a generation reset: found=%t err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The projection is a compare-and-set row: a writer holding a stale revision is
// refused rather than overwriting a fold it never read.
func TestSavedViewProjectionIsCompareAndSet(t *testing.T) {
	ctx := context.Background()
	f := newViewFixture(t)
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	view := f.view(t, f.owner, "my-work", false)
	record := f.record(t, view, strings.Repeat("1", 64))
	var revision uint64
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, f.generationRecord()); err != nil {
			return err
		}
		var e error
		revision, e = tx.ReplaceSavedViewProjection(ctx, record, 0)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if revision == 0 {
		t.Fatal("a stored projection has no row revision")
	}

	renamed := view
	renamed.Name = "My work (revised)"
	next := f.record(t, renamed, strings.Repeat("1", 64))
	err = store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceSavedViewProjection(ctx, next, revision+7)
		return e
	})
	if err == nil {
		t.Fatal("a stale expected revision overwrote a projection")
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceSavedViewProjection(ctx, next, revision)
		return e
	}); err != nil {
		t.Fatalf("a current expected revision was refused: %v", err)
	}

	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		stored, found, e := tx.SavedView(ctx, record.Key, f.generation)
		if e != nil || !found {
			t.Fatalf("view found=%t err=%v", found, e)
		}
		if stored.View.Name != "My work (revised)" {
			t.Fatalf("stored name = %q", stored.View.Name)
		}
		if stored.RowRevision <= revision {
			t.Fatalf("row revision did not advance: %d", stored.RowRevision)
		}
		// A returned record must not share memory with the row: a caller that
		// mutated a filter tree would corrupt every later read.
		clone := stored.Clone()
		clone.View.Display.Columns[0] = protocol.ViewColumnStatus
		if stored.View.Display.Columns[0] != protocol.ViewColumnTitle {
			t.Fatal("Clone shares its display columns with the record")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Tombstones stay retained and addressable but leave ordinary listings, and a
// row whose canonical form no longer matches its digest is an integrity
// failure rather than a value to be read back and trusted.
func TestSavedViewTombstonesAndCorruptRowsAreHandledHonestly(t *testing.T) {
	ctx := context.Background()
	f := newViewFixture(t)
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	live := f.record(t, f.view(t, f.owner, "live", false), strings.Repeat("1", 64))
	tombstone := f.record(t, f.view(t, f.owner, "retired", true), strings.Repeat("2", 64))
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, f.generationRecord()); err != nil {
			return err
		}
		for _, record := range []indexstore.SavedViewRecord{live, tombstone} {
			if err := tx.PutSavedViewRevision(ctx, record); err != nil {
				return err
			}
			if _, err := tx.ReplaceSavedViewProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		listed, e := tx.ListSavedViews(ctx, f.generation, indexstore.SavedViewQuery{Repository: f.repository})
		if e != nil {
			return e
		}
		if len(listed) != 1 || listed[0].View.ID != "live" {
			t.Fatalf("default listing = %d rows", len(listed))
		}
		all, e := tx.ListSavedViews(ctx, f.generation, indexstore.SavedViewQuery{Repository: f.repository, IncludeDeleted: true})
		if e != nil {
			return e
		}
		if len(all) != 2 {
			t.Fatalf("inclusive listing = %d rows", len(all))
		}
		// Every retained revision is visible to a fold, including the terminal
		// one: a fold that could not see a tombstone would decide its own
		// lineage was missing.
		revisions, e := tx.ListSavedViewRevisions(ctx, f.generation, indexstore.SavedViewQuery{Repository: f.repository})
		if e != nil {
			return e
		}
		if len(revisions) != 2 {
			t.Fatalf("revision listing = %d rows", len(revisions))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.DB().ExecContext(ctx, `UPDATE saved_view_projections SET record_json=replace(CAST(record_json AS TEXT), '"View live"', '"Tampered"') WHERE view_id='live'`); err != nil {
		t.Fatal(err)
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		_, _, e := tx.SavedView(ctx, live.Key, f.generation)
		return e
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("tampered view row read error = %v", err)
	}
}

// Every principal's intent about one view carries the same `d` value, so the
// store has to key them by owner or one favorite would overwrite another.
func TestViewIntentsAreKeyedByOwner(t *testing.T) {
	ctx := context.Background()
	f := newViewFixture(t)
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	view := f.view(t, f.owner, "my-work", false)
	first := f.intent(t, f.owner, view.ViewCoordinate, strings.Repeat("1", 64))
	second := f.intent(t, f.rival, view.ViewCoordinate, strings.Repeat("2", 64))
	if first.Key.IntentID != second.Key.IntentID {
		t.Fatal("the fixture no longer proves two owners share one intent id")
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, f.generationRecord()); err != nil {
			return err
		}
		for _, record := range []indexstore.ViewUserIntentRecord{first, second} {
			if err := tx.PutViewUserIntentRevision(ctx, record); err != nil {
				return err
			}
			if _, err := tx.ReplaceViewUserIntentProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		listed, e := tx.ListViewUserIntents(ctx, f.generation, indexstore.ViewUserIntentQuery{
			Repository: f.repository, ViewCoordinate: view.ViewCoordinate,
		})
		if e != nil {
			return e
		}
		if len(listed) != 2 {
			t.Fatalf("two owners produced %d rows", len(listed))
		}
		favorites, e := tx.ListViewUserIntents(ctx, f.generation, indexstore.ViewUserIntentQuery{
			Repository: f.repository, Owner: f.rival, FavoritesOnly: true,
		})
		if e != nil {
			return e
		}
		if len(favorites) != 1 || favorites[0].Key.Owner != f.rival {
			t.Fatalf("owner-scoped favorites = %d rows", len(favorites))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
