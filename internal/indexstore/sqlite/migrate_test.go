package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestFreshMigrationToVersionFive(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	version, err := store.SchemaVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != 5 {
		t.Fatalf("schema version = %d, want 5", version)
	}
}

func TestMigrationVersionOneToFive(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:1]); err != nil {
		t.Fatal(err)
	}
	if version, err := schemaVersion(ctx, db); err != nil || version != 1 {
		t.Fatalf("v1 schema: version=%d err=%v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if version, err := store.SchemaVersion(ctx); err != nil || version != 5 {
		t.Fatalf("upgraded schema: version=%d err=%v", version, err)
	}
}

func TestMigrationVersionThreeToFivePreservesPopulatedStreams(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:3]); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO valid_events(event_id,kind,pubkey,created_at,repository,raw,raw_digest,encoding,input_sequence,first_seen_ns,record_json) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, strings.Repeat("a", 64), 1900, strings.Repeat("b", 64), 1, "repo", []byte("{}"), digest, "canonical_nostr_json", 1, 1, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_relay_observations VALUES (?,?,?,?,?,?,?,?,?)`, strings.Repeat("a", 64), "wss://relay", digest, "operations", "filter", "scan", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO rejected_inputs(raw_digest,raw,raw_length,truncated,reject_stage,reason,encoding,first_seen_ns,record_json) VALUES (?,?,?,0,'raw_bounds','raw_too_large','canonical_nostr_json',1,?)`, strings.Repeat("e", 64), []byte("x"), 1, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO rejected_relay_observations VALUES (?,?,?,?,?,?,?,?)`, strings.Repeat("e", 64), "wss://relay", "operations", "filter", "scan", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO relay_cursors VALUES ('repo','wss://relay','operations','filter',1,'[]','scan',0,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coverage VALUES ('repo','wss://relay','operations','filter','complete','complete','','scan',0,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coverage_gaps VALUES ('gap','repo','wss://relay','operations','filter','page_limit','{}','scan',1,NULL,'{}')`); err != nil {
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
	for _, table := range []string{"event_relay_observations", "rejected_relay_observations", "relay_cursors", "coverage", "coverage_gaps"} {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s count=%d err=%v", table, count, err)
		}
	}
	var violations int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign-key violations=%d err=%v", violations, err)
	}
}

