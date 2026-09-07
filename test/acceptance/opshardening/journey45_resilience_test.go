package opshardening

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// JOURNEY 4 — corruption detection and recovery.
//
// Drift is injected with raw SQL because the store REPAIRS anything offered
// through its own writers: ReplaceTaskProjection recanonicalizes every record it
// is handed, so a tampered row cannot be stored through the API. What deep
// verification exists to catch is the class that bypasses that guard, and the
// test has to arrive the same way.
func TestJourney4CorruptionIsNamedThenRecovered(t *testing.T) {
	journey(t, 4, "injected drift is named by index verify --deep and recovered by rebuild")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "corruption")
	w.publishBatch(t, 3)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}
	relays := []string{"wss://a.example"}

	machine := openWorkspace(t, filepath.Join(root, "index"), fetcher, relays, indexer.Options{})
	defer machine.close()
	machine.ingestAll(t, w.operations, relays[0])
	machine.recordCoverage(t, w.repository, relays, indexstore.CompletenessComplete, "")
	machine.rebuild(t, w.repository)

	healthy := machine.fingerprint(t, w.repository)
	generation := machine.activeGeneration(t, w.repository)

	// A clean corpus verifies clean, which is what makes a later finding mean
	// something.
	clean, err := machine.engine.VerifyRepository(ctx, w.repository)
	if err != nil {
		t.Fatalf("verify clean corpus: %v", err)
	}
	if !clean.Clean() {
		t.Fatalf("a clean corpus reported drift: %#v", clean.Drift)
	}

	// --- Inject drift past every guard. ---
	corruptTaskRow(t, machine.path, w.repository, generation, "task-01")

	drifted, err := machine.engine.VerifyRepository(ctx, w.repository)
	if err != nil {
		t.Fatalf("verify corrupted index: %v", err)
	}
	if drifted.Clean() {
		t.Fatal("injected drift was not detected: silent drift is a real defect")
	}
	named := false
	for _, entry := range drifted.Drift {
		if strings.Contains(entry.Key, "task-01") || strings.Contains(entry.Detail, "task-01") {
			named = true
			if entry.Detail == "" {
				t.Fatalf("drift=%+v, want a stated reason", entry)
			}
		}
	}
	if !named {
		t.Fatalf("drift did not name the corrupted task: %#v", drifted.Drift)
	}
	t.Logf("drift named: %d finding(s), first=%+v", len(drifted.Drift), drifted.Drift[0])

	// --- Recovery: a rebuild re-derives the projection from retained events. ---
	//
	// The retained events were never touched, which is the whole reason a
	// projection can be called disposable.
	if events := retainedCount(t, machine, w.repository); events != len(w.operations) {
		t.Fatalf("retained events=%d, want the corpus intact at %d", events, len(w.operations))
	}
	machine.rebuild(t, w.repository)
	recovered := machine.fingerprint(t, w.repository)
	if !bytes.Equal(healthy.Bytes, recovered.Bytes) {
		t.Fatalf("recovery is not byte-identical to the pre-corruption index:\n before %s\n after  %s",
			healthy.Digest, recovered.Digest)
	}
	after, err := machine.engine.VerifyRepository(ctx, w.repository)
	if err != nil {
		t.Fatalf("verify after recovery: %v", err)
	}
	if !after.Clean() {
		t.Fatalf("drift survived the rebuild: %#v", after.Drift)
	}

	// And byte-identical to a fresh index built from the same events, which is
	// the stronger claim: recovery did not merely restore a previous state, it
	// reproduced the one the corpus determines.
	fresh := openWorkspace(t, filepath.Join(root, "fresh"), fetcher, relays, indexer.Options{})
	defer fresh.close()
	fresh.ingestAll(t, w.operations, relays[0])
	fresh.recordCoverage(t, w.repository, relays, indexstore.CompletenessComplete, "")
	fresh.rebuild(t, w.repository)
	if !bytes.Equal(fresh.fingerprint(t, w.repository).Bytes, recovered.Bytes) {
		t.Fatal("the recovered index differs from a fresh build of the same corpus")
	}
	t.Logf("recovered byte-identically: %s", recovered.Digest)
}

