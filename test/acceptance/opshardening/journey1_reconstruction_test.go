package opshardening

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// JOURNEY 1 — THE PHASE 3 CRITERION.
//
//	"Hosted service loss does not prevent reconstruction from team-selected
//	 relays and backups."
//
// The loss is total and the test makes it total on purpose: the coordinator's
// handles are discarded, both relays are stopped, and BOTH index directories
// are deleted from the filesystem and asserted gone. What is left is one archive
// file and a relay that can be started again.
//
// Reconstruction then has to come from those two things alone, and the assertion
// is not "it ran": it is that the rebuilt workspace's projections are
// byte-identical to the ones the destroyed coordinator served, at the same
// evidence frontier, having re-verified every signature on the way in.
func TestJourney1ReconstructionAfterTotalHostedServiceLoss(t *testing.T) {
	journey(t, 1, "hosted service loss does not prevent reconstruction from team-selected relays and backups")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "reconstruction")
	w.publishBatch(t, 4)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}

	// --- The team's relays, and the coordinator serving from them. ---
	primary := fakerelay.Start(t, fakerelay.Script{Events: dereference(append([]*gonostr.Event{w.policy}, w.operations...))})
	secondary := fakerelay.Start(t, fakerelay.Script{Events: dereference(append([]*gonostr.Event{w.policy}, w.operations...))})
	teamRelays := []string{primary.URL(), secondary.URL()}

	coordinatorDir := filepath.Join(root, "coordinator")
	agentDir := filepath.Join(root, "agent")
	coordinator := openWorkspace(t, coordinatorDir, fetcher, teamRelays, indexer.Options{})
	agent := openWorkspace(t, agentDir, fetcher, teamRelays, indexer.Options{})

	// Both machines ingest the batch, attributed to both relays: this is a real
	// two-relay pool, so the archive's contribution manifest has something to
	// say. The second relay is deliberately given one operation the first never
	// served, so exclusivity is a fact rather than a formality.
	shared := w.operations[:len(w.operations)-1]
	exclusive := w.operations[len(w.operations)-1:]
	for _, machine := range []*workspace{coordinator, agent} {
		machine.ingestAll(t, shared, primary.URL())
		machine.ingestAll(t, shared, secondary.URL())
		machine.ingestAll(t, exclusive, secondary.URL())
		machine.recordCoverage(t, w.repository, teamRelays, indexstore.CompletenessComplete, "")
		machine.rebuild(t, w.repository)
	}
	if got := coordinator.taskCount(t, w.repository); got != 4 {
		t.Fatalf("coordinator serves %d tasks, want the 4 published", got)
	}
	before := coordinator.fingerprint(t, w.repository)
	frontierBefore := coordinator.activeGeneration(t, w.repository)
	t.Logf("pre-loss: generation=%s projection=%s", frontierBefore, before.Digest)

	// --- Take the backup. This is the only durable artifact that survives. ---
	archivePath := filepath.Join(root, "manifest.backup")
	archiveFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	report, err := backup.Create(ctx, backup.Source{
		Store: coordinator.store, Repository: w.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{
			Fetcher: fetcher, Relays: teamRelays,
		}),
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
	if report.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("archive completeness=%s reasons=%v, want complete", report.Completeness, report.CompletenessReasons)
	}
	if report.EventCount != len(w.operations) {
		t.Fatalf("archive holds %d events, want the %d published", report.EventCount, len(w.operations))
	}
	// The archive's coverage evidence is honest about which relay held what.
	var exclusiveSeen bool
	for _, contribution := range report.Header.Contributions {
		if contribution.Relay == secondary.URL() && contribution.ExclusiveEventCount == len(exclusive) {
			exclusiveSeen = true
		}
	}
	if !exclusiveSeen {
		t.Fatalf("archive does not record the second relay's exclusive contribution: %#v", report.Header.Contributions)
	}

	// --- TOTAL LOSS. ---
	//
	// Coordinator handles discarded (a process exit, as far as this subsystem is
	// concerned), both relays stopped, both index directories deleted.
	coordinator.close()
	agent.close()
	primary.Close()
	secondary.Close()
	wipe(t, coordinatorDir)
	wipe(t, agentDir)
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("the archive did not survive the loss: %v", err)
	}

	// --- Reconstruction from the archive alone, with no network at all. ---
	restoredDir := filepath.Join(root, "restored")
	restoredStore := openWorkspace(t, restoredDir, fetcher, nil, indexer.Options{})
	defer restoredStore.close()
	handle, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	restore, err := backup.Restore(ctx, handle, backup.RestoreDependencies{
		Store: restoredStore.store,
		Authorizer: func(_ backup.Header, records []backup.AuthorityRecord) (indexer.Authorizer, error) {
			// No relay, no fallback: the archive carried the policy its own
			// history was authorized under, so reconstruction is offline.
			archiveFetcher, buildErr := backup.NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(archiveFetcher, []string{backup.ArchiveRelay}, restoredStore.store), nil
		},
	}, backup.RestoreOptions{
		Repository: w.repository, ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !restore.FrontierMatches {
		t.Fatalf("restore reached a different evidence frontier: events=%d/%d corpus=%s/%s",
			restore.EventCount, report.Header.Frontier.EventCount,
			restore.CorpusDigest, report.Header.Frontier.CorpusDigest)
	}
	if len(restore.UnresolvedEvents) != 0 {
		t.Fatalf("restore left %d event(s) unresolved: %v", len(restore.UnresolvedEvents), restore.UnresolvedEvents)
	}

	// THE ASSERTION: byte-identical projections at the same evidence frontier.
	after := restoredStore.fingerprint(t, w.repository)
	if !bytes.Equal(before.Bytes, after.Bytes) {
		t.Fatalf("reconstruction is not byte-identical:\n destroyed %s\n restored  %s", before.Digest, after.Digest)
	}
	if restore.CorpusDigest != report.Header.Frontier.CorpusDigest {
		t.Fatalf("corpus digest moved: %s vs %s", restore.CorpusDigest, report.Header.Frontier.CorpusDigest)
	}
	if got := restoredStore.taskCount(t, w.repository); got != 4 {
		t.Fatalf("restored workspace serves %d tasks, want 4", got)
	}
	t.Logf("post-loss: projection=%s frontier=%s (byte-identical)", after.Digest, restore.CorpusDigest)

	// --- And a FRESH RELAY SESSION converges rather than diverging. ---
	//
	// The team brings a relay back. It re-serves history the archive already
	// carried, which is the case where a naive implementation would double-apply
	// or reorder something. The projection must not move.
	revived := fakerelay.Start(t, fakerelay.Script{Events: dereference(append([]*gonostr.Event{w.policy}, w.operations...))})
	liveEngine, err := indexer.New(restoredStore.store,
		localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{revived.URL()}, restoredStore.store),
		indexer.NewDefaultNostrSource(), indexer.Options{
			MaxBackfillEvents: 500,
			Materializer:      materializerConfig(),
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
		Repository: w.repository, Relay: revived.URL(), Query: filters,
		UpperBound: upper, ScanGeneration: "scan-revived",
	})
	if err != nil {
		t.Fatalf("fresh relay session: %v", err)
	}
	if len(scan.Results) == 0 {
		t.Fatal("the revived relay delivered nothing, so convergence was not exercised")
	}
	if _, err := liveEngine.RebuildRepository(ctx, w.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatalf("rebuild after the fresh relay session: %v", err)
	}
	converged := restoredStore.fingerprint(t, w.repository)
	if !bytes.Equal(before.Bytes, converged.Bytes) {
		t.Fatalf("a fresh relay session moved the reconstructed projection: %s -> %s", after.Digest, converged.Digest)
	}

	// The reconstruction is also independently verifiable: a deep verification
	// of the rebuilt index finds no drift against the corpus it replayed.
	verification, err := liveEngine.VerifyRepository(ctx, w.repository)
	if err != nil {
		t.Fatalf("deep verify the reconstruction: %v", err)
	}
	if !verification.Clean() {
		t.Fatalf("the reconstructed index drifted from its own corpus: %#v", verification.Drift)
	}
	t.Logf("criterion PROVEN: reconstruction byte-identical, relay session converged, deep verify clean")
}

