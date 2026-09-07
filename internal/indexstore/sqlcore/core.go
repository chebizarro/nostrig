package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Dialect is the complete list of things a SQL backend is allowed to change.
//
// The list is short on purpose. Every statement in this package is written in
// SQLite's idiom and translated on the way out, so a backend that needs
// something not expressible here is a backend this package does not support
// yet -- which is a visible compile-time fact rather than a silent behavioral
// difference discovered in production.
type Dialect interface {
	// Name identifies the backend in errors and diagnostics.
	Name() string
	// BindMarker renders the ordinal placeholder for argument n (1-based).
	// SQLite answers "?" for every n; PostgreSQL answers "$n".
	BindMarker(n int) string
	// BeginWriteStatement is the statement that opens a serialized write
	// transaction.
	BeginWriteStatement() string
	// RewriteSQL adapts the handful of scalar spellings that genuinely differ
	// between engines, after placeholders have been substituted. SQLite answers
	// with the statement unchanged, because the corpus is written in its idiom.
	RewriteSQL(string) string
	// SchemaMigrationsDDL creates the migration ledger.
	//
	// It is the one table the runner creates itself rather than reading from a
	// migration file, so it is the one piece of DDL that cannot be written in
	// the backend's own migration dialect and has to be asked for.
	SchemaMigrationsDDL() string
	// CoerceArg adapts one bound Go value to the driver's type system and
	// reports whether it changed anything. It returns a changed flag rather
	// than leaving the caller to compare, because bound values include
	// uncomparable types such as []byte.
	CoerceArg(any) (any, bool)
	// CheckMigrationIntegrity runs whatever structural check the engine offers
	// after each migration step, or nothing when it offers none.
	CheckMigrationIntegrity(context.Context, Queryer) error
	// CheckPhysicalIntegrity runs the engine's whole-database structural check,
	// or nothing when it offers none.
	CheckPhysicalIntegrity(context.Context, Queryer) error
	// EnsureSearchIndex creates whatever full-text structure the engine can
	// offer and reports whether the accelerated path is available, plus a
	// human-readable detail recorded in index_features.
	//
	// A backend with no full-text engine answers (false, reason, nil) and the
	// store serves the deterministic lexical fallback, which is pure SQL over
	// the shared schema and therefore always available.
	EnsureSearchIndex(context.Context, Queryer, SearchMode) (bool, string, error)
	// SearchCandidatePredicate renders the accelerated candidate filter over
	// task_search_fts for a set of already-hashed query terms, as a SQL fragment
	// in this package's `?` idiom plus the values to bind.
	//
	// The fragment must select exactly the rows whose hashed_tokens contain
	// EVERY given hash, and nothing else. "Nothing else" is not a nicety: a
	// candidate that does not carry every literal term is treated by
	// SearchTasks as an integrity violation and fails the query, because an
	// accelerator that quietly widened the result set would make the accelerated
	// and fallback paths disagree.
	//
	// It renders a FILTER and never an ordering. Ranking, snippets, and
	// tie-breaking are computed in Go over the canonical search document by
	// internal/search, identically on every backend, and no engine's own
	// relevance score is ever consulted. That is what makes search results
	// byte-identical across backends rather than approximately similar.
	SearchCandidatePredicate(termHashes []string) (string, []any)
}

// placeholderPattern matches the `?` bind markers this package's SQL uses.
//
// A plain byte scan is safe here because the SQL corpus contains no literal
// `?` inside a string literal; TestNoLiteralQuestionMarksInSQL guards that.
var placeholderPattern = regexp.MustCompile(`\?`)

// translate rewrites one statement from the canonical SQLite idiom into the
// dialect's own. It is the only place SQL text differs between backends.
func translate(d Dialect, query string) string {
	if d.BindMarker(1) != "?" {
		index := 0
		query = placeholderPattern.ReplaceAllStringFunc(query, func(string) string {
			index++
			return d.BindMarker(index)
		})
	}
	return d.RewriteSQL(query)
}

// coerceArgs adapts bound values for the dialect.
//
// The 0/1 flag columns are INTEGER in both schemas -- the PostgreSQL mirror
// keeps SQLite's storage types so one SQL corpus serves both -- but Go binds
// some of them as bool. SQLite's driver accepts that; a strictly typed backend
// does not, so the dialect narrows it here rather than forcing every call site
// to know which columns are flags.
func coerceArgs(d Dialect, args []any) []any {
	if len(args) == 0 {
		return args
	}
	var out []any
	for i, arg := range args {
		coerced, changed := d.CoerceArg(arg)
		if !changed {
			continue
		}
		if out == nil {
			out = make([]any, len(args))
			copy(out, args)
		}
		out[i] = coerced
	}
	if out == nil {
		return args
	}
	return out
}

