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
	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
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

// TestRequireFTS5IsSatisfiedByTheTsvectorAccelerator is the behavior change in
// nostrig-n4f5.
//
// It used to be TestRefusesRequireFTS5, and the refusal was correct while
// PostgreSQL served only the unaccelerated fallback. The setting asks one
// question -- "must this deployment have accelerated search?" -- and PostgreSQL
// can now answer yes, so refusing would be refusing a guarantee it meets.
//
// Nothing about the ANSWERS changes when it is on. That is the whole claim, and
// TestSearchIsByteIdenticalAcrossBackendsAndSearchModes is what proves it.
func TestRequireFTS5IsSatisfiedByTheTsvectorAccelerator(t *testing.T) {
	dsn := requireDSN(t)
	store, err := Open(context.Background(), Options{DSN: scopedDSN(dsn, freshSchema(t, dsn)), SearchMode: sqlcore.SearchRequireFTS5})
	if err != nil {
		t.Fatalf("postgres refused require_fts5: %v", err)
	}
	defer store.Close()
	features := store.Features()
	if !features.FTS5Available || !features.FTS5Enabled {
		t.Fatalf("require_fts5 opened a store with acceleration off: %#v", features)
	}
}

// TestForcedFallbackDisablesTheAccelerator keeps the escape hatch real: an
// operator who distrusts the accelerator must be able to turn it off and still
// get search, not get a store that quietly ignored them.
func TestForcedFallbackDisablesTheAccelerator(t *testing.T) {
	dsn := requireDSN(t)
	store, err := Open(context.Background(), Options{DSN: scopedDSN(dsn, freshSchema(t, dsn)), SearchMode: sqlcore.SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if features := store.Features(); features.FTS5Available || features.FTS5Enabled {
		t.Fatalf("force_fallback left acceleration on: %#v", features)
	}
	storetest.SeedSearchCorpus(t, store)
	if fingerprint := storetest.SearchFingerprint(t, store); fingerprint == "" {
		t.Fatal("the fallback returned nothing at all")
	}
}

// TestAcceleratorStoresOneLexemePerTerm pins the storage decision that the
// backend-neutral contract cannot see.
//
// array_to_tsvector stores each hashed term as one verbatim lexeme.
// to_tsvector('simple', ...) would instead run PostgreSQL's text-search parser,
// which splits a hex hash whose head has scientific-notation shape into two
// lexemes -- sha256("z9") = 91154e3dc6d41b78... becomes '91154e3' +
// 'dc6d41b78...'.
//
// Both spellings ANSWER correctly today, which is exactly why this test exists:
// every behavioral test in the suite passes under either one, so without a
// structural assertion the cheaper-looking spelling could be adopted years from
// now with nothing objecting. What it would cost is stated on EnsureSearchIndex:
// a dependency on PostgreSQL's number grammar, up to twice the lexemes against
// tsvector's ceilings, and token boundaries that no longer exist.
func TestAcceleratorStoresOneLexemePerTerm(t *testing.T) {
	dsn := requireDSN(t)
	schema := freshSchema(t, dsn)
	scoped := scopedDSN(dsn, schema)
	store, err := Open(context.Background(), Options{DSN: scoped, SearchMode: sqlcore.SearchRequireFTS5})
	if err != nil {
		t.Fatal(err)
	}
	storetest.SeedSearchCorpus(t, store)
	store.Close()

	db, err := sql.Open("pgx", scoped)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(context.Background(), `SELECT task_id,
		length(hashed_lexemes),
		coalesce(array_length(string_to_array(hashed_tokens, ' '), 1), 0)
		FROM task_search_fts ORDER BY task_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	inspected := 0
	for rows.Next() {
		var taskID string
		var lexemes, terms int
		if err := rows.Scan(&taskID, &lexemes, &terms); err != nil {
			t.Fatal(err)
		}
		if lexemes != terms {
			t.Errorf("%s: %d lexemes for %d hashed terms; the accelerator is parsing its tokens", taskID, lexemes, terms)
		}
		inspected++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if inspected == 0 {
		t.Fatal("no accelerator rows were written at all")
	}
}

// TestSearchIsByteIdenticalAcrossBackendsAndSearchModes is the acceptance
// criterion for nostrig-n4f5.
//
// Four stores -- SQLite accelerated, SQLite fallback, PostgreSQL accelerated,
// PostgreSQL fallback -- are given the same corpus and the same questions, and
// must return the same answers down to the byte: same rows, same order, same
// scores, same matched fields, same snippets, same paging.
//
// This is the claim that lets the accelerator exist at all. Ranking is
// internal/search.Score in Go over the canonical document; no backend's own
// relevance function is consulted, so bm25 and ts_rank_cd never get a chance to
// disagree. If someone later wires either engine's score into the ordering,
// this is the test that says so.
func TestSearchIsByteIdenticalAcrossBackendsAndSearchModes(t *testing.T) {
	dsn := requireDSN(t)
	fingerprints := map[string]string{}
	for _, backend := range []struct {
		name string
		open func(testing.TB, sqlcore.SearchMode) *sqlcore.Store
	}{
		{"sqlite", func(tb testing.TB, mode sqlcore.SearchMode) *sqlcore.Store {
			store, err := sqlite.Open(context.Background(), tb.TempDir()+"/index.db", sqlite.Options{SearchMode: mode})
			if err != nil {
				tb.Fatal(err)
			}
			tb.Cleanup(func() { store.Close() })
			return store
		}},
		{"postgres", func(tb testing.TB, mode sqlcore.SearchMode) *sqlcore.Store {
			store, err := Open(context.Background(), Options{DSN: scopedDSN(dsn, freshSchema(tb, dsn)), SearchMode: mode})
			if err != nil {
				tb.Fatal(err)
			}
			tb.Cleanup(func() { store.Close() })
			return store
		}},
	} {
		for _, mode := range []sqlcore.SearchMode{sqlcore.SearchAuto, sqlcore.SearchForceFallback} {
			name := backend.name + "/" + string(mode)
			if mode == sqlcore.SearchAuto {
				name = backend.name + "/accelerated"
			}
			t.Run(name, func(t *testing.T) {
				store := backend.open(t, mode)
				// An "accelerated" case that silently fell back would compare
				// equal for the wrong reason, so the claim is checked rather
				// than assumed.
				if got := store.Features().FTS5Enabled; got != (mode == sqlcore.SearchAuto) {
					t.Fatalf("%s: FTS5Enabled = %t", name, got)
				}
				storetest.SeedSearchCorpus(t, store)
				fingerprints[name] = storetest.SearchFingerprint(t, store)
			})
		}
	}
	if len(fingerprints) != 4 {
		t.Fatalf("expected four fingerprints, got %d", len(fingerprints))
	}
	reference := fingerprints["sqlite/accelerated"]
	if reference == "" {
		t.Fatal("the reference fingerprint is empty")
	}
	for name, fingerprint := range fingerprints {
		if fingerprint != reference {
			t.Errorf("%s diverges from sqlite/accelerated:\n got %s\nwant %s", name, fingerprint, reference)
		}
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
