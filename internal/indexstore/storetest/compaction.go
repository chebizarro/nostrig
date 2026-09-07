package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// runCompactionDeletionContract holds the one write in this interface that
// destroys durable history.
//
// Every other write treats retained events as permanent, which is what lets a
// rebuild be a pure function of them. This one is the exception, so the store
// must enforce the two things it can check without knowing anything about
// folds: that the caller is not reaching into another repository, and that the
// evidence keyed to a deleted event goes with it rather than being orphaned.
func runCompactionDeletionContract(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("compaction-deletes-an-event-and-its-evidence", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("7", 1, 40)
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutValidEvent(ctx, event); err != nil {
				return err
			}
			if err := tx.ObserveValidEvent(ctx, indexstore.ValidEventObservation{
				EventID: event.EventID, Relay: "wss://one.example", RawDigest: event.RawDigest,
				Stream: indexstore.RelayStreamOperations, FilterDigest: digest("filter"),
				ScanGeneration: "scan-1", FirstSeenAt: fixedTime, LastSeenAt: fixedTime,
			}); err != nil {
				return err
			}
			return tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{
				EventID: event.EventID, AttemptSequence: 1,
				Resolution: indexstore.AuthorizationAllowed, DecisionDigest: digest("decision"),
				Effective: true, DecidedAt: fixedTime,
			})
		}); err != nil {
			t.Fatal(err)
		}

		var deleted int
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			var err error
			deleted, err = tx.DeleteRetainedEvents(ctx, "repo", []string{event.EventID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if deleted != 1 {
			t.Fatalf("deleted=%d, want 1", deleted)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			_, found, err := tx.ValidEvent(ctx, event.EventID)
			if err != nil {
				return err
			}
			if found {
				return errors.New("compacted event is still retained")
			}
			// The evidence keyed to it must be gone too. A row referencing an
			// event that no longer exists is not evidence; it is a dangling
			// claim no reader could resolve.
			evidence, err := tx.AuthorizationEvidence(ctx, event.EventID)
			if err != nil {
				return err
			}
			if len(evidence) != 0 {
				return errors.New("authorization evidence outlived the event it was about")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("compaction-refuses-another-repositorys-event", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("8", 1, 41)
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.PutValidEvent(ctx, event)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.DeleteRetainedEvents(ctx, "other-repo", []string{event.EventID})
			return e
		})
		if !errors.Is(err, indexstore.ErrIntegrityViolation) {
			t.Fatalf("err=%v, want a cross-repository refusal", err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			_, found, e := tx.ValidEvent(ctx, event.EventID)
			if e == nil && !found {
				e = errors.New("a refused deletion removed the event anyway")
			}
			return e
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("compaction-of-an-absent-event-is-not-an-error", func(t *testing.T) {
		// A compaction re-run after a partial failure must be able to finish
		// rather than refusing on the events it already removed.
		store := fresh(t, factory)
		ctx := context.Background()
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			deleted, err := tx.DeleteRetainedEvents(ctx, "repo", []string{"00" + repeatRune('d', 62)})
			if err == nil && deleted != 0 {
				err = errors.New("absent event reported as deleted")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func repeatRune(r rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = r
	}
	return string(out)
}
