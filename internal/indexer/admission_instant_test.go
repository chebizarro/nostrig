package indexer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// oneYear is "far future" in the sense that matters: long enough that a
// replaceable coordinate pinned at that instant is unreachable by any honest
// revision for a working lifetime.
const oneYear = 365 * 24 * time.Hour

// admissionStore opens a store the test owns, so two indexers with different
// clocks can be pointed at the same retained corpus.
func admissionStore(t *testing.T, name string) indexstore.Store {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), filepath.Join(t.TempDir(), name), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// admissionIndexer builds an indexer over an existing store with its clock
// pinned. Pinning is the whole point: the guard is a clock comparison, and a
// test that depended on when it ran would prove nothing.
func admissionIndexer(t *testing.T, store indexstore.Store, now time.Time) *Indexer {
	t.Helper()
	auth := &savedViewTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

// TestFarFutureReplaceableInstantIsRefusedAtAdmission is nostrig-ia4u.
//
// A saved view is a replaceable coordinate whose current revision is the
// retained one with the highest created_at. A signer who dates one a year
// ahead is not publishing a revision; they are publishing a coordinate nobody
// -- including its rightful owner -- can supersede for a year. The index
// refuses to retain it, and says why.
//
// The same payload signed at the index's own instant is admitted, which is the
// half that makes the refusal a bound rather than a ban.
func TestFarFutureReplaceableInstantIsRefusedAtAdmission(t *testing.T) {
	ctx := context.Background()
	scenario := newSavedViewScenario(t)
	store := admissionStore(t, "admission.db")
	idx := admissionIndexer(t, store, scenario.at)

	live := scenario.signView(t, scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "live", ""), scenario.owner, scenario.at)
	admitted, err := idx.Ingest(ctx, SourceEnvelope{Event: live})
	if err != nil {
		t.Fatal(err)
	}
	if admitted.Status != IngestApplied && admitted.Status != IngestQuarantined {
		t.Fatalf("an event at the index's own instant was not admitted: status=%q reason=%q", admitted.Status, admitted.Reason)
	}

	poisoned := scenario.signView(t, scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "poisoned", ""), scenario.owner, scenario.at.Add(oneYear))
	refused, err := idx.Ingest(ctx, SourceEnvelope{Event: poisoned})
	if err != nil {
		t.Fatal(err)
	}
	if refused.Status != IngestRejected {
		t.Fatalf("a year-ahead replaceable revision was admitted: status=%q", refused.Status)
	}
	if refused.Reason != indexstore.ReasonFutureAdmissionInstant {
		t.Fatalf("refusal reason = %q, want %q", refused.Reason, indexstore.ReasonFutureAdmissionInstant)
	}

	// The reason has to be retrievable, not just returned: an operator asking
	// why an event is missing reads the rejected-input row, and a refusal that
	// leaves no record is indistinguishable from a relay that never delivered.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		record, found, viewErr := tx.RejectedInput(ctx, refused.RawDigest)
		if viewErr != nil {
			return viewErr
		}
		if !found {
			t.Fatalf("the refusal left no rejected-input row")
		}
		if record.Stage != indexstore.RejectStageAdmissionInstant || record.Reason != indexstore.ReasonFutureAdmissionInstant {
			t.Fatalf("rejected input stage=%q reason=%q", record.Stage, record.Reason)
		}
		if record.ClaimedID != poisoned.ID.Hex() {
			t.Fatalf("rejected input claimed id = %q, want %q", record.ClaimedID, poisoned.ID.Hex())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Nothing about the poisoned event reached the corpus, so no later rebuild
	// has to re-decide it.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, found, viewErr := tx.ValidEvent(ctx, poisoned.ID.Hex())
		if viewErr != nil {
			return viewErr
		}
		if found {
			t.Fatalf("a refused event was retained as a valid event")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The refusal is "not yet", not "never". A signer whose clock runs a year fast
// is believed a year later, from the same bytes, with no operator action: the
// guard bounds when an instant may be retained, and never destroys a signed
// fact.
func TestARefusedFutureInstantIsAdmittedOnceTheClockReachesIt(t *testing.T) {
	ctx := context.Background()
	scenario := newSavedViewScenario(t)
	store := admissionStore(t, "later.db")

	event := scenario.signView(t, scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "early", ""), scenario.owner, scenario.at.Add(oneYear))

	early := admissionIndexer(t, store, scenario.at)
	if refused, err := early.Ingest(ctx, SourceEnvelope{Event: event}); err != nil {
		t.Fatal(err)
	} else if refused.Reason != indexstore.ReasonFutureAdmissionInstant {
		t.Fatalf("first presentation reason = %q", refused.Reason)
	}

	later := admissionIndexer(t, store, scenario.at.Add(oneYear))
	admitted, err := later.Ingest(ctx, SourceEnvelope{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	if admitted.Status == IngestRejected {
		t.Fatalf("the same event was still refused after the clock reached it: reason=%q", admitted.Reason)
	}
}

// A regular kind carries no supersession claim, so a far-future instant buys
// its signer nothing and refusing it would throw away a signed fact. The
// kind-1900 operation stream orders by causal parent links, not by clock.
func TestNonReplaceableFamiliesAdmitFarFutureInstants(t *testing.T) {
	ctx := context.Background()
	authorizer := &testAuthorizer{result: allowAuthorization()}
	now := time.Unix(1_700_000_000, 0).UTC()
	idx, _ := newTestIndexer(t, authorizer, nil, func(options *Options) {
		options.Now = func() time.Time { return now }
	})
	event := signedOperation(t, now.Add(oneYear).Unix(), "task-future", protocol.OpFieldSet, "title", "far future")
	result, err := idx.Ingest(ctx, envelope(t, event, "wss://relay.example"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == IngestRejected {
		t.Fatalf("a far-future kind-%d operation was refused: reason=%q", protocol.KindOperation, result.Reason)
	}
}

// The guard's reach is asserted against the protocol's own kind constants
// rather than literals copied into the test, and the guard itself is written
// against the ranges rather than those constants, so a replaceable kind minted
// later inherits it.
func TestAdmissionGuardCoversEveryReplaceableKind(t *testing.T) {
	// Every replaceable kind Manifest mints today.
	guarded := []int{protocol.KindCollaborationEntity, protocol.KindTaskCheckpoint}
	for _, kind := range guarded {
		if !supersededByCreatedAt(kind) {
			t.Errorf("kind %d is replaceable but escapes the admission guard", kind)
		}
	}
	for _, kind := range []int{protocol.KindOperation, protocol.KindPresence, protocol.KindGiftWrap, protocol.KindAppInstallChallenge} {
		if supersededByCreatedAt(kind) {
			t.Errorf("kind %d is not replaceable but is guarded", kind)
		}
	}
	// A kind Manifest has not minted yet, inside the addressable range.
	if !supersededByCreatedAt(30912) {
		t.Errorf("a future addressable kind escapes the guard by default")
	}
}

// TestRebuildNeverReappliesTheAdmissionClock is the half of nostrig-ia4u that
// would have been a real defect: a rebuild replays events that were ALREADY
// ADMITTED, so it must not re-ask the admission question. If it did, the same
// corpus would mean different things on machines whose clocks differ, and an
// index rebuilt on a box with a wrong clock would silently discard its history.
//
// The clock is pinned a year BEFORE the corpus deliberately. A rebuild ten
// years after ingest proves nothing -- every stored event is in the past by
// then, so a rebuild that wrongly re-ran the guard would still pass. Pinning
// the rebuild's clock behind the corpus makes every retained event look
// "far future" to a guard that ran, so the projection can only survive if no
// guard runs at all.
func TestRebuildNeverReappliesTheAdmissionClock(t *testing.T) {
	ctx := context.Background()
	scenario := newSavedViewScenario(t)
	scenario.build(t)

	store := admissionStore(t, "rebuild.db")
	live := admissionIndexer(t, store, scenario.at.Add(time.Hour))
	ingestAll(t, live, scenario.events)
	before := savedViewFingerprint(t, store, scenario.repository)

	for _, clock := range []struct {
		name string
		now  time.Time
	}{
		{"a decade after ingest", scenario.at.Add(10 * 365 * 24 * time.Hour)},
		{"a year before the corpus", scenario.at.Add(-oneYear)},
	} {
		t.Run(clock.name, func(t *testing.T) {
			rebuilder := admissionIndexer(t, store, clock.now)
			result, err := rebuilder.RebuildRepository(ctx, scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
			if err != nil {
				t.Fatal(err)
			}
			if !result.Activated {
				t.Fatalf("rebuild did not activate: %#v", result)
			}
			if after := savedViewFingerprint(t, store, scenario.repository); after != before {
				t.Fatalf("the rebuild's clock changed what the corpus means:\n got %s\nwant %s", after, before)
			}
		})
	}
}

// The admission bound is the live-dispatch bound. Three layers refuse a
// too-far-ahead instant -- the resolver's live check, the triage preparer, and
// now admission -- and an operator reading three refusals should not have to
// hold three numbers. If one of them is deliberately re-tuned, this fails and
// the decision gets made on purpose.
func TestAdmissionBoundMatchesTheLiveDispatchBound(t *testing.T) {
	want := time.Duration(protocol.MaxSecurityClockSkewSeconds) * time.Second
	if BoundedFutureAdmissionSkew != want {
		t.Fatalf("admission bound %s drifted from the live-dispatch bound %s", BoundedFutureAdmissionSkew, want)
	}
}

// A deployment may tune the bound, and narrowing it must actually narrow --
// otherwise the option is decoration.
func TestConfiguredAdmissionSkewIsHonoured(t *testing.T) {
	ctx := context.Background()
	scenario := newSavedViewScenario(t)
	store := admissionStore(t, "configured.db")
	auth := &savedViewTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{
		Materializer:               materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
		Now:                        func() time.Time { return scenario.at },
		BoundedFutureAdmissionSkew: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inside the default five minutes, outside the configured one second.
	event := scenario.signView(t, scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "tuned", ""), scenario.owner, scenario.at.Add(time.Minute))
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != indexstore.ReasonFutureAdmissionInstant {
		t.Fatalf("a narrowed bound did not refuse: status=%q reason=%q", result.Status, result.Reason)
	}
}
