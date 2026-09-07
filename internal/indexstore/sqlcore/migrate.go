package sqlcore

import (
	"context"
	"crypto/sha256"
	"database/sql"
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

// SearchMode selects full-text acceleration or the deterministic lexical
// fallback. The fallback is pure SQL over the shared schema, so it is the path
// every backend can always offer.
type SearchMode string

const (
	SearchAuto          SearchMode = ""
	SearchRequireFTS5   SearchMode = "require_fts5"
	SearchForceFallback SearchMode = "force_fallback"
)

// ValidateSearchMode rejects unknown modes.
func ValidateSearchMode(mode SearchMode) error {
	switch mode {
	case SearchAuto, SearchRequireFTS5, SearchForceFallback:
		return nil
	default:
		return fmt.Errorf("unsupported search mode %q", mode)
	}
}

// Migration is one forward-only schema step, identified by version and pinned
// by the checksum of its bytes.
type Migration struct {
	Version  int
	Name     string
	Checksum string
	SQL      string
}

// CompileMigrations reads and orders a backend's embedded migration set.
//
// Versions must be contiguous from 1 so that a store's schema version is the
// count of its migrations, which is what lets two backends agree on a version
// number without sharing migration bytes.
func CompileMigrations(files fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	migrations := make([]Migration, 0, len(entries))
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
		body, err := fs.ReadFile(files, dir+"/"+entry.Name())
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(body)
		migrations = append(migrations, Migration{
			Version: version, Name: entry.Name(), Checksum: hex.EncodeToString(digest[:]), SQL: string(body),
		})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Version < migrations[j].Version })
	for i, candidate := range migrations {
		if candidate.Version != i+1 {
			return nil, fmt.Errorf("migration versions must be contiguous from 1; got %d at position %d", candidate.Version, i)
		}
	}
	return migrations, nil
}

// ApplyMigrations forward-migrates a database to the supplied set.
//
// It is backend-neutral: the dialect supplies the write-transaction statement
// and whatever post-migration structural check the engine offers, and every
// statement is translated on the way out.
func ApplyMigrations(ctx context.Context, db *sql.DB, d Dialect, migrations []Migration, modes ...SearchMode) error {
	mode := SearchAuto
	if len(modes) != 0 {
		mode = modes[0]
	}
	if err := ValidateSearchMode(mode); err != nil {
		return err
	}
	q := Wrap(db, d)
	if _, err := q.ExecContext(ctx, d.SchemaMigrationsDDL()); err != nil {
		return fmt.Errorf("create schema migration table: %w", err)
	}

	known := make(map[int]Migration, len(migrations))
	for _, candidate := range migrations {
		known[candidate.Version] = candidate
	}
	rows, err := q.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations ORDER BY version`)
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
		if checksum != candidate.Checksum {
			return &indexstore.SchemaChecksumError{Version: version, Found: checksum, Expected: candidate.Checksum}
		}
	}

	for _, candidate := range migrations {
		if _, ok := applied[candidate.Version]; ok {
			continue
		}
		for prior := 1; prior < candidate.Version; prior++ {
			if _, ok := applied[prior]; !ok {
				return fmt.Errorf("%w: missing migration %d before %d", indexstore.ErrIntegrityViolation, prior, candidate.Version)
			}
		}
		if err := applyOneMigration(ctx, db, d, candidate, mode); err != nil {
			return err
		}
		applied[candidate.Version] = candidate.Checksum
	}
	return nil
}

func applyOneMigration(ctx context.Context, db *sql.DB, d Dialect, candidate Migration, mode SearchMode) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	q := Wrap(conn, d)
	if _, err = conn.ExecContext(ctx, d.BeginWriteStatement()); err != nil {
		return fmt.Errorf("begin migration %d: %w", candidate.Version, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	// Migration bodies are raw dialect DDL and are executed untranslated: each
	// backend ships its own migration set written in its own idiom.
	if _, err = conn.ExecContext(ctx, candidate.SQL); err != nil {
		return fmt.Errorf("apply migration %d (%s): %w", candidate.Version, candidate.Name, err)
	}
	if err = applyMigrationBackfill(ctx, q, d, candidate.Version, mode); err != nil {
		return fmt.Errorf("backfill migration %d (%s): %w", candidate.Version, candidate.Name, err)
	}
	if candidate.Version >= 4 {
		if err = d.CheckMigrationIntegrity(ctx, conn); err != nil {
			return fmt.Errorf("integrity check migration %d: %w", candidate.Version, err)
		}
	}
	if _, err = q.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (?, ?, ?)`,
		candidate.Version, candidate.Checksum, time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("record migration %d: %w", candidate.Version, err)
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit migration %d: %w", candidate.Version, err)
	}
	committed = true
	return nil
}

func applyMigrationBackfill(ctx context.Context, conn queryer, d Dialect, version int, mode SearchMode) error {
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
		return backfillTaskQuerySearch(ctx, conn, d, mode)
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

func backfillTaskQuerySearch(ctx context.Context, conn queryer, d Dialect, mode SearchMode) error {
	ftsAvailable, detail, err := d.EnsureSearchIndex(ctx, conn, mode)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO index_features(name, enabled, detail) VALUES ('fts5', ?, ?)
		ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled, detail=excluded.detail`, ftsAvailable, detail); err != nil {
		return err
	}
	rows, queryErr := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if queryErr != nil {
		return queryErr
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

func backfillTaskDuplicateDetection(ctx context.Context, conn queryer) error {
	ftsAvailable, err := ReadSearchFeature(ctx, conn)
	if err != nil {
		return fmt.Errorf("read stored FTS5 decision for duplicate backfill: %w", err)
	}
	rows, queryErr := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if queryErr != nil {
		return queryErr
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

func backfillTaskHierarchyAliases(ctx context.Context, conn queryer) error {
	ftsAvailable, err := ReadSearchFeature(ctx, conn)
	if err != nil {
		return err
	}
	rows, queryErr := conn.QueryContext(ctx, `SELECT record_json FROM task_projections ORDER BY repository, generation_id, task_id`)
	if queryErr != nil {
		return queryErr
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

func backfillImportContributions(ctx context.Context, conn queryer) error {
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

// readSearchFeature reports the stored full-text decision.
//
// index_features.enabled is an INTEGER 0/1 column in every backend's schema, so
// it is scanned as an integer rather than a bool: SQLite's driver would accept
// either, and a strictly typed backend accepts only the former.
func ReadSearchFeature(ctx context.Context, q Queryer) (bool, error) {
	var enabled int64
	if err := q.QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("read search index feature: %w", err)
	}
	return enabled != 0, nil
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

// SchemaVersionOf returns the highest applied migration version on a handle.
func SchemaVersionOf(ctx context.Context, q Queryer) (int, error) {
	return schemaVersion(ctx, q)
}
