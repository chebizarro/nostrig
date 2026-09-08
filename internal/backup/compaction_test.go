package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
)

// compactedSource is a repository whose history an owner-signed compaction
// record has already pruned, and which is therefore the case this whole file
// exists for: an index whose projections cannot be re-derived from the events it
// still holds.
type compactedSource struct {
	corpus     testCorpus
	dir        string
	store      *indexsqlite.Store
	engine     *indexer.Indexer
	fetcher    *staticPolicyFetcher
	checkpoint *gonostr.Event
	record     *gonostr.Event
	pruned     []string
	rebuild    indexer.RebuildResult
	projection ProjectionFingerprint
}

// newCompactedSource drives the whole v4zf walk -- policy, checkpoint, plan,
// prove, sign, fold, apply -- so the archive under test is taken from a genuinely
// compacted index rather than one a test hand-edited into looking compacted.
func newCompactedSource(t *testing.T, ctx context.Context, root string) *compactedSource {
	t.Helper()
	corpus := buildTestCorpus(t)
	dir := filepath.Join(root, "source")
	fetcher := &staticPolicyFetcher{events: []*gonostr.Event{corpus.policy}}
	store := openIndex(t, dir)
	engine := newTestIndexer(t, store, localindex.NewIndexedPolicyAuthorizerWithFetcher(
		fetcher, []string{relayA, relayB}, store), nil)
	seedSourceIndex(t, ctx, corpus, store, engine)

	// An owner-signed retention policy. Without one a compaction refuses, so
	// this is the authority the whole chain hangs from.
	retention, err := nip34.BuildRetentionPolicyEntityEvent(protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: corpus.repository,
		Policy: corpus.policyCoordinate, PolicyEventID: corpus.policy.ID.Hex(),
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: protocol.MinRetentionDays},
		},
	}, time.Unix(50, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := retention.Sign(corpus.owner); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Ingest(ctx, envelopeFor(t, retention, relayA)); err != nil {
		t.Fatalf("ingest retention policy: %v", err)
	}
	corpus.shared = append(corpus.shared, retention)
	if _, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatal(err)
	}

	// An owner-signed checkpoint over task-alpha. It is what makes task-alpha's
	// operations prunable at all, and -- once they are gone -- the only thing a
	// reader has left to fold the task from.
	task, found, err := engine.Task(ctx, indexstore.TaskKey{Repository: corpus.repository, TaskID: "task-alpha"})
	if err != nil || !found {
		t.Fatalf("task-alpha found=%v err=%v", found, err)
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		t.Fatal(err)
	}
	checkpointEvent, err := nip34.BuildManifestCheckpointEvent(checkpoint, time.Unix(60, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkpointEvent.Sign(corpus.owner); err != nil {
		t.Fatal(err)
	}
	result, err := engine.Ingest(ctx, envelopeFor(t, checkpointEvent, relayA))
	if err != nil {
		t.Fatalf("ingest checkpoint: %v", err)
	}
	if result.Disposition != indexstore.DispositionCheckpointSelected {
		t.Fatalf("checkpoint disposition=%s, want it selected as a seed", result.Disposition)
	}
	corpus.shared = append(corpus.shared, checkpointEvent)
	if _, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatal(err)
	}

	// Plan and prove. Nothing is deleted yet.
	future := func() time.Time { return time.Unix(60, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := engine.CompactRepository(ctx, corpus.repository, indexer.CompactionOptions{Now: future})
	if err != nil {
		t.Fatalf("compaction refused a checkpointed corpus: %v", err)
	}
	if !planned.Verified || len(planned.Plan.Candidates) == 0 {
		t.Fatalf("planned=%+v, want a verified plan with candidates", planned)
	}

	// Sign the record and fold it, then apply it: the bytes go away here.
	payload, err := indexer.CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := protocol.BuildCompactionRecordOperation(payload, corpus.policyCoordinate, corpus.policy.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	recordEvent, err := nip34.BuildManifestOperationEvent(operation, time.Unix(70, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := recordEvent.Sign(corpus.owner); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Ingest(ctx, envelopeFor(t, recordEvent, relayA)); err != nil {
		t.Fatalf("ingest compaction record: %v", err)
	}
	corpus.shared = append(corpus.shared, recordEvent)
	applied, err := engine.ApplyCompactionRecords(ctx, corpus.repository, indexer.CompactionOptions{})
	if err != nil {
		t.Fatalf("apply the record its own plan proved safe: %v", err)
	}
	if applied.Deleted != len(planned.Plan.Candidates) {
		t.Fatalf("deleted=%d, authorized=%d", applied.Deleted, len(planned.Plan.Candidates))
	}

	rebuild, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto})
	if err != nil {
		t.Fatal(err)
	}
	projection, err := Fingerprint(ctx, store, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	// The events really are gone. Every assertion after this one is worthless if
	// this is not true.
	for _, candidate := range planned.Plan.Candidates {
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			_, present, e := tx.ValidEvent(ctx, candidate.EventID)
			if e == nil && present {
				t.Fatalf("%s survived the compaction, so nothing here tests a compacted archive", candidate.EventID)
			}
			return e
		}); err != nil {
			t.Fatal(err)
		}
	}
	pruned := append([]string(nil), payload.PrunedEvents...)
	return &compactedSource{
		corpus: corpus, dir: dir, store: store, engine: engine, fetcher: fetcher,
		checkpoint: checkpointEvent, record: recordEvent, pruned: pruned,
		rebuild: rebuild, projection: projection,
	}
}

func (s *compactedSource) archive(t *testing.T, ctx context.Context) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if _, err := Create(ctx, Source{
		Store: s.store, Repository: s.corpus.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{
			Fetcher: s.fetcher, Relays: []string{relayA, relayB},
		}),
	}, &buffer, Options{
		ChunkBytes: 4096, ChunkEvents: 2, PageSize: 2,
		ExpectedRelays: []string{relayA, relayB}, ProtocolVersion: "3", MaterializerVersion: "backup-test",
	}); err != nil {
		t.Fatalf("create archive: %v", err)
	}
	return buffer.Bytes()
}

