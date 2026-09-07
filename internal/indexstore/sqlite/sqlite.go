// Package sqlite binds the shared SQL index store to SQLite.
//
// It intentionally uses modernc.org/sqlite rather than mattn/go-sqlite3. The
// modernc driver is pure Go, so ordinary tests, race builds, containers, and
// cross-platform binaries do not acquire a C compiler or CGO prerequisite.
// SQLite is a serialized single-writer backend here; WAL permits concurrent
// readers while process-local write transactions use BEGIN IMMEDIATE.
//
// The store behavior itself lives in internal/indexstore/sqlcore, which every
// SQL backend shares. This package contributes only what is genuinely SQLite:
// the DSN and pragmas, the embedded SQLite migration set, and the FTS5 probe.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// SynchronousMode controls SQLite durability at transaction boundaries.
type SynchronousMode string

const (
	SynchronousNormal SynchronousMode = "NORMAL"
	SynchronousFull   SynchronousMode = "FULL"
)

// SearchMode selects FTS5 acceleration or the deterministic lexical fallback.
type SearchMode = sqlcore.SearchMode

const (
	SearchAuto          = sqlcore.SearchAuto
	SearchRequireFTS5   = sqlcore.SearchRequireFTS5
	SearchForceFallback = sqlcore.SearchForceFallback
)

// Store is a WAL-backed, serialized-writer index store.
type Store = sqlcore.Store

// Features reports concrete SQLite capabilities without widening the
// backend-neutral indexstore.Store interface.
type Features = sqlcore.Features

// Options configures SQLite connection and search behavior.
type Options struct {
	BusyTimeout        time.Duration
	Synchronous        SynchronousMode
	MaxOpenConnections int
	SearchMode         SearchMode
}

var memoryDatabaseSequence atomic.Uint64

// dialect is SQLite's answer to the sqlcore.Dialect contract. The SQL corpus is
// already written in SQLite's idiom, so almost every answer is the identity.
type dialect struct{}

func (dialect) Name() string                { return "sqlite" }
func (dialect) BindMarker(int) string       { return "?" }
func (dialect) BeginWriteStatement() string { return "BEGIN IMMEDIATE" }

// SchemaMigrationsDDL is SQLite's migration ledger. INTEGER PRIMARY KEY is
// deliberate: it aliases the rowid, which is the shape SQLite wants here.
// RewriteSQL is the identity: the shared corpus is already SQLite's idiom.
func (dialect) RewriteSQL(query string) string { return query }

func (dialect) SchemaMigrationsDDL() string {
	return `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_ns INTEGER NOT NULL
	)`
}
func (dialect) CoerceArg(value any) (any, bool) { return value, false }

