package sqlite

import (
	"context"
	"database/sql"
	"testing"
)

// Migration 0018 is append-only: it creates the two template tables and adds
// one derived column to the intake revisions table. It backfills nothing,
// because a projection is disposable and is re-derived from retained signed
// events -- so the empty default on existing rows is corrected by the next
// rebuild rather than by this migration guessing.
//
// Rollback is therefore a database operation rather than a schema one. There is
// no down-migration: an older binary refuses a newer schema outright
// (TestDiagnosticInspectSchemaReportsTooNewDatabase proves the refusal), so
// rolling back means restoring the pre-upgrade backup or rebuilding an
// old-schema index from the signed events. Dropping these tables in place is
// not supported, and quietly tolerating a newer schema would be far worse: a
// binary that did not know about form conformance would silently report every
// pinned intake request as unvalidated.
func TestMigration0018CreatesTemplateProjectionsWithoutBackfill(t *testing.T) {
	ctx := context.Background()
	path := migratedFixture(t)
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	version, err := store.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != SupportedSchemaVersion() {
		t.Fatalf("schema version = %d, want %d", version, SupportedSchemaVersion())
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, table := range []string{"template_revisions", "template_projections"} {
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("table %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("migration backfilled %d rows into %s", count, table)
		}
	}

	// The intake column exists and is usable as a lookup key, which is what
	// lets a late template release exactly the requests that pinned it instead
	// of forcing a repository-wide rescan.
	var pinned int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM intake_request_revisions WHERE form_template_event_id=?`, "").Scan(&pinned); err != nil {
		t.Fatalf("form_template_event_id column: %v", err)
	}

	// Every landed table survives: nothing in 0018 rewrites or drops earlier
	// state.
	for _, table := range []string{
		"task_projections", "workflow_configuration_projections", "intake_triage_projections",
		"intake_request_revisions", "project_projections", "cycle_projections",
	} {
		var name string
		if err := db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("landed table %s did not survive migration 0018: %v", table, err)
		}
	}
}
