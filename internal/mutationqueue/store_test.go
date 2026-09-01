package mutationqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/mutationqueue"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func openStore(t *testing.T, root string) *mutationqueue.Store {
	t.Helper()
	store, err := mutationqueue.Open(root)
	if err != nil {
		t.Fatalf("open queue: %v", err)
	}
	store.LockTimeout = 2 * time.Second
	return store
}

func stateDir(root string) string {
	return filepath.Join(root, statepath.CanonicalDir)
}

// The whole point of the queue is that an intent survives the process that
// created it, so the round trip through the file is the primary contract.
func TestEnqueueSurvivesReopen(t *testing.T) {
	root := t.TempDir()
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_100_000, 0))

	stored, existed, err := openStore(t, root).Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if existed {
		t.Fatal("a first enqueue must not report an existing record")
	}
	if stored.State != mutationqueue.StatePending || stored.Version != 1 {
		t.Fatalf("stored entry = %s v%d, want pending v1", stored.State, stored.Version)
	}

	reopened := openStore(t, root)
	loaded, err := reopened.Get(context.Background(), entry.QueueID)
	if err != nil {
		t.Fatalf("get after reopen: %v", err)
	}
	if loaded.QueueID != entry.QueueID || loaded.PublishedEventID != entry.PublishedEventID {
		t.Fatal("reopened entry lost its request identity")
	}
	if string(loaded.InnerEventJSON) != string(stored.InnerEventJSON) {
		t.Fatal("reopened entry lost its exact request bytes")
	}

	info, err := os.Stat(reopened.QueuePath())
	if err != nil {
		t.Fatalf("stat queue: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("queue mode = %v, want 0600", info.Mode().Perm())
	}
	assertNoStrayFiles(t, stateDir(root))
}

func assertNoStrayFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read state dir: %v", err)
	}
	allowed := map[string]bool{
		mutationqueue.QueueFileName: true,
		mutationqueue.LockFileName:  true,
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] {
			t.Errorf("unexpected file left in state directory: %s", entry.Name())
		}
	}
}

// Inspecting a workspace that has never queued anything must leave no trace,
// so a read can never be mistaken for local intent.
func TestReadsCreateNoState(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entries, err := store.List(context.Background(), mutationqueue.Filter{})
	if err != nil {
		t.Fatalf("list empty queue: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected an empty queue, got %d entries", len(entries))
	}
	if _, err := store.Get(context.Background(), entries2ID()); !errors.Is(err, mutationqueue.ErrNotFound) {
		t.Fatalf("get on an empty queue = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(stateDir(root)); !os.IsNotExist(err) {
		t.Fatalf("reading a queue created state: %v", err)
	}
}

func entries2ID() string {
	return "0000000000000000000000000000000000000000000000000000000000000001"
}

// Re-running the same command with the same signed bytes must be a no-op. The
// queue id is the request event id precisely so a retry cannot double-queue.
func TestEnqueueIsIdempotentForIdenticalBytes(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-comment-add", map[string]any{
		"task_id": "task-1", "base_event_id": "rev-1", "repo_addr": testRepository, "body": "offline note",
	}, time.Unix(1_700_100_100, 0))

	if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	stored, existed, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}
	if !existed {
		t.Fatal("re-enqueueing identical bytes must report the existing record")
	}
	if stored.Version != 1 {
		t.Fatalf("idempotent enqueue bumped the version to %d", stored.Version)
	}
	all, err := store.List(context.Background(), mutationqueue.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("expected one entry, got %d", len(all))
	}
}

// One identifier must never describe two different requests: silently keeping
// either one would make the queue lie about what will be published.
func TestEnqueueRefusesConflictingBytes(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_100_200, 0))
	if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	other := newSignedEntry(t, "task-update", updateParams("task-2"), time.Unix(1_700_100_300, 0))
	conflicting := entry
	conflicting.GiftWrapEventJSON = other.GiftWrapEventJSON
	conflicting.PublishedEventID = other.PublishedEventID
	if _, _, err := store.Enqueue(context.Background(), conflicting); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("conflicting bytes under one queue id = %v, want ErrIntegrity", err)
	}
}