func TestMigrationVersionTwoBackfillsPopulatedTaskProjection(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:2]); err != nil {
		t.Fatal(err)
	}
	generation := indexstore.GenerationRecord{Repository: "repo", GenerationID: "v2", Status: indexstore.GenerationActive, Mode: indexstore.RebuildFullHistory}
	generationJSON, _ := json.Marshal(generation)
	if _, err := db.ExecContext(ctx, `INSERT INTO repository_generations(
		repository,generation_id,status,rebuild_mode,input_set_digest,started_at_ns,failure_reason,record_json
	) VALUES ('repo','v2','active','full_history','input',1,'',?)`, generationJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO active_generations(repository,generation_id) VALUES ('repo','v2')`); err != nil {
		t.Fatal(err)
	}
	oldRecord := map[string]any{
		"key":                   map[string]any{"repository": "repo", "task_id": "task-1"},
		"projection_generation": "v2", "checkpoint_json": map[string]any{"task": "preserved"},
		"snapshot_digest": "old-snapshot", "replay_basis_json": map[string]any{"version": "v1"},
		"replay_basis_digest": "old-basis", "frontier": []any{}, "frontier_digest": "old-frontier",
		"conflicts": []any{}, "conflicts_digest": "old-conflicts", "dependencies": []any{},
		"dependencies_digest": "old-dependencies", "pending": []any{}, "pending_digest": "old-pending",
		"pending_count": 0, "materializer_completeness": "complete", "missing_seed_provenance": false,
		"protocol_version": "v3", "materializer_version": "m1", "projection_revision": "old-revision", "row_revision": 7,
	}
	oldJSON, _ := json.Marshal(oldRecord)
	if _, err := db.ExecContext(ctx, `INSERT INTO task_projections(
		repository,generation_id,task_id,checkpoint_json,snapshot_digest,replay_basis_json,replay_basis_digest,
		frontier_digest,conflicts_digest,dependencies_digest,pending_digest,pending_count,state_completeness,
		missing_seed_provenance,protocol_version,materializer_version,projection_revision,row_revision,record_json
	) VALUES ('repo','v2','task-1',?, 'old-snapshot', ?, 'old-basis','old-frontier','old-conflicts',
		'old-dependencies','old-pending',0,'complete',0,'v3','m1','old-revision',7,?)`,
		[]byte(`{"task":"preserved"}`), []byte(`{"version":"v1"}`), oldJSON); err != nil {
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
	var backfilledQueryDigest string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, "repo")
		if err != nil || !found || active != "v2" {
			return fmt.Errorf("active generation: %q found=%v err=%w", active, found, err)
		}
		record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}, "v2")
		if err != nil || !found {
			return fmt.Errorf("task: found=%v err=%w", found, err)
		}
		emptyDigest := indexstore.DigestBytes([]byte("[]"))
		if record.CommentsDigest != emptyDigest || record.CommentRevisionsDigest != emptyDigest || record.QueryDigest == "" || record.ProjectionRevision == "old-revision" || record.RowRevision != 7 {
			return fmt.Errorf("backfilled projection = %#v", record)
		}
		backfilledQueryDigest = record.QueryDigest
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var searchDigest string
	var searchRows, labelRows int
	if err := store.db.QueryRowContext(ctx, `SELECT query_digest FROM task_search_documents WHERE repository='repo' AND generation_id='v2' AND task_id='task-1'`).Scan(&searchDigest); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_search_documents WHERE repository='repo' AND generation_id='v2'`).Scan(&searchRows); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_projection_labels WHERE repository='repo' AND generation_id='v2'`).Scan(&labelRows); err != nil {
		t.Fatal(err)
	}
	if searchDigest != backfilledQueryDigest || searchRows != 1 || labelRows != 0 {
		t.Fatalf("query backfill digest=%q/%q search_rows=%d label_rows=%d", searchDigest, backfilledQueryDigest, searchRows, labelRows)
	}
	if err := store.CheckIntegrity(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFailedMigrationRollsBackDDLAndMetadata(t *testing.T) {
	ctx := context.Background()
	db := openRawDatabase(t, t.TempDir()+"/index.db")
	defer db.Close()
	body := `CREATE TABLE rollback_probe(id INTEGER PRIMARY KEY); THIS IS NOT SQL;`
	digest := sha256.Sum256([]byte(body))
	err := applyMigrations(ctx, db, []migration{{
		version: 1, name: "0001_failure.sql", checksum: hex.EncodeToString(digest[:]), sql: body,
	}})
	if err == nil {
		t.Fatal("expected migration failure")
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='rollback_probe'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed migration left DDL visible")
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=1`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed migration left metadata visible")
	}
}

func TestOpenReadOnlyRequiresCurrentSchema(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:4]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = OpenReadOnly(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaMigrationRequired) {
		t.Fatalf("read-only open error=%v, want migration required", err)
	}
}

func TestNewerSchemaRejected(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (999, 'future', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaTooNew) {
		t.Fatalf("open error = %v, want ErrSchemaTooNew", err)
	}
}

func TestAppliedMigrationChecksumMismatchRejected(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE schema_migrations SET checksum='modified' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaChecksumMismatch) {
		t.Fatalf("open error = %v, want ErrSchemaChecksumMismatch", err)
	}
}

func TestForeignKeysEnabledOnPooledConnections(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{MaxOpenConnections: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	connections := make([]*sql.Conn, 0, 4)
	for range 4 {
		conn, err := store.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, conn)
		var enabled int
		if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil {
			t.Fatal(err)
		}
		if enabled != 1 {
			t.Fatal("foreign keys disabled on pooled connection")
		}
	}
	for _, conn := range connections {
		conn.Close()
	}
}

func openRawDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	options := Options{BusyTimeout: 5_000_000_000, Synchronous: SynchronousFull, MaxOpenConnections: 1}
	db, err := sql.Open("sqlite", dataSourceName(path, options))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}
