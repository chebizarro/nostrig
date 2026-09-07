package indexer

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// A clean corpus verifies clean, and the report states what it covered rather
// than implying it checked everything.
func TestDeepVerificationReportsNoDriftOnACleanCorpus(t *testing.T) {
	ctx := context.Background()
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, indexer, "task-clean-a")
	seedPublishableTask(t, indexer, "task-clean-b")
	if _, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}

	report, err := indexer.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !report.Clean() {
		t.Fatalf("clean corpus reported drift: %#v", report.Drift)
	}
	if report.TaskCount != 2 || report.EventCount == 0 {
		t.Fatalf("report=%+v, want the corpus it actually walked", report)
	}
	if len(report.FamiliesCompared) == 0 {
		t.Fatal("a clean report claims no scope at all")
	}
	// The verification leaves the index exactly as it found it.
	if active := activeGenerationOf(t, ctx, indexer, testRepository); active != report.ActiveGeneration {
		t.Fatalf("active generation moved from %s to %s during a verification", report.ActiveGeneration, active)
	}
	if report.ShadowGeneration == report.ActiveGeneration {
		t.Fatal("the verification activated its own shadow generation")
	}
}

// Drift injected directly into the served projection is found and pinpointed by
// family and key. This is the "silent drift is a real defect" assertion: the
// corpus is authority, so a row that disagrees with it is reported against the
// row, not against the corpus.
func TestDeepVerificationPinpointsInjectedTaskDrift(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	indexer, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedPublishableTask(t, indexer, "task-drifted")
	seedPublishableTask(t, indexer, "task-intact")
	if _, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	generation := activeGenerationOf(t, ctx, indexer, testRepository)

	// Corrupt what the index serves for one task, leaving the retained events
	// untouched. This is exactly the shape of a silent projection defect.
	//
	// The corruption is written with raw SQL rather than through the store API,
	// and that is a finding in itself: ReplaceTaskProjection recanonicalizes
	// every record it is handed, so a tampered row offered through the ordinary
	// write path is silently REPAIRED rather than stored. The store therefore
	// cannot be made to hold drift by a caller. What deep verification exists to
	// catch is the class that bypasses that guard -- bit rot, a manual edit, a
	// future writer with a bug, a restore from a damaged file -- so the test has
	// to arrive the same way.
	injectTaskProjectionDrift(t, path, generation, "task-drifted")

	report, err := indexer.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Clean() {
		t.Fatal("injected drift was not detected: silent drift is a real defect")
	}
	found := false
	for _, drift := range report.Drift {
		if drift.Family == "task" && drift.Key == "task-drifted" {
			found = true
			if drift.Expected == drift.Actual {
				t.Fatalf("drift=%+v, want distinguishable expected and actual", drift)
			}
			if drift.Detail == "" {
				t.Fatalf("drift=%+v, want a stated reason", drift)
			}
		}
		if drift.Family == "task" && drift.Key == "task-intact" {
			t.Fatalf("an intact task was reported as drifted: %+v", drift)
		}
	}
	if !found {
		t.Fatalf("drift did not name the corrupted task: %#v", report.Drift)
	}
}

// A projection row that is simply GONE is drift too, and it exercises the
// comparison path rather than the unreadable-row path: the remaining rows are
// perfectly self-consistent, so nothing but recomputation from the corpus can
// notice that one is missing.
func TestDeepVerificationFindsALostProjectionRow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	indexer, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedPublishableTask(t, indexer, "task-lost")
	seedPublishableTask(t, indexer, "task-kept")
	if _, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	generation := activeGenerationOf(t, ctx, indexer, testRepository)
	deleteTaskProjectionRow(t, path, generation, "task-lost")

	report, err := indexer.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Clean() {
		t.Fatal("a lost projection row was not detected")
	}
	found := false
	for _, drift := range report.Drift {
		if drift.Family == "task" && drift.Key == "task-lost" {
			found = true
			if !strings.Contains(drift.Detail, "holds no projection") {
				t.Fatalf("drift=%+v, want the missing row named as missing", drift)
			}
		}
		if drift.Family == "task" && drift.Key == "task-kept" {
			t.Fatalf("an intact task was reported as drifted: %+v", drift)
		}
	}
	if !found {
		t.Fatalf("drift did not name the lost task: %#v", report.Drift)
	}
}