// restoreInto replays an archive into a fresh index with no relay and no policy
// service, exactly as the criterion requires.
func restoreCompacted(t *testing.T, ctx context.Context, raw []byte, dir string, repository string) (*indexsqlite.Store, RestoreReport, error) {
	t.Helper()
	store := openIndex(t, dir)
	report, err := Restore(ctx, bytes.NewReader(raw), RestoreDependencies{
		Store: store,
		Authorizer: func(_ Header, records []AuthorityRecord) (indexer.Authorizer, error) {
			fetcher, buildErr := NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{ArchiveRelay}, store), nil
		},
	}, RestoreOptions{Repository: repository, ProtocolVersion: "3", MaterializerVersion: "backup-test"})
	return store, report, err
}

// THE PROPERTY nostrig-2xpy owes: a data-destroying operation survives a backup.
//
// A repository is compacted under an owner-signed record, archived, and the
// source index directory is deleted. The reconstruction from the archive alone
// must reach projections that are byte-for-byte the compacted source's -- not the
// pre-compaction ones, and not a weaker checkpoint-only approximation of them.
//
// Reverting the seed-basis section makes this fail with a projection mismatch on
// task-alpha, whose materializer completeness drops to bounded_incomplete with
// missing_seed_provenance: the restored index can no longer tell which operations
// the surviving checkpoint folded, because the compaction deleted them.
func TestReconstructionFromACompactedArchiveIsByteIdentical(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)

	parts := readArchiveParts(t, raw)
	// The compaction record travels as an ordinary signed event -- no schema
	// addition was needed for that -- and the header names it so a reader can
	// find it without decoding every kind-1900 body in the archive.
	if !parts.contains(source.record.ID.Hex()) {
		t.Fatal("the archive did not carry the compaction record, so a restore could not reproduce the pruning")
	}
	if parts.header.Compaction.RecordCount != 1 || len(parts.header.Compaction.RecordEventIDs) != 1 ||
		parts.header.Compaction.RecordEventIDs[0] != source.record.ID.Hex() {
		t.Fatalf("header compaction summary=%#v, want it to name %s", parts.header.Compaction, source.record.ID.Hex())
	}
	if parts.header.Compaction.PrunedEventCount != len(source.pruned) {
		t.Fatalf("header states %d pruned events, the record names %d",
			parts.header.Compaction.PrunedEventCount, len(source.pruned))
	}
	// And the archive carries exactly one thing that is not a signed event: the
	// replay basis the deletion made non-re-derivable.
	if len(parts.bases) != 1 || parts.bases[0].CheckpointEventID != source.checkpoint.ID.Hex() {
		t.Fatalf("seed bases=%#v, want one for checkpoint %s", parts.bases, source.checkpoint.ID.Hex())
	}
	if strings.Join(parts.bases[0].PrunedNodes, ",") != strings.Join(source.pruned, ",") {
		t.Fatalf("basis justifies itself with %v, the record pruned %v", parts.bases[0].PrunedNodes, source.pruned)
	}
	// The pruned events are NOT in the archive. If they were, this test would
	// prove nothing about a compaction surviving a backup.
	for _, id := range source.pruned {
		if parts.contains(id) {
			t.Fatalf("the archive carried pruned event %s", id)
		}
	}

	// TOTAL LOSS.
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(source.dir); err != nil {
		t.Fatal(err)
	}

	target, report, err := restoreCompacted(t, ctx, raw, filepath.Join(root, "restored"), source.corpus.repository)
	defer target.Close()
	if err != nil {
		t.Fatalf("restore a compacted archive: %v", err)
	}
	if report.CompactionRecords != 1 || report.PrunedEvents != len(source.pruned) {
		t.Fatalf("restore folded %d records over %d pruned events, want 1 over %d",
			report.CompactionRecords, report.PrunedEvents, len(source.pruned))
	}
	if report.SeedBasesInstalled != 1 {
		t.Fatalf("restore installed %d seed bases, want the one the compaction destroyed", report.SeedBasesInstalled)
	}
	if len(report.UnresolvedEvents) != 0 {
		t.Fatalf("restore left %d event(s) unresolved: %v", len(report.UnresolvedEvents), report.UnresolvedEvents)
	}

	after, err := Fingerprint(ctx, target, source.corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(source.projection.Bytes, after.Bytes) {
		t.Fatalf("a compacted repository did not reconstruct byte-identically:\nsource   %s\nrestored %s",
			source.projection.Digest, after.Digest)
	}
	if !report.ProjectionMatches {
		t.Fatalf("restore did not recognize its own match: archive=%s restored=%s",
			parts.header.Frontier.ProjectionDigest, report.Projection.Digest)
	}
	// The seed token the rebuild digest folds carries the seed quality and the
	// replay basis digest, so agreeing on the input set is the statement that the
	// restored index seeded task-alpha from the same basis rather than merely
	// landing on the same rows.
	if report.Rebuild.InputSetDigest != source.rebuild.InputSetDigest {
		t.Fatalf("input set digest=%s, source=%s", report.Rebuild.InputSetDigest, source.rebuild.InputSetDigest)
	}
	if report.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("restore completeness=%s reasons=%v, want a compacted archive to restore complete",
			report.Completeness, report.CompletenessReasons)
	}
}

