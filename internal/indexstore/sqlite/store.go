package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// SynchronousMode controls SQLite durability at transaction boundaries.
type SynchronousMode string

const (
	SynchronousNormal SynchronousMode = "NORMAL"
	SynchronousFull   SynchronousMode = "FULL"
)

// SearchMode selects FTS5 acceleration or the deterministic lexical fallback.
type SearchMode string

const (
	SearchAuto          SearchMode = ""
	SearchRequireFTS5   SearchMode = "require_fts5"
	SearchForceFallback SearchMode = "force_fallback"
)

// Options configures SQLite connection and search behavior.
type Options struct {
	BusyTimeout        time.Duration
	Synchronous        SynchronousMode
	MaxOpenConnections int
	SearchMode         SearchMode
}

// Store is a WAL-backed, serialized-writer index store.
type Store struct {
	db           *sql.DB
	writerMu     sync.Mutex
	ftsAvailable bool
	useFTS       bool
}

// Features reports concrete SQLite capabilities without widening the backend-
// neutral indexstore.Store interface.
type Features struct {
	FTS5Available bool `json:"fts5_available"`
	FTS5Enabled   bool `json:"fts5_enabled"`
}

var memoryDatabaseSequence atomic.Uint64

// Open opens, configures, and forward-migrates a SQLite index database.
func Open(ctx context.Context, path string, options Options) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("sqlite path is required")
	}
	if options.BusyTimeout <= 0 {
		options.BusyTimeout = 5 * time.Second
	}
	if options.Synchronous == "" {
		options.Synchronous = SynchronousNormal
	}
	if options.Synchronous != SynchronousNormal && options.Synchronous != SynchronousFull {
		return nil, fmt.Errorf("unsupported sqlite synchronous mode %q", options.Synchronous)
	}
	if options.MaxOpenConnections <= 0 {
		options.MaxOpenConnections = 8
	}
	if err := validateSearchMode(options.SearchMode); err != nil {
		return nil, err
	}

	dsn := dataSourceName(path, options)
	db, err := sql.Open("sqlite", dsn)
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
	if err := applyMigrations(ctx, db, migrations, options.SearchMode); err != nil {
		db.Close()
		return nil, err
	}
	ftsAvailable, err := readFTSFeature(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	if options.SearchMode == SearchRequireFTS5 && !ftsAvailable {
		db.Close()
		return nil, fmt.Errorf("%w: FTS5 is required but the migrated index uses fallback search", indexstore.ErrSearchUnavailable)
	}
	store := &Store{db: db, ftsAvailable: ftsAvailable, useFTS: ftsAvailable && options.SearchMode != SearchForceFallback}
	if err := store.verifyForeignKeys(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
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

func (s *Store) verifyForeignKeys(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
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
	if err := validateSearchMode(options.SearchMode); err != nil {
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
	version, err := schemaVersion(ctx, db)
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
	ftsAvailable, err := readFTSFeature(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	if options.SearchMode == SearchRequireFTS5 && !ftsAvailable {
		db.Close()
		return nil, fmt.Errorf("%w: FTS5 is required but the index uses fallback search", indexstore.ErrSearchUnavailable)
	}
	store := &Store{db: db, ftsAvailable: ftsAvailable, useFTS: ftsAvailable && options.SearchMode != SearchForceFallback}
	if err := store.verifyForeignKeys(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func validateSearchMode(mode SearchMode) error {
	switch mode {
	case SearchAuto, SearchRequireFTS5, SearchForceFallback:
		return nil
	default:
		return fmt.Errorf("unsupported sqlite search mode %q", mode)
	}
}

func readFTSFeature(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	var enabled bool
	if err := q.QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("read FTS5 index feature: %w", err)
	}
	return enabled, nil
}

// Close closes all SQLite connections.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SchemaVersion returns the highest applied embedded migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return schemaVersion(ctx, s.db)
}

// Features returns the stored FTS5 decision and whether this handle selected
// the FTS-backed query path.
func (s *Store) Features() Features {
	if s == nil {
		return Features{}
	}
	return Features{FTS5Available: s.ftsAvailable, FTS5Enabled: s.useFTS}
}

// View runs fn in a consistent read transaction.
func (s *Store) View(ctx context.Context, fn func(indexstore.ReadTx) error) error {
	if fn == nil {
		return fmt.Errorf("read transaction callback is required")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return mapSQLError(err)
	}
	defer tx.Rollback()
	if err := fn(&readTx{q: tx, useFTS: s.useFTS}); err != nil {
		return err
	}
	return mapSQLError(tx.Commit())
}

// Write serializes writers and runs fn inside BEGIN IMMEDIATE.
func (s *Store) Write(ctx context.Context, fn func(indexstore.WriteTx) error) (err error) {
	if fn == nil {
		return fmt.Errorf("write transaction callback is required")
	}
	s.writerMu.Lock()
	defer s.writerMu.Unlock()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return mapSQLError(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return mapSQLError(err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err = fn(&writeTx{q: conn, ftsAvailable: s.ftsAvailable}); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return mapSQLError(err)
	}
	committed = true
	return nil
}

type queryer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type readTx struct {
	q      queryer
	useFTS bool
}
type writeTx struct {
	q            queryer
	ftsAvailable bool
}

var _ indexstore.Store = (*Store)(nil)
var _ indexstore.ReadTx = (*readTx)(nil)
var _ indexstore.WriteTx = (*writeTx)(nil)

func mapSQLError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "constraint failed") || strings.Contains(message, "foreign key constraint") ||
		strings.Contains(message, "unique constraint") || strings.Contains(message, "check constraint") {
		return fmt.Errorf("%w: %v", indexstore.ErrIntegrityViolation, err)
	}
	return err
}
