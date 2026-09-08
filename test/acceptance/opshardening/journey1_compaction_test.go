package opshardening

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// JOURNEY 1, THE DESTRUCTIVE CASE — nostrig-2xpy.
//
//	"Hosted service loss does not prevent reconstruction from team-selected
//	 relays and backups."
//
// TestJourney1ReconstructionAfterTotalHostedServiceLoss proves that criterion
// for a repository nothing ever removed history from. This proves it for the one
// that had: a repository the owner compacted under a signed retention policy and
// a signed compaction record, so a set of signed events was DELETED before the
// backup was taken.
//
// That is a harder claim, and it is harder for a reason the pre-v4zf archive
// contract did not have to face. A compaction deletes the operations a retained
// checkpoint folded, and the exact replay basis naming them -- ordinarily derived
// state, recomputed by any reader holding the same corpus -- becomes derivable by
// nobody. An archive of signed events alone therefore restores a STRICTLY WEAKER
// workspace than its source: checkpoint-only seeds, missing_seed_provenance, and
// projections that are not byte-identical. The archive carries that one basis,
// and the materializer refuses it unless it reconstructs the signed checkpoint it
// is paired to.
//
// The walk ends with the case that has nothing to do with backups and everything
// to do with whether a compaction is real: a relay that never heard about the
// compaction re-serves the pruned events to the reconstructed workspace.
func TestJourney1ReconstructionOfACompactedRepository(t *testing.T) {
	journey(t, 1, "a compaction survives a backup: reconstruction reproduces the pruning")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "compacted")
	w.publishBatch(t, 3)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}

	relay := fakerelay.Start(t, fakerelay.Script{Events: dereference(append([]*gonostr.Event{w.policy}, w.operations...))})
	teamRelays := []string{relay.URL()}

	sourceDir := filepath.Join(root, "coordinator")
	source := openWorkspace(t, sourceDir, fetcher, teamRelays, indexer.Options{})
	source.ingestAll(t, w.operations, relay.URL())
	source.recordCoverage(t, w.repository, teamRelays, indexstore.CompletenessComplete, "")
	source.rebuild(t, w.repository)

	// --- The owner authorizes deletion, twice over: a retention window, and then
	// --- a record of what was actually removed under it. ---
	retention, err := manifestnostr.BuildRetentionPolicyEntityEvent(protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: w.repository,
		Policy: w.policyCoordinate, PolicyEventID: w.policy.ID.Hex(),
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: protocol.MinRetentionDays},
		},
	}, time.Unix(50, 0))
	if err != nil {
		t.Fatal(err)
	}
	source.ingestAll(t, []*gonostr.Event{w.signedEntity(t, retention)}, relay.URL())
	source.rebuild(t, w.repository)

	// A checkpoint over one task. It is what makes that task's operations
	// prunable, and once they are gone it is all a reader has left.
	task, found, err := source.engine.Task(ctx, indexstore.TaskKey{Repository: w.repository, TaskID: "task-00"})
	if err != nil || !found {
		t.Fatalf("task-00 found=%v err=%v", found, err)
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		t.Fatal(err)
	}
	checkpointEvent, err := manifestnostr.BuildManifestCheckpointEvent(checkpoint, time.Unix(60, 0))
	if err != nil {
		t.Fatal(err)
	}
	source.ingestAll(t, []*gonostr.Event{w.signedEntity(t, checkpointEvent)}, relay.URL())
	source.rebuild(t, w.repository)

	future := func() time.Time { return time.Unix(60, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := source.engine.CompactRepository(ctx, w.repository, indexer.CompactionOptions{Now: future})
	if err != nil {
		t.Fatalf("compaction refused a checkpointed corpus: %v", err)
	}
	if !planned.Verified || len(planned.Plan.Candidates) == 0 {
		t.Fatalf("planned=%+v, want a verified plan with candidates", planned)
	}
	payload, err := indexer.CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := protocol.BuildCompactionRecordOperation(payload, w.policyCoordinate, w.policy.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	recordEvent, err := manifestnostr.BuildManifestOperationEvent(operation, time.Unix(70, 0))
	if err != nil {
		t.Fatal(err)
	}
	source.ingestAll(t, []*gonostr.Event{w.signedEntity(t, recordEvent)}, relay.URL())
	applied, err := source.engine.ApplyCompactionRecords(ctx, w.repository, indexer.CompactionOptions{})
	if err != nil {
		t.Fatalf("apply the record its own plan proved safe: %v", err)
	}
	if applied.Deleted == 0 {
		t.Fatal("nothing was deleted, so nothing here tests a compaction surviving a backup")
	}
	source.rebuild(t, w.repository)

	before := source.fingerprint(t, w.repository)
	tasksBefore := source.taskCount(t, w.repository)
	t.Logf("compacted: deleted=%d projection=%s tasks=%d", applied.Deleted, before.Digest, tasksBefore)

	// --- The backup. ---
	archivePath := filepath.Join(root, "manifest.backup")
	archiveFile, err := createFile(t, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	report, err := backup.Create(ctx, backup.Source{
		Store: source.store, Repository: w.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Fetcher: fetcher, Relays: teamRelays}),
	}, archiveFile, backup.Options{
		ExpectedRelays: teamRelays, ChunkEvents: 3, PageSize: 3,
		ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	})
	if err != nil {
		t.Fatalf("backup create: %v", err)
	}
	if err := archiveFile.Close(); err != nil {
		t.Fatal(err)
	}
	// The archive says, in its header, that it was taken from a repository whose
	// history had been pruned. An operator reading only the header can tell.
	if !report.Compaction.Compacted() || report.Compaction.PrunedEventCount != applied.Deleted {
		t.Fatalf("archive compaction summary=%#v, want it to declare the %d-event pruning",
			report.Compaction, applied.Deleted)
	}
	if report.Compaction.SeedBasisCount == 0 {
		t.Fatal("the archive carries no replay basis, so the pruning destroyed seed provenance it cannot restore")
	}
	if report.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("archive completeness=%s reasons=%v, want a compacted archive to be complete",
			report.Completeness, report.CompletenessReasons)
	}

	// --- TOTAL LOSS. ---
	source.close()
	relay.Close()
	wipe(t, sourceDir)

	// --- Reconstruction from the archive alone, offline. ---
	restoredDir := filepath.Join(root, "restored")
	restored := openWorkspace(t, restoredDir, fetcher, nil, indexer.Options{})
	defer restored.close()
	handle, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	result, err := backup.Restore(ctx, handle, backup.RestoreDependencies{
		Store: restored.store,
		Authorizer: func(_ backup.Header, records []backup.AuthorityRecord) (indexer.Authorizer, error) {
			archiveFetcher, buildErr := backup.NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(archiveFetcher, []string{backup.ArchiveRelay}, restored.store), nil
		},
	}, backup.RestoreOptions{
		Repository: w.repository, ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	})
	if err != nil {
		t.Fatalf("restore a compacted archive: %v", err)
	}
	if result.CompactionRecords == 0 || result.SeedBasesInstalled == 0 {
		t.Fatalf("restore folded %d records and installed %d bases, want both",
			result.CompactionRecords, result.SeedBasesInstalled)
	}
	if len(result.UnresolvedEvents) != 0 {
		t.Fatalf("restore left %d event(s) unresolved: %v", len(result.UnresolvedEvents), result.UnresolvedEvents)
	}

	// THE ASSERTION: byte-identical to the COMPACTED source, not to the history
	// it had before the compaction.
	after := restored.fingerprint(t, w.repository)
	if !bytes.Equal(before.Bytes, after.Bytes) {
		t.Fatalf("a compacted repository did not reconstruct byte-identically:\n destroyed %s\n restored  %s",
			before.Digest, after.Digest)
	}
	if got := restored.taskCount(t, w.repository); got != tasksBefore {
		t.Fatalf("restored workspace serves %d tasks, the compacted source served %d", got, tasksBefore)
	}
	if result.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("restore completeness=%s reasons=%v", result.Completeness, result.CompletenessReasons)
	}

	// --- AND THE CHATTY RELAY. ---
	//
	// A relay that never heard about the compaction comes back serving every
	// event the owner pruned. This is the case where "the archive reproduced the
	// pruning" is either true or decorative: the reconstructed workspace now
	// HOLDS the deleted bytes again, and it must still fold to the projection the
	// compacted source served. If the exclusion were not carried by the signed
	// record the archive transported, the projection would move here and every
	// reader of this workspace would disagree with the source it restored.
	chatty := fakerelay.Start(t, fakerelay.Script{
		Events: dereference(append([]*gonostr.Event{w.policy, retention, checkpointEvent, recordEvent}, w.operations...)),
	})
	liveEngine, err := indexer.New(restored.store,
		localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{chatty.URL()}, restored.store),
		indexer.NewDefaultNostrSource(), indexer.Options{
			MaxBackfillEvents: 500, Materializer: materializerConfig(),
		})
	if err != nil {
		t.Fatal(err)
	}
	upper := int64(1_900_000_000)
	filters, err := indexer.OperationFilters(w.repository, indexer.QueryBounds{Until: &upper})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := liveEngine.BackfillStream(ctx, indexer.RepositoryStream{
		Repository: w.repository, Relay: chatty.URL(), Query: filters,
		UpperBound: upper, ScanGeneration: "scan-chatty",
	})
	if err != nil {
		t.Fatalf("chatty relay session: %v", err)
	}
	if len(scan.Results) == 0 {
		t.Fatal("the chatty relay delivered nothing, so re-admission was never exercised")
	}
	readmitted := 0
	for _, pruned := range payload.PrunedEvents {
		if err := restored.store.View(ctx, func(tx indexstore.ReadTx) error {
			_, present, e := tx.ValidEvent(ctx, pruned)
			if e == nil && present {
				readmitted++
			}
			return e
		}); err != nil {
			t.Fatal(err)
		}
	}
	if readmitted == 0 {
		t.Fatal("the chatty relay re-admitted none of the pruned events, so the exclusion was never under test")
	}
	if _, err := liveEngine.RebuildRepository(ctx, w.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatalf("rebuild after the chatty relay session: %v", err)
	}
	converged := restored.fingerprint(t, w.repository)
	if !bytes.Equal(before.Bytes, converged.Bytes) {
		t.Fatalf("a relay re-serving %d pruned events moved the reconstructed projection: %s -> %s",
			readmitted, after.Digest, converged.Digest)
	}
	t.Logf("criterion PROVEN: %d pruned events re-admitted, projection unmoved at %s", readmitted, converged.Digest)
}
