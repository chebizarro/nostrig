package bdfixture

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func seed(t *testing.T, spec SeedSpec) Fixture {
	t.Helper()
	fixture, err := Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return fixture
}

// The shared fixture must materialize every task it declares, with the
// certified display alias preferred for presentation.
func TestSharedSpecProjectsEveryTask(t *testing.T) {
	fixture := seed(t, SharedSeedSpec(true))

	records := queryTasks(t, fixture)
	got := map[string]bool{}
	for _, record := range records {
		got[record.Key.TaskID] = true
	}
	for _, id := range []string{"task-alpha", "task-beta", "task-gamma", "task-delta"} {
		if !got[id] {
			t.Errorf("task %s was not projected", id)
		}
	}
	alpha, ok := fixture.Task("task-alpha")
	if !ok {
		t.Fatal("task-alpha has no evidence entry")
	}
	if alpha.DisplayAlias != "bd-a3f8" {
		t.Errorf("display alias = %q, want bd-a3f8", alpha.DisplayAlias)
	}
	if alpha.HeadEventID == "" || len(alpha.EventIDs) < 2 {
		t.Errorf("alpha evidence is incomplete: %#v", alpha)
	}
}

// The shared fixture grants coordination authority so display-alias
// certification actually materializes. It previously granted mutation only,
// which refused that one operation and left every reader exercising the
// alias-fallback path while claiming to seed a certified alias.
//
// The refusal plumbing still matters, so the unprivileged spec is exercised
// here as the explicit contrast.
func TestSharedSpecCertifiesTheDisplayAliasAndReportsRefusalWhenUnprivileged(t *testing.T) {
	certified := seed(t, SharedSeedSpec(true))
	if err := certified.RejectionError(); err != nil {
		t.Errorf("the shared spec must materialize every seeded operation: %v", err)
	}
	if len(certified.Rejected) != 0 {
		t.Errorf("rejected = %#v, want none", certified.Rejected)
	}

	// Without coordination authority the certification is refused, reported,
	// and not silently dropped.
	unprivileged := SharedSeedSpec(true)
	unprivileged.Capabilities = []materializer.AuthorityCapability{materializer.CapabilityMutation}
	refused := seed(t, unprivileged)
	if len(refused.Rejected) != 1 {
		t.Fatalf("rejected = %#v, want exactly the display-alias certification", refused.Rejected)
	}
	if refused.RejectionError() == nil {
		t.Error("a refused operation must be reportable as an error")
	}
}

// A seeded index is a pure function of its spec: the same spec must produce
// the same events, so goldens captured against it stay stable.
func TestSeedIsDeterministic(t *testing.T) {
	first := seed(t, SharedSeedSpec(true))
	second := seed(t, SharedSeedSpec(true))

	for id, evidence := range first.Tasks {
		other, ok := second.Tasks[id]
		if !ok {
			t.Fatalf("second seed is missing %s", id)
		}
		if evidence.HeadEventID != other.HeadEventID {
			t.Errorf("%s head = %s and %s across identical seeds", id, evidence.HeadEventID, other.HeadEventID)
		}
	}
}

// Insertion order is evidence plumbing, not semantics: the projected task set
// must not depend on it.
func TestReversedIngestionProjectsTheSameTasks(t *testing.T) {
	forward := queryTasks(t, seed(t, SharedSeedSpec(true)))

	spec := SharedSeedSpec(true)
	spec.Reversed = true
	reversed := queryTasks(t, seed(t, spec))

	if len(forward) != len(reversed) {
		t.Fatalf("forward projected %d tasks, reversed projected %d", len(forward), len(reversed))
	}
	for index := range forward {
		if forward[index].Key.TaskID != reversed[index].Key.TaskID {
			t.Errorf("position %d = %s forward, %s reversed", index,
				forward[index].Key.TaskID, reversed[index].Key.TaskID)
		}
		if forward[index].SnapshotDigest != reversed[index].SnapshotDigest {
			t.Errorf("%s snapshot digest differs across insertion orders", forward[index].Key.TaskID)
		}
	}
}

// Coverage is the difference between an authoritative read and an unproven
// one, so the flag must actually reach the store.
func TestCompletenessIsRecordedOnlyWhenDeclared(t *testing.T) {
	for _, complete := range []bool{true, false} {
		fixture := seed(t, SharedSeedSpec(complete))
		var coverage []indexstore.Coverage
		withStore(t, fixture, func(tx indexstore.ReadTx) error {
			var err error
			coverage, err = tx.Coverage(context.Background(), fixture.Repository)
			return err
		})
		if complete && len(coverage) == 0 {
			t.Error("a complete fixture must record proven coverage")
		}
		if !complete && len(coverage) != 0 {
			t.Errorf("an incomplete fixture must record no coverage, got %d rows", len(coverage))
		}
	}
}