// CheckMigrationIntegrity runs SQLite's foreign-key check.
func (dialect) CheckMigrationIntegrity(ctx context.Context, q sqlcore.Queryer) error {
	rows, err := q.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	if rows.Next() {
		var table string
		var rowID any
		var parent string
		var foreignKey int
		_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
		rows.Close()
		return fmt.Errorf("%w: foreign-key violation in %s", indexstore.ErrIntegrityViolation, table)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	return rows.Close()
}

// CheckPhysicalIntegrity runs SQLite's foreign-key and page-level checks.
func (d dialect) CheckPhysicalIntegrity(ctx context.Context, q sqlcore.Queryer) error {
	if err := d.CheckMigrationIntegrity(ctx, q); err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			return err
		}
		if !strings.EqualFold(result, "ok") {
			rows.Close()
			return fmt.Errorf("%w: sqlite integrity_check: %s", indexstore.ErrIntegrityViolation, result)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	return rows.Close()
}

// EnsureSearchIndex probes for FTS5 and creates the task search table when the
// build supports it, falling back to the deterministic lexical path otherwise.
func (dialect) EnsureSearchIndex(ctx context.Context, q sqlcore.Queryer, mode SearchMode) (bool, string, error) {
	var compiled int
	if err := q.QueryRowContext(ctx, `SELECT sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&compiled); err != nil {
		return false, "", err
	}
	if mode == SearchForceFallback {
		return false, fmt.Sprintf("forced fallback; compileoption=%d", compiled), nil
	}
	probeStatements := []string{
		`CREATE VIRTUAL TABLE temp.nostrig_fts5_probe USING fts5(body)`,
		`INSERT INTO temp.nostrig_fts5_probe(body) VALUES ('probe')`,
	}
	for _, statement := range probeStatements {
		if _, err := q.ExecContext(ctx, statement); err != nil {
			message := strings.ToLower(err.Error())
			if strings.Contains(message, "no such module") && strings.Contains(message, "fts5") {
				if mode == SearchRequireFTS5 {
					return false, "", fmt.Errorf("%w: FTS5 probe failed: %v", indexstore.ErrSearchUnavailable, err)
				}
				return false, fmt.Sprintf("module unavailable; compileoption=%d", compiled), nil
			}
			return false, "", err
		}
	}
	var matched int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM temp.nostrig_fts5_probe WHERE body MATCH 'probe'`).Scan(&matched); err != nil {
		return false, "", err
	}
	if _, err := q.ExecContext(ctx, `DROP TABLE temp.nostrig_fts5_probe`); err != nil {
		return false, "", err
	}
	if matched != 1 {
		return false, "", fmt.Errorf("%w: FTS5 probe returned %d matches", indexstore.ErrSearchUnavailable, matched)
	}
	if _, err := q.ExecContext(ctx, `CREATE VIRTUAL TABLE task_search_fts USING fts5(
		repository UNINDEXED, generation_id UNINDEXED, task_id UNINDEXED, hashed_tokens,
		tokenize='unicode61'
	)`); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("probe passed; compileoption=%d", compiled), nil
}

// SearchCandidatePredicate narrows candidates with FTS5's MATCH.
//
// The stored column holds sha256 hex token hashes separated by spaces, and the
// unicode61 tokenizer splits exactly on that space, so each hash is one FTS5
// token and an AND conjunction of them is an exact all-terms-present test.
//
// FTS5's own bm25() rank is deliberately never asked for. Ranking is
// internal/search.Score, computed in Go over the canonical document, so the
// accelerated and the fallback paths return not merely the same rows but the
// same order.
func (dialect) SearchCandidatePredicate(termHashes []string) (string, []any) {
	return `hashed_tokens MATCH ?`, []any{strings.Join(termHashes, " AND ")}
}

var _ sqlcore.Dialect = dialect{}

// compiledMigrations returns the embedded SQLite migration set.
func compiledMigrations() ([]sqlcore.Migration, error) {
	return sqlcore.CompileMigrations(migrationFiles, "migrations")
}

// Open opens, configures, and forward-migrates a SQLite index database.
func Open(ctx context.Context, path string, options Options) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("sqlite path is required")
	}
	options, err := normalizeOptions(options)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dataSourceName(path, options))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(options.MaxOpenConnections)
	db.SetMaxIdleConns(options.MaxOpenConnections)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode=WAL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("enable sqlite WAL: %w", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA synchronous=`+string(options.Synchronous)); err != nil {
		db.Close()
		return nil, fmt.Errorf("set sqlite synchronous mode: %w", err)
	}
	migrations, err := compiledMigrations()
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := sqlcore.ApplyMigrations(ctx, db, dialect{}, migrations, options.SearchMode); err != nil {
		db.Close()
		return nil, err
	}
	ftsAvailable, err := sqlcore.ReadSearchFeature(ctx, sqlcore.Wrap(db, dialect{}))
	if err != nil {
		db.Close()
		return nil, err
	}
	if options.SearchMode == SearchRequireFTS5 && !ftsAvailable {
		db.Close()
		return nil, fmt.Errorf("%w: FTS5 is required but the migrated index uses fallback search", indexstore.ErrSearchUnavailable)
	}
	store := sqlcore.New(db, dialect{}, ftsAvailable, options.SearchMode != SearchForceFallback)
	if err := verifyForeignKeys(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

// OpenReadOnly opens an existing migrated index without applying migrations or
// changing journal settings. All connections are placed in SQLite query-only
// mode so CLI inspection cannot mutate index state.
func OpenReadOnly(ctx context.Context, path string, options Options) (*Store, error) {
	if strings.TrimSpace(path) == "" || path == ":memory:" {
		return nil, fmt.Errorf("existing sqlite path is required for read-only access")
	}
	if options.BusyTimeout <= 0 {
		options.BusyTimeout = 5 * time.Second
	}
	if options.MaxOpenConnections <= 0 {
		options.MaxOpenConnections = 8
	}
	if err := sqlcore.ValidateSearchMode(options.SearchMode); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", readOnlyDataSourceName(path, options))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(options.MaxOpenConnections)
	db.SetMaxIdleConns(options.MaxOpenConnections)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open read-only sqlite database: %w", err)
	}
	migrations, err := compiledMigrations()
	if err != nil {
		db.Close()
		return nil, err
	}
	version, err := sqlcore.SchemaVersionOf(ctx, sqlcore.Wrap(db, dialect{}))
	if err != nil {
		db.Close()
		return nil, err
	}
	if version < len(migrations) {
		db.Close()
		return nil, fmt.Errorf("%w: found version %d, need %d", indexstore.ErrSchemaMigrationRequired, version, len(migrations))
	}
	if version > len(migrations) {
		db.Close()
		return nil, &indexstore.SchemaVersionError{Found: version, Supported: len(migrations)}
	}
	ftsAvailable, err := sqlcore.ReadSearchFeature(ctx, sqlcore.Wrap(db, dialect{}))
	if err != nil {
		db.Close()
		return nil, err
	}
	if options.SearchMode == SearchRequireFTS5 && !ftsAvailable {
		db.Close()
		return nil, fmt.Errorf("%w: FTS5 is required but the index uses fallback search", indexstore.ErrSearchUnavailable)
	}
	store := sqlcore.New(db, dialect{}, ftsAvailable, options.SearchMode != SearchForceFallback)
	if err := verifyForeignKeys(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func normalizeOptions(options Options) (Options, error) {
	if options.BusyTimeout <= 0 {
		options.BusyTimeout = 5 * time.Second
	}
	if options.Synchronous == "" {
		options.Synchronous = SynchronousNormal
	}
	if options.Synchronous != SynchronousNormal && options.Synchronous != SynchronousFull {
		return options, fmt.Errorf("unsupported sqlite synchronous mode %q", options.Synchronous)
	}
	if options.MaxOpenConnections <= 0 {
		options.MaxOpenConnections = 8
	}
	if err := sqlcore.ValidateSearchMode(options.SearchMode); err != nil {
		return options, err
	}
	return options, nil
}

func verifyForeignKeys(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var enabled int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil {
		return err
	}
	if enabled != 1 {
		return fmt.Errorf("%w: PRAGMA foreign_keys is disabled", indexstore.ErrIntegrityViolation)
	}
	return nil
}

// fileDataSourceBase normalizes a filesystem path into a SQLite file: URI.
func fileDataSourceBase(path string) string {
	if strings.HasPrefix(path, "file:") {
		return path
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String()
}

func dataSourceName(path string, options Options) string {
	var base string
	if path == ":memory:" {
		base = fmt.Sprintf("file:nostrig-index-%d?mode=memory&cache=shared", memoryDatabaseSequence.Add(1))
	} else {
		base = fileDataSourceBase(path)
	}
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	busyMillis := options.BusyTimeout.Milliseconds()
	if busyMillis <= 0 {
		busyMillis = 5000
	}
	return fmt.Sprintf("%s%s_pragma=foreign_keys%%281%%29&_pragma=busy_timeout%%28%d%%29&_pragma=synchronous%%28%s%%29", base, separator, busyMillis, options.Synchronous)
}
