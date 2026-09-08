package mutationqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/mutationqueue"
)

// nostrig-1jsl. The queue's coordination record is the attempt lease, and until
// now nothing measured it across a process boundary.
//
// `Store.mu` is a process-local sync.Mutex, so it cannot be the defense when two
// flushers share a workspace. The defense is `Store.Update`: it takes
// flock(LOCK_EX) on `mutation-queue.lock`, re-reads the durable document from
// disk under that lock, checks the caller's base against the stored `Version`,
// runs the transition, and writes through `durable.JSONFile` (temp file, fsync,
// rename). flock is a kernel lock on an inode rather than a lock in one Go heap,
// so the exclusion survives a process boundary.
//
// The existing coverage did not prove that. `TestConcurrentEnqueueSerialises`
// runs eight goroutines in ONE process, and `TestOptimisticVersionConflictsAreReported`
// is sequential. These tests release two real OS processes at a barrier and
// prove exactly one claims the record. See
// docs/designs/coordinator-mutation-exclusion.md for the layers this pins.

const (
	queueLeaseInputEnv   = "NOSTRIG_QUEUE_LEASE_INPUT"
	queueLeaseReadyEnv   = "NOSTRIG_QUEUE_LEASE_READY"
	queueLeaseReleaseEnv = "NOSTRIG_QUEUE_LEASE_RELEASE"
	queueLeaseResultEnv  = "NOSTRIG_QUEUE_LEASE_RESULT"
)

type queueLeaseProcessInput struct {
	Root            string    `json:"root"`
	QueueID         string    `json:"queue_id"`
	ExpectedVersion uint64    `json:"expected_version"`
	AttemptID       string    `json:"attempt_id"`
	Owner           string    `json:"owner"`
	AcquiredAt      time.Time `json:"acquired_at"`
	ExpiresAt       time.Time `json:"expires_at"`
}

