package indexstore

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The PostgreSQL migrations are a hand-maintained mirror of the SQLite ones:
// their headers claim to be "generated," but no generator exists (there is no
// go:generate under internal/indexstore and nothing in scripts/). Rather than
// invent a generator, we make the invariant the headers describe mechanically
// enforceable. TestMigrationDialectParity is that enforcement: it fails the
// build if a PostgreSQL migration diverges from its SQLite twin by anything
// other than the three documented dialect deltas.
//
// This matters because sqlcore/migrate.go requires both backends to report the
// same schema version, so a *missing* file fails loudly -- but a *diverged*
// file (a column, index, or CHECK ported to one dialect and not the other) does
// not, and the two backends would then carry the same version number and
// different physical schemas. This test closes that gap.

const (
	sqliteMigrationsDir   = "sqlite/migrations"
	postgresMigrationsDir = "postgres/migrations"
)

// dialectDeltas: BLOB -> BYTEA, INTEGER -> BIGINT, TEXT -> TEXT COLLATE "C".
// canonicalizeDDL rewrites both dialects to a single neutral form so any
// remaining difference is a real schema divergence, not an expected delta.
func canonicalizeDDL(sql, dialect string) string {
	lines := make([]string, 0, 256)
	for _, line := range strings.Split(sql, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if s := strings.TrimSpace(trimmed); s == "" || strings.HasPrefix(s, "--") {
			continue
		}
		lines = append(lines, trimmed)
	}
	body := strings.Join(lines, "\n")
	word := func(tok string) *regexp.Regexp { return regexp.MustCompile(`\b` + tok + `\b`) }
	switch dialect {
	case "sqlite":
		body = word("BLOB").ReplaceAllString(body, "~BYTES~")
		body = word("INTEGER").ReplaceAllString(body, "~INT~")
		body = word("TEXT").ReplaceAllString(body, "~TXT~")
	case "postgres":
		// Only the COLLATE "C" form is the accepted counterpart of SQLite TEXT.
		// A bare Postgres TEXT is deliberately left un-normalized so it diverges
		// and fails the comparison: the collation is load-bearing (replay order,
		// cursor paging and digest inputs are all ORDER BY text), and folding
		// bare TEXT into the neutral token here would make this test unable to
		// detect the one delta it exists to enforce.
		body = regexp.MustCompile(`\bTEXT COLLATE "C"`).ReplaceAllString(body, "~TXT~")
		body = word("BYTEA").ReplaceAllString(body, "~BYTES~")
		body = word("BIGINT").ReplaceAllString(body, "~INT~")
	default:
		panic("unknown dialect " + dialect)
	}
	return body
}

func migrationNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestMigrationDialectParity(t *testing.T) {
	sqliteNames := migrationNames(t, sqliteMigrationsDir)
	postgresNames := migrationNames(t, postgresMigrationsDir)

	// The schema version is the migration count; the two sets must correspond
	// exactly, file for file.
	if len(sqliteNames) != len(postgresNames) {
		t.Fatalf("migration count mismatch: %d sqlite vs %d postgres", len(sqliteNames), len(postgresNames))
	}
	sqliteSet := make(map[string]bool, len(sqliteNames))
	for _, n := range sqliteNames {
		sqliteSet[n] = true
	}
	for _, n := range postgresNames {
		if !sqliteSet[n] {
			t.Errorf("postgres migration %s has no sqlite twin", n)
		}
	}
	if t.Failed() {
		return
	}

	for _, name := range sqliteNames {
		name := name
		t.Run(name, func(t *testing.T) {
			sqliteSQL, err := os.ReadFile(filepath.Join(sqliteMigrationsDir, name))
			if err != nil {
				t.Fatalf("read sqlite %s: %v", name, err)
			}
			postgresSQL, err := os.ReadFile(filepath.Join(postgresMigrationsDir, name))
			if err != nil {
				t.Fatalf("read postgres %s: %v", name, err)
			}
			want := canonicalizeDDL(string(sqliteSQL), "sqlite")
			got := canonicalizeDDL(string(postgresSQL), "postgres")
			if want == got {
				return
			}
			wantLines := strings.Split(want, "\n")
			gotLines := strings.Split(got, "\n")
			limit := len(wantLines)
			if len(gotLines) > limit {
				limit = len(gotLines)
			}
			for i := 0; i < limit; i++ {
				var w, g string
				if i < len(wantLines) {
					w = wantLines[i]
				}
				if i < len(gotLines) {
					g = gotLines[i]
				}
				if w != g {
					t.Fatalf("%s: postgres diverges from sqlite beyond the documented dialect deltas\n"+
						"  first difference at canonical line %d:\n"+
						"  sqlite:   %q\n"+
						"  postgres: %q", name, i+1, w, g)
				}
			}
			t.Fatalf("%s: canonical forms differ in length (%d sqlite vs %d postgres lines)", name, len(wantLines), len(gotLines))
		})
	}
}