// The store is fail-closed on its own: an online-only mutation is refused
// before any durable state exists, even if a caller skipped the CLI gate.
func TestOnlineOnlyOperationsAreRefusedBeforeStorage(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-claim", map[string]any{
		"task_id": "task-1", "base_event_id": "rev-1", "repo_addr": testRepository, "claimer": "agent",
	}, time.Unix(1_700_100_400, 0))

	_, _, err := store.Enqueue(context.Background(), entry)
	if !errors.Is(err, taskfabric.ErrQueueIneligible) {
		t.Fatalf("enqueueing a claim = %v, want a queue eligibility refusal", err)
	}
	if _, statErr := os.Stat(store.QueuePath()); !os.IsNotExist(statErr) {
		t.Fatalf("a refused enqueue created durable state: %v", statErr)
	}
}

func TestEnqueueRefusesUnreviewedUpdateFields(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", map[string]any{
		"task_id": "task-1", "base_event_id": "rev-1", "repo_addr": testRepository, "status": "closed",
	}, time.Unix(1_700_100_500, 0))
	if _, _, err := store.Enqueue(context.Background(), entry); !errors.Is(err, taskfabric.ErrQueueIneligible) {
		t.Fatalf("enqueueing a status change = %v, want a queue eligibility refusal", err)
	}
}

// A corrupt file must surface loudly. Silently starting from an empty document
// would discard signed intents an operator believes are still queued.
func TestCorruptQueueIsAnIntegrityFailure(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_100_600, 0))
	if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	original, err := os.ReadFile(store.QueuePath())
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	truncated := original[:len(original)/2]
	if err := os.WriteFile(store.QueuePath(), truncated, 0o600); err != nil {
		t.Fatalf("truncate queue: %v", err)
	}

	if _, err := store.List(context.Background(), mutationqueue.Filter{}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("listing a truncated queue = %v, want ErrIntegrity", err)
	}
	next := newSignedEntry(t, "task-update", updateParams("task-2"), time.Unix(1_700_100_700, 0))
	if _, _, err := store.Enqueue(context.Background(), next); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("enqueue onto a truncated queue = %v, want ErrIntegrity", err)
	}
	after, err := os.ReadFile(store.QueuePath())
	if err != nil {
		t.Fatalf("re-read queue: %v", err)
	}
	if string(after) != string(truncated) {
		t.Fatal("a failed enqueue rewrote the damaged queue file")
	}
}

// A tampered but well-formed document must also be refused, so editing state by
// hand cannot smuggle in a request the workspace never signed.
func TestTamperedDocumentIsRefused(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_100_800, 0))
	if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	raw, err := os.ReadFile(store.QueuePath())
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode queue: %v", err)
	}
	entries := document["entries"].([]any)
	first := entries[0].(map[string]any)
	first["state"] = "materialized"
	edited, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("re-encode queue: %v", err)
	}
	if err := os.WriteFile(store.QueuePath(), edited, 0o600); err != nil {
		t.Fatalf("write tampered queue: %v", err)
	}
	if _, err := store.Get(context.Background(), entry.QueueID); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a hand-edited state = %v, want ErrIntegrity", err)
	}
}

// A symlinked queue or lock could redirect writes outside the workspace.
func TestSymlinkedStateIsRefused(t *testing.T) {
	for _, name := range []string{mutationqueue.QueueFileName, mutationqueue.LockFileName} {
		root := t.TempDir()
		if err := os.MkdirAll(stateDir(root), 0o700); err != nil {
			t.Fatalf("create state dir: %v", err)
		}
		target := filepath.Join(t.TempDir(), "elsewhere.json")
		if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(stateDir(root), name)); err != nil {
			t.Fatalf("symlink %s: %v", name, err)
		}
		if _, err := mutationqueue.Open(root); !errors.Is(err, mutationqueue.ErrIntegrity) {
			t.Fatalf("opening a symlinked %s = %v, want ErrIntegrity", name, err)
		}
	}
}

