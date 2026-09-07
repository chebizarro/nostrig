package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
)

// SchemaState is the closed diagnostic classification of an index database's
// migration state. It is reported for databases this binary cannot open
// normally, so it must never imply that the database was modified.
type SchemaState string

const (
	SchemaStateCurrent           SchemaState = "current"
	SchemaStateMigrationRequired SchemaState = "migration_required"
	SchemaStateTooNew            SchemaState = "too_new"
	SchemaStateChecksumMismatch  SchemaState = "checksum_mismatch"
	SchemaStateCorrupt           SchemaState = "corrupt"
)

// SchemaInspection is a read-only migration-state report.
type SchemaInspection struct {
	State            SchemaState `json:"state"`
	FoundVersion     int         `json:"found_version"`
	SupportedVersion int         `json:"supported_version"`
	DriftedVersions  []int       `json:"drifted_versions,omitempty"`
	Detail           string      `json:"detail,omitempty"`
}

// SupportedSchemaVersion returns the highest embedded migration version this
// binary can apply.
func SupportedSchemaVersion() int {
	migrations, err := compiledMigrations()
	if err != nil {
		return 0
	}
	return len(migrations)
}

// DiagnosticStore is a strictly read-only handle used to inspect databases that
// the ordinary reader refuses to open: older, newer, checksum-drifted, and
// physically damaged files. It never migrates, never writes, and never changes
// journal mode.
type DiagnosticStore struct {
	db   *sql.DB
	path string
}

// OpenDiagnosticReadOnly opens an existing index database for diagnosis only.
// It deliberately does not ping or validate the file, so a malformed database
// is reported as a diagnostic finding rather than an open failure.
func OpenDiagnosticReadOnly(ctx context.Context, path string, options Options) (*DiagnosticStore, error) {
	if strings.TrimSpace(path) == "" || path == ":memory:" {
		return nil, fmt.Errorf("existing sqlite path is required for diagnostic access")
	}
	// A plain filesystem path is verified up front so a typo becomes an open
	// error rather than a "corrupt database" finding. `file:` URIs carry their
	// own options and are left to SQLite, exactly as the ordinary reader does.
	if !strings.HasPrefix(path, "file:") {
		if info, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("open diagnostic sqlite database: %w", err)
		} else if info.IsDir() {
			return nil, fmt.Errorf("open diagnostic sqlite database: %s is a directory", path)
		}
	}
	if options.BusyTimeout <= 0 {
		options.BusyTimeout = 5 * time.Second
	}
	db, err := sql.Open("sqlite", readOnlyDataSourceName(path, options))
	if err != nil {
		return nil, err
	}
	// One connection keeps a damaged file from producing interleaved,
	// order-dependent diagnostics across pooled handles.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return &DiagnosticStore{db: db, path: path}, nil
}

// Close releases the diagnostic handle.
func (d *DiagnosticStore) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

