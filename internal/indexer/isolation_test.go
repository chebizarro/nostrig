package indexer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// tenantB is a second repository sharing one coordinator and one index file
// with testRepository, which is how a real multi-tenant coordinator runs.
const tenantB = "30617:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb:manifest/other"

// panicOnRepositoryStore panics inside the fold for exactly one repository,
// modelling a bug reached by one tenant's data.
type panicOnRepositoryStore struct {
	indexstore.Store
	repository string
	armed      bool
}

func (s *panicOnRepositoryStore) Write(ctx context.Context, fn func(indexstore.WriteTx) error) error {
	return s.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		return fn(&panicOnRepositoryWriteTx{WriteTx: tx, owner: s})
	})
}

type panicOnRepositoryWriteTx struct {
	indexstore.WriteTx
	owner *panicOnRepositoryStore
}

func (tx *panicOnRepositoryWriteTx) ReplaceTaskProjection(ctx context.Context, record indexstore.TaskRecord, expected uint64) (uint64, error) {
	if tx.owner.armed && record.Key.Repository == tx.owner.repository {
		panic("fold bug reached by " + record.Key.Repository)
	}
	return tx.WriteTx.ReplaceTaskProjection(ctx, record, expected)
}

// One repository's fold panic must not affect another repository's projections
// or reads.
//
// Before the containment barrier this test could not exist: the panic unwound
// out of the fold, past every repository boundary, and terminated the process,
// so "repository B is unaffected" was not a property the coordinator had. The
// panic is a fold bug reached by one tenant's data, which is the realistic
// shape -- a malformed payload that got past validation, a nil map in one
// entity family's reducer.
func TestOneRepositoryFoldPanicLeavesOtherTenantsServing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	base, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	guarded := &panicOnRepositoryStore{Store: base, repository: testRepository}
	engine, err := New(guarded, &testAuthorizer{result: allowAuthorization()}, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Both tenants are healthy first.
	seedPublishableTask(t, engine, "task-tenant-a")
	seedTenantTask(t, engine, tenantB, "task-tenant-b")
	if _, err := engine.RebuildRepository(ctx, tenantB, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatalf("tenant B rebuild: %v", err)
	}
	generationB := activeGenerationOf(t, ctx, engine, tenantB)
	beforeB := projectionFingerprint(t, ctx, base, tenantB, generationB)

	// Now break repository A catastrophically.
	guarded.armed = true
	_, err = engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if !IsRepositoryFoldFailure(err) {
		t.Fatalf("err=%v, want repository A's failure contained to repository A", err)
	}
	var foldPanic *FoldPanicError
	if !errors.As(err, &foldPanic) || foldPanic.Repository != testRepository {
		t.Fatalf("err=%v, want the failure attributed to repository A", err)
	}

	// Repository B must still SERVE reads, byte-identically.
	if after := projectionFingerprint(t, ctx, base, tenantB, generationB); after != beforeB {
		t.Fatalf("repository A's failure changed repository B's projections:\n before %s\n after  %s", beforeB, after)
	}
	if active := activeGenerationOf(t, ctx, engine, tenantB); active != generationB {
		t.Fatalf("repository B's active generation moved to %s", active)
	}

	// And must still ACCEPT writes.
	guarded.armed = false
	seedTenantTask(t, engine, tenantB, "task-tenant-b2")
	rebuildB, err := engine.RebuildRepository(ctx, tenantB, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !rebuildB.Activated {
		t.Fatalf("repository B could not accept a write after A failed: activated=%v err=%v", rebuildB.Activated, err)
	}
	if !containsTask(t, ctx, base, tenantB, rebuildB.Generation, "task-tenant-b2") {
		t.Fatal("repository B's new write is not being served")
	}

	// Repository A's own state is unharmed too: the panic happened before
	// activation, so A keeps serving whatever it served before.
	verifyB, err := engine.VerifyRepository(ctx, tenantB)
	if err != nil {
		t.Fatalf("verify tenant B: %v", err)
	}
	if !verifyB.Clean() {
		t.Fatalf("repository B drifted because of repository A: %#v", verifyB.Drift)
	}
}

// Corrupting one repository's served rows must not make another repository's
// reads fail. The two share one database file and one connection pool, so this
// is the case where a physical coupling could become a logical one.
func TestOneRepositoryRowCorruptionDoesNotBreakAnotherTenantsReads(t *testing.T) {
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
	seedPublishableTask(t, engine, "task-corrupt-a")
	seedTenantTask(t, engine, tenantB, "task-healthy-b")
	if _, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RebuildRepository(ctx, tenantB, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	generationA := activeGenerationOf(t, ctx, engine, testRepository)
	generationB := activeGenerationOf(t, ctx, engine, tenantB)
	beforeB := projectionFingerprint(t, ctx, store, tenantB, generationB)

	corruptProjectionRow(t, path, testRepository, generationA, "task-corrupt-a")

	// Repository A's read is refused, which is correct: a row that disagrees
	// with itself must never be served as if it were fine.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, _, readErr := tx.Task(ctx, indexstore.TaskKey{Repository: testRepository, TaskID: "task-corrupt-a"}, generationA)
		return readErr
	}); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("err=%v, want repository A's corrupt row refused", err)
	}
	// Repository B is untouched.
	if after := projectionFingerprint(t, ctx, store, tenantB, generationB); after != beforeB {
		t.Fatal("repository A's corruption changed repository B's projections")
	}
	if !containsTask(t, ctx, store, tenantB, generationB, "task-healthy-b") {
		t.Fatal("repository B stopped serving after repository A was corrupted")
	}
	// And a deep verification of B is still clean: A's corruption is not B's.
	report, err := engine.VerifyRepository(ctx, tenantB)
	if err != nil {
		t.Fatalf("verify tenant B: %v", err)
	}
	if !report.Clean() {
		t.Fatalf("repository B reported drift caused by repository A: %#v", report.Drift)
	}
}

func seedTenantTask(t *testing.T, engine *Indexer, repository, taskID string) {
	t.Helper()
	title := tenantOperation(t, repository, 10, taskID, protocol.OpFieldSet, "title", "seed")
	lifecycle := tenantOperation(t, repository, 20, taskID, protocol.OpLifecycleTransition, "",
		materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	for _, event := range []*gonostr.Event{title, lifecycle} {
		if _, err := engine.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
			t.Fatalf("ingest into %s: %v", repository, err)
		}
	}
}

func tenantOperation(t *testing.T, repository string, createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	rawValue, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: repository, TaskID: taskID,
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), Parents: append([]string(nil), parents...),
		Field: field, Value: rawValue,
	}
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainTask.Topic()},
			{protocol.TagOp, string(op)},
			{protocol.TagAddress, repository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	if err := event.Sign([32]byte{2}); err != nil {
		t.Fatal(err)
	}
	return event
}

func containsTask(t *testing.T, ctx context.Context, store indexstore.Store, repository, generation, taskID string) bool {
	t.Helper()
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		_, found, err = tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: taskID}, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func corruptProjectionRow(t *testing.T, path, repository, generation, taskID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body []byte
	if err := db.QueryRow(`SELECT record_json FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?`,
		repository, generation, taskID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record["snapshot_digest"] = strings.Repeat("e", 64)
	tampered, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE task_projections SET record_json=? WHERE repository=? AND generation_id=? AND task_id=?`,
		tampered, repository, generation, taskID); err != nil {
		t.Fatal(err)
	}
}