// A tampered compaction record is refused by the chunk chain qwd8 already built.
//
// Compaction records are archived bytes like any others, so the chain covers
// them: nothing new had to be added for this, and this test exists to prove that
// claim rather than to assert it.
func TestATamperedCompactionRecordBreaksTheChunkChain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)
	repository := source.corpus.repository
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}

	// Flip one bit INSIDE the compaction record's own signed bytes, in the chunk
	// that carries them, leaving every declared digest and chain link untouched.
	// Aiming the mutation is the point: an archive that refused a bit flipped
	// anywhere would not have proved that the chain covers this event.
	tampered := tamperEventInPlace(t, raw, source.record.ID.Hex())

	target, _, err := restoreCompacted(t, ctx, tampered, filepath.Join(root, "restored"), repository)
	defer target.Close()
	if err == nil {
		t.Fatal("an archive with an altered compaction record restored without complaint")
	}
	var broken *ChainBreak
	if !errors.As(err, &broken) {
		t.Fatalf("err=%v, want the chunk chain to name the damaged frame", err)
	}
	t.Logf("altered compaction record refused: %v", err)
}

// An archive can transport a replay basis; it can never assert one.
//
// The basis is re-encoded so every digest the archive itself checks passes -- the
// row digest, the basis's own self-digest, and the chunk chain -- and it claims a
// task title nobody signed. The materializer refuses it because it no longer
// reconstructs the signed checkpoint it is paired to, so the forged value cannot
// reach a projection.
func TestAForgedReplayBasisCannotAssertATaskStateNobodySigned(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)
	repository := source.corpus.repository
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}

	forged := reframeArchive(t, raw, func(parts *archiveParts) {
		basis := decodeBasis(t, parts.bases[0].ReplayBasis)
		mutated := false
		for i := range basis.Nodes {
			if basis.Nodes[i].Context.Operation.Field == "title" {
				basis.Nodes[i].Context.Operation.Value = json.RawMessage(`"Forged"`)
				mutated = true
			}
		}
		if !mutated {
			t.Fatal("no title operation in the basis: the forgery would prove nothing")
		}
		parts.bases[0].ReplayBasis, parts.bases[0].ReplayBasisDigest = encodeBasis(t, basis)
	})

	target, report, err := restoreCompacted(t, ctx, forged, filepath.Join(root, "restored"), repository)
	defer target.Close()
	if err == nil {
		fingerprint, ferr := Fingerprint(ctx, target, repository)
		if ferr != nil {
			t.Fatal(ferr)
		}
		if bytes.Contains(fingerprint.Bytes, []byte("Forged")) {
			t.Fatal("a forged replay basis put an unsigned title into a restored projection")
		}
		// A restore that refused the basis rather than the archive must at least
		// not claim the reconstruction succeeded.
		if report.ProjectionMatches {
			t.Fatal("a forged replay basis produced a projection the archive called a match")
		}
		t.Logf("forged basis did not reach a projection; restore qualified as %s %v",
			report.Completeness, report.CompletenessReasons)
		return
	}
	t.Logf("forged replay basis refused: %v", err)
}

