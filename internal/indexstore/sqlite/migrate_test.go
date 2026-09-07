package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// latestSchemaVersion is the highest compiled migration. Asserting against it
// rather than a literal is deliberate: a hard-coded number turns every new
// migration into an unrelated test edit, and an edit made to silence a failure
// is not evidence that the migration ran.
func latestSchemaVersion(t *testing.T) int {
	t.Helper()
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) == 0 {
		t.Fatal("no migrations are compiled in")
	}
	return migrations[len(migrations)-1].Version
}

func TestFreshMigrationReachesTheLatestSchemaVersion(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	version, err := store.SchemaVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := latestSchemaVersion(t); version != want {
		t.Fatalf("schema version = %d, want %d", version, want)
	}
}

func TestMigrationVersionOneUpgradesToLatest(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:1]); err != nil {
		t.Fatal(err)
	}
	if version, err := schemaVersion(ctx, db); err != nil || version != 1 {
		t.Fatalf("v1 schema: version=%d err=%v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if version, err := store.SchemaVersion(ctx); err != nil || version != latestSchemaVersion(t) {
		t.Fatalf("upgraded schema: version=%d err=%v", version, err)
	}
}

func TestMigrationVersionThreeToEightPreservesPopulatedStreams(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:3]); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO valid_events(event_id,kind,pubkey,created_at,repository,raw,raw_digest,encoding,input_sequence,first_seen_ns,record_json) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, strings.Repeat("a", 64), 1900, strings.Repeat("b", 64), 1, "repo", []byte("{}"), digest, "canonical_nostr_json", 1, 1, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_relay_observations VALUES (?,?,?,?,?,?,?,?,?)`, strings.Repeat("a", 64), "wss://relay", digest, "operations", "filter", "scan", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO rejected_inputs(raw_digest,raw,raw_length,truncated,reject_stage,reason,encoding,first_seen_ns,record_json) VALUES (?,?,?,0,'raw_bounds','raw_too_large','canonical_nostr_json',1,?)`, strings.Repeat("e", 64), []byte("x"), 1, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO rejected_relay_observations VALUES (?,?,?,?,?,?,?,?)`, strings.Repeat("e", 64), "wss://relay", "operations", "filter", "scan", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO relay_cursors VALUES ('repo','wss://relay','operations','filter',1,'[]','scan',0,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coverage VALUES ('repo','wss://relay','operations','filter','complete','complete','','scan',0,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coverage_gaps VALUES ('gap','repo','wss://relay','operations','filter','page_limit','{}','scan',1,NULL,'{}')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, table := range []string{"event_relay_observations", "rejected_relay_observations", "relay_cursors", "coverage", "coverage_gaps"} {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s count=%d err=%v", table, count, err)
		}
	}
	var violations int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign-key violations=%d err=%v", violations, err)
	}
}

func TestMigrationVersionTwoBackfillsPopulatedTaskProjection(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:2]); err != nil {
		t.Fatal(err)
	}
	generation := indexstore.GenerationRecord{Repository: "repo", GenerationID: "v2", Status: indexstore.GenerationActive, Mode: indexstore.RebuildFullHistory}
	generationJSON, _ := json.Marshal(generation)
	if _, err := db.ExecContext(ctx, `INSERT INTO repository_generations(
		repository,generation_id,status,rebuild_mode,input_set_digest,started_at_ns,failure_reason,record_json
	) VALUES ('repo','v2','active','full_history','input',1,'',?)`, generationJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO active_generations(repository,generation_id) VALUES ('repo','v2')`); err != nil {
		t.Fatal(err)
	}
	oldRecord := map[string]any{
		"key":                   map[string]any{"repository": "repo", "task_id": "task-1"},
		"projection_generation": "v2", "checkpoint_json": map[string]any{"task": "preserved"},
		"snapshot_digest": "old-snapshot", "replay_basis_json": map[string]any{"version": "v1"},
		"replay_basis_digest": "old-basis", "frontier": []any{}, "frontier_digest": "old-frontier",
		"conflicts": []any{}, "conflicts_digest": "old-conflicts", "dependencies": []any{},
		"dependencies_digest": "old-dependencies", "pending": []any{}, "pending_digest": "old-pending",
		"pending_count": 0, "materializer_completeness": "complete", "missing_seed_provenance": false,
		"protocol_version": "v3", "materializer_version": "m1", "projection_revision": "old-revision", "row_revision": 7,
	}
	oldJSON, _ := json.Marshal(oldRecord)
	if _, err := db.ExecContext(ctx, `INSERT INTO task_projections(
		repository,generation_id,task_id,checkpoint_json,snapshot_digest,replay_basis_json,replay_basis_digest,
		frontier_digest,conflicts_digest,dependencies_digest,pending_digest,pending_count,state_completeness,
		missing_seed_provenance,protocol_version,materializer_version,projection_revision,row_revision,record_json
	) VALUES ('repo','v2','task-1',?, 'old-snapshot', ?, 'old-basis','old-frontier','old-conflicts',
		'old-dependencies','old-pending',0,'complete',0,'v3','m1','old-revision',7,?)`,
		[]byte(`{"task":"preserved"}`), []byte(`{"version":"v1"}`), oldJSON); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var backfilledQueryDigest string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, "repo")
		if err != nil || !found || active != "v2" {
			return fmt.Errorf("active generation: %q found=%v err=%w", active, found, err)
		}
		record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}, "v2")
		if err != nil || !found {
			return fmt.Errorf("task: found=%v err=%w", found, err)
		}
		emptyDigest := indexstore.DigestBytes([]byte("[]"))
		if record.CommentsDigest != emptyDigest || record.CommentRevisionsDigest != emptyDigest || record.QueryDigest == "" || record.ProjectionRevision == "old-revision" || record.RowRevision != 7 {
			return fmt.Errorf("backfilled projection = %#v", record)
		}
		backfilledQueryDigest = record.QueryDigest
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var searchDigest string
	var searchRows, labelRows int
	if err := store.DB().QueryRowContext(ctx, `SELECT query_digest FROM task_search_documents WHERE repository='repo' AND generation_id='v2' AND task_id='task-1'`).Scan(&searchDigest); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM task_search_documents WHERE repository='repo' AND generation_id='v2'`).Scan(&searchRows); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM task_projection_labels WHERE repository='repo' AND generation_id='v2'`).Scan(&labelRows); err != nil {
		t.Fatal(err)
	}
	if searchDigest != backfilledQueryDigest || searchRows != 1 || labelRows != 0 {
		t.Fatalf("query backfill digest=%q/%q search_rows=%d label_rows=%d", searchDigest, backfilledQueryDigest, searchRows, labelRows)
	}
	if err := store.CheckIntegrity(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationVersionFiveToSixBackfillsDuplicateProjection(t *testing.T) {
	for _, test := range []struct {
		name        string
		setupMode   SearchMode
		upgradeMode SearchMode
	}{
		{name: "fts decision remains enabled", setupMode: SearchAuto, upgradeMode: SearchForceFallback},
		{name: "fallback decision remains disabled", setupMode: SearchForceFallback, upgradeMode: SearchAuto},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			path := t.TempDir() + "/index.db"
			db := openRawDatabase(t, path)
			migrations, err := compiledMigrations()
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMigrations(ctx, db, migrations[:5], test.setupMode); err != nil {
				t.Fatal(err)
			}
			generation := testQueryGeneration("generation")
			generationJSON, err := json.Marshal(generation)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO repository_generations(
				repository,generation_id,status,rebuild_mode,input_set_digest,started_at_ns,failure_reason,record_json
			) VALUES (?,?,?,?,?,1,'',?)`, generation.Repository, generation.GenerationID, generation.Status, generation.Mode, generation.InputSetDigest, generationJSON); err != nil {
				t.Fatal(err)
			}
			target := querySearchTask(t, generation.GenerationID, protocol.TaskStateV3{ID: "target", Repository: "repo", Title: "target"}, nil)
			linked := querySearchTask(t, generation.GenerationID, protocol.TaskStateV3{ID: "linked", Repository: "repo", Title: "duplicate", DuplicateOf: "target"}, nil)
			legacyDigest := insertVersionFiveTask(t, ctx, db, target, 3)
			linkedLegacyDigest := insertVersionFiveTask(t, ctx, db, linked, 7)
			if legacyDigest == "" || linkedLegacyDigest == "" {
				t.Fatal("legacy query digest is empty")
			}
			var featureEnabled bool
			var featureDetail string
			if err := db.QueryRowContext(ctx, `SELECT enabled,detail FROM index_features WHERE name='fts5'`).Scan(&featureEnabled, &featureDetail); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			store, err := Open(ctx, path, Options{SearchMode: test.upgradeMode})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			var upgradedEnabled bool
			var upgradedDetail string
			if err := store.DB().QueryRowContext(ctx, `SELECT enabled,detail FROM index_features WHERE name='fts5'`).Scan(&upgradedEnabled, &upgradedDetail); err != nil {
				t.Fatal(err)
			}
			if upgradedEnabled != featureEnabled || upgradedDetail != featureDetail {
				t.Fatalf("FTS decision changed during v6: before=%v/%q after=%v/%q", featureEnabled, featureDetail, upgradedEnabled, upgradedDetail)
			}
			var duplicateOf string
			if err := store.DB().QueryRowContext(ctx, `SELECT duplicate_of FROM task_projections WHERE repository='repo' AND generation_id='generation' AND task_id='linked'`).Scan(&duplicateOf); err != nil {
				t.Fatal(err)
			}
			if duplicateOf != "target" {
				t.Fatalf("backfilled duplicate_of=%q", duplicateOf)
			}
			var indexCount int
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='task_projections_duplicate_of_query_idx'`).Scan(&indexCount); err != nil || indexCount != 1 {
				t.Fatalf("duplicate index count=%d err=%v", indexCount, err)
			}
			if err := store.View(ctx, func(tx indexstore.ReadTx) error {
				page, err := tx.ListDuplicates(ctx, generation.GenerationID, indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target"})
				if err != nil || page.Target.RowRevision != 3 || page.Target.ProjectionRevision != target.ProjectionRevision || page.Target.QueryDigest == legacyDigest ||
					len(page.Links) != 1 || page.Links[0].Source.RowRevision != 7 || page.Links[0].Source.ProjectionRevision != linked.ProjectionRevision ||
					page.Links[0].Source.QueryDigest == linkedLegacyDigest || page.Links[0].DuplicateOf != "target" {
					return fmt.Errorf("upgraded duplicate page=%#v err=%w", page, err)
				}
				candidates, err := tx.ScanDuplicateCandidates(ctx, generation.GenerationID, indexstore.DuplicateCandidateQuery{Repository: "repo"})
				if err != nil || len(candidates.Candidates) != 2 || candidates.Candidates[0].Task.Key.TaskID != "linked" || candidates.Candidates[0].Document.DuplicateOf != "target" {
					return fmt.Errorf("upgraded candidates=%#v err=%w", candidates, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func insertVersionFiveTask(t *testing.T, ctx context.Context, db *sql.DB, canonical indexstore.TaskRecord, rowRevision uint64) string {
	t.Helper()
	document, _, _, err := indexstore.CanonicalTaskQueryDocument(canonical)
	if err != nil {
		t.Fatal(err)
	}
	documentBody, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var legacyDocument map[string]any
	if err := json.Unmarshal(documentBody, &legacyDocument); err != nil {
		t.Fatal(err)
	}
	delete(legacyDocument, "duplicate_of")
	documentBody, err = json.Marshal(legacyDocument)
	if err != nil {
		t.Fatal(err)
	}
	documentJSON, err := indexstore.CanonicalJSON(documentBody)
	if err != nil {
		t.Fatal(err)
	}
	legacyDigest := indexstore.DigestBytes(documentJSON)
	record := canonical
	record.QueryDigest = legacyDigest
	record.RowRevision = rowRevision
	recordBody, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO task_projections(
		repository,generation_id,task_id,checkpoint_json,snapshot_digest,replay_basis_json,replay_basis_digest,
		frontier_digest,conflicts_digest,dependencies_digest,pending_digest,comments_digest,comment_revisions_digest,
		pending_count,state_completeness,missing_seed_provenance,protocol_version,materializer_version,
		projection_revision,row_revision,record_json,title,status,status_category,assignee,priority,issue_type,parent_id,queue,
		created_at,updated_at,due_at,deleted,query_digest
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, record.CheckpointJSON, record.SnapshotDigest,
		nullableBytes(record.ReplayBasisJSON), record.ReplayBasisDigest, record.FrontierDigest, record.ConflictsDigest,
		record.DependenciesDigest, record.PendingDigest, record.CommentsDigest, record.CommentRevisionsDigest,
		record.PendingCount, record.MaterializerCompleteness, record.MissingSeedProvenance, record.ProtocolVersion,
		record.MaterializerVersion, record.ProjectionRevision, record.RowRevision, recordBody,
		document.Title, document.Status, document.StatusCategory, document.Assignee, nullableInt32(document.Priority),
		document.IssueType, document.ParentID, document.Queue, nullableInt64(document.CreatedAt), nullableInt64(document.UpdatedAt),
		nullableInt64(document.DueAt), document.Deleted, legacyDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO task_search_documents(repository,generation_id,task_id,document_json,hashed_tokens,query_digest)
		VALUES (?,?,?,?,?,?)`, record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, documentJSON, document.Search.HashedStream, legacyDigest); err != nil {
		t.Fatal(err)
	}
	var ftsEnabled bool
	if err := db.QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&ftsEnabled); err != nil {
		t.Fatal(err)
	}
	if ftsEnabled {
		if _, err := db.ExecContext(ctx, `INSERT INTO task_search_fts(repository,generation_id,task_id,hashed_tokens) VALUES (?,?,?,?)`,
			record.Key.Repository, record.ProjectionGeneration, record.Key.TaskID, strings.Join(document.Search.HashedTerms, " ")); err != nil {
			t.Fatal(err)
		}
	}
	return legacyDigest
}

func TestMigrationVersionSixToSevenBackfillsHierarchyAliases(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:6]); err != nil {
		t.Fatal(err)
	}
	generation := testQueryGeneration("generation")
	generation.Status = indexstore.GenerationActive
	body, _ := json.Marshal(generation)
	if _, err := db.ExecContext(ctx, `INSERT INTO repository_generations(repository,generation_id,status,rebuild_mode,input_set_digest,started_at_ns,failure_reason,record_json) VALUES (?,?,?,?,?,1,'',?)`, generation.Repository, generation.GenerationID, generation.Status, generation.Mode, generation.InputSetDigest, body); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO active_generations(repository,generation_id) VALUES ('repo','generation')`); err != nil {
		t.Fatal(err)
	}
	state := hierarchyState("root", "", "epic", "bd-a1b2c3d4", "legacy")
	insertVersionFiveTask(t, ctx, db, querySearchTask(t, "generation", state, nil), 4)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		key, found, err := tx.ResolveTaskIdentifier(ctx, "generation", "repo", "bd-a1b2c3d4")
		if err != nil || !found || key.TaskID != "root" {
			return fmt.Errorf("backfilled alias key=%#v found=%v err=%w", key, found, err)
		}
		reservation, found, err := tx.DisplayAliasReservation(ctx, "repo", "root")
		if err != nil || !found || reservation.Alias != "bd-a1b2c3d4" {
			return fmt.Errorf("backfilled reservation=%#v found=%v err=%w", reservation, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFailedMigrationRollsBackDDLAndMetadata(t *testing.T) {
	ctx := context.Background()
	db := openRawDatabase(t, t.TempDir()+"/index.db")
	defer db.Close()
	body := `CREATE TABLE rollback_probe(id INTEGER PRIMARY KEY); THIS IS NOT SQL;`
	digest := sha256.Sum256([]byte(body))
	err := applyMigrations(ctx, db, []migration{{
		Version: 1, Name: "0001_failure.SQL", Checksum: hex.EncodeToString(digest[:]), SQL: body,
	}})
	if err == nil {
		t.Fatal("expected migration failure")
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='rollback_probe'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed migration left DDL visible")
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=1`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed migration left metadata visible")
	}
}

func TestOpenReadOnlyRequiresCurrentSchema(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	db := openRawDatabase(t, path)
	migrations, err := compiledMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(ctx, db, migrations[:4]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = OpenReadOnly(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaMigrationRequired) {
		t.Fatalf("read-only open error=%v, want migration required", err)
	}
}

func TestNewerSchemaRejected(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO schema_migrations(version, checksum, applied_at_ns) VALUES (999, 'future', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaTooNew) {
		t.Fatalf("open error = %v, want ErrSchemaTooNew", err)
	}
}

func TestAppliedMigrationChecksumMismatchRejected(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/index.db"
	store, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE schema_migrations SET checksum='modified' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, path, Options{})
	if !errors.Is(err, indexstore.ErrSchemaChecksumMismatch) {
		t.Fatalf("open error = %v, want ErrSchemaChecksumMismatch", err)
	}
}

func TestForeignKeysEnabledOnPooledConnections(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{MaxOpenConnections: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	connections := make([]*sql.Conn, 0, 4)
	for range 4 {
		conn, err := store.DB().Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, conn)
		var enabled int
		if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil {
			t.Fatal(err)
		}
		if enabled != 1 {
			t.Fatal("foreign keys disabled on pooled connection")
		}
	}
	for _, conn := range connections {
		conn.Close()
	}
}

func openRawDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	options := Options{BusyTimeout: 5_000_000_000, Synchronous: SynchronousFull, MaxOpenConnections: 1}
	db, err := sql.Open("sqlite", dataSourceName(path, options))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}
