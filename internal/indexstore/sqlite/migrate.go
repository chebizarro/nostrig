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

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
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

func applyMigrations(ctx context.Context, db *sql.DB, migrations []migration, modes ...SearchMode) error {
	mode := SearchAuto
	if len(modes) != 0 {
		mode = modes[0]
	}
	if err := validateSearchMode(mode); err != nil {
		return err
	}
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
		if err := applyOneMigration(ctx, db, candidate, mode); err != nil {
			return err
		}
		applied[candidate.version] = candidate.checksum
	}
	return nil
}

func applyOneMigration(ctx context.Context, db *sql.DB, candidate migration, mode SearchMode) (err error) {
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
	if err = applyMigrationBackfill(ctx, conn, candidate.version, mode); err != nil {
		return fmt.Errorf("backfill migration %d (%s): %w", candidate.version, candidate.name, err)
	}
	if candidate.version >= 4 {
		rows, checkErr := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
		if checkErr != nil {
			return fmt.Errorf("foreign-key check migration %d: %w", candidate.version, checkErr)
		}
		if rows.Next() {
			var table string
			var rowID any
			var parent string
			var foreignKey int
			_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
			rows.Close()
			return fmt.Errorf("%w: migration %d foreign-key violation in %s", indexstore.ErrIntegrityViolation, candidate.version, table)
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

func applyMigrationBackfill(ctx context.Context, conn *sql.Conn, version int, mode SearchMode) error {
	if version == 8 {
		return backfillImportContributions(ctx, conn)
	}
	if version == 7 {
		return backfillTaskHierarchyAliases(ctx, conn)
	}
	if version == 6 {
		return backfillTaskDuplicateDetection(ctx, conn)
	}
	if version == 5 {
		return backfillTaskQuerySearch(ctx, conn, mode)
	}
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

func backfillTaskQuerySearch(ctx context.Context, conn *sql.Conn, mode SearchMode) error {
	ftsAvailable, detail, err := probeAndCreateFTS5(ctx, conn, mode)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO index_features(name, enabled, detail) VALUES ('fts5', ?, ?)
		ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled, detail=excluded.detail`, ftsAvailable, detail); err != nil {
		return err
	}
	rows, err := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if err != nil {
		return err
	}
	projections := make([]indexstore.TaskRecord, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return err
		}
		var record indexstore.TaskRecord
		if err := json.Unmarshal(body, &record); err != nil {
			rows.Close()
			return fmt.Errorf("decode task projection for query backfill: %w", err)
		}
		canonical, err := indexstore.CanonicalTaskRecord(record)
		if err != nil {
			rows.Close()
			return err
		}
		canonical.RowRevision = record.RowRevision
		projections = append(projections, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, record := range projections {
		if err := replaceTaskQueryProjectionV5(ctx, conn, record, ftsAvailable); err != nil {
			return err
		}
	}
	return nil
}

func backfillTaskDuplicateDetection(ctx context.Context, conn *sql.Conn) error {
	var ftsAvailable bool
	if err := conn.QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&ftsAvailable); err != nil {
		return fmt.Errorf("read stored FTS5 decision for duplicate backfill: %w", err)
	}
	rows, err := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if err != nil {
		return err
	}
	projections := make([]indexstore.TaskRecord, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return err
		}
		var record indexstore.TaskRecord
		if err := json.Unmarshal(body, &record); err != nil {
			rows.Close()
			return fmt.Errorf("decode task projection for duplicate backfill: %w", err)
		}
		canonical, err := indexstore.CanonicalTaskRecord(record)
		if err != nil {
			rows.Close()
			return err
		}
		if canonical.ProjectionRevision != record.ProjectionRevision {
			rows.Close()
			return fmt.Errorf("%w: duplicate backfill changed projection revision for %s/%s", indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID)
		}
		canonical.RowRevision = record.RowRevision
		projections = append(projections, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, record := range projections {
		if err := replaceTaskQueryProjectionV6(ctx, conn, record, ftsAvailable); err != nil {
			return err
		}
	}
	return nil
}

func backfillTaskHierarchyAliases(ctx context.Context, conn *sql.Conn) error {
	var ftsAvailable bool
	if err := conn.QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&ftsAvailable); err != nil {
		return err
	}
	rows, err := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if err != nil {
		return err
	}
	projections := make([]indexstore.TaskRecord, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return err
		}
		var record indexstore.TaskRecord
		if err := json.Unmarshal(body, &record); err != nil {
			rows.Close()
			return fmt.Errorf("decode task projection for hierarchy backfill: %w", err)
		}
		canonical, err := indexstore.CanonicalTaskRecord(record)
		if err != nil {
			rows.Close()
			return err
		}
		if canonical.ProjectionRevision != record.ProjectionRevision {
			rows.Close()
			return fmt.Errorf("%w: hierarchy backfill changed projection revision for %s/%s", indexstore.ErrIntegrityViolation, record.Key.Repository, record.Key.TaskID)
		}
		canonical.RowRevision = record.RowRevision
		projections = append(projections, canonical)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, record := range projections {
		if err := replaceTaskQueryProjection(ctx, conn, record, ftsAvailable); err != nil {
			return err
		}
	}
	return nil
}

func probeAndCreateFTS5(ctx context.Context, conn *sql.Conn, mode SearchMode) (bool, string, error) {
	var compiled int
	if err := conn.QueryRowContext(ctx, `SELECT sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&compiled); err != nil {
		return false, "", err
	}
	if mode == SearchForceFallback {
		return false, fmt.Sprintf("forced fallback; compileoption=%d", compiled), nil
	}
	probeStatements := []string{
		`CREATE VIRTUAL TABLE temp.nostrig_fts5_probe USING fts5(body)`,
		`INSERT INTO temp.nostrig_fts5_probe(body) VALUES ('probe')`,
	}
	for _, statement := range probeStatements {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			message := strings.ToLower(err.Error())
			if strings.Contains(message, "no such module") && strings.Contains(message, "fts5") {
				if mode == SearchRequireFTS5 {
					return false, "", fmt.Errorf("%w: FTS5 probe failed: %v", indexstore.ErrSearchUnavailable, err)
				}
				return false, fmt.Sprintf("module unavailable; compileoption=%d", compiled), nil
			}
			return false, "", err
		}
	}
	var matched int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM temp.nostrig_fts5_probe WHERE body MATCH 'probe'`).Scan(&matched); err != nil {
		return false, "", err
	}
	if _, err := conn.ExecContext(ctx, `DROP TABLE temp.nostrig_fts5_probe`); err != nil {
		return false, "", err
	}
	if matched != 1 {
		return false, "", fmt.Errorf("%w: FTS5 probe returned %d matches", indexstore.ErrSearchUnavailable, matched)
	}
	if _, err := conn.ExecContext(ctx, `CREATE VIRTUAL TABLE task_search_fts USING fts5(
		repository UNINDEXED, generation_id UNINDEXED, task_id UNINDEXED, hashed_tokens,
		tokenize='unicode61'
	)`); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("probe passed; compileoption=%d", compiled), nil
}

func backfillImportContributions(ctx context.Context, conn *sql.Conn) error {
	const pageSize = 500
	after := ""
	for {
		rows, err := conn.QueryContext(ctx, `SELECT event_id, raw, input_sequence FROM valid_events
			WHERE kind=? AND event_id>? ORDER BY event_id LIMIT ?`, protocol.KindOperation, after, pageSize)
		if err != nil {
			return err
		}
		type stored struct {
			eventID  string
			raw      []byte
			sequence uint64
		}
		page := make([]stored, 0, pageSize)
		for rows.Next() {
			var item stored
			if err := rows.Scan(&item.eventID, &item.raw, &item.sequence); err != nil {
				rows.Close()
				return err
			}
			page = append(page, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, item := range page {
			var event gonostr.Event
			if err := json.Unmarshal(item.raw, &event); err != nil {
				continue
			}
			operation, err := protocol.ValidateOperationEvent(&event)
			if err != nil {
				continue
			}
			if operation.Import == nil {
				continue
			}
			memoryID := ""
			if operation.Domain == protocol.DomainMemory && operation.Op == protocol.OpMemoryAppend {
				payload, _, err := protocol.CanonicalMemoryAppendPayload(operation, event.PubKey.Hex())
				if err != nil {
					return fmt.Errorf("revalidate memory operation %s during import backfill: %w", item.eventID, err)
				}
				memoryID = payload.MemoryID
			}
			record := indexstore.ImportContributionRecord{
				Repository: operation.Repository, BatchID: operation.Import.BatchID, Source: operation.Import.Source,
				SourceID: operation.Import.SourceID, EventID: item.eventID, Domain: operation.Domain, Operation: operation.Op,
				TaskID: operation.TaskID, MemoryID: memoryID, Actor: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt), InputSequence: item.sequence,
			}
			body, err := json.Marshal(record)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO import_contributions(
				event_id, repository, batch_id, source, source_id, domain, operation_selector,
				task_id, memory_id, actor, created_at, input_sequence, record_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, record.EventID, record.Repository,
				record.BatchID, record.Source, record.SourceID, record.Domain, record.Operation, record.TaskID,
				record.MemoryID, record.Actor, record.CreatedAt, record.InputSequence, body); err != nil {
				return err
			}
		}
		if len(page) < pageSize {
			return nil
		}
		after = page[len(page)-1].eventID
	}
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
