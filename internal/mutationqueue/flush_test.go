package mutationqueue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/mutationqueue"
)

func queuedEntry(t *testing.T, store *mutationqueue.Store, createdAt time.Time) mutationqueue.Entry {
	t.Helper()
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), createdAt)
	stored, _, err := store.Enqueue(context.Background(), entry)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return stored
}

func lease(attempt string, at time.Time) mutationqueue.AttemptLease {
	return mutationqueue.AttemptLease{
		AttemptID: attempt, Owner: "flusher", AcquiredAt: at, ExpiresAt: at.Add(time.Minute),
	}
}

// The full happy path: claim, publish, acknowledge, then prove locally. Each
// step is a separate durable commit so a crash between any two leaves a state
// the next run can interpret from the stored signed request alone.
func TestFlushLifecycleEndsInMaterialized(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_000, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	if claimed.State != mutationqueue.StatePending || claimed.Lease == nil {
		t.Fatalf("claimed entry = %s lease=%v", claimed.State, claimed.Lease)
	}

	published, err := store.RecordPublication(ctx, entry.QueueID, claimed.Version, "attempt-1",
		mutationqueue.Publication{At: at.Add(time.Second), AcceptedRelays: 2})
	if err != nil {
		t.Fatalf("record publication: %v", err)
	}
	if published.State != mutationqueue.StatePublished {
		t.Fatalf("state after publication = %s", published.State)
	}

	acknowledged, err := store.RecordAcknowledgement(ctx, entry.QueueID, published.Version, "attempt-1",
		mutationqueue.Acknowledgement{
			ReceivedAt: at.Add(2 * time.Second),
			Revision:   strings.Repeat("b", 64),
			EvidenceIDs: []string{
				strings.Repeat("c", 64),
			},
		})
	if err != nil {
		t.Fatalf("record acknowledgement: %v", err)
	}
	if acknowledged.State != mutationqueue.StatePublished {
		t.Fatalf("an acknowledgement must not materialize an entry, got %s", acknowledged.State)
	}
	if acknowledged.Lease != nil {
		t.Fatal("a completed attempt must release its lease")
	}

	materialized, err := store.MarkMaterialized(ctx, entry.QueueID, acknowledged.Version,
		mutationqueue.MaterializationEvidence{
			At:          at.Add(3 * time.Second),
			Revision:    strings.Repeat("b", 64),
			EvidenceIDs: []string{strings.Repeat("c", 64)},
			IndexKeys:   []string{"task:task-1"},
		})
	if err != nil {
		t.Fatalf("mark materialized: %v", err)
	}
	if materialized.State != mutationqueue.StateMaterialized {
		t.Fatalf("final state = %s", materialized.State)
	}

	_, err = store.Update(ctx, entry.QueueID, 0, func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
		return current, nil
	})
	if !errors.Is(err, mutationqueue.ErrTerminal) {
		t.Fatalf("updating a materialized entry = %v, want ErrTerminal", err)
	}
}

