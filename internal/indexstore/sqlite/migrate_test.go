package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestFreshMigrationToVersionThree(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	version, err := store.SchemaVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("schema version = %d, want 3", version)
	}
}

func TestMigrationVersionOneToThree(t *testing.T) {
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
	if version, err := store.SchemaVersion(ctx); err != nil || version != 3 {
		t.Fatalf("upgraded schema: version=%d err=%v", version, err)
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
		if record.CommentsDigest != emptyDigest || record.CommentRevisionsDigest != emptyDigest || record.ProjectionRevision == "old-revision" || record.RowRevision != 7 {
			return fmt.Errorf("backfilled projection = %#v", record)
		}
		return nil
	}); err != nil {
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
