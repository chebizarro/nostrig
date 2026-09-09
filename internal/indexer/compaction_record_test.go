package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// newCompactionRecordIndexer builds an engine whose authorizer answers the
// owner-only retention seam. newTestIndexer takes the concrete testAuthorizer,
// so a domain with its own authorizer interface needs its own constructor.
func newCompactionRecordIndexer(t *testing.T, auth *compactionRecordAuthorizer) (*Indexer, *indexsqlite.Store) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return engine, store
}

// compactionRecordAuthorizer answers the owner-only seam the retention domain
// requires. It is separate from testAuthorizer so a test can deny a record while
// leaving ordinary operations allowed, which is what the owner-only assertion
// needs.
type compactionRecordAuthorizer struct {
	testAuthorizer
	recordResult *AuthorizationResult
}

func (a *compactionRecordAuthorizer) DecideCompactionRecord(context.Context, AuthorizedEvent, protocol.Operation, protocol.CompactionRecordV1) (AuthorizationResult, error) {
	if a.recordResult != nil {
		return *a.recordResult, nil
	}
	return a.decide()
}

// signedCompactionRecord builds and signs one retention/compact operation with
// the same key every other test operation uses.
func signedCompactionRecord(t *testing.T, createdAt int64, record protocol.CompactionRecordV1) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation, err := protocol.BuildCompactionRecordOperation(record,
		"30910:"+strings.Repeat("b", 64)+":"+policyD, strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainRetention.Topic()},
			{protocol.TagOp, string(protocol.OpRetentionCompact)},
			{protocol.TagAddress, testRepository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	secret := [32]byte{1}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

// The end-to-end property v4zf exists for.
//
// This is jifg's TestCompactionRemovesCheckpointedHistoryAndPreservesProjections
// with its mechanism updated and every one of its assertions intact. jifg drove
// deletion straight from a local plan; deletion is now authorized by a signed
// record, so the walk is plan -> sign -> fold -> apply. What is asserted is
// unchanged: a smaller index, a surviving checkpoint, and byte-identical
// projections before and after.
func TestCompactionDeletesOnlyWhatASignedRecordAuthorizes(t *testing.T) {
	ctx := context.Background()
	engine, store := newCompactionRecordIndexer(t, &compactionRecordAuthorizer{testAuthorizer: testAuthorizer{result: allowAuthorization()}})
	_, _, task := seedPublishableTask(t, engine, "task-compactable")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	before := len(retainedEventIDs(t, ctx, store, testRepository))
	beforeProjection := projectionBytes(t, store, testRepository)

	// Plan and prove. Nothing is deleted by this call, and that is the seam:
	// a node that can plan a compaction is not thereby a node that can perform
	// one.
	future := func() time.Time { return time.Unix(30, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{Now: future})
	if err != nil {
		t.Fatalf("compaction refused a checkpointed corpus: %v", err)
	}
	if !planned.Verified {
		t.Fatalf("result=%+v, want a verified compaction", planned)
	}
	if len(planned.Plan.Candidates) == 0 {
		t.Fatal("no candidates: a checkpointed corpus past its window must be prunable, or every refusal test proves nothing")
	}
	if planned.Deleted != 0 {
		t.Fatalf("deleted=%d: planning must not delete, or the signed record is not the deletion authority", planned.Deleted)
	}
	if mid := len(retainedEventIDs(t, ctx, store, testRepository)); mid != before {
		t.Fatalf("retained events went from %d to %d before any record was signed", before, mid)
	}

	// Applying with no accepted record refuses, so the authority is load-bearing
	// rather than decorative.
	if _, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{}); !errors.Is(err, ErrNoCompactionRecord) {
		t.Fatalf("err=%v, want a refusal naming the absent compaction record", err)
	}

	record, err := CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Ingest(ctx, envelope(t, signedCompactionRecord(t, 40, record), "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	applied, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{})
	if err != nil {
		t.Fatalf("apply refused the record its own plan proved safe: %v", err)
	}
	if applied.Deleted != len(planned.Plan.Candidates) {
		t.Fatalf("deleted=%d, authorized=%d", applied.Deleted, len(planned.Plan.Candidates))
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

// A record cannot authorize deleting a load-bearing event, proven by mutation.
//
// This is the criterion asked of the record rather than of a local plan. The
// record is signed, accepted, and folded -- it has every authority the design
// gives it -- and it names events that are still load-bearing here. The apply
// must refuse, and the events must still exist when it does.
func TestASignedRecordCannotAuthorizeDeletingALoadBearingEvent(t *testing.T) {
	ctx := context.Background()
	engine, store := newCompactionRecordIndexer(t, &compactionRecordAuthorizer{testAuthorizer: testAuthorizer{result: allowAuthorization()}})
	_, lifecycle, task := seedPublishableTask(t, engine, "task-load-bearing-record")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	// History written AFTER the checkpoint. This is what makes the mutation
	// real, and getting it wrong is how a refusal test comes to prove nothing:
	// the checkpoint's replay basis already covers everything before it, so a
	// record naming those events would name events that genuinely ARE prunable,
	// and the apply would rightly succeed. Nothing carries these two forward.
	description := signedOperation(t, 50, "task-load-bearing-record", protocol.OpFieldSet,
		"description", "written after the checkpoint", lifecycle.ID.Hex())
	if _, err := engine.Ingest(ctx, envelope(t, description, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	// A hand-built record naming an event that IS load-bearing, citing the
	// checkpoint as the basis that supposedly makes it prunable. It is signed by
	// the same owner key a real record would be, accepted by the same authorizer,
	// and folded like any other: nothing about its authority is weaker than a
	// genuine record's. Only the proof is missing.
	victims := []string{description.ID.Hex()}
	sort.Strings(victims)
	forged := protocol.CompactionRecordV1{
		Schema:                 protocol.SchemaCompactionRecordV1,
		Repository:             testRepository,
		RetentionPolicyEventID: "cc" + repeatHex(62),
		BasisCheckpoints:       []string{checkpoint.ID.Hex()},
		PrunedEvents:           victims,
		ProjectionDigest:       repeatHex(64),
		CompactedAt:            1_700_000_000,
	}
	if _, err := engine.Ingest(ctx, envelope(t, signedCompactionRecord(t, 40, forged), "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	_, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{})
	if !errors.Is(err, ErrCompactionUnsafe) {
		t.Fatalf("err=%v, want a refusal: a signature is authority, never proof", err)
	}
	// And the events are still there. A refusal must happen while the history it
	// protects still exists, because there is no way back from a deletion.
	for _, victim := range victims {
		var found bool
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			var e error
			_, found, e = tx.ValidEvent(ctx, victim)
			return e
		}); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("%s was deleted on the strength of a signature alone", victim)
		}
	}
}

// A record this workspace did not authorize changes nothing at all.
//
// An unauthorized record must not reach the fold exclusion. If it did, anyone
// who could get an event onto a relay could make every reader drop events from
// its projections -- the same harm as deletion, without needing a key that can
// delete anything.
func TestAnUnauthorizedCompactionRecordIsNotHonoured(t *testing.T) {
	ctx := context.Background()
	denied := denyAuthorization()
	auth := &compactionRecordAuthorizer{testAuthorizer: testAuthorizer{result: allowAuthorization()}, recordResult: &denied}
	engine, store := newCompactionRecordIndexer(t, auth)
	title, _, task := seedPublishableTask(t, engine, "task-unauthorized-record")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	record := protocol.CompactionRecordV1{
		Schema:                 protocol.SchemaCompactionRecordV1,
		Repository:             testRepository,
		RetentionPolicyEventID: "cc" + repeatHex(62),
		BasisCheckpoints:       []string{checkpoint.ID.Hex()},
		PrunedEvents:           []string{title.ID.Hex()},
		ProjectionDigest:       repeatHex(64),
		CompactedAt:            1_700_000_000,
	}
	if _, err := engine.Ingest(ctx, envelope(t, signedCompactionRecord(t, 40, record), "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	accepted, err := engine.AcceptedCompactionRecords(ctx, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted) != 0 {
		t.Fatalf("accepted=%d, want a denied record honoured by nobody", len(accepted))
	}
	if _, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{}); !errors.Is(err, ErrNoCompactionRecord) {
		t.Fatalf("err=%v, want a denied record to authorize nothing", err)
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
		t.Fatal("a denied compaction record deleted an event")
	}
}

// A compaction record is itself unprunable.
//
// A later compaction that pruned an earlier record would erase the statement
// that made its own history reproducible: a restore would then re-admit
// everything the first compaction removed. The retention family vocabulary
// refuses the retention domain, and this pins that.
func TestCompactionRecordsAreNeverThemselvesPrunable(t *testing.T) {
	if _, prunable := protocol.RetentionFamilyForDomain(protocol.DomainRetention); prunable {
		t.Fatal("the retention domain is prunable: a compaction could erase the record of a compaction")
	}
	for _, domain := range []protocol.OperationDomain{protocol.DomainTask, protocol.DomainComment} {
		if _, prunable := protocol.RetentionFamilyForDomain(domain); !prunable {
			t.Fatalf("%s stopped being prunable; the positive cases must stay positive", domain)
		}
	}
}

// A compaction record that references a retention-policy revision other than
// the currently active one is refused at apply. Survivable for events (the
// shadow fold would catch a projection diff), but blobs have no projection
// to compare, so the pin check is the only backstop.
func TestApplyRefusesCompactionRecordWithStalePolicyPin(t *testing.T) {
	ctx := context.Background()
	engine, store := newCompactionRecordIndexer(t, &compactionRecordAuthorizer{testAuthorizer: testAuthorizer{result: allowAuthorization()}})
	_, _, task := seedPublishableTask(t, engine, "task-stale-pin")
	checkpoint := signedCheckpointFromTask(t, task, 30, 9)
	if _, err := engine.Ingest(ctx, envelope(t, checkpoint, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(30, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{Now: future})
	if err != nil {
		t.Fatal(err)
	}
	if !planned.Verified || len(planned.Plan.Candidates) == 0 {
		t.Fatal("plan must produce candidates for this test to be meaningful")
	}

	record, err := CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	record.RetentionPolicyEventID = "ff" + repeatHex(62)

	if _, err := engine.Ingest(ctx, envelope(t, signedCompactionRecord(t, 40, record), "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	_, err = engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{})
	if !errors.Is(err, ErrCompactionPolicyStale) {
		t.Fatalf("err=%v, want a refusal naming the stale policy pin", err)
	}
}