// An ORPHAN row -- a projection the index serves for a task the corpus does not
// produce -- must be found.
//
// It is the drift class a corpus-keyed comparison cannot see, because nothing
// in the corpus would ever name the key to look it up. Before the compared key
// set became the union of both sides, this row was invisible and the
// "holds a projection for a task the corpus does not produce" branch could
// never fire.
func TestDeepVerificationFindsAnOrphanProjectionRow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedPublishableTask(t, engine, "task-real")
	if _, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	generation := activeGenerationOf(t, ctx, engine, testRepository)
	cloneTaskProjectionRow(t, path, generation, "task-real", "task-orphan")

	report, err := engine.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Clean() {
		t.Fatal("an orphan projection row was not detected")
	}
	// The orphan must be NAMED, whichever guard catches it.
	//
	// A row cloned under a new task id is not self-consistent -- its embedded
	// checkpoint still names the original task -- so the snapshot's canonical
	// check fires first and reports the offending task in its detail. That is
	// still an actionable, named finding, which is the property that matters.
	//
	// The union of corpus and served keys covers the other variant: a
	// SELF-CONSISTENT orphan, which is what a buggy writer would actually
	// produce, because ReplaceTaskProjection canonicalizes whatever it is handed
	// and would happily store a coherent row under a wrong key. That variant
	// cannot be constructed here without reimplementing canonicalization in the
	// test, so it is covered by the union logic rather than by this case.
	named := false
	for _, drift := range report.Drift {
		if strings.Contains(drift.Key, "task-orphan") || strings.Contains(drift.Detail, "task-orphan") {
			named = true
		}
	}
	if !named {
		t.Fatalf("drift did not name the orphan row anywhere: %#v", report.Drift)
	}
}

// Drift in a family that has no dedicated digest comparison is still found,
// through the repository snapshot. A rebuild that re-derived every task
// correctly and lost a formula has still drifted.
func TestDeepVerificationFindsDriftOutsideTheTaskFamily(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	indexer, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedPublishableTask(t, indexer, "task-with-formula")
	seedFormula(t, indexer, "build")
	if _, err := indexer.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	generation := activeGenerationOf(t, ctx, indexer, testRepository)

	// Offering a tampered formula through the store API is refused outright --
	// ReplaceFormulaProjection recanonicalizes and the digests disagree -- so the
	// drift has to arrive the way real corruption does, past that guard.
	deleteProjectionRow(t, path, "formula_projections", generation, "formula_id", "build")

	report, err := indexer.VerifyRepository(ctx, testRepository)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Clean() {
		t.Fatal("formula drift was not detected")
	}
	found := false
	for _, drift := range report.Drift {
		if drift.Family == "formula" {
			found = true
		}
	}
	if !found {
		t.Fatalf("drift did not name the formula family: %#v", report.Drift)
	}
}