// A replay basis for a checkpoint the archive did not carry is refused.
//
// Such a basis has nothing signed to validate it against, so it could assert any
// task state at all. The chain is intact -- this is a well-formed archive asking
// to seed a fold from bytes no signature covers.
func TestAReplayBasisForACheckpointTheArchiveDidNotCarryIsRefused(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)
	repository := source.corpus.repository
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}

	orphaned := reframeArchive(t, raw, func(parts *archiveParts) {
		parts.bases[0].CheckpointEventID = strings.Repeat("ab", 32)
	})
	target, _, err := restoreCompacted(t, ctx, orphaned, filepath.Join(root, "restored"), repository)
	defer target.Close()
	if !errors.Is(err, ErrSeedBasisUnauthorized) {
		t.Fatalf("err=%v, want a refusal naming the unauthorized replay basis", err)
	}
	t.Logf("orphaned replay basis refused: %v", err)
}

// A replay basis whose absent events no record pruned is refused.
//
// This is the check that keeps the seed-basis section as narrow as the harm a
// compaction did. Here the basis is genuine but its justification is rewritten to
// name an event the corpus still holds, so the archive is claiming an
// intervention it is not making.
func TestAReplayBasisMustJustifyItselfWithTheEventsItIsMissing(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)
	repository := source.corpus.repository
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}

	misjustified := reframeArchive(t, raw, func(parts *archiveParts) {
		parts.bases[0].PrunedNodes = []string{parts.events[0].EventID}
	})
	target, _, err := restoreCompacted(t, ctx, misjustified, filepath.Join(root, "restored"), repository)
	defer target.Close()
	if !errors.Is(err, ErrSeedBasisUnauthorized) {
		t.Fatalf("err=%v, want a refusal naming the unauthorized replay basis", err)
	}
	t.Logf("misjustified replay basis refused: %v", err)
}

// A replay basis with no compaction record to authorize it is refused outright.
//
// Without a record there is no authority under which any event could be missing,
// so every basis in the section is unjustifiable. Dropping the record is also the
// exact shape of the attack the section invites: keep the convenient unsigned
// bytes, discard the signed statement that explains why they are there.
func TestAReplayBasisWithNoCompactionRecordIsRefused(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := newCompactedSource(t, ctx, root)
	raw := source.archive(t, ctx)
	repository := source.corpus.repository
	recordID := source.record.ID.Hex()
	if err := source.store.Close(); err != nil {
		t.Fatal(err)
	}

	stripped := reframeArchive(t, raw, func(parts *archiveParts) {
		kept := parts.events[:0]
		for _, event := range parts.events {
			if event.EventID != recordID {
				kept = append(kept, event)
			}
		}
		if len(kept) == len(parts.events) {
			t.Fatal("the archive did not carry the compaction record")
		}
		parts.events = kept
	})
	target, _, err := restoreCompacted(t, ctx, stripped, filepath.Join(root, "restored"), repository)
	defer target.Close()
	if !errors.Is(err, ErrSeedBasisUnauthorized) {
		t.Fatalf("err=%v, want a refusal naming the unauthorized replay basis", err)
	}
	t.Logf("unauthorized replay basis refused: %v", err)
}