// Queryer is the transaction-shaped subset of database/sql this package uses.
// Backend packages name it when implementing Dialect.
type Queryer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// queryer is the in-package spelling used by every statement site.
type queryer = Queryer

// dialectQueryer applies the dialect to every statement leaving this package.
//
// It has the same method set as the raw database/sql handles, so the ~375
// statement sites in this package are written once and are dialect-agnostic
// by construction rather than by review.
type dialectQueryer struct {
	q Queryer
	d Dialect
}

func (dq dialectQueryer) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return dq.q.ExecContext(ctx, translate(dq.d, query), coerceArgs(dq.d, args)...)
}

func (dq dialectQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return dq.q.QueryContext(ctx, translate(dq.d, query), coerceArgs(dq.d, args)...)
}

func (dq dialectQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return dq.q.QueryRowContext(ctx, translate(dq.d, query), coerceArgs(dq.d, args)...)
}

// Wrap adapts a raw database/sql handle to this package's dialect pipeline. It
// is exported so a backend package can run its own migration backfills through
// the same translation the store uses.
func Wrap(q Queryer, d Dialect) Queryer { return dialectQueryer{q: q, d: d} }

// Store is a serialized-writer index store over one SQL backend.
type Store struct {
	db           *sql.DB
	dialect      Dialect
	writerMu     sync.Mutex
	ftsAvailable bool
	useFTS       bool
}

// Features reports concrete search capabilities without widening the
// backend-neutral indexstore.Store interface.
type Features struct {
	FTS5Available bool `json:"fts5_available"`
	FTS5Enabled   bool `json:"fts5_enabled"`
}

// New builds a store over an already-opened, already-migrated database.
func New(db *sql.DB, dialect Dialect, ftsAvailable, useFTS bool) *Store {
	return &Store{db: db, dialect: dialect, ftsAvailable: ftsAvailable, useFTS: ftsAvailable && useFTS}
}

// DB exposes the underlying handle to the owning backend package.
func (s *Store) DB() *sql.DB { return s.db }

// Dialect returns the dialect this store speaks.
func (s *Store) Dialect() Dialect { return s.dialect }

// Close closes all connections.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SchemaVersion returns the highest applied migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return schemaVersion(ctx, Wrap(s.db, s.dialect))
}

// Features returns the stored FTS decision and whether this handle selected the
// FTS-backed query path.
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
	if err := fn(&readTx{q: dialectQueryer{q: tx, d: s.dialect}, d: s.dialect, useFTS: s.useFTS}); err != nil {
		return err
	}
	return mapSQLError(tx.Commit())
}

// Write serializes writers and runs fn inside one write transaction.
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
	if _, err = conn.ExecContext(ctx, s.dialect.BeginWriteStatement()); err != nil {
		return mapSQLError(err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err = fn(&writeTx{q: dialectQueryer{q: conn, d: s.dialect}, d: s.dialect, ftsAvailable: s.ftsAvailable}); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return mapSQLError(err)
	}
	committed = true
	return nil
}

type readTx struct {
	q      queryer
	d      Dialect
	useFTS bool
}

type writeTx struct {
	q            queryer
	d            Dialect
	ftsAvailable bool
}

// mapSQLError classifies a driver error against the indexstore sentinels.
//
// It recognizes both engines' constraint vocabularies rather than dispatching
// through the dialect, because callers treat an integrity violation the same
// way whichever backend reported it, and a single classifier cannot drift out
// of step with one of two backends.
func mapSQLError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		// SQLite
		"constraint failed",
		// PostgreSQL, and the shared tail of SQLite's own phrasing
		"unique constraint",
		"foreign key constraint",
		"check constraint",
		"not-null constraint",
		"exclusion constraint",
	} {
		if strings.Contains(message, marker) {
			return fmt.Errorf("%w: %v", indexstore.ErrIntegrityViolation, err)
		}
	}
	return err
}

var _ indexstore.Store = (*Store)(nil)
var _ indexstore.ReadTx = (*readTx)(nil)
var _ indexstore.WriteTx = (*writeTx)(nil)