// InspectSchema reads applied migration versions and checksums without applying
// anything. It works on databases older or newer than this binary supports.
func (d *DiagnosticStore) InspectSchema(ctx context.Context) (SchemaInspection, error) {
	migrations, err := compiledMigrations()
	if err != nil {
		return SchemaInspection{}, err
	}
	inspection := SchemaInspection{SupportedVersion: len(migrations)}
	rows, err := d.db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		if corruptDatabaseError(err) {
			inspection.State, inspection.Detail = SchemaStateCorrupt, err.Error()
			return inspection, nil
		}
		if missingTableError(err) {
			inspection.State = SchemaStateMigrationRequired
			inspection.Detail = "schema_migrations table is absent; the database has never been migrated"
			return inspection, nil
		}
		return SchemaInspection{}, err
	}
	applied := make(map[int]string)
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			rows.Close()
			if corruptDatabaseError(err) {
				inspection.State, inspection.Detail = SchemaStateCorrupt, err.Error()
				return inspection, nil
			}
			return SchemaInspection{}, err
		}
		applied[version] = checksum
		if version > inspection.FoundVersion {
			inspection.FoundVersion = version
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		if corruptDatabaseError(err) {
			inspection.State, inspection.Detail = SchemaStateCorrupt, err.Error()
			return inspection, nil
		}
		return SchemaInspection{}, err
	}
	if err := rows.Close(); err != nil {
		return SchemaInspection{}, err
	}

	known := make(map[int]sqlcore.Migration, len(migrations))
	for _, candidate := range migrations {
		known[candidate.Version] = candidate
	}
	// A ledger is only current when every supported version is recorded exactly
	// once with a matching checksum. Trusting the maximum version alone would
	// let a database that skipped a migration report itself as healthy.
	missing := make([]int, 0)
	for version := 1; version <= inspection.SupportedVersion; version++ {
		checksum, recorded := applied[version]
		if !recorded {
			missing = append(missing, version)
			continue
		}
		if checksum != known[version].Checksum {
			inspection.DriftedVersions = append(inspection.DriftedVersions, version)
		}
	}
	unknown := make([]int, 0)
	for version := range applied {
		if version < 1 {
			unknown = append(unknown, version)
			continue
		}
		if _, ok := known[version]; !ok && version <= inspection.SupportedVersion {
			unknown = append(unknown, version)
		}
	}
	sort.Ints(inspection.DriftedVersions)
	sort.Ints(missing)
	sort.Ints(unknown)

	// Precedence is deliberate: a binary that cannot represent the database at
	// all is reported before drift, and drift before a mere upgrade need.
	switch {
	case len(unknown) != 0:
		inspection.State = SchemaStateCorrupt
		inspection.Detail = fmt.Sprintf("migration ledger records unusable version(s) %v", unknown)
	case inspection.FoundVersion > inspection.SupportedVersion:
		inspection.State = SchemaStateTooNew
		inspection.Detail = fmt.Sprintf("database version %d exceeds supported version %d",
			inspection.FoundVersion, inspection.SupportedVersion)
	case len(inspection.DriftedVersions) != 0:
		inspection.State = SchemaStateChecksumMismatch
		inspection.Detail = fmt.Sprintf("applied migration checksums differ from this binary for version(s) %v", inspection.DriftedVersions)
	case len(missing) != 0:
		inspection.State = SchemaStateMigrationRequired
		if inspection.FoundVersion >= inspection.SupportedVersion {
			// A gap below an already-maximal version is a damaged ledger, not a
			// database that simply predates this binary.
			inspection.State = SchemaStateCorrupt
			inspection.Detail = fmt.Sprintf("migration ledger is missing version(s) %v below recorded version %d",
				missing, inspection.FoundVersion)
			break
		}
		inspection.Detail = fmt.Sprintf("database version %d is older than supported version %d; missing version(s) %v",
			inspection.FoundVersion, inspection.SupportedVersion, missing)
	default:
		inspection.State = SchemaStateCurrent
	}
	return inspection, nil
}

// CheckPhysicalIntegrity runs SQLite's own structural and foreign-key checks.
// It makes no assumption about schema version, so it is safe on old databases.
func (d *DiagnosticStore) CheckPhysicalIntegrity(ctx context.Context) error {
	rows, err := d.db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		if corruptDatabaseError(err) {
			return fmt.Errorf("%w: sqlite integrity_check: %v", indexstore.ErrIntegrityViolation, err)
		}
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
		if corruptDatabaseError(err) {
			return fmt.Errorf("%w: sqlite integrity_check: %v", indexstore.ErrIntegrityViolation, err)
		}
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = d.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent string
		var rowID, foreignKey any
		_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
		return fmt.Errorf("%w: foreign key check failed for table %s parent %s", indexstore.ErrIntegrityViolation, table, parent)
	}
	return rows.Err()
}

// readOnlyDataSourceName builds the shared strictly read-only DSN. Both the
// ordinary reader and the diagnostic opener use it so neither can drift into
// weaker isolation than the other.
func readOnlyDataSourceName(path string, options Options) string {
	base := fileDataSourceBase(path)
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	busyMillis := options.BusyTimeout.Milliseconds()
	if busyMillis <= 0 {
		busyMillis = 5000
	}
	return fmt.Sprintf("%s%smode=ro&_pragma=foreign_keys%%281%%29&_pragma=query_only%%281%%29&_pragma=busy_timeout%%28%d%%29",
		base, separator, busyMillis)
}

func corruptDatabaseError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "file is not a database") ||
		strings.Contains(message, "database disk image is malformed") ||
		strings.Contains(message, "file is encrypted") ||
		strings.Contains(message, "malformed database schema")
}

func missingTableError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}