// JOURNEY 5 — multi-tenant kill test.
//
// Two repositories share one coordinator and one index file, which is how a
// real multi-tenant deployment runs. Repository A is broken catastrophically --
// a fold panic AND corrupted served rows -- and repository B must be unaffected
// in every way that matters: it keeps serving byte-identically, it accepts new
// writes, and its own deep verification stays clean.
func TestJourney5OneTenantsCatastropheDoesNotTouchAnother(t *testing.T) {
	journey(t, 5, "one repository's catastrophic failure leaves another serving byte-identically")
	ctx := context.Background()
	root := t.TempDir()
	tenantA := newWorld(t, "tenant-a")
	tenantA.publishBatch(t, 2)
	tenantB := newWorld(t, "tenant-b")
	tenantB.publishBatch(t, 3)
	// One fetcher serving both owners' policies: one coordinator, two tenants.
	fetcher := &policyFetcher{events: []*gonostr.Event{tenantA.policy, tenantB.policy}}
	relays := []string{"wss://a.example"}

	directory := filepath.Join(root, "shared")
	shared := openWorkspace(t, directory, fetcher, relays, indexer.Options{})
	defer shared.close()
	shared.ingestAll(t, tenantA.operations, relays[0])
	shared.ingestAll(t, tenantB.operations, relays[0])
	shared.recordCoverage(t, tenantA.repository, relays, indexstore.CompletenessComplete, "")
	shared.recordCoverage(t, tenantB.repository, relays, indexstore.CompletenessComplete, "")
	shared.rebuild(t, tenantA.repository)
	shared.rebuild(t, tenantB.repository)

	beforeB := shared.fingerprint(t, tenantB.repository)
	generationB := shared.activeGeneration(t, tenantB.repository)
	if got := shared.taskCount(t, tenantB.repository); got != 3 {
		t.Fatalf("tenant B serves %d tasks, want 3", got)
	}

	// --- CATASTROPHE 1: a fold panic in repository A. ---
	panicking := &tenantPanicStore{Store: shared.store, repository: tenantA.repository, armed: true}
	panicEngine, err := indexer.New(panicking,
		localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, relays, shared.store), nil,
		indexer.Options{Materializer: materializerConfig()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = panicEngine.RebuildRepository(ctx, tenantA.repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if !indexer.IsRepositoryFoldFailure(err) {
		t.Fatalf("err=%v, want repository A's panic contained to repository A", err)
	}
	var foldPanic *indexer.FoldPanicError
	if !errors.As(err, &foldPanic) || foldPanic.Repository != tenantA.repository {
		t.Fatalf("err=%v, want the failure attributed to repository A", err)
	}

	// --- CATASTROPHE 2: corrupted served rows in repository A. ---
	generationA := shared.activeGeneration(t, tenantA.repository)
	corruptTaskRow(t, shared.path, tenantA.repository, generationA, "task-00")

	// Repository A is genuinely broken: its own read is refused rather than
	// served as if it were fine.
	if err := shared.store.View(ctx, func(tx indexstore.ReadTx) error {
		_, _, readErr := tx.Task(ctx, indexstore.TaskKey{Repository: tenantA.repository, TaskID: "task-00"}, generationA)
		return readErr
	}); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("err=%v, want repository A's corrupt row refused", err)
	}

	// --- Repository B is untouched. ---
	if after := shared.fingerprint(t, tenantB.repository); !bytes.Equal(beforeB.Bytes, after.Bytes) {
		t.Fatalf("repository A's catastrophe changed repository B's projections:\n before %s\n after  %s",
			beforeB.Digest, after.Digest)
	}
	if active := shared.activeGeneration(t, tenantB.repository); active != generationB {
		t.Fatalf("repository B's active generation moved to %s", active)
	}
	if got := shared.taskCount(t, tenantB.repository); got != 3 {
		t.Fatalf("repository B serves %d tasks after A broke, want 3", got)
	}
	// B still accepts writes. A whole task, not a bare field: a single field/set
	// with no lifecycle transition is an incomplete task and does not project,
	// so asserting on one would have been asserting on nothing.
	lateTitle := tenantB.operation(t, 400, "task-late", protocol.OpFieldSet, "title", "Late task")
	lateLifecycle := tenantB.operation(t, 401, "task-late", protocol.OpLifecycleTransition, "",
		materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted},
		lateTitle.ID.Hex())
	tenantB.operations = append(tenantB.operations, lateTitle, lateLifecycle)
	shared.ingestAll(t, []*gonostr.Event{lateTitle, lateLifecycle}, relays[0])
	shared.rebuild(t, tenantB.repository)
	if got := shared.taskCount(t, tenantB.repository); got != 4 {
		t.Fatalf("repository B serves %d tasks after a new write, want 4", got)
	}
	// And B's own deep verification is clean: A's corruption is not B's.
	reportB, err := shared.engine.VerifyRepository(ctx, tenantB.repository)
	if err != nil {
		t.Fatalf("verify tenant B: %v", err)
	}
	if !reportB.Clean() {
		t.Fatalf("repository B reported drift caused by repository A: %#v", reportB.Drift)
	}
	t.Logf("tenant isolation held: A contained (%s), B serving %d tasks and verifying clean",
		foldPanic.Repository, shared.taskCount(t, tenantB.repository))

	// Repository A is itself recoverable: its retained events were never
	// touched, so a rebuild through a healthy engine restores it.
	shared.rebuild(t, tenantA.repository)
	reportA, err := shared.engine.VerifyRepository(ctx, tenantA.repository)
	if err != nil {
		t.Fatalf("verify tenant A after recovery: %v", err)
	}
	if !reportA.Clean() {
		t.Fatalf("repository A did not recover: %#v", reportA.Drift)
	}
	t.Logf("tenant A recovered by rebuild from its own retained events")
}

