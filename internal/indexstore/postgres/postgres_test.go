package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/indexstore/storetest"
)

var schemaSequence atomic.Uint64

// requireDSN skips unless an operator supplied a database.
func requireDSN(tb testing.TB) string {
	tb.Helper()
	dsn := strings.TrimSpace(os.Getenv(DSNEnv))
	if dsn == "" {
		tb.Skipf("%s is not set; run `make acceptance-postgres`", DSNEnv)
	}
	return dsn
}

// freshSchema gives one store its own isolated namespace.
//
// Conformance opens many independent stores, and each must start empty. A
// schema per store is the PostgreSQL analogue of SQLite's temporary file: the
// migrations name tables unqualified, so they land in whichever schema the
// search path selects.
func freshSchema(tb testing.TB, dsn string) string {
	tb.Helper()
	name := fmt.Sprintf("conformance_%d_%d", os.Getpid(), schemaSequence.Add(1))
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		tb.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.ExecContext(context.Background(), `CREATE SCHEMA `+name); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		cleanup, err := sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		defer cleanup.Close()
		_, _ = cleanup.ExecContext(context.Background(), `DROP SCHEMA `+name+` CASCADE`)
	})
	return name
}

// scopedDSN points a connection at one schema.
func scopedDSN(dsn, schema string) string {
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	return dsn + separator + "search_path=" + schema
}

func openScoped(tb testing.TB, dsn string) *Store {
	tb.Helper()
	store, err := Open(context.Background(), Options{DSN: scopedDSN(dsn, freshSchema(tb, dsn))})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { store.Close() })
	return store
}

// TestStoreConformance runs the backend-neutral contract against PostgreSQL.
//
// It is the same suite the SQLite store passes, invoked through the same
// factory shape, which is the point: a backend earns the name by passing it.
func TestStoreConformance(t *testing.T) {
	dsn := requireDSN(t)
	storetest.Run(t, func(tb testing.TB) indexstore.Store {
		tb.Helper()
		return openScoped(tb, dsn)
	})
}

// TestSchemaVersionParity holds the two migration sets in lockstep.
//
// A store's schema version is the count of its migrations, and callers compare
// versions across backends. If one set grows without the other, a PostgreSQL
// index would claim a version whose SQLite meaning is different.
func TestSchemaVersionParity(t *testing.T) {
	if got, want := SupportedSchemaVersion(), sqlite.SupportedSchemaVersion(); got != want {
		t.Fatalf("postgres schema version = %d, sqlite = %d; the migration sets have diverged", got, want)
	}
}

// TestRefusesRequireFTS5 keeps an unsatisfiable search guarantee loud.
func TestRefusesRequireFTS5(t *testing.T) {
	dsn := requireDSN(t)
	if _, err := Open(context.Background(), Options{DSN: dsn, SearchMode: "require_fts5"}); err == nil {
		t.Fatal("postgres accepted require_fts5")
	}
}

// TestRejectsNonByteOrderedText proves the collation guard is live.
//
// Ordering is part of this store's contract, so a schema whose text columns
// would sort by locale rather than by bytes must be refused rather than served
// as a quietly different projection.
func TestRejectsNonByteOrderedText(t *testing.T) {
	dsn := requireDSN(t)
	schema := freshSchema(t, dsn)
	scoped := scopedDSN(dsn, schema)
	store, err := Open(context.Background(), Options{DSN: scoped})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	db, err := sql.Open("pgx", scoped)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Undo the pin on one column, the way an older migration set would have
	// left it.
	if _, err := db.ExecContext(context.Background(),
		`ALTER TABLE valid_events ALTER COLUMN event_id TYPE text COLLATE "default"`); err != nil {
		t.Skipf("could not construct a locale-collated column: %v", err)
	}
	if _, err := Open(context.Background(), Options{DSN: scoped}); err == nil {
		t.Fatal("postgres served an index whose text ordering is not bytewise")
	}
}

// TestRewriteSQLTranslatesOnlyWhatDiffers pins the narrow set of spellings the
// PostgreSQL dialect changes.
//
// The scalar MIN/MAX rewrite is the delicate one: PostgreSQL reserves those
// names for aggregates, so a rewrite that was one character less careful would
// silently convert `MAX(v.created_at)` -- a real aggregate in the shared corpus
// -- into a GREATEST over a single value, which parses and returns the wrong
// answer rather than failing.
func TestRewriteSQLTranslatesOnlyWhatDiffers(t *testing.T) {
	for name, testCase := range map[string]struct{ in, want string }{
		"scalar min becomes least": {
			"first_seen_ns=MIN(t.first_seen_ns, excluded.first_seen_ns)",
			"first_seen_ns=LEAST(t.first_seen_ns, excluded.first_seen_ns)",
		},
		"scalar max becomes greatest": {
			"last_seen_ns=MAX(t.last_seen_ns, excluded.last_seen_ns)",
			"last_seen_ns=GREATEST(t.last_seen_ns, excluded.last_seen_ns)",
		},
		"single argument aggregate is untouched": {
			"SELECT MAX(v.created_at) FROM valid_events v",
			"SELECT MAX(v.created_at) FROM valid_events v",
		},
		"schema version aggregate is untouched": {
			"SELECT MAX(version) FROM schema_migrations",
			"SELECT MAX(version) FROM schema_migrations",
		},
		"instr becomes strpos": {
			"AND instr(p.normalized_search_text, $1) > 0",
			"AND strpos(p.normalized_search_text, $1) > 0",
		},
		"insert or ignore becomes on conflict do nothing": {
			"INSERT OR IGNORE INTO import_contributions(event_id) VALUES ($1)",
			"INSERT INTO import_contributions(event_id) VALUES ($1) ON CONFLICT DO NOTHING",
		},
		"an existing on conflict clause is left alone": {
			"INSERT OR IGNORE INTO t(a) VALUES ($1) ON CONFLICT(a) DO UPDATE SET a=excluded.a",
			"INSERT INTO t(a) VALUES ($1) ON CONFLICT(a) DO UPDATE SET a=excluded.a",
		},
		"ordinary statements are unchanged": {
			"SELECT record_json FROM task_projections WHERE repository=$1 AND deleted=0",
			"SELECT record_json FROM task_projections WHERE repository=$1 AND deleted=0",
		},
	} {
		if got := (dialect{}).RewriteSQL(testCase.in); got != testCase.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, testCase.want)
		}
	}
}

// The dialect must narrow Go bools onto the integral flag columns, and leave
// everything else exactly as bound.
func TestCoerceArgNarrowsOnlyBools(t *testing.T) {
	truthy, falsy := true, false
	for name, testCase := range map[string]struct {
		in      any
		want    any
		changed bool
	}{
		"true becomes one":   {true, int64(1), true},
		"false becomes zero": {false, int64(0), true},
		"pointer to true":    {&truthy, int64(1), true},
		"pointer to false":   {&falsy, int64(0), true},
		"strings pass":       {"deleted", "deleted", false},
		"integers pass":      {int64(7), int64(7), false},
		"nil passes":         {nil, nil, false},
	} {
		got, changed := (dialect{}).CoerceArg(testCase.in)
		if changed != testCase.changed || got != testCase.want {
			t.Errorf("%s: got (%v, %t), want (%v, %t)", name, got, changed, testCase.want, testCase.changed)
		}
	}
	// Byte slices are uncomparable; the coercer must not attempt equality on
	// them. A regression here panics rather than fails.
	if _, changed := (dialect{}).CoerceArg([]byte("record")); changed {
		t.Fatal("byte slice was coerced")
	}
}
