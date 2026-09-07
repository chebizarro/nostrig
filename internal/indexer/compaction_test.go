package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// retentionPolicyRecord installs a signed-equivalent retention projection.
//
// The projection is what a compaction reads; the authority for it is the signed
// event whose ID it carries, and that identity is asserted separately by the
// owner-only authorization test. Writing the projection directly here keeps
// this file about compaction rather than about entity ingest.
func installRetentionPolicy(t *testing.T, store indexstore.Store, repository, generation string, days int64) string {
	t.Helper()
	ctx := context.Background()
	eventID := "cc" + repeatHex(62)
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		t.Fatal(err)
	}
	policyCoordinate := "30910:" + owner + ":" + policyD
	record, err := indexstore.CanonicalRetentionPolicyRecord(indexstore.RetentionPolicyRecord{
		Repository: repository, ProjectionGeneration: generation,
		RetentionPolicy: protocol.RetentionPolicyV1{
			Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
			Policy: policyCoordinate, PolicyEventID: "ab" + repeatHex(62),
			Windows: []protocol.RetentionWindowV1{
				{Family: protocol.RetentionFamilyTaskOperation, RetainDays: days},
			},
		},
		EventID: eventID, Author: "ff" + repeatHex(62), CreatedAt: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutRetentionPolicyRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceRetentionPolicyProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return eventID
}

func repeatHex(n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = 'a'
	}
	return string(out)
}

func compactionActiveGeneration(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	var generation string
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		var err error
		generation, _, err = tx.ActiveGeneration(context.Background(), repository)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return generation
}

// An absent retention policy keeps everything forever, and says so.
//
// Returning "0 events compacted" would be worse than an error: an operator who
// ran a compaction and saw nothing removed would reasonably conclude their
// history is already minimal, when the truth is that nobody has authorized any
// deletion at all.
func TestCompactionRefusesWithoutASignedRetentionPolicy(t *testing.T) {
	ctx := context.Background()
	engine, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-no-policy")

	_, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true})
	if !errors.Is(err, ErrNoRetentionPolicy) {
		t.Fatalf("err=%v, want a refusal naming the absent retention policy", err)
	}
}

// Nothing is a candidate until a checkpoint covers it, however old it is.
//
// This is the property that makes compaction safe at all: an event whose
// contribution is not already folded into a retained checkpoint cannot be
// removed without changing what a fold produces.
func TestCompactionSkipsHistoryNoCheckpointCovers(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-uncheckpointed")
	installRetentionPolicy(t, store, testRepository, compactionActiveGeneration(t, store, testRepository), protocol.MinRetentionDays)

	// Far in the future, so every event is well past its window.
	future := func() time.Time { return time.Unix(20, 0).UTC().Add(4000 * 24 * time.Hour) }
	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Plan.Candidates) != 0 {
		t.Fatalf("candidates=%+v, want none without a checkpoint", result.Plan.Candidates)
	}
	if result.Plan.SkippedUncheckpointed == 0 {
		t.Fatal("nothing reported as skipped; an operator cannot tell 'too new' from 'never checkpointed'")
	}
}

// The safety property, proven by mutation.
//
// A plan is built by hand containing an event that IS load-bearing -- the
// task's own history with no checkpoint over it -- and the verification must
// refuse. This is the criterion stated directly: the check folds the corpus
// without the event and compares the projection, so it cannot pass by agreeing
// with a rule that was itself wrong.
func TestCompactionRefusesToDeleteALoadBearingEvent(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	title, lifecycle, _ := seedPublishableTask(t, engine, "task-load-bearing")
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	for name, victim := range map[string]string{
		"the field set that decided the title": title.ID.Hex(),
		"the lifecycle transition":             lifecycle.ID.Hex(),
	} {
		plan := CompactionPlan{
			Repository: testRepository,
			Candidates: []CompactionCandidate{{
				EventID: victim, TaskID: "task-load-bearing",
				Family: protocol.RetentionFamilyTaskOperation, BasisCheckpoint: "forged",
			}},
		}
		if _, err := engine.verifyCompaction(ctx, plan, generation); !errors.Is(err, ErrCompactionUnsafe) {
			t.Fatalf("%s: err=%v, want a refusal", name, err)
		}
		// And the event is still there: a refusal must happen while the history
		// it protects still exists.
		var found bool
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			var e error
			_, found, e = tx.ValidEvent(ctx, victim)
			return e
		}); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("%s: the refused event was deleted anyway", name)
		}
	}
}

// An empty plan is safe and costs nothing, and a compaction that proves nothing
// unsafe deletes nothing.
func TestEmptyCompactionIsSafeAndDeletesNothing(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	seedPublishableTask(t, engine, "task-empty-plan")
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MaxRetentionDays)

	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Verified || result.Deleted != 0 || len(result.Plan.Candidates) != 0 {
		t.Fatalf("result=%+v, want a verified no-op", result)
	}
	if result.ProjectionDigest == "" {
		t.Fatal("no projection digest recorded; a restore would have nothing to compare against")
	}
}

// The store refuses to delete a checkpoint seed even when asked directly.
//
// A checkpoint is what makes its own history prunable, so removing it would
// leave a task whose remaining events fold from nothing.
func TestStoreRefusesToCompactACheckpointSeed(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, _, task := seedPublishableTask(t, engine, "task-checkpoint-seed")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.DeleteRetainedEvents(ctx, testRepository, []string{checkpoint.ID.Hex()})
		return e
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("err=%v, want the store to refuse deleting a checkpoint seed", err)
	}
}

