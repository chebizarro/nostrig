package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

const (
	relayA = "wss://relay-a.example"
	relayB = "wss://relay-b.example"
)

// testCorpus is a genuinely signed repository: an owner, the owner-signed
// repository policy every operation pins, and the history itself.
type testCorpus struct {
	owner            gonostr.SecretKey
	ownerHex         string
	repository       string
	policy           *gonostr.Event
	policyCoordinate string
	// shared is served by both relays; exclusiveB only by the second, which is
	// what makes the per-relay contribution manifest testable rather than
	// decorative.
	shared     []*gonostr.Event
	exclusiveB []*gonostr.Event
}

func (c testCorpus) all() []*gonostr.Event {
	return append(append([]*gonostr.Event(nil), c.shared...), c.exclusiveB...)
}

func buildTestCorpus(t *testing.T) testCorpus {
	t.Helper()
	owner := gonostr.Generate()
	corpus := testCorpus{owner: owner, ownerHex: owner.Public().Hex()}
	corpus.repository = nip34.RepoAddress(corpus.ownerHex, "reconstruction")

	d, err := protocol.EntityDValue(protocol.EntityPolicy, corpus.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{corpus.ownerHex},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	entity := protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: corpus.repository, ID: "current", Data: data,
	}
	content, err := json.Marshal(entity)
	if err != nil {
		t.Fatal(err)
	}
	policyEvent := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(5), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, corpus.repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := policyEvent.Sign(owner); err != nil {
		t.Fatal(err)
	}
	corpus.policy = policyEvent
	corpus.policyCoordinate = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, corpus.ownerHex, d)

	// Two tasks with causal chains, so the restored fold has real parents to
	// resolve rather than a flat set of independent registers.
	first := corpus.operation(t, 10, "task-alpha", protocol.OpFieldSet, "title", "Alpha")
	firstLifecycle := corpus.lifecycle(t, 20, "task-alpha", first.ID.Hex())
	firstDescription := corpus.operation(t, 30, "task-alpha", protocol.OpFieldSet, "description", "restored", firstLifecycle.ID.Hex())
	second := corpus.operation(t, 12, "task-beta", protocol.OpFieldSet, "title", "Beta")
	secondLifecycle := corpus.lifecycle(t, 22, "task-beta", second.ID.Hex())

	// A collaboration entity joins the corpus so the proof covers more than the
	// task graph: a reconstruction that re-derived every task and lost the
	// repository's formulas has not reconstructed the workspace.
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{
		Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: "Build",
		Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}},
	}, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	formulaEvent, err := nip34.BuildFormulaEntityEvent(formula, corpus.repository, time.Unix(40, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := formulaEvent.Sign(owner); err != nil {
		t.Fatal(err)
	}

	corpus.shared = []*gonostr.Event{first, firstLifecycle, second, secondLifecycle, formulaEvent}
	// Only the second relay ever served this one. If a restore lost it, the
	// task-alpha projection would differ; if the contribution manifest lost it,
	// the archive would be claiming coverage it does not have.
	corpus.exclusiveB = []*gonostr.Event{firstDescription}
	return corpus
}

func (c testCorpus) operation(t *testing.T, createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: c.repository, TaskID: taskID,
		Policy: c.policyCoordinate, PolicyEventID: c.policy.ID.Hex(),
		Parents: append([]string(nil), parents...), Field: field, Value: raw,
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(c.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

func (c testCorpus) lifecycle(t *testing.T, createdAt int64, taskID, parent string) *gonostr.Event {
	t.Helper()
	return c.operation(t, createdAt, taskID, protocol.OpLifecycleTransition, "", materializer.LifecycleTransitionPayload{
		Status: "open", StatusCategory: protocol.StatusUnstarted,
	}, parent)
}

// staticPolicyFetcher serves the owner-signed policy without a network. The
// loader still verifies everything it is handed.
type staticPolicyFetcher struct{ events []*gonostr.Event }

func (f *staticPolicyFetcher) Fetch(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error) {
	return append([]*gonostr.Event(nil), f.events...), nil
}

func openIndex(t *testing.T, dir string) *indexsqlite.Store {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(context.Background(), filepath.Join(dir, "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newTestIndexer(t *testing.T, store indexstore.Store, authorizer indexer.Authorizer, relay indexer.RelaySource) *indexer.Indexer {
	t.Helper()
	engine, err := indexer.New(store, authorizer, relay, indexer.Options{
		MaxBackfillEvents: 500,
		Materializer:      materializer.Config{ProtocolVersion: "3", MaterializerVersion: "backup-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func envelopeFor(t *testing.T, event *gonostr.Event, relay string) indexer.SourceEnvelope {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	stream := indexstore.RelayStreamOperations
	if int(event.Kind) == protocol.KindCollaborationEntity {
		stream = indexstore.RelayStreamEntities
	}
	return indexer.SourceEnvelope{
		Relay: relay, Event: event, Raw: raw, Encoding: indexstore.RawEncodingExactRelayWire,
		Stream: stream, FilterDigest: indexstore.DigestBytes([]byte(stream)),
		ScanGeneration: "scan-source", ReceivedAt: time.Unix(1_800_000_000, 0).UTC(),
	}
}

// seedSourceIndex builds the workspace a backup is taken from: both relays
// served the shared history, only the second served its exclusive event, and
// both recorded complete coverage.
func seedSourceIndex(t *testing.T, ctx context.Context, corpus testCorpus, store indexstore.Store, engine *indexer.Indexer) {
	t.Helper()
	deliver := func(event *gonostr.Event, relays ...string) {
		for _, relay := range relays {
			if _, err := engine.Ingest(ctx, envelopeFor(t, event, relay)); err != nil {
				t.Fatalf("ingest %s from %s: %v", event.ID.Hex(), relay, err)
			}
		}
	}
	for _, event := range corpus.shared {
		deliver(event, relayA, relayB)
	}
	for _, event := range corpus.exclusiveB {
		deliver(event, relayB)
	}
	observed := time.Unix(1_800_000_100, 0).UTC()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, relay := range []string{relayA, relayB} {
			for _, stream := range []indexstore.RelayStream{indexstore.RelayStreamOperations, indexstore.RelayStreamEntities} {
				key := indexstore.CursorKey{
					Repository: corpus.repository, Relay: relay, Stream: stream,
					FilterDigest: indexstore.DigestBytes([]byte(stream)),
				}
				cursor := indexstore.RelayCursor{
					Key: key, BoundarySecond: 40, ScanGeneration: "scan-source",
					LowerBound: 0, UpperBound: 100, LastSuccessAt: observed,
				}
				if err := tx.PutCursor(ctx, cursor); err != nil {
					return err
				}
				if err := tx.PutCoverage(ctx, indexstore.Coverage{
					Key: key, NetworkState: indexstore.CompletenessComplete,
					SemanticState: indexstore.CompletenessComplete, ScanGeneration: "scan-source",
					LowerBound: 0, UpperBound: 100, Cursor: cursor, ObservedAt: observed,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// THE Phase 3 criterion: hosted service loss does not prevent reconstruction
// from team-selected relays and backups.
//
// The proof is deliberately destructive. The source index is archived, then its
// whole directory is deleted -- so nothing later in the test can read it even by
// accident -- and the workspace is rebuilt into a fresh directory from the
// archive alone, with no relay and no policy service. The assertion is not
// "restore ran": it is that the reconstructed repository projection snapshot is
// byte-for-byte the snapshot the destroyed index held, at the same evidence
// frontier, having re-derived every projection from the signed events.
func TestReconstructionFromArchiveProducesByteIdenticalProjections(t *testing.T) {
	ctx := context.Background()
	corpus := buildTestCorpus(t)
	root := t.TempDir()
	sourceDir := filepath.Join(root, "source")
	archivePath := filepath.Join(root, "manifest.backup")

	fetcher := &staticPolicyFetcher{events: []*gonostr.Event{corpus.policy}}
	sourceStore := openIndex(t, sourceDir)
	sourceAuthorizer := localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{relayA, relayB}, sourceStore)
	sourceEngine := newTestIndexer(t, sourceStore, sourceAuthorizer, nil)
	seedSourceIndex(t, ctx, corpus, sourceStore, sourceEngine)

	sourceRebuild, err := sourceEngine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto})
	if err != nil || !sourceRebuild.Activated {
		t.Fatalf("source rebuild activated=%v err=%v", sourceRebuild.Activated, err)
	}
	before, err := Fingerprint(ctx, sourceStore, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Present || len(before.Bytes) < 64 {
		t.Fatalf("source projection fingerprint is empty: %#v", before)
	}
	assertSourceProjection(t, ctx, sourceStore, corpus)

	archiveFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Create(ctx, Source{
		Store: sourceStore, Repository: corpus.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{
			Fetcher: fetcher, Relays: []string{relayA, relayB},
		}),
	}, archiveFile, Options{
		// Deliberately tiny bounds so a six-event corpus still exercises multiple
		// chunks and multiple store pages: chunking that only ever runs once is
		// chunking that has never been tested.
		ChunkBytes: 512, ChunkEvents: 2, PageSize: 2,
		ExpectedRelays:  []string{relayA, relayB},
		ProtocolVersion: "3", MaterializerVersion: "backup-test",
	})
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	if err := archiveFile.Close(); err != nil {
		t.Fatal(err)
	}

	if report.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("archive completeness=%s reasons=%v gaps=%#v, want complete",
			report.Completeness, report.CompletenessReasons, report.DeclaredGaps)
	}
	if report.EventCount != len(corpus.all()) {
		t.Fatalf("archived %d events, corpus holds %d", report.EventCount, len(corpus.all()))
	}
	if report.ChunkCount < 3 {
		t.Fatalf("chunk_count=%d, want a genuinely chunked archive", report.ChunkCount)
	}
	if report.AuthorityRecordCount == 0 {
		t.Fatal("the archive carries no repository policy, so an offline restore could not authorize anything")
	}
	assertContributions(t, report.Header.Contributions, len(corpus.shared), len(corpus.exclusiveB))

	// Hosted service loss, simulated exactly: the index and its whole directory
	// are gone.
	if err := sourceStore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(sourceDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sourceDir); !os.IsNotExist(err) {
		t.Fatalf("source index survived the wipe: %v", err)
	}

	targetDir := filepath.Join(root, "restored")
	targetStore := openIndex(t, targetDir)
	defer targetStore.Close()
	handle, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	restored, err := Restore(ctx, handle, RestoreDependencies{
		Store: targetStore,
		Authorizer: func(_ Header, records []AuthorityRecord) (indexer.Authorizer, error) {
			// No relay, no fallback: the restore has nothing but the archive.
			archiveFetcher, buildErr := NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(archiveFetcher, []string{ArchiveRelay}, targetStore), nil
		},
	}, RestoreOptions{Repository: corpus.repository})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}

	if !restored.FrontierMatches {
		t.Fatalf("restore reached a different evidence frontier: events=%d/%d corpus=%s/%s",
			restored.EventCount, report.Header.Frontier.EventCount,
			restored.CorpusDigest, report.Header.Frontier.CorpusDigest)
	}
	if len(restored.UnresolvedEvents) != 0 {
		t.Fatalf("restore left %d event(s) unresolved: %v", len(restored.UnresolvedEvents), restored.UnresolvedEvents)
	}
	after, err := Fingerprint(ctx, targetStore, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.Bytes, after.Bytes) {
		t.Fatalf("reconstruction is not byte-identical:\nsource  %s\nrestored %s", before.Digest, after.Digest)
	}
	if !restored.ProjectionMatches {
		t.Fatalf("restore did not recognize its own match: archive=%s restored=%s",
			report.Header.Frontier.ProjectionDigest, restored.Projection.Digest)
	}
	// The rebuild input digest is derived from event identities, raw digests, and
	// authorization decisions, and from nothing local. Two indexes agreeing on it
	// is the statement that the restored workspace re-decided the same corpus the
	// same way, rather than merely landing on the same rows.
	if restored.Rebuild.InputSetDigest != sourceRebuild.InputSetDigest {
		t.Fatalf("input set digest=%s, source=%s", restored.Rebuild.InputSetDigest, sourceRebuild.InputSetDigest)
	}
	if restored.Coverage.State != indexstore.CompletenessComplete || len(restored.Coverage.OpenGaps) != 0 {
		t.Fatalf("restored coverage=%s gaps=%d, want the archive's complete evidence",
			restored.Coverage.State, len(restored.Coverage.OpenGaps))
	}
	if restored.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("restore completeness=%s reasons=%v", restored.Completeness, restored.CompletenessReasons)
	}
	assertRestoredProvenance(t, ctx, targetStore, corpus)

	// ... and a fresh relay session over the reconstructed workspace converges
	// rather than diverging: the relay re-serves history the archive already
	// carried, and the projection must not move.
	relay := fakerelay.Start(t, fakerelay.Script{Events: dereference(corpus.all())})
	liveEngine := newTestIndexer(t, targetStore, localindex.NewIndexedPolicyAuthorizerWithFetcher(
		&staticPolicyFetcher{events: []*gonostr.Event{corpus.policy}}, []string{relay.URL()}, targetStore),
		indexer.NewDefaultNostrSource())
	upperBound := int64(1_900_000_000)
	filters, err := indexer.OperationFilters(corpus.repository, indexer.QueryBounds{Until: &upperBound})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := liveEngine.BackfillStream(ctx, indexer.RepositoryStream{
		Repository: corpus.repository, Relay: relay.URL(), Query: filters,
		UpperBound: upperBound, ScanGeneration: "scan-live",
	})
	if err != nil {
		t.Fatalf("fresh relay session: %v", err)
	}
	if len(scan.Results) == 0 {
		t.Fatal("the fresh relay session delivered nothing, so it proved no convergence")
	}
	if _, err := liveEngine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatalf("rebuild after the fresh relay session: %v", err)
	}
	converged, err := Fingerprint(ctx, targetStore, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.Bytes, converged.Bytes) {
		t.Fatalf("a relay session over the restored workspace moved the projection: %s -> %s", after.Digest, converged.Digest)
	}
}

// assertSourceProjection keeps the byte comparison meaningful. A snapshot that
// happened to be empty on both sides would compare equal and prove nothing, so
// the source is required to actually hold the corpus before it is archived.
func assertSourceProjection(t *testing.T, ctx context.Context, store indexstore.Store, corpus testCorpus) {
	t.Helper()
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, corpus.repository)
		if err != nil || !found {
			return fmt.Errorf("active generation found=%v err=%v", found, err)
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(ctx, corpus.repository, generation)
		if err != nil {
			return err
		}
		if len(snapshot.Tasks) != 2 {
			return fmt.Errorf("source holds %d tasks, want 2", len(snapshot.Tasks))
		}
		if len(snapshot.Formulas) != 1 {
			return fmt.Errorf("source holds %d formulas, want 1", len(snapshot.Formulas))
		}
		for _, task := range snapshot.Tasks {
			if task.MaterializerCompleteness != indexstore.CompletenessComplete {
				return fmt.Errorf("task %s completeness=%s, want a settled fold to compare",
					task.Key.TaskID, task.MaterializerCompleteness)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func assertContributions(t *testing.T, contributions []RelayContribution, shared, exclusive int) {
	t.Helper()
	byRelay := map[string]RelayContribution{}
	for _, contribution := range contributions {
		byRelay[contribution.Relay] = contribution
	}
	first, found := byRelay[relayA]
	if !found {
		t.Fatalf("no contribution recorded for %s", relayA)
	}
	second, found := byRelay[relayB]
	if !found {
		t.Fatalf("no contribution recorded for %s", relayB)
	}
	if first.EventCount != shared {
		t.Fatalf("%s contributed %d events, want %d", relayA, first.EventCount, shared)
	}
	if second.EventCount != shared+exclusive {
		t.Fatalf("%s contributed %d events, want %d", relayB, second.EventCount, shared+exclusive)
	}
	// The honesty assertion: the archive must say that one relay held history the
	// other did not, and must not attribute exclusivity to the relay that had no
	// exclusive events.
	if second.ExclusiveEventCount != exclusive {
		t.Fatalf("%s exclusive=%d, want %d", relayB, second.ExclusiveEventCount, exclusive)
	}
	if first.ExclusiveEventCount != 0 {
		t.Fatalf("%s exclusive=%d, want 0: every event it served was also served elsewhere", relayA, first.ExclusiveEventCount)
	}
}

// assertRestoredProvenance proves the reconstruction kept per-relay evidence
// rather than flattening it into "came from a backup".
func assertRestoredProvenance(t *testing.T, ctx context.Context, store indexstore.Store, corpus testCorpus) {
	t.Helper()
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		observations, err := tx.ListValidEventObservations(ctx, corpus.repository, indexstore.ValidEventQuery{})
		if err != nil {
			return err
		}
		relays := map[string]int{}
		exclusive := corpus.exclusiveB[0].ID.Hex()
		exclusiveRelays := map[string]struct{}{}
		for _, observation := range observations {
			relays[observation.Relay]++
			if observation.EventID == exclusive {
				exclusiveRelays[observation.Relay] = struct{}{}
			}
		}
		if relays[relayA] == 0 || relays[relayB] == 0 {
			return fmt.Errorf("restored observations lost a relay: %#v", relays)
		}
		if len(exclusiveRelays) != 1 {
			return fmt.Errorf("the single-relay event is attributed to %d relays after restore", len(exclusiveRelays))
		}
		if _, found := exclusiveRelays[relayB]; !found {
			return fmt.Errorf("the single-relay event was re-attributed to %v", exclusiveRelays)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func dereference(events []*gonostr.Event) []gonostr.Event {
	output := make([]gonostr.Event, 0, len(events))
	for _, event := range events {
		output = append(output, *event)
	}
	return output
}
