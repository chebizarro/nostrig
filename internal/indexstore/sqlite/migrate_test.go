package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestFreshMigrationToVersionTwo(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	version, err := store.SchemaVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("schema version = %d, want 2", version)
	}
}

func TestMigrationVersionOneToTwo(t *testing.T) {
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
	if version, err := store.SchemaVersion(ctx); err != nil || version != 2 {
		t.Fatalf("upgraded schema: version=%d err=%v", version, err)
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