// Concurrent writers must serialise, and every accepted enqueue must survive.
func TestConcurrentEnqueueSerialises(t *testing.T) {
	root := t.TempDir()
	const writers = 8
	entries := make([]mutationqueue.Entry, writers)
	for index := range entries {
		entries[index] = newSignedEntry(t, "task-update",
			updateParams("task-"+string(rune('a'+index))), time.Unix(int64(1_700_200_000+index), 0))
	}

	var wait sync.WaitGroup
	failures := make(chan error, writers)
	for index := range entries {
		wait.Add(1)
		go func(entry mutationqueue.Entry) {
			defer wait.Done()
			store, err := mutationqueue.Open(root)
			if err != nil {
				failures <- err
				return
			}
			store.LockTimeout = 10 * time.Second
			if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
				failures <- err
			}
		}(entries[index])
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Fatalf("concurrent enqueue: %v", err)
	}

	stored, err := openStore(t, root).List(context.Background(), mutationqueue.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(stored) != writers {
		t.Fatalf("stored %d entries, want %d", len(stored), writers)
	}
	for index := 1; index < len(stored); index++ {
		if stored[index].CreatedAt.Before(stored[index-1].CreatedAt) {
			t.Fatal("entries are not in stable creation order")
		}
	}
	assertNoStrayFiles(t, stateDir(root))
}

// Concurrent transitions on one entry must be serialised by version, so a
// flusher can never record progress against state it did not observe.
func TestOptimisticVersionConflictsAreReported(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_300_000, 0))
	stored, _, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	first, err := store.Update(context.Background(), stored.QueueID, stored.Version,
		func(current mutationqueue.Entry) (mutationqueue.Entry, error) { return current, nil })
	if err != nil {
		t.Fatalf("first update: %v", err)
	}
	if first.Version != stored.Version+1 {
		t.Fatalf("version = %d, want %d", first.Version, stored.Version+1)
	}
	_, err = store.Update(context.Background(), stored.QueueID, stored.Version,
		func(current mutationqueue.Entry) (mutationqueue.Entry, error) { return current, nil })
	if !errors.Is(err, mutationqueue.ErrVersionConflict) {
		t.Fatalf("stale version update = %v, want ErrVersionConflict", err)
	}
}

// Identity and stored bytes are immutable: a transition records what happened,
// it never rewrites the request that was queued.
func TestUpdateRefusesToRewriteTheRequest(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_300_100, 0))
	other := newSignedEntry(t, "task-update", updateParams("task-2"), time.Unix(1_700_300_200, 0))
	stored, _, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	for name, mutate := range map[string]mutationqueue.Transition{
		"bytes": func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
			current.InnerEventJSON = other.InnerEventJSON
			return current, nil
		},
		"signer": func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
			current.SignerPubKey = other.SignerPubKey
			return current, nil
		},
		"lineage": func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
			current.SupersededBy = other.QueueID
			return current, nil
		},
		"operation": func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
			current.CLIOperation = "task-close"
			current.Method = "task/close"
			return current, nil
		},
	} {
		if _, err := store.Update(context.Background(), stored.QueueID, 0, mutate); !errors.Is(err, mutationqueue.ErrIntegrity) {
			t.Errorf("rewriting %s = %v, want ErrIntegrity", name, err)
		}
	}
}

func TestUpdateRefusesIllegalTransitions(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_300_300, 0))
	stored, _, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	_, err = store.Update(context.Background(), stored.QueueID, 0,
		func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
			current.State = mutationqueue.StateMaterialized
			return current, nil
		})
	if !errors.Is(err, mutationqueue.ErrInvalidTransition) {
		t.Fatalf("pending -> materialized = %v, want ErrInvalidTransition", err)
	}
}