// The two family lists must not overlap and must not silently omit a family
// that the snapshot actually carries. A "families compared" list that drifted
// from reality would make a clean report a lie about its own scope.
func TestDeepVerifyScopeListsAreDisjointAndComplete(t *testing.T) {
	compared := map[string]bool{}
	for _, family := range deepVerifyFamilies() {
		if compared[family] {
			t.Fatalf("family %q is listed twice as compared", family)
		}
		compared[family] = true
	}
	for _, family := range DeepVerifyUncoveredFamilies() {
		if compared[family] {
			t.Fatalf("family %q is claimed as both compared and uncovered", family)
		}
	}
	// Every family the snapshot renders must be claimed as compared, or the
	// report understates what it checked.
	rendered, err := snapshotFamilies(indexstore.RepositoryProjectionSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	for family := range rendered {
		if !compared[family] {
			t.Errorf("snapshot family %q is compared but not listed in the report scope", family)
		}
	}
}

// injectTaskProjectionDrift rewrites one served projection row through a
// second connection to the same database file, bypassing every guard the store
// applies to its own writers. It models corruption that did not arrive through
// the API: bit rot, a manual edit, a damaged restore.
func injectTaskProjectionDrift(t *testing.T, path, generation, taskID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body []byte
	if err := db.QueryRow(`SELECT record_json FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?`,
		testRepository, generation, taskID).Scan(&body); err != nil {
		t.Fatalf("read projection row: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	// Move the snapshot digest and the revision the comparison reads, leaving
	// the row structurally valid so the drift is genuinely silent.
	record["snapshot_digest"] = strings.Repeat("d", 64)
	record["projection_revision"] = "injected-drift"
	tampered, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE task_projections SET record_json=? WHERE repository=? AND generation_id=? AND task_id=?`,
		tampered, testRepository, generation, taskID); err != nil {
		t.Fatalf("inject drift: %v", err)
	}
}

// deleteTaskProjectionRow removes one served row, leaving every other row
// self-consistent. Only recomputation from the corpus can notice.
func deleteTaskProjectionRow(t *testing.T, path, generation, taskID string) {
	t.Helper()
	deleteProjectionRow(t, path, "task_projections", generation, "task_id", taskID)
}

// cloneTaskProjectionRow copies one served row under a task id the corpus never
// produced, which is what an orphan looks like.
func cloneTaskProjectionRow(t *testing.T, path, generation, sourceTaskID, orphanTaskID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body []byte
	if err := db.QueryRow(`SELECT record_json FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?`,
		testRepository, generation, sourceTaskID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	if key, ok := record["key"].(map[string]any); ok {
		key["task_id"] = orphanTaskID
	}
	cloned, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	// The column list is read from the schema rather than written out, so this
	// keeps working when a later migration adds a column.
	rows, err := db.Query(`PRAGMA table_info(task_projections)`)
	if err != nil {
		t.Fatal(err)
	}
	columns := make([]string, 0, 32)
	for rows.Next() {
		var index int
		var name, columnType string
		var notNull int
		var defaultValue any
		var primaryKey int
		if err := rows.Scan(&index, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	selected := make([]string, 0, len(columns))
	for _, column := range columns {
		switch column {
		case "task_id":
			selected = append(selected, "?")
		case "record_json":
			selected = append(selected, "?")
		default:
			selected = append(selected, column)
		}
	}
	statement := "INSERT INTO task_projections(" + strings.Join(columns, ",") + ") SELECT " +
		strings.Join(selected, ",") + " FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?"
	if _, err := db.Exec(statement, orphanTaskID, cloned, testRepository, generation, sourceTaskID); err != nil {
		t.Fatalf("clone projection row: %v", err)
	}
}

func deleteProjectionRow(t *testing.T, path, table, generation, keyColumn, keyValue string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statement := "DELETE FROM " + table + " WHERE repository=? AND generation_id=? AND " + keyColumn + "=?"
	result, err := db.Exec(statement, testRepository, generation, keyValue)
	if err != nil {
		t.Fatalf("delete %s row: %v", table, err)
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		t.Fatalf("deleted %d rows from %s, want exactly the seeded projection", affected, table)
	}
}

func seedFormula(t *testing.T, indexer *Indexer, formulaID string) {
	t.Helper()
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{
		Schema: protocol.SchemaFormulaV1, FormulaID: formulaID, Name: "Build",
		Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}},
	}, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	event, err := nip34.BuildFormulaEntityEvent(formula, testRepository, time.Unix(50, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign([32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
}

func activeGenerationOf(t *testing.T, ctx context.Context, indexer *Indexer, repository string) string {
	t.Helper()
	var generation string
	if err := indexer.store.View(ctx, func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		generation, found, err = tx.ActiveGeneration(ctx, repository)
		if err == nil && !found {
			t.Fatal("no active generation")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return generation
}