// Deletion is repository-scoped: one tenant's compaction can never reach
// another's history.
func TestCompactionDeletionCannotCrossARepositoryBoundary(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	title, _, _ := seedPublishableTask(t, engine, "task-tenant-a")

	err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.DeleteRetainedEvents(ctx, tenantB, []string{title.ID.Hex()})
		return e
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("err=%v, want a cross-repository refusal", err)
	}
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		_, found, e = tx.ValidEvent(ctx, title.ID.Hex())
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("another repository's event was deleted")
	}
}

// The positive case, without which every refusal above would be vacuous.
//
// A task is checkpointed, so its earlier operations are folded into a signed
// state that a rebuild can start from. Those operations then become genuinely
// prunable: the compaction proves the projection unchanged without them,
// deletes them, and the index is smaller while every projection is identical.
func TestCompactionRemovesCheckpointedHistoryAndPreservesProjections(t *testing.T) {
	ctx := context.Background()
	engine, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	_, _, task := seedPublishableTask(t, engine, "task-compactable")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	before := len(retainedEventIDs(t, ctx, store, testRepository))
	beforeProjection := projectionBytes(t, store, testRepository)

	future := func() time.Time { return time.Unix(30, 0).UTC().Add(4000 * 24 * time.Hour) }
	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{Now: future})
	if err != nil {
		t.Fatalf("compaction refused a checkpointed corpus: %v", err)
	}
	if !result.Verified {
		t.Fatalf("result=%+v, want a verified compaction", result)
	}
	if len(result.Plan.Candidates) == 0 {
		t.Fatal("no candidates: a checkpointed corpus past its window must be prunable, or every refusal test above proves nothing")
	}
	if result.Deleted != len(result.Plan.Candidates) {
		t.Fatalf("deleted=%d, planned=%d", result.Deleted, len(result.Plan.Candidates))
	}

	// A smaller index...
	after := len(retainedEventIDs(t, ctx, store, testRepository))
	if after >= before {
		t.Fatalf("retained events went from %d to %d; the index did not shrink", before, after)
	}
	// ...whose checkpoint survived, because it is the basis the rest rests on.
	var checkpointPresent bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		_, checkpointPresent, e = tx.ValidEvent(ctx, checkpoint.ID.Hex())
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !checkpointPresent {
		t.Fatal("the compaction deleted the checkpoint its own safety rested on")
	}

	// ...and identical projections. This is the reconstruction property: what a
	// caller reads must not depend on whether a compaction has run.
	if afterProjection := projectionBytes(t, store, testRepository); string(afterProjection) != string(beforeProjection) {
		t.Fatalf("compaction changed the projection\nbefore: %s\nafter:  %s", beforeProjection, afterProjection)
	}
}

type retentionPolicyTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *retentionPolicyTestAuthorizer) DecideRetentionPolicy(context.Context, AuthorizedEvent, protocol.RetentionPolicyV1) (AuthorizationResult, error) {
	return a.decide()
}

// The retention policy must fold from a signed event, not merely be storable.
//
// Every other test in this file writes the projection directly so it can be
// about compaction; this one proves the projection those tests rely on is one
// the ingest path actually produces from an owner-signed revision, and that a
// later revision replaces an earlier one by the same (created_at, event_id)
// rule every other replaceable entity uses.
func TestRetentionPolicyFoldsFromASignedEvent(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 73
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	at := time.Unix(1_700_000_000, 0).UTC()
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")

	payload := protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
		Policy: "30910:" + author + ":" + policyD, PolicyEventID: repeatHex(64),
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 90},
		},
	}
	sign := func(value protocol.RetentionPolicyV1, when time.Time) *gonostr.Event {
		event, err := nostrig.BuildRetentionPolicyEntityEvent(value, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	revised := payload
	revised.Windows = append(append([]protocol.RetentionWindowV1(nil), payload.Windows...),
		protocol.RetentionWindowV1{Family: protocol.RetentionFamilyCommentOperation, RetainDays: 120})

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "retention.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &retentionPolicyTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	engine, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []*gonostr.Event{sign(payload, at), sign(revised, at.Add(time.Minute))} {
		if result, err := engine.Ingest(ctx, envelope(t, event, "wss://relay.example")); err != nil || result.Status != IngestApplied {
			t.Fatalf("ingest status=%q err=%v", result.Status, err)
		}
	}

	generation := compactionActiveGeneration(t, store, repository)
	var current indexstore.RetentionPolicyRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.RetentionPolicy(ctx, repository, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("no retention policy projected from a signed revision")
	}
	if len(current.RetentionPolicy.Windows) != 2 {
		t.Fatalf("windows=%+v, want the later revision's two", current.RetentionPolicy.Windows)
	}
	// A rebuild must re-derive the same answer from the same retained events.
	if _, err := engine.RebuildRepository(ctx, repository, RebuildOptions{Mode: indexstore.RebuildFullHistory}); err != nil {
		t.Fatal(err)
	}
	rebuilt := compactionActiveGeneration(t, store, repository)
	var after indexstore.RetentionPolicyRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		after, found, e = tx.RetentionPolicy(ctx, repository, rebuilt)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found || after.CanonicalDataDigest != current.CanonicalDataDigest {
		t.Fatalf("rebuild re-derived a different retention policy: %q vs %q", after.CanonicalDataDigest, current.CanonicalDataDigest)
	}
}