// Dependencies, comments, and memories must materialize through the same
// projection path a real operation would take.
func TestDependenciesCommentsAndMemoriesMaterialize(t *testing.T) {
	spec := SharedSeedSpec(true)
	spec.Dependencies = []DependencySeed{
		{EdgeID: "edge-one", Source: "task-alpha", Target: "task-beta", Type: "blocks", CreatedAt: 500},
	}
	spec.Capabilities = []materializer.AuthorityCapability{
		materializer.CapabilityMutation, materializer.CapabilityCoordination,
	}
	spec.Comments = []CommentSeed{{TaskID: "task-alpha", Body: "review note", CreatedAt: 600}}
	spec.Memories = []MemorySeed{
		{Key: "fixture-key", Title: "Fixture", Body: "remembered body", CreatedAt: 700},
	}
	fixture := seed(t, spec)

	var dependencies []indexstore.DependencyRecord
	var comments []indexstore.CommentProjection
	var memories []indexstore.MemoryRecord
	withStore(t, fixture, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(context.Background(), fixture.Repository)
		if err != nil {
			return err
		}
		key := indexstore.TaskKey{Repository: fixture.Repository, TaskID: "task-alpha"}
		record, _, err := tx.Task(context.Background(), key, generation)
		if err != nil {
			return err
		}
		dependencies = record.Dependencies
		if comments, err = tx.ListComments(context.Background(), key, generation, indexstore.CommentQuery{}); err != nil {
			return err
		}
		memories, err = tx.ListMemories(context.Background(), generation, indexstore.MemoryQuery{Repository: fixture.Repository})
		return err
	})

	if len(dependencies) != 1 || dependencies[0].TargetTaskID != "task-beta" {
		t.Errorf("dependencies = %#v, want one blocks edge onto task-beta", dependencies)
	}
	if len(comments) != 1 || comments[0].Current.Body != "review note" {
		t.Errorf("comments = %#v, want the seeded review note", comments)
	}
	if len(memories) != 1 || memories[0].Snapshot.Key != "fixture-key" {
		t.Errorf("memories = %#v, want the seeded fixture-key memory", memories)
	}
	if fixture.MemoryIDs["fixture-key"] == "" {
		t.Error("the derived memory ID must be reported for assertions")
	}
	if err := fixture.RejectionError(); err != nil {
		t.Errorf("every seeded operation must land here: %v", err)
	}
}

// The compatibility shell must discover Manifest configuration only. A fixture
// that wrote a Beads projection would let a test pass for the wrong reason.
func TestSeedWritesNoBeadsProjection(t *testing.T) {
	root := t.TempDir()
	fixture, err := Seed(context.Background(), filepath.Join(root, "index.db"), SharedSeedSpec(true))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == ".beads" {
			t.Fatal("the fixture must never write a Beads projection")
		}
	}
	if fixture.Env["MANIFEST_INDEX_DB"] != fixture.IndexPath {
		t.Errorf("env index db = %q, want %q", fixture.Env["MANIFEST_INDEX_DB"], fixture.IndexPath)
	}
	if fixture.Env["MANIFEST_REPO_ADDR"] != fixture.Repository {
		t.Errorf("env repo addr = %q, want %q", fixture.Env["MANIFEST_REPO_ADDR"], fixture.Repository)
	}
}

// A spec that cannot produce deterministic evidence must fail at seed time,
// not produce a subtly order-dependent index.
func TestSeedRejectsUnusableSpecs(t *testing.T) {
	cases := map[string]SeedSpec{
		"no tasks": {},
		"duplicate base": {Tasks: []TaskSeed{
			{ID: "one", Title: "One", Status: "open", Category: protocol.StatusUnstarted, Base: 10},
			{ID: "two", Title: "Two", Status: "open", Category: protocol.StatusUnstarted, Base: 10},
		}},
		"unknown dependency source": {
			Tasks: []TaskSeed{{ID: "one", Title: "One", Status: "open", Category: protocol.StatusUnstarted, Base: 10}},
			Dependencies: []DependencySeed{
				{EdgeID: "edge", Source: "missing", Target: "one", Type: "blocks", CreatedAt: 20},
			},
		},
		"comment on unknown task": {
			Tasks:    []TaskSeed{{ID: "one", Title: "One", Status: "open", Category: protocol.StatusUnstarted, Base: 10}},
			Comments: []CommentSeed{{TaskID: "missing", Body: "orphan", CreatedAt: 20}},
		},
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Seed(context.Background(), filepath.Join(t.TempDir(), "index.db"), spec); err == nil {
				t.Fatal("expected the spec to be rejected")
			}
		})
	}
}

// Evidence event IDs must be the real signed identifiers, so an assertion can
// join them against operation history.
func TestEventIDsAreRealSignedIdentifiers(t *testing.T) {
	fixture := seed(t, SharedSeedSpec(true))
	alpha, _ := fixture.Task("task-alpha")
	for _, id := range alpha.EventIDs {
		if len(id) != 64 {
			t.Errorf("event id %q is not a 32-byte hex identifier", id)
		}
	}
	var found bool
	withStore(t, fixture, func(tx indexstore.ReadTx) error {
		record, ok, err := tx.ValidEvent(context.Background(), alpha.HeadEventID)
		if err != nil {
			return err
		}
		found = ok && record.EventID == alpha.HeadEventID
		return nil
	})
	if !found {
		t.Errorf("head event %s is not recorded as a valid event", alpha.HeadEventID)
	}
}

func queryTasks(t *testing.T, fixture Fixture) []indexstore.TaskRecord {
	t.Helper()
	var page indexstore.TaskPage
	withStore(t, fixture, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(context.Background(), fixture.Repository)
		if err != nil {
			return err
		}
		if !ok {
			t.Fatal("the seeded index has no active generation")
		}
		page, err = tx.QueryTasks(context.Background(), generation, indexstore.TaskQuery{
			Repository: fixture.Repository, Sort: indexstore.TaskSortTaskID,
		})
		return err
	})
	return page.Tasks
}

func withStore(t *testing.T, fixture Fixture, read func(indexstore.ReadTx) error) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), fixture.IndexPath, indexsqlite.Options{})
	if err != nil {
		t.Fatalf("open %s: %v", fixture.IndexPath, err)
	}
	defer store.Close()
	if err := store.View(context.Background(), read); err != nil {
		t.Fatalf("read index: %v", err)
	}
}

var _ = json.Marshal
