package indexer

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexpostgres "github.com/chebizarro/nostrig/internal/indexstore/postgres"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
)

var crossBackendSchema atomic.Uint64

// openCrossBackendPostgres gives one store its own schema on the acceptance
// database, so a run is repeatable and leaves nothing behind.
func openCrossBackendPostgres(t *testing.T, dsn string) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("crossbackend_%d_%d", os.Getpid(), crossBackendSchema.Add(1))
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	admin.Close()
	t.Cleanup(func() {
		cleanup, err := sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		defer cleanup.Close()
		_, _ = cleanup.ExecContext(context.Background(), `DROP SCHEMA `+name+` CASCADE`)
	})
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	store, err := indexpostgres.Open(ctx, indexpostgres.Options{DSN: dsn + separator + "search_path=" + name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// projectRepository ingests one canonical event stream into one store and
// returns the repository projection snapshot it produced.
func projectRepository(t *testing.T, store indexstore.Store, scenario *cycleScenario) indexstore.RepositoryProjectionSnapshot {
	t.Helper()
	ctx := context.Background()
	auth := &cycleTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	ingestAll(t, idx, scenario.events)

	var snapshot indexstore.RepositoryProjectionSnapshot
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		snapshot, err = tx.RepositoryProjectionSnapshot(ctx, scenario.repository, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// TestSQLiteAndPostgresProjectByteIdentically is the property the hosted store
// exists to preserve.
//
// A projection is disposable and rebuildable, but it is not arbitrary: the same
// canonical event stream must fold to the same answer wherever it is held,
// because callers compare projection snapshots across workspaces to decide
// whether an index is current. A backend that folded to a merely equivalent
// answer -- the same tasks in a different order, an integer where a string was,
// a timestamp rounded differently -- would break that comparison while looking
// correct in isolation.
//
// Comparing the serialized snapshot rather than the struct is deliberate: bytes
// are what a caller actually exchanges.
func TestSQLiteAndPostgresProjectByteIdentically(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv(indexpostgres.DSNEnv))
	if dsn == "" {
		t.Skipf("%s is not set; run `make acceptance-postgres`", indexpostgres.DSNEnv)
	}
	ctx := context.Background()

	scenario := newCycleScenario(t)
	scenario.build(t)

	sqliteStore, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "crossbackend.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqliteStore.Close() })

	sqliteSnapshot := projectRepository(t, sqliteStore, scenario)
	postgresSnapshot := projectRepository(t, openCrossBackendPostgres(t, dsn), scenario)

	sqliteBytes, err := json.Marshal(sqliteSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	postgresBytes, err := json.Marshal(postgresSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sqliteBytes, postgresBytes) {
		t.Fatalf("projection snapshots differ across backends\nsqlite:   %s\npostgres: %s", sqliteBytes, postgresBytes)
	}
	// A corpus that projected nothing would satisfy byte-equality vacuously.
	if len(sqliteSnapshot.Cycles) == 0 || len(sqliteBytes) < 128 {
		t.Fatalf("cross-backend comparison ran on an empty projection: %s", sqliteBytes)
	}
}

// TestStreamingRebuildIsByteIdenticalOnPostgres proves the streaming rebuild on
// the hosted backend, not only on SQLite.
//
// The streaming fold asks the store for a grouped total order and hashes its
// input-set digest in that order, so the digest and the projection both depend
// on how the backend orders text. That is the coupling worth testing across
// backends: a database whose task IDs sorted by locale rather than by bytes
// would group the same corpus into the same entities but visit them in a
// different order, and would produce a different digest for identical history.
func TestStreamingRebuildIsByteIdenticalOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv(indexpostgres.DSNEnv))
	if dsn == "" {
		t.Skipf("%s is not set; run `make acceptance-postgres`", indexpostgres.DSNEnv)
	}
	ctx := context.Background()
	const (
		tasks          = 40
		deepOperations = 9
		ceiling        = 8
	)
	events := streamingCorpus(t, tasks, deepOperations)
	if int64(len(events)) < ceiling*10 {
		t.Fatalf("corpus of %d events is not 10x the ceiling of %d", len(events), ceiling)
	}

	run := func(store indexstore.Store, pageSize int) (RebuildResult, []byte) {
		engine, err := New(store, &testAuthorizer{result: allowAuthorization()}, nil, Options{
			MaxRebuildEvents: ceiling,
			ReplayPageSize:   pageSize,
			Materializer:     materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		ingestAll(t, engine, events)
		result, err := engine.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil || !result.Activated {
			t.Fatalf("activated=%v err=%v", result.Activated, err)
		}
		return result, projectionBytes(t, store, testRepository)
	}

	sqliteStore, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "streaming.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqliteStore.Close() })

	// Different page sizes on purpose: the two backends must agree on the fold,
	// not merely on how they happened to be paged.
	sqliteResult, sqliteBytes := run(sqliteStore, 7)
	postgresResult, postgresBytes := run(openCrossBackendPostgres(t, dsn), 5)

	if sqliteResult.InputSetDigest != postgresResult.InputSetDigest {
		t.Fatalf("input set digest differs across backends: sqlite=%q postgres=%q",
			sqliteResult.InputSetDigest, postgresResult.InputSetDigest)
	}
	if string(sqliteBytes) != string(postgresBytes) {
		t.Fatalf("projections differ across backends\nsqlite:   %s\npostgres: %s", sqliteBytes, postgresBytes)
	}
	// The memory bound holds on both, and is the largest entity rather than the
	// corpus on both.
	for name, result := range map[string]RebuildResult{"sqlite": sqliteResult, "postgres": postgresResult} {
		if result.PeakEntityInputs != deepOperations {
			t.Fatalf("%s peak entity inputs=%d, want exactly %d", name, result.PeakEntityInputs, deepOperations)
		}
		if len(result.CeilingAdvisories) != 1 {
			t.Fatalf("%s advisories=%+v, want one", name, result.CeilingAdvisories)
		}
	}
	if len(sqliteBytes) < 128 {
		t.Fatalf("comparison ran on nothing: %s", sqliteBytes)
	}
}
