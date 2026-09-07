// Package postgres binds the shared SQL index store to PostgreSQL.
//
// It exists for the hosted deployment the replacement plan commits to:
// horizontally scalable read replicas in front of one central write
// coordinator. The store behavior is not reimplemented here. Every statement
// lives in internal/indexstore/sqlcore and is shared verbatim with SQLite,
// because the contract this store owes its callers -- that a repository
// indexed from one canonical event stream projects identically wherever it is
// held -- is not something two independent implementations of a ~200-method
// interface would keep true for long.
//
// What is genuinely PostgreSQL lives here: the driver and DSN, the ordinal
// bind markers, the mirrored migration set, and the collation guard.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
)

// DSNEnv names the connection string for PostgreSQL-backed acceptance runs.
//
// Coverage that needs a database is opt-in: `go test ./...` on a developer
// machine skips it rather than failing, and `make acceptance-postgres`
// provisions the container and sets this.
const DSNEnv = "MANIFEST_POSTGRES_DSN"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Store is a PostgreSQL-backed index store.
type Store = sqlcore.Store

// Features reports search capabilities. PostgreSQL serves the deterministic
// lexical fallback; see Options.SearchMode.
type Features = sqlcore.Features

// Options configures the PostgreSQL connection.
type Options struct {
	// DSN is a libpq connection string or postgres:// URL.
	DSN string
	// MaxOpenConnections bounds the pool. Reads are concurrent; writes are
	// serialized by the store regardless.
	MaxOpenConnections int
	// SearchMode must be empty or force_fallback. PostgreSQL has no FTS5, and
	// this store does not yet map the search path onto tsvector, so requiring
	// FTS5 here is an error rather than a silently different ranking.
	SearchMode sqlcore.SearchMode
}

// dialect is PostgreSQL's answer to the sqlcore.Dialect contract.
type dialect struct{}

func (dialect) Name() string            { return "postgres" }
func (dialect) BindMarker(n int) string { return "$" + strconv.Itoa(n) }

// BeginWriteStatement opens a serializable write transaction.
//
// SQLite's BEGIN IMMEDIATE excludes other writers for the life of the
// transaction. The documented PostgreSQL deployment has a single write
// coordinator, and the store serializes writers within a process, so no two
// write transactions are expected to overlap; SERIALIZABLE is what makes that
// expectation enforced rather than assumed if an operator runs a second
// coordinator anyway.
func (dialect) BeginWriteStatement() string { return "BEGIN ISOLATION LEVEL SERIALIZABLE" }

// scalarMinPattern and scalarMaxPattern match SQLite's two-argument scalar
// MIN/MAX. PostgreSQL spells those LEAST and GREATEST and reserves MIN/MAX for
// aggregates, so the one-argument aggregate calls elsewhere in the corpus must
// not match -- requiring exactly one comma at depth zero is what keeps them out.
var (
	scalarMinPattern = regexp.MustCompile(`(?i)\bMIN\(([^(),]+),([^(),]+)\)`)
	scalarMaxPattern = regexp.MustCompile(`(?i)\bMAX\(([^(),]+),([^(),]+)\)`)
	instrPattern     = regexp.MustCompile(`(?i)\binstr\(`)
	// insertIgnorePattern matches SQLite's INSERT OR IGNORE prefix, which has
	// no PostgreSQL spelling and becomes ON CONFLICT DO NOTHING.
	insertIgnorePattern = regexp.MustCompile(`(?i)\bINSERT\s+OR\s+IGNORE\s+INTO\b`)
)

// RewriteSQL adapts the scalar spellings that genuinely differ from SQLite.
//
// There are exactly three, and each is a drop-in with identical semantics:
// instr and strpos both return a 1-based offset or 0; MIN/MAX over two scalars
// are LEAST/GREATEST.
func (dialect) RewriteSQL(query string) string {
	query = instrPattern.ReplaceAllString(query, "strpos(")
	query = scalarMinPattern.ReplaceAllString(query, "LEAST($1,$2)")
	query = scalarMaxPattern.ReplaceAllString(query, "GREATEST($1,$2)")
	if insertIgnorePattern.MatchString(query) {
		query = insertIgnorePattern.ReplaceAllString(query, "INSERT INTO")
		if !strings.Contains(strings.ToUpper(query), "ON CONFLICT") {
			query = strings.TrimRight(query, "; \t\n") + " ON CONFLICT DO NOTHING"
		}
	}
	return query
}

// SchemaMigrationsDDL is PostgreSQL's migration ledger.
//
// applied_at_ns is BIGINT rather than INTEGER: PostgreSQL's INTEGER is 32-bit
// and a nanosecond timestamp does not fit in it, whereas SQLite's INTEGER is
// variable width and does. The text column is byte-ordered for the same reason
// every other text column in this schema is.
func (dialect) SchemaMigrationsDDL() string {
	return `CREATE TABLE IF NOT EXISTS schema_migrations (
		version BIGINT PRIMARY KEY,
		checksum TEXT COLLATE "C" NOT NULL,
		applied_at_ns BIGINT NOT NULL
	)`
}