// An acknowledgement proves the coordinator accepted the command, not that this
// workspace can see the result. Incomplete evidence must leave the entry
// published so the gap stays visible.
func TestIncompleteEvidenceLeavesTheEntryPublished(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_100, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	published, err := store.RecordPublication(ctx, entry.QueueID, claimed.Version, "attempt-1",
		mutationqueue.Publication{At: at, AcceptedRelays: 1})
	if err != nil {
		t.Fatalf("record publication: %v", err)
	}
	acknowledged, err := store.RecordAcknowledgement(ctx, entry.QueueID, published.Version, "attempt-1",
		mutationqueue.Acknowledgement{
			ReceivedAt:  at,
			Revision:    strings.Repeat("b", 64),
			EvidenceIDs: []string{strings.Repeat("c", 64)},
		})
	if err != nil {
		t.Fatalf("record acknowledgement: %v", err)
	}

	for name, evidence := range map[string]mutationqueue.MaterializationEvidence{
		"missing revision": {At: at, EvidenceIDs: []string{strings.Repeat("c", 64)}},
		"wrong revision":   {At: at, Revision: strings.Repeat("d", 64), EvidenceIDs: []string{strings.Repeat("c", 64)}},
		"missing evidence": {At: at, Revision: strings.Repeat("b", 64)},
	} {
		if _, err := store.MarkMaterialized(ctx, entry.QueueID, acknowledged.Version, evidence); !errors.Is(err, mutationqueue.ErrIncompleteEvidence) {
			t.Errorf("%s = %v, want ErrIncompleteEvidence", name, err)
		}
	}
	current, err := store.Get(ctx, entry.QueueID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if current.State != mutationqueue.StatePublished {
		t.Fatalf("state after failed materialization = %s, want published", current.State)
	}
}

// A publication may already have been accepted by a relay, so nothing may take
// the entry back to pending.
func TestPublishedEntriesNeverReturnToPending(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_200, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	ambiguous, err := store.RecordPublication(ctx, entry.QueueID, claimed.Version, "attempt-1",
		mutationqueue.Publication{At: at, Ambiguous: true})
	if err != nil {
		t.Fatalf("record ambiguous publication: %v", err)
	}
	if !ambiguous.Attempts[0].Ambiguous {
		t.Fatal("ambiguity was not recorded on the attempt")
	}
	_, err = store.Update(ctx, entry.QueueID, 0, func(current mutationqueue.Entry) (mutationqueue.Entry, error) {
		current.State = mutationqueue.StatePending
		return current, nil
	})
	if !errors.Is(err, mutationqueue.ErrInvalidTransition) {
		t.Fatalf("published -> pending = %v, want ErrInvalidTransition", err)
	}
}

// A crashed flusher must not wedge an entry forever, and a live flusher must
// not be elbowed aside while its attempt is still valid.
func TestLeasesAreExclusiveThenRecoverable(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_300, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	held := mutationqueue.AttemptLease{
		AttemptID: "attempt-1", Owner: "first", AcquiredAt: at, ExpiresAt: at.Add(30 * time.Second),
	}
	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, held)
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	contended := mutationqueue.AttemptLease{
		AttemptID: "attempt-2", Owner: "second",
		AcquiredAt: at.Add(10 * time.Second), ExpiresAt: at.Add(70 * time.Second),
	}
	if _, err := store.BeginAttempt(ctx, entry.QueueID, claimed.Version, contended); !errors.Is(err, mutationqueue.ErrLeased) {
		t.Fatalf("contending for a live lease = %v, want ErrLeased", err)
	}
	if _, err := store.RecordPublication(ctx, entry.QueueID, claimed.Version, "attempt-2",
		mutationqueue.Publication{At: at, AcceptedRelays: 1}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("recording an unknown attempt = %v, want ErrIntegrity", err)
	}

	recovered := mutationqueue.AttemptLease{
		AttemptID: "attempt-2", Owner: "second",
		AcquiredAt: at.Add(31 * time.Second), ExpiresAt: at.Add(91 * time.Second),
	}
	takeover, err := store.BeginAttempt(ctx, entry.QueueID, claimed.Version, recovered)
	if err != nil {
		t.Fatalf("recovering a stale lease: %v", err)
	}
	if takeover.Lease == nil || takeover.Lease.AttemptID != "attempt-2" {
		t.Fatalf("lease after recovery = %v", takeover.Lease)
	}
	if len(takeover.Attempts) != 2 || takeover.Attempts[0].Outcome != mutationqueue.AttemptAbandoned {
		t.Fatalf("the stale attempt was not recorded as abandoned: %+v", takeover.Attempts)
	}
}

// A local failure proves nothing about the authority, so the entry stays
// exactly as queued and can be republished from the same signed bytes.
func TestLocalFailureReleasesTheLeaseWithoutChangingState(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_400, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	failed, err := store.RecordAttemptFailure(ctx, entry.QueueID, claimed.Version, "attempt-1",
		mutationqueue.SafeError{
			Code: "signer_mismatch", Category: "local",
			Message: "resolved signer nsec1abcdefghij does not match the queued entry", OccurredAt: at,
		})
	if err != nil {
		t.Fatalf("record attempt failure: %v", err)
	}
	if failed.State != mutationqueue.StatePending {
		t.Fatalf("state after a local failure = %s, want pending", failed.State)
	}
	if failed.Lease != nil {
		t.Fatal("a failed attempt must release its lease")
	}
	if failed.LastError == nil || strings.Contains(failed.LastError.Message, "nsec1") {
		t.Fatalf("persisted error was not redacted: %+v", failed.LastError)
	}

	retry, err := store.BeginAttempt(ctx, entry.QueueID, failed.Version, lease("attempt-2", at.Add(time.Minute)))
	if err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if string(retry.InnerEventJSON) != string(entry.InnerEventJSON) {
		t.Fatal("a retry must republish the original signed bytes")
	}
}

