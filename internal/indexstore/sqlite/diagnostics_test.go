package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// migratedFixture returns the path of a freshly migrated, closed index.
func migratedFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// mutateFixture edits a migrated fixture through the ordinary writable store so
// the diagnostic opener is always pointed at a real, closed database.
func mutateFixture(t *testing.T, path, statement string, args ...any) {
	t.Helper()
	store, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(context.Background(), statement, args...); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func inspect(t *testing.T, path string) SchemaInspection {
	t.Helper()
	store, err := OpenDiagnosticReadOnly(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inspection, err := store.InspectSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return inspection
}

func TestDiagnosticInspectSchemaReportsCurrentDatabase(t *testing.T) {
	inspection := inspect(t, migratedFixture(t))
	if inspection.State != SchemaStateCurrent || inspection.FoundVersion != SupportedSchemaVersion() ||
		inspection.SupportedVersion != SupportedSchemaVersion() || len(inspection.DriftedVersions) != 0 {
		t.Fatalf("inspection=%#v supported=%d", inspection, SupportedSchemaVersion())
	}
}

func TestDiagnosticInspectSchemaReportsOldDatabaseWithoutMigrating(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `DELETE FROM schema_migrations WHERE version=?`, SupportedSchemaVersion())
	inspection := inspect(t, path)
	if inspection.State != SchemaStateMigrationRequired || inspection.FoundVersion != SupportedSchemaVersion()-1 {
		t.Fatalf("inspection=%#v", inspection)
	}
	// Diagnosis must never upgrade the database it inspected.
	after := inspect(t, path)
	if after.FoundVersion != inspection.FoundVersion {
		t.Fatalf("diagnostic inspection migrated the database: %#v", after)
	}
	// The ordinary reader still refuses an old schema.
	if _, err := OpenReadOnly(context.Background(), path, Options{}); !errors.Is(err, indexstore.ErrSchemaMigrationRequired) {
		t.Fatalf("read-only open error = %v", err)
	}
}

func TestDiagnosticInspectSchemaReportsUnmigratedDatabase(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `DROP TABLE schema_migrations`)
	inspection := inspect(t, path)
	if inspection.State != SchemaStateMigrationRequired || inspection.FoundVersion != 0 ||
		!strings.Contains(inspection.Detail, "never been migrated") {
		t.Fatalf("inspection=%#v", inspection)
	}
}

func TestDiagnosticInspectSchemaReportsTooNewDatabase(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (?, ?, ?)`,
		SupportedSchemaVersion()+1, strings.Repeat("a", 64), 1)
	inspection := inspect(t, path)
	if inspection.State != SchemaStateTooNew || inspection.FoundVersion != SupportedSchemaVersion()+1 {
		t.Fatalf("inspection=%#v", inspection)
	}
	var versionError *indexstore.SchemaVersionError
	if _, err := OpenReadOnly(context.Background(), path, Options{}); !errors.As(err, &versionError) {
		t.Fatalf("read-only open error = %v", err)
	}
}

func TestDiagnosticInspectSchemaReportsChecksumDrift(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `UPDATE schema_migrations SET checksum=? WHERE version=2`, strings.Repeat("b", 64))
	inspection := inspect(t, path)
	if inspection.State != SchemaStateChecksumMismatch || len(inspection.DriftedVersions) != 1 || inspection.DriftedVersions[0] != 2 {
		t.Fatalf("inspection=%#v", inspection)
	}
}

func TestDiagnosticInspectSchemaReportsCorruptDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(path, []byte("this is definitely not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	inspection := inspect(t, path)
	if inspection.State != SchemaStateCorrupt || inspection.Detail == "" {
		t.Fatalf("inspection=%#v", inspection)
	}
	store, err := OpenDiagnosticReadOnly(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CheckPhysicalIntegrity(context.Background()); err == nil {
		t.Fatal("physical integrity check accepted a corrupt file")
	}
}

func TestDiagnosticPhysicalIntegrityPassesOnHealthyDatabase(t *testing.T) {
	store, err := OpenDiagnosticReadOnly(context.Background(), migratedFixture(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CheckPhysicalIntegrity(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenDiagnosticReadOnlyRefusesWritesAndMissingFiles(t *testing.T) {
	path := migratedFixture(t)
	store, err := OpenDiagnosticReadOnly(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.db.ExecContext(context.Background(),
		`INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (99, 'x', 1)`); err == nil {
		t.Fatal("diagnostic store accepted a write")
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	if opened, err := OpenDiagnosticReadOnly(context.Background(), missing, Options{}); err == nil {
		opened.Close()
		t.Fatal("diagnostic open accepted a missing database")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("diagnostic open created a database: %v", err)
	}
}

func TestDiagnosticInspectSchemaRejectsANonContiguousLedger(t *testing.T) {
	// A ledger whose maximum version is current but which skipped an earlier
	// migration is damaged, not healthy.
	path := migratedFixture(t)
	mutateFixture(t, path, `DELETE FROM schema_migrations WHERE version=2`)
	inspection := inspect(t, path)
	if inspection.State != SchemaStateCorrupt || !strings.Contains(inspection.Detail, "missing version") {
		t.Fatalf("inspection=%#v", inspection)
	}
}

func TestDiagnosticInspectSchemaReportsGapsBelowAnOlderVersionAsMigrationRequired(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `DELETE FROM schema_migrations WHERE version>=?`, SupportedSchemaVersion()-1)
	inspection := inspect(t, path)
	if inspection.State != SchemaStateMigrationRequired {
		t.Fatalf("inspection=%#v", inspection)
	}
}

func TestDiagnosticInspectSchemaRejectsUnusableVersions(t *testing.T) {
	path := migratedFixture(t)
	mutateFixture(t, path, `INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (0, ?, 1)`, strings.Repeat("c", 64))
	inspection := inspect(t, path)
	if inspection.State != SchemaStateCorrupt || !strings.Contains(inspection.Detail, "unusable version") {
		t.Fatalf("inspection=%#v", inspection)
	}
}

func TestOpenDiagnosticReadOnlyAcceptsFileURIsLikeTheOrdinaryReader(t *testing.T) {
	path := migratedFixture(t)
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	uri := "file:" + filepath.ToSlash(absolute)
	store, err := OpenDiagnosticReadOnly(context.Background(), uri, Options{})
	if err != nil {
		t.Fatalf("diagnostic open rejected a file URI the ordinary reader accepts: %v", err)
	}
	defer store.Close()
	inspection, err := store.InspectSchema(context.Background())
	if err != nil || inspection.State != SchemaStateCurrent {
		t.Fatalf("inspection=%#v err=%v", inspection, err)
	}
	reader, err := OpenReadOnly(context.Background(), uri, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
}