// tenantPanicStore panics inside the fold for exactly one repository.
type tenantPanicStore struct {
	indexstore.Store
	repository string
	armed      bool
}

func (s *tenantPanicStore) Write(ctx context.Context, fn func(indexstore.WriteTx) error) error {
	return s.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		return fn(&tenantPanicWriteTx{WriteTx: tx, owner: s})
	})
}

type tenantPanicWriteTx struct {
	indexstore.WriteTx
	owner *tenantPanicStore
}

func (tx *tenantPanicWriteTx) ReplaceTaskProjection(ctx context.Context, record indexstore.TaskRecord, expected uint64) (uint64, error) {
	if tx.owner.armed && record.Key.Repository == tx.owner.repository {
		panic("fold bug reached by " + record.Key.Repository)
	}
	return tx.WriteTx.ReplaceTaskProjection(ctx, record, expected)
}

// corruptTaskRow rewrites one served row through a second connection to the
// same file, bypassing every guard the store applies to its own writers.
func corruptTaskRow(t *testing.T, path, repository, generation, taskID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var body []byte
	if err := db.QueryRow(`SELECT record_json FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?`,
		repository, generation, taskID).Scan(&body); err != nil {
		t.Fatalf("read row for %s/%s: %v", repository, taskID, err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record["snapshot_digest"] = strings.Repeat("d", 64)
	record["projection_revision"] = "injected-drift"
	tampered, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.Exec(`UPDATE task_projections SET record_json=? WHERE repository=? AND generation_id=? AND task_id=?`,
		tampered, repository, generation, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		t.Fatalf("corrupted %d rows, want exactly one", affected)
	}
}

func retainedCount(t *testing.T, machine *workspace, repository string) int {
	t.Helper()
	var count int
	if err := machine.store.View(context.Background(), func(tx indexstore.ReadTx) error {
		events, err := tx.ListValidEvents(context.Background(), repository, indexstore.ValidEventQuery{})
		count = len(events)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return count
}
