package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

type migration struct {
	version  int
	name     string
	checksum string
	sql      string
}

func compiledMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			return nil, fmt.Errorf("migration %q has no numeric prefix", entry.Name())
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("migration %q has invalid version", entry.Name())
		}
		body, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(body)
		migrations = append(migrations, migration{
			version: version, name: entry.Name(), checksum: hex.EncodeToString(digest[:]), sql: string(body),
		})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })
	for i, candidate := range migrations {
		if candidate.version != i+1 {
			return nil, fmt.Errorf("migration versions must be contiguous from 1; got %d at position %d", candidate.version, i)
		}
	}
	return migrations, nil
}

func applyMigrations(ctx context.Context, db *sql.DB, migrations []migration) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at_ns INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema migration table: %w", err)
	}

	known := make(map[int]migration, len(migrations))
	for _, candidate := range migrations {
		known[candidate.version] = candidate
	}
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		return fmt.Errorf("read schema migrations: %w", err)
	}
	applied := make(map[int]string)
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			rows.Close()
			return err
		}
		applied[version] = checksum
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for version, checksum := range applied {
		candidate, ok := known[version]
		if !ok {
			return &indexstore.SchemaVersionError{Found: version, Supported: len(migrations)}
		}
		if checksum != candidate.checksum {
			return &indexstore.SchemaChecksumError{Version: version, Found: checksum, Expected: candidate.checksum}
		}
	}

	for _, candidate := range migrations {
		if _, ok := applied[candidate.version]; ok {
			continue
		}
		for prior := 1; prior < candidate.version; prior++ {
			if _, ok := applied[prior]; !ok {
				return fmt.Errorf("%w: missing migration %d before %d", indexstore.ErrIntegrityViolation, prior, candidate.version)
			}
		}
		if err := applyOneMigration(ctx, db, candidate); err != nil {
			return err
		}
		applied[candidate.version] = candidate.checksum
	}
	return nil
}

func applyOneMigration(ctx context.Context, db *sql.DB, candidate migration) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin migration %d: %w", candidate.version, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if _, err = conn.ExecContext(ctx, candidate.sql); err != nil {
		return fmt.Errorf("apply migration %d (%s): %w", candidate.version, candidate.name, err)
	}
	if err = applyMigrationBackfill(ctx, conn, candidate.version); err != nil {
		return fmt.Errorf("backfill migration %d (%s): %w", candidate.version, candidate.name, err)
	}
	if candidate.version == 4 {
		rows, checkErr := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
		if checkErr != nil {
			return fmt.Errorf("foreign-key check migration 4: %w", checkErr)
		}
		if rows.Next() {
			var table string
			var rowID any
			var parent string
			var foreignKey int
			_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
			rows.Close()
			return fmt.Errorf("%w: migration 4 foreign-key violation in %s", indexstore.ErrIntegrityViolation, table)
		}
		if checkErr = rows.Err(); checkErr != nil {
			rows.Close()
			return checkErr
		}
		if checkErr = rows.Close(); checkErr != nil {
			return checkErr
		}
	}
	if _, err = conn.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (?, ?, ?)`,
		candidate.version, candidate.checksum, time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("record migration %d: %w", candidate.version, err)
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit migration %d: %w", candidate.version, err)
	}
	committed = true
	return nil
}

func applyMigrationBackfill(ctx context.Context, conn *sql.Conn, version int) error {
	if version != 3 {
		return nil
	}
	rows, err := conn.QueryContext(ctx, `SELECT repository, generation_id, task_id, record_json FROM task_projections`)
	if err != nil {
		return err
	}
	type projection struct {
		repository, generation, task string
		record                       indexstore.TaskRecord
	}
	projections := make([]projection, 0)
	for rows.Next() {
		var item projection
		var body []byte
		if err := rows.Scan(&item.repository, &item.generation, &item.task, &body); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(body, &item.record); err != nil {
			rows.Close()
			return fmt.Errorf("decode task projection %s/%s: %w", item.repository, item.task, err)
		}
		if item.record.Key != (indexstore.TaskKey{Repository: item.repository, TaskID: item.task}) || item.record.ProjectionGeneration != item.generation {
			rows.Close()
			return fmt.Errorf("%w: task projection identity disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		canonical, err := indexstore.CanonicalTaskRecord(item.record)
		if err != nil {
			rows.Close()
			return err
		}
		canonical.RowRevision = item.record.RowRevision
		item.record = canonical
		projections = append(projections, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range projections {
		body, err := json.Marshal(item.record)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE task_projections SET
			comments_digest=?, comment_revisions_digest=?, projection_revision=?, record_json=?
			WHERE repository=? AND generation_id=? AND task_id=?`,
			item.record.CommentsDigest, item.record.CommentRevisionsDigest, item.record.ProjectionRevision, body,
			item.repository, item.generation, item.task); err != nil {
			return err
		}
	}
	return nil
}

func schemaVersion(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int, error) {
	var version sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	if !version.Valid {
		return 0, nil
	}
	return int(version.Int64), nil
}