// --- archive reframing, so a negative test can build a VALID archive that is
// --- nonetheless asking for something it may not have.

type archiveParts struct {
	header    Header
	authority []AuthorityRecord
	events    []EventRecord
	bases     []SeedBasisRecord
}

func (p archiveParts) contains(eventID string) bool {
	for _, event := range p.events {
		if event.EventID == eventID {
			return true
		}
	}
	return false
}

func readArchiveParts(t *testing.T, raw []byte) archiveParts {
	t.Helper()
	reader, err := NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	parts := archiveParts{header: reader.Header()}
	for {
		chunk, err := reader.Next()
		if err != nil {
			t.Fatal(err)
		}
		if chunk == nil {
			break
		}
		for _, line := range chunk.Records {
			switch chunk.Frame.Section {
			case SectionAuthority:
				var record AuthorityRecord
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				parts.authority = append(parts.authority, record)
			case SectionHistory:
				var record EventRecord
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				parts.events = append(parts.events, record)
			case SectionSeedBasis:
				var record SeedBasisRecord
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				parts.bases = append(parts.bases, record)
			}
		}
	}
	if _, err := reader.Trailer(); err != nil {
		t.Fatal(err)
	}
	return parts
}

// reframeArchive re-emits an archive through the ordinary writer after a
// mutation, so every digest and chain link is correct and the only thing wrong
// with the result is what the test made wrong.
func reframeArchive(t *testing.T, raw []byte, mutate func(*archiveParts)) []byte {
	t.Helper()
	parts := readArchiveParts(t, raw)
	mutate(&parts)

	corpus := newCorpusDigest()
	observations := 0
	for _, event := range parts.events {
		corpus.add(event.EventID)
		observations += len(event.Observations)
	}
	header := parts.header
	header.Frontier.EventCount = len(parts.events)
	header.Frontier.ObservationCount = observations
	header.Frontier.CorpusDigest = corpus.sum()
	header.Compaction.SeedBasisCount = len(parts.bases)

	var buffer bytes.Buffer
	writer, err := newArchiveWriter(&buffer, header, header.ChunkBytes, header.ChunkEvents)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range parts.authority {
		if err := writer.addAuthority(record); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range parts.events {
		if err := writer.addEvent(record); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range parts.bases {
		if err := writer.addSeedBasis(record); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writer.close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func decodeBasis(t *testing.T, raw json.RawMessage) materializer.ReplayBasis {
	t.Helper()
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(raw, &basis); err != nil {
		t.Fatal(err)
	}
	return basis
}

// encodeBasis re-seals a mutated basis so its own self-digest is consistent.
// The point of a forgery test is that every check the FILE can do passes and the
// refusal comes from the signed checkpoint instead.
func encodeBasis(t *testing.T, basis materializer.ReplayBasis) (json.RawMessage, string) {
	t.Helper()
	basis.Digest = ""
	unsealed, err := json.Marshal(basis)
	if err != nil {
		t.Fatal(err)
	}
	basis.Digest = indexstore.DigestBytes(unsealed)
	sealed, err := json.Marshal(basis)
	if err != nil {
		t.Fatal(err)
	}
	return sealed, indexstore.DigestBytes(sealed)
}

// tamperEventInPlace flips one bit of one archived event's raw bytes, inside the
// chunk that carries it, and leaves every declared digest and chain link exactly
// as the writer emitted them.
func tamperEventInPlace(t *testing.T, raw []byte, eventID string) []byte {
	t.Helper()
	lines := bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n"))
	for index, line := range lines {
		var frame ChunkFrame
		if json.Unmarshal(line, &frame) != nil || frame.Frame != frameChunk || frame.Section != SectionHistory {
			continue
		}
		offset := bytes.Index(frame.Payload, []byte(eventID))
		if offset < 0 {
			continue
		}
		// Move past the record's own event_id field into the raw signed bytes it
		// carries, so the flip lands in the event rather than in its index key.
		signature := bytes.Index(frame.Payload[offset:], []byte(`"raw"`))
		if signature < 0 {
			t.Fatalf("chunk %d carries %s with no raw bytes", frame.Index, eventID)
		}
		frame.Payload[offset+signature+16] ^= 0x01
		mutated, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		lines[index] = mutated
		return append(bytes.Join(lines, []byte("\n")), '\n')
	}
	t.Fatalf("no history chunk carries %s", eventID)
	return nil
}
