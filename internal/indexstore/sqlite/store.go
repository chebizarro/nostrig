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

// Options configures SQLite connection behavior.
type Options struct {
	BusyTimeout        time.Duration
	Synchronous        SynchronousMode
	MaxOpenConnections int
}

// Store is a WAL-backed, serialized-writer index store.
type Store struct {
	db       *sql.DB
	writerMu sync.Mutex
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
	if err := applyMigrations(ctx, db, migrations); err != nil {
		db.Close()
		return nil, err
	}
	store := &Store{db: db}
	if err := store.verifyForeignKeys(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func dataSourceName(path string, options Options) string {
	var base string
	if path == ":memory:" {
		base = fmt.Sprintf("file:nostrig-index-%d?mode=memory&cache=shared", memoryDatabaseSequence.Add(1))
	} else if strings.HasPrefix(path, "file:") {
		base = path
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			absolute = path
		}
		base = (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String()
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
	var base string
	if strings.HasPrefix(path, "file:") {
		base = path
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			absolute = path
		}
		base = (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String()
	}
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	dsn := fmt.Sprintf("%s%smode=ro&_pragma=foreign_keys%%281%%29&_pragma=query_only%%281%%29&_pragma=busy_timeout%%28%d%%29",
		base, separator, options.BusyTimeout.Milliseconds())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(options.MaxOpenConnections)
	db.SetMaxIdleConns(options.MaxOpenConnections)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open read-only sqlite database: %w", err)
	}
	store := &Store{db: db}
	if err := store.verifyForeignKeys(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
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
	if err := fn(&readTx{q: tx}); err != nil {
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
	if err = fn(&writeTx{q: conn}); err != nil {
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

type readTx struct{ q queryer }
type writeTx struct{ q queryer }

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