// TestQueueAttemptLeaseProcessHelper is a child-process entry point, not a test.
// It opens the shared workspace queue, announces readiness, waits for the parent
// to release both children at once, and then attempts exactly one claim.
func TestQueueAttemptLeaseProcessHelper(t *testing.T) {
	inputPath := strings.TrimSpace(os.Getenv(queueLeaseInputEnv))
	if inputPath == "" {
		t.Skip("child-process entry point; the parent test sets " + queueLeaseInputEnv)
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	var input queueLeaseProcessInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	// Opening happens before the barrier so the race the parent releases is the
	// claim itself and not the store construction around it.
	store, err := mutationqueue.Open(input.Root)
	if err != nil {
		t.Fatal(err)
	}
	// The loser must WAIT for the advisory lock rather than time out on it.
	// ErrLocked would prove only that two processes contended for the file; it
	// would say nothing about whether the record refuses a second writer once
	// that writer is actually holding the lock. A generous timeout forces the
	// interesting answer.
	store.LockTimeout = 60 * time.Second

	if err := os.WriteFile(os.Getenv(queueLeaseReadyEnv), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForQueueLeaseFile(os.Getenv(queueLeaseReleaseEnv), 60*time.Second); err != nil {
		t.Fatal(err)
	}

	result := "leased"
	_, err = store.BeginAttempt(context.Background(), input.QueueID, input.ExpectedVersion,
		mutationqueue.AttemptLease{
			AttemptID:  input.AttemptID,
			Owner:      input.Owner,
			AcquiredAt: input.AcquiredAt,
			ExpiresAt:  input.ExpiresAt,
		})
	switch {
	case err == nil:
	case errors.Is(err, mutationqueue.ErrLeased):
		result = "refused-leased"
	case errors.Is(err, mutationqueue.ErrVersionConflict):
		result = "refused-conflict"
	case errors.Is(err, mutationqueue.ErrLocked):
		result = "refused-locked"
	default:
		result = "error: " + err.Error()
	}
	if err := os.WriteFile(os.Getenv(queueLeaseResultEnv), []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}

type queueLeaseRace struct {
	root    string
	entry   mutationqueue.Entry
	results []string
}

// runQueueLeaseRace enqueues one signed request, then releases two flusher
// processes at a barrier so both try to claim it from the same observed base.
func runQueueLeaseRace(t *testing.T, expectedVersion func(mutationqueue.Entry) uint64) queueLeaseRace {
	t.Helper()
	root := t.TempDir()
	at := time.Unix(1_700_800_000, 0).UTC()
	entry := queuedEntry(t, openStore(t, root), at)

	// The barrier files live outside the workspace root so the state directory
	// still holds only the queue and its lock.
	dir := t.TempDir()
	releasePath := filepath.Join(dir, "release")
	const flushers = 2
	readyPaths := make([]string, flushers)
	resultPaths := make([]string, flushers)
	children := make([]*exec.Cmd, flushers)

	for index := 0; index < flushers; index++ {
		inputPath := filepath.Join(dir, fmt.Sprintf("input-%d.json", index))
		readyPaths[index] = filepath.Join(dir, fmt.Sprintf("ready-%d", index))
		resultPaths[index] = filepath.Join(dir, fmt.Sprintf("result-%d", index))
		encoded, err := json.Marshal(queueLeaseProcessInput{
			Root:            root,
			QueueID:         entry.QueueID,
			ExpectedVersion: expectedVersion(entry),
			AttemptID:       fmt.Sprintf("attempt-%d", index),
			Owner:           fmt.Sprintf("flusher-%d", index),
			// Both claim the same instant and the same generous window, so a
			// clock cannot be what refuses the loser: the winner's lease is
			// unexpired at the exact moment the loser evaluates it.
			AcquiredAt: at,
			ExpiresAt:  at.Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inputPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		child := exec.Command(os.Args[0], "-test.run=^TestQueueAttemptLeaseProcessHelper$")
		child.Env = append(os.Environ(),
			queueLeaseInputEnv+"="+inputPath,
			queueLeaseReadyEnv+"="+readyPaths[index],
			queueLeaseReleaseEnv+"="+releasePath,
			queueLeaseResultEnv+"="+resultPaths[index],
		)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		children[index] = child
	}

	for _, readyPath := range readyPaths {
		if err := waitForQueueLeaseFile(readyPath, 120*time.Second); err != nil {
			t.Fatalf("child never became ready: %v", err)
		}
	}
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	for index, child := range children {
		if err := child.Wait(); err != nil {
			body, _ := os.ReadFile(resultPaths[index])
			t.Fatalf("child %d failed: %v (result %q)", index, err, string(body))
		}
	}

	results := make([]string, flushers)
	for index, resultPath := range resultPaths {
		body, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatal(err)
		}
		results[index] = string(body)
	}
	return queueLeaseRace{root: root, entry: entry, results: results}
}

// Two flusher processes read the same queued request, observe the same version,
// and each try to claim it. Exactly one may win. The loser must be told it lost
// rather than silently overwriting the winner's lease, because two flushers that
// both believed they held the claim would publish the same signed request twice
// and then race to record contradictory outcomes for it.
func TestQueueAttemptLeaseExcludesSecondFlusherProcess(t *testing.T) {
	race := runQueueLeaseRace(t, func(entry mutationqueue.Entry) uint64 { return entry.Version })
	assertExactlyOneClaim(t, race, "refused-conflict")
	assertSingleDurableClaim(t, race)
}

// The same race with the optimistic version check deliberately switched off.
//
// `Update` documents that an expectedVersion of zero skips the version
// comparison, and `BeginAttempt` passes the caller's value straight through, so
// this is a supported call and not an abuse. It matters because it removes the
// version CAS from the picture and leaves the lease predicate as the only thing
// standing between two processes and a double claim. That predicate is only
// sound if the document it reads was re-read from disk while holding flock --
// if the read were cached or unlocked, both processes would see a lease-free
// entry and both would win.
func TestQueueAttemptLeaseExcludesWithoutTheOptimisticVersionCheck(t *testing.T) {
	race := runQueueLeaseRace(t, func(mutationqueue.Entry) uint64 { return 0 })
	assertExactlyOneClaim(t, race, "refused-leased")
	assertSingleDurableClaim(t, race)
}

func assertExactlyOneClaim(t *testing.T, race queueLeaseRace, wantRefusal string) {
	t.Helper()
	leased, refused := 0, 0
	for index, result := range race.results {
		switch result {
		case "leased":
			leased++
		case wantRefusal:
			refused++
		default:
			t.Fatalf("child %d reported %q, want \"leased\" or %q", index, result, wantRefusal)
		}
	}
	if leased != 1 || refused != 1 {
		t.Fatalf("cross-process claim admitted %d flushers and refused %d: %q", leased, refused, race.results)
	}
}

// The durable record must hold exactly the winner's claim. A race that reported
// one winner but left two commits on disk would be worse than no exclusion at
// all, because the queue would look consistent while holding an attempt no
// flusher believes it owns.
func assertSingleDurableClaim(t *testing.T, race queueLeaseRace) {
	t.Helper()
	stored, err := openStore(t, race.root).Get(context.Background(), race.entry.QueueID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Lease == nil {
		t.Fatal("no lease survived the race")
	}
	// Exactly one commit past the base. Two admitted writers would show as +2
	// even if the second had overwritten the first's lease cleanly.
	if stored.Version != race.entry.Version+1 {
		t.Fatalf("version = %d, want exactly one commit past %d", stored.Version, race.entry.Version)
	}
	inFlight := 0
	for _, attempt := range stored.Attempts {
		if attempt.Outcome == mutationqueue.AttemptInFlight {
			inFlight++
		}
	}
	if len(stored.Attempts) != 1 || inFlight != 1 {
		t.Fatalf("durable record holds %d attempts (%d in flight), want exactly one: %#v",
			len(stored.Attempts), inFlight, stored.Attempts)
	}
	if stored.Lease.AttemptID != stored.Attempts[0].AttemptID {
		t.Fatalf("lease names attempt %q but the recorded attempt is %q",
			stored.Lease.AttemptID, stored.Attempts[0].AttemptID)
	}
	if stored.State != mutationqueue.StatePending {
		t.Fatalf("state = %s, want the claim to leave it pending", stored.State)
	}
	assertNoStrayFiles(t, stateDir(race.root))
}

func waitForQueueLeaseFile(path string, timeout time.Duration) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("barrier path is required")
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", path)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
