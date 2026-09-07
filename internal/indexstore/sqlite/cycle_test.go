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

// Migration 13 creates the cycle tables empty. It is a disposable projection, so
// it performs no backfill: an existing index gains cycle state by rebuilding,
// not by translation, and a workspace that migrated without rebuilding must be
// able to tell those apart.
func TestMigrationTwelveToThirteenCreatesEmptyCycleTables(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	// Everything up to but not including the cycle migration. The bound is the
	// cycle migration's own version rather than "the last one", so a later
	// family's migration does not silently turn this into a test of itself.
	if err := applyMigrations(ctx, db, migrations[:12]); err != nil {
		t.Fatal(err)
	}
	if version, err := schemaVersion(ctx, db); err != nil || version != 12 {
		t.Fatalf("pre-cycle schema: version=%d err=%v", version, err)
	}
	// The tables must not exist yet; otherwise this test would prove nothing
	// about the migration that creates them.
	for _, table := range []string{"cycle_revisions", "cycle_projections"} {
		var name string
		err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
		if err == nil {
			t.Fatalf("table %s exists before migration 13", table)
		}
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
	for _, table := range []string{"cycle_revisions", "cycle_projections"} {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("query %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("migration backfilled %d rows into %s", count, table)
		}
	}
}

// Cycle rows are generation-scoped and disposable, so resetting a generation
// cannot leave a cycle behind to be inherited by the generation that replaces
// it, and a row can never be written against a generation that does not exist.
func TestCycleRowsAreGenerationScopedAndDisposable(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(owner, repository, "c-01")
	if err != nil {
		t.Fatal(err)
	}
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	const generation = "gen-1"
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: generation, EventID: strings.Repeat("1", 64),
		Author: owner, CreatedAt: 1_700_000_000,
		Cycle: protocol.CycleV1{
			Schema: protocol.SchemaCycleV1, Repository: repository, ID: "c-01",
			CycleCoordinate: coordinate, Action: protocol.CycleActionCreate, Creator: owner,
			Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
			Sequence: 1, Name: "Cycle 1", TimeZone: "UTC",
			StartDate: "2026-01-05", EndDate: "2026-01-19", CooldownDays: 0,
			RolloverPolicy: protocol.CycleRolloverNone, AutoAssignment: protocol.CycleAutoAssignmentDisabled,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		if err := tx.PutCycleRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceCycleProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A row whose generation does not exist is refused by the foreign key, which
	// is what stops a projection from outliving the evidence it was derived from.
	orphan := record
	orphan.ProjectionGeneration = "gen-does-not-exist"
	canonicalOrphan, err := indexstore.CanonicalCycleRecord(orphan)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCycleRevision(ctx, canonicalOrphan)
	})
	if err == nil {
		t.Fatal("a cycle revision was stored against a generation that does not exist")
	}

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.ResetGeneration(ctx, repository, generation)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		if _, found, err := tx.Cycle(ctx, key, generation); err != nil || found {
			t.Fatalf("cycle survived a generation reset: found=%t err=%v", found, err)
		}
		if _, found, err := tx.CycleRevision(ctx, repository, generation, record.EventID); err != nil || found {
			t.Fatalf("cycle revision survived a generation reset: found=%t err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A stored row whose canonical form no longer matches its digest is an
// integrity failure, not a value to be read back and trusted.
func TestCorruptCycleRowIsRefusedOnRead(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(owner, repository, "c-01")
	if err != nil {
		t.Fatal(err)
	}
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	const generation = "gen-1"
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: generation, EventID: strings.Repeat("1", 64),
		Author: owner, CreatedAt: 1_700_000_000,
		Cycle: protocol.CycleV1{
			Schema: protocol.SchemaCycleV1, Repository: repository, ID: "c-01",
			CycleCoordinate: coordinate, Action: protocol.CycleActionCreate, Creator: owner,
			Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
			Sequence: 1, Name: "Cycle 1", TimeZone: "UTC",
			StartDate: "2026-01-05", EndDate: "2026-01-19",
			RolloverPolicy: protocol.CycleRolloverNone, AutoAssignment: protocol.CycleAutoAssignmentDisabled,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		_, err := tx.ReplaceCycleProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Rewrite the stored payload behind the store's back, leaving the digest
	// describing bytes that are no longer there.
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE cycle_projections SET record_json=replace(CAST(record_json AS TEXT),'"Cycle 1"','"Cycle 9"')`); err != nil {
		t.Fatal(err)
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		_, _, viewErr := tx.Cycle(ctx, key, generation)
		return viewErr
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("corrupt cycle row error = %v, want ErrIntegrityViolation", err)
	}
}

// Every generation-scoped table must be cleared by a generation reset, either
// directly or by cascading from a table that is. A table that survives lets the
// generation replacing it silently inherit rows it never re-derived -- which is
// indistinguishable, afterwards, from rows it did.
//
// This is a rule rather than a review note because the list is hand-kept: the
// project family added four such tables and none of them reached it.
//
// Cascading from repository_generations does not count. A reset keeps the
// generation row and clears only what hangs off it, so that foreign key fires on
// deletion of a whole generation and never on a reset.
func TestEveryGenerationScopedTableIsReset(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cleared := map[string]bool{}
	for _, table := range generationScopedProjectionTables() {
		cleared[table] = true
	}
	// The search index is cleared by the same reset, guarded by FTS5 support.
	cleared["task_search_fts"] = true

	tables := sqliteTableNames(t, store)
	parents := map[string][]string{}
	for _, table := range tables {
		parents[table] = sqliteParentTables(t, store, table)
	}

	var covered func(string, map[string]bool) bool
	covered = func(table string, seen map[string]bool) bool {
		if cleared[table] {
			return true
		}
		if seen[table] {
			return false
		}
		seen[table] = true
		for _, parent := range parents[table] {
			if parent == "repository_generations" || parent == table {
				continue
			}
			if covered(parent, seen) {
				return true
			}
		}
		return false
	}

	// These carry a generation column but are not disposable projections: they
	// are the generation ledger itself, the durable evidence a rebuild replays
	// from, or reservations that deliberately outlive a generation.
	exempt := map[string]bool{
		"repository_generations": true, "active_generations": true,
		"valid_events": true, "raw_events": true, "display_aliases": true,
	}
	for _, table := range tables {
		if exempt[table] {
			continue
		}
		var count int
		if err := store.DB().QueryRowContext(ctx,
			`SELECT count(*) FROM pragma_table_info(?) WHERE name IN ('generation_id','staging_generation')`, table).Scan(&count); err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if count == 0 {
			continue
		}
		if !covered(table, map[string]bool{}) {
			t.Errorf("table %s is generation-scoped but no generation reset clears it, directly or by cascade", table)
		}
	}
}

func sqliteTableNames(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.DB().QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type IN ('table') AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func sqliteParentTables(t *testing.T, store *Store, table string) []string {
	t.Helper()
	rows, err := store.DB().QueryContext(context.Background(),
		`SELECT DISTINCT "table" FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		t.Fatalf("foreign keys of %s: %v", table, err)
	}
	defer rows.Close()
	var parents []string
	for rows.Next() {
		var parent string
		if err := rows.Scan(&parent); err != nil {
			t.Fatal(err)
		}
		parents = append(parents, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return parents
}