// A tampered archive is refused, so reconstruction cannot be poisoned by the
// one artifact the whole criterion depends on.
func TestJourney1TamperedArchiveIsRefused(t *testing.T) {
	journey(t, 1, "the archive reconstruction depends on refuses a tampered byte")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "tamper")
	w.publishBatch(t, 2)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}

	source := openWorkspace(t, filepath.Join(root, "source"), fetcher, []string{"wss://a.example"}, indexer.Options{})
	source.ingestAll(t, w.operations, "wss://a.example")
	source.recordCoverage(t, w.repository, []string{"wss://a.example"}, indexstore.CompletenessComplete, "")
	source.rebuild(t, w.repository)

	var archive bytes.Buffer
	if _, err := backup.Create(ctx, backup.Source{
		Store: source.store, Repository: w.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://a.example"}}),
	}, &archive, backup.Options{
		ChunkEvents: 2, ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	}); err != nil {
		t.Fatal(err)
	}
	source.close()

	// Flip one bit in the middle of the stream.
	tampered := append([]byte(nil), archive.Bytes()...)
	tampered[len(tampered)/2] ^= 0x01

	target := openWorkspace(t, filepath.Join(root, "target"), fetcher, nil, indexer.Options{})
	defer target.close()
	_, err := backup.Restore(ctx, bytes.NewReader(tampered), backup.RestoreDependencies{
		Store: target.store,
		Authorizer: func(_ backup.Header, records []backup.AuthorityRecord) (indexer.Authorizer, error) {
			archiveFetcher, buildErr := backup.NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(archiveFetcher, []string{backup.ArchiveRelay}, target.store), nil
		},
	}, backup.RestoreOptions{Repository: w.repository})
	if err == nil {
		t.Fatal("a tampered archive restored without complaint")
	}
	// Whatever the flipped byte landed in -- a header field, a chunk payload, a
	// framing character -- the archive must refuse rather than restore a
	// repository nobody signed.
	if !containsAll(err.Error(), "backup archive") {
		t.Fatalf("err=%v, want a stated archive refusal", err)
	}
	t.Logf("tampered archive refused: %v", err)
}