// A rebase must be atomic and must leave the losing request exactly as signed.
func TestRebaseLinksLineageWithoutAlteringTheOriginal(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	original := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_400_000, 0))
	stored, _, err := store.Enqueue(context.Background(), original)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	begun, err := store.BeginAttempt(context.Background(), stored.QueueID, stored.Version, mutationqueue.AttemptLease{
		AttemptID: "attempt-1", Owner: "test",
		AcquiredAt: time.Unix(1_700_400_010, 0), ExpiresAt: time.Unix(1_700_400_070, 0),
	})
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	conflicted, err := store.RecordConflict(context.Background(), stored.QueueID, begun.Version, "attempt-1",
		mutationqueue.NewSafeError("conflict", "revision", "stale base revision", time.Unix(1_700_400_020, 0)))
	if err != nil {
		t.Fatalf("record conflict: %v", err)
	}

	replacement := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_400_100, 0))
	linked, err := store.Rebase(context.Background(), conflicted.QueueID, replacement)
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	if len(linked.Rebases) != 1 || linked.Rebases[0] != conflicted.QueueID {
		t.Fatalf("replacement lineage = %v", linked.Rebases)
	}
	if linked.State != mutationqueue.StatePending {
		t.Fatalf("replacement state = %s, want pending", linked.State)
	}

	previous, err := store.Get(context.Background(), conflicted.QueueID)
	if err != nil {
		t.Fatalf("get original: %v", err)
	}
	if previous.SupersededBy != linked.QueueID {
		t.Fatalf("original supersede link = %q", previous.SupersededBy)
	}
	if previous.State != mutationqueue.StateConflicted {
		t.Fatalf("original state = %s, want conflicted", previous.State)
	}
	if string(previous.InnerEventJSON) != string(conflicted.InnerEventJSON) ||
		string(previous.GiftWrapEventJSON) != string(conflicted.GiftWrapEventJSON) {
		t.Fatal("rebase altered the original signed request")
	}
	if _, err := store.Rebase(context.Background(), conflicted.QueueID, newSignedEntry(
		t, "task-update", updateParams("task-1"), time.Unix(1_700_400_200, 0))); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("re-rebasing a superseded entry = %v, want ErrIntegrity", err)
	}
}

func TestRebaseRefusesLiveEntries(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_400_300, 0))
	stored, _, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	replacement := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_400_400, 0))
	if _, err := store.Rebase(context.Background(), stored.QueueID, replacement); !errors.Is(err, mutationqueue.ErrInvalidTransition) {
		t.Fatalf("rebasing a pending entry = %v, want ErrInvalidTransition", err)
	}
}

// A lock held by another live process is a conflict, not an unbounded wait.
func TestLockedQueueIsReportedAsAConflict(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	store.LockTimeout = 50 * time.Millisecond
	if err := os.MkdirAll(stateDir(root), 0o700); err != nil {
		t.Fatalf("create state dir: %v", err)
	}
	holder, err := os.OpenFile(store.LockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("hold lock: %v", err)
	}
	defer syscall.Flock(int(holder.Fd()), syscall.LOCK_UN)

	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_500_000, 0))
	if _, _, err := store.Enqueue(context.Background(), entry); !errors.Is(err, mutationqueue.ErrLocked) {
		t.Fatalf("enqueue against a held lock = %v, want ErrLocked", err)
	}
}

func TestListFiltersAndOrders(t *testing.T) {
	root := t.TempDir()
	store := openStore(t, root)
	first := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_600_000, 0))
	second := newSignedEntry(t, "task-comment-add", map[string]any{
		"task_id": "task-2", "base_event_id": "rev-2", "repo_addr": testRepository, "body": "note",
	}, time.Unix(1_700_600_100, 0))
	for _, entry := range []mutationqueue.Entry{second, first} {
		if _, _, err := store.Enqueue(context.Background(), entry); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}

	all, err := store.List(context.Background(), mutationqueue.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 || all[0].QueueID != first.QueueID {
		t.Fatal("entries are not ordered by creation time")
	}
	byOperation, err := store.List(context.Background(), mutationqueue.Filter{CLIOperations: []string{"task-comment-add"}})
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if len(byOperation) != 1 || byOperation[0].QueueID != second.QueueID {
		t.Fatalf("operation filter returned %d entries", len(byOperation))
	}
	byState, err := store.List(context.Background(), mutationqueue.Filter{States: []mutationqueue.State{mutationqueue.StatePublished}})
	if err != nil {
		t.Fatalf("state list: %v", err)
	}
	if len(byState) != 0 {
		t.Fatalf("state filter returned %d entries", len(byState))
	}
}