// An authoritative refusal freezes the entry: only an explicit rebase, which
// signs a new request, can continue the work.
func TestAuthoritativeRefusalsFreezeTheEntry(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		record func(*mutationqueue.Store, context.Context, string, uint64) (mutationqueue.Entry, error)
		want   mutationqueue.State
	}{
		{
			name: "conflict",
			record: func(store *mutationqueue.Store, ctx context.Context, id string, version uint64) (mutationqueue.Entry, error) {
				return store.RecordConflict(ctx, id, version, "attempt-1",
					mutationqueue.NewSafeError("conflict", "revision", "stale base", time.Unix(1_700_700_500, 0)))
			},
			want: mutationqueue.StateConflicted,
		},
		{
			name: "rejection",
			record: func(store *mutationqueue.Store, ctx context.Context, id string, version uint64) (mutationqueue.Entry, error) {
				return store.RecordRejection(ctx, id, version, "attempt-1",
					mutationqueue.NewSafeError("rejected", "policy", "not permitted", time.Unix(1_700_700_500, 0)))
			},
			want: mutationqueue.StateRejected,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := openStore(t, t.TempDir())
			at := time.Unix(1_700_700_500, 0).UTC()
			entry := queuedEntry(t, store, at)
			ctx := context.Background()

			claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
			if err != nil {
				t.Fatalf("begin attempt: %v", err)
			}
			frozen, err := testCase.record(store, ctx, entry.QueueID, claimed.Version)
			if err != nil {
				t.Fatalf("record %s: %v", testCase.name, err)
			}
			if frozen.State != testCase.want {
				t.Fatalf("state = %s, want %s", frozen.State, testCase.want)
			}
			if frozen.Lease != nil || frozen.LastError == nil {
				t.Fatal("a frozen entry must release its lease and record why")
			}
			if _, err := store.BeginAttempt(ctx, entry.QueueID, frozen.Version,
				lease("attempt-2", at.Add(time.Minute))); !errors.Is(err, mutationqueue.ErrTerminal) {
				t.Fatalf("re-attempting a frozen entry = %v, want ErrTerminal", err)
			}
		})
	}
}

func TestPrimitivesValidateTheirInputs(t *testing.T) {
	store := openStore(t, t.TempDir())
	at := time.Unix(1_700_700_600, 0).UTC()
	entry := queuedEntry(t, store, at)
	ctx := context.Background()

	if _, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, mutationqueue.AttemptLease{
		Owner: "flusher", AcquiredAt: at, ExpiresAt: at.Add(time.Minute),
	}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a lease without an attempt id = %v, want ErrIntegrity", err)
	}
	if _, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, mutationqueue.AttemptLease{
		AttemptID: "attempt-1", Owner: "flusher", AcquiredAt: at, ExpiresAt: at,
	}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a lease that never expires later = %v, want ErrIntegrity", err)
	}
	claimed, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, lease("attempt-1", at))
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	if _, err := store.RecordPublication(ctx, entry.QueueID, claimed.Version, "attempt-1",
		mutationqueue.Publication{At: at}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a publication with no acceptance and no ambiguity = %v, want ErrIntegrity", err)
	}
	if _, err := store.MarkMaterialized(ctx, entry.QueueID, claimed.Version,
		mutationqueue.MaterializationEvidence{At: at}); !errors.Is(err, mutationqueue.ErrIncompleteEvidence) {
		t.Fatalf("materializing without an acknowledgement = %v, want ErrIncompleteEvidence", err)
	}
	if _, err := store.BeginAttempt(ctx, "0000000000000000000000000000000000000000000000000000000000000009",
		0, lease("attempt-9", at)); !errors.Is(err, mutationqueue.ErrNotFound) {
		t.Fatalf("attempting an unknown entry = %v, want ErrNotFound", err)
	}
}