// CoerceArg narrows Go bools onto the integral flag columns.
//
// The 0/1 flag columns are BIGINT in both schemas -- keeping SQLite's storage
// types is what lets one SQL corpus serve both backends -- but a number of call
// sites bind a Go bool to them. SQLite's driver accepts that; PostgreSQL will
// not encode a bool into a bigint, so the narrowing happens here rather than in
// the ~20 statement sites that would each have to remember which columns are
// flags.
//
// This is only sound because no parameter in the corpus appears in boolean
// expression position, where a bool would be the correct type and an integer
// wrong. There is one place that would otherwise have -- the include-deleted
// predicate in ListComments -- and it is written `?=1` for exactly this reason.
func (dialect) CoerceArg(value any) (any, bool) {
	switch typed := value.(type) {
	case bool:
		if typed {
			return int64(1), true
		}
		return int64(0), true
	case *bool:
		if typed == nil {
			return nil, false
		}
		if *typed {
			return int64(1), true
		}
		return int64(0), true
	default:
		return value, false
	}
}

// CheckMigrationIntegrity is a no-op: PostgreSQL validates foreign keys as
// statements run, so there is no deferred violation for a post-migration sweep
// to discover. SQLite needs the explicit check because it will happily apply a
// migration that leaves dangling references.
func (dialect) CheckMigrationIntegrity(context.Context, sqlcore.Queryer) error { return nil }

// CheckPhysicalIntegrity re-validates every foreign key rather than trusting
// that nothing bypassed them.
//
// PostgreSQL has no PRAGMA integrity_check equivalent that is safe to run from
// a normal session, so this checks what is checkable: that no constraint is
// sitting in the NOT VALID state where it would be silently unenforced.
func (dialect) CheckPhysicalIntegrity(ctx context.Context, q sqlcore.Queryer) error {
	rows, err := q.QueryContext(ctx, `SELECT conrelid::regclass::text, conname
		FROM pg_constraint WHERE NOT convalidated ORDER BY conname`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, name string
		if err := rows.Scan(&table, &name); err != nil {
			return err
		}
		return fmt.Errorf("%w: constraint %s on %s is not validated", indexstore.ErrIntegrityViolation, name, table)
	}
	return rows.Err()
}

// EnsureSearchIndex reports that no accelerated engine is available, so the
// store serves the deterministic lexical fallback.
//
// That fallback is pure SQL over the shared schema and is the same code path
// SQLite uses when built without FTS5, which is what makes search results
// identical across backends today. Mapping search onto tsvector would be
// faster and would rank differently, so it is deliberately not done here.
func (dialect) EnsureSearchIndex(_ context.Context, _ sqlcore.Queryer, mode sqlcore.SearchMode) (bool, string, error) {
	if mode == sqlcore.SearchRequireFTS5 {
		return false, "", fmt.Errorf("%w: postgres has no FTS5 engine", indexstore.ErrSearchUnavailable)
	}
	return false, "postgres: deterministic lexical fallback", nil
}

var _ sqlcore.Dialect = dialect{}

// compiledMigrations returns the embedded PostgreSQL migration set.
func compiledMigrations() ([]sqlcore.Migration, error) {
	return sqlcore.CompileMigrations(migrationFiles, "migrations")
}

// SupportedSchemaVersion is the schema version this build migrates to. It must
// equal the SQLite package's answer; TestSchemaVersionParity holds that.
func SupportedSchemaVersion() int {
	migrations, err := compiledMigrations()
	if err != nil {
		return 0
	}
	return len(migrations)
}

// Open connects to, verifies, and forward-migrates a PostgreSQL index database.
func Open(ctx context.Context, options Options) (*Store, error) {
	if strings.TrimSpace(options.DSN) == "" {
		return nil, fmt.Errorf("postgres DSN is required")
	}
	switch options.SearchMode {
	case sqlcore.SearchAuto, sqlcore.SearchForceFallback:
	case sqlcore.SearchRequireFTS5:
		return nil, fmt.Errorf("%w: postgres cannot satisfy require_fts5", indexstore.ErrSearchUnavailable)
	default:
		return nil, fmt.Errorf("unsupported search mode %q", options.SearchMode)
	}
	if options.MaxOpenConnections <= 0 {
		options.MaxOpenConnections = 8
	}
	db, err := sql.Open("pgx", options.DSN)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(options.MaxOpenConnections)
	db.SetMaxIdleConns(options.MaxOpenConnections)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open postgres database: %w", err)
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
	if err := verifyByteOrdering(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	ftsAvailable, err := sqlcore.ReadSearchFeature(ctx, sqlcore.Wrap(db, dialect{}))
	if err != nil {
		db.Close()
		return nil, err
	}
	return sqlcore.New(db, dialect{}, ftsAvailable, false), nil
}

// verifyByteOrdering refuses to serve an index whose text columns would not
// sort bytewise.
//
// This store's projections are ordered data: replay order, cursor paging, and
// digest inputs are all "ORDER BY <text column>", and SQLite compares text
// bytewise. The migrations pin COLLATE "C" on every text column so a database
// created under any locale still orders identically, and this check confirms
// the schema in front of us actually carries that pin -- a database migrated by
// an older or hand-edited migration set would otherwise produce projections
// that are self-consistent and quietly different from every other backend.
func verifyByteOrdering(ctx context.Context, db *sql.DB) error {
	var deviating int
	if err := db.QueryRowContext(ctx, `SELECT count(*)
		FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND data_type = 'text'
		  AND collation_name IS DISTINCT FROM 'C'`).Scan(&deviating); err != nil {
		return fmt.Errorf("verify text collation: %w", err)
	}
	if deviating != 0 {
		return fmt.Errorf("%w: %d text columns are not COLLATE \"C\"; projections would not be byte-identical to other backends",
			indexstore.ErrIntegrityViolation, deviating)
	}
	return nil
}
