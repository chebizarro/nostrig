package backup

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
)

// archiveFixture builds one complete archive over a signed corpus and keeps the
// pieces a tamper test needs.
type archiveFixture struct {
	corpus  testCorpus
	report  CreateReport
	archive []byte
	fetcher *staticPolicyFetcher
}

func buildArchive(t *testing.T, options Options) archiveFixture {
	t.Helper()
	ctx := context.Background()
	corpus := buildTestCorpus(t)
	fetcher := &staticPolicyFetcher{events: []*gonostr.Event{corpus.policy}}
	store := openIndex(t, filepath.Join(t.TempDir(), "source"))
	t.Cleanup(func() { _ = store.Close() })
	engine := newTestIndexer(t, store, localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{relayA, relayB}, store), nil)
	seedSourceIndex(t, ctx, corpus, store, engine)
	if _, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatal(err)
	}
	if options.ProtocolVersion == "" {
		options.ProtocolVersion, options.MaterializerVersion = "3", "backup-test"
	}
	if options.ChunkEvents == 0 {
		options.ChunkBytes, options.ChunkEvents, options.PageSize = 512, 2, 2
	}
	var buffer bytes.Buffer
	report, err := Create(ctx, Source{
		Store: store, Repository: corpus.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{relayA}}),
	}, &buffer, options)
	if err != nil {
		t.Fatal(err)
	}
	return archiveFixture{corpus: corpus, report: report, archive: buffer.Bytes(), fetcher: fetcher}
}

func restoreInto(t *testing.T, archive []byte, repository string) (RestoreReport, error) {
	t.Helper()
	store := openIndex(t, filepath.Join(t.TempDir(), "restored"))
	t.Cleanup(func() { _ = store.Close() })
	return Restore(context.Background(), bytes.NewReader(archive), RestoreDependencies{
		Store: store,
		Authorizer: func(_ Header, records []AuthorityRecord) (indexer.Authorizer, error) {
			fetcher, err := NewArchivePolicyFetcher(records, nil, nil)
			if err != nil {
				return nil, err
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{ArchiveRelay}, store), nil
		},
	}, RestoreOptions{Repository: repository})
}

// A single flipped bit anywhere in a chunk payload must refuse with the chunk it
// broke at, not restore a subtly different repository.
func TestTamperedChunkPayloadIsRefusedWithAStatedChainBreak(t *testing.T) {
	fixture := buildArchive(t, Options{})
	lines := bytes.Split(bytes.TrimRight(fixture.archive, "\n"), []byte("\n"))
	// The last history chunk: tampering there proves the chain is checked all the
	// way through rather than only at the seam next to the header.
	target := len(lines) - 2
	var frame ChunkFrame
	if err := json.Unmarshal(lines[target], &frame); err != nil {
		t.Fatalf("line %d is not a chunk: %v", target, err)
	}
	if frame.Frame != frameChunk {
		t.Fatalf("line %d is a %q frame, want a chunk to tamper with", target, frame.Frame)
	}
	// Flip exactly one bit of one byte of the payload, leaving every declared
	// length and every other frame untouched.
	frame.Payload[len(frame.Payload)/2] ^= 0x01
	rewritten, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	lines[target] = rewritten
	tampered := append(bytes.Join(lines, []byte("\n")), '\n')

	_, err = restoreInto(t, tampered, fixture.corpus.repository)
	if !errors.Is(err, ErrArchiveIntegrity) {
		t.Fatalf("err=%v, want an integrity refusal", err)
	}
	var chainBreak *ChainBreak
	if !errors.As(err, &chainBreak) {
		t.Fatalf("err=%v, want a stated chunk-chain break", err)
	}
	if chainBreak.Index != frame.Index {
		t.Fatalf("break reported at chunk %d, tampered chunk was %d", chainBreak.Index, frame.Index)
	}
	if !strings.Contains(err.Error(), "chunk chain break") {
		t.Fatalf("refusal does not state the chain break: %v", err)
	}
}

// Tampering with the header breaks the header's own digest, so the refusal
// names the header rather than blaming the first chunk for carrying it.
func TestTamperedHeaderIsRefusedBeforeAnyChunkIsRead(t *testing.T) {
	fixture := buildArchive(t, Options{})
	lines := bytes.Split(bytes.TrimRight(fixture.archive, "\n"), []byte("\n"))
	var header Header
	if err := json.Unmarshal(lines[0], &header); err != nil {
		t.Fatal(err)
	}
	// A lie an operator would care about: claim a larger frontier than the
	// archive carries.
	header.Frontier.EventCount += 1
	rewritten, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	lines[0] = rewritten
	_, err = restoreInto(t, append(bytes.Join(lines, []byte("\n")), '\n'), fixture.corpus.repository)
	var chainBreak *ChainBreak
	if !errors.As(err, &chainBreak) || chainBreak.Frame != frameHeader {
		t.Fatalf("err=%v, want a header digest break", err)
	}
}

// An archive that stops early must refuse rather than restore a prefix. This is
// the difference between "the copy failed" and "the repository is smaller than
// you thought".
func TestTruncatedArchiveIsRefusedForWantOfATrailer(t *testing.T) {
	fixture := buildArchive(t, Options{})
	lines := bytes.Split(bytes.TrimRight(fixture.archive, "\n"), []byte("\n"))
	truncated := append(bytes.Join(lines[:len(lines)-1], []byte("\n")), '\n')
	_, err := restoreInto(t, truncated, fixture.corpus.repository)
	if !errors.Is(err, ErrArchiveTruncated) {
		t.Fatalf("err=%v, want a truncation refusal", err)
	}
}

// A dropped whole chunk keeps every surviving chunk's chain self-consistent
// only if the chain is not chained. It is, so the next chunk refuses.
func TestDroppedChunkIsRefused(t *testing.T) {
	fixture := buildArchive(t, Options{})
	lines := bytes.Split(bytes.TrimRight(fixture.archive, "\n"), []byte("\n"))
	if len(lines) < 5 {
		t.Fatalf("archive has %d frames, too few to drop one meaningfully", len(lines))
	}
	surviving := append([][]byte{}, lines[:2]...)
	surviving = append(surviving, lines[3:]...)
	_, err := restoreInto(t, append(bytes.Join(surviving, []byte("\n")), '\n'), fixture.corpus.repository)
	if !errors.Is(err, ErrArchiveIntegrity) {
		t.Fatalf("err=%v, want an integrity refusal for the missing chunk", err)
	}
}

// A restore must never quietly merge into a workspace that already holds
// history: two coverage stories under one generation cannot be told apart
// afterwards.
func TestRestoreRefusesANonEmptyIndex(t *testing.T) {
	ctx := context.Background()
	fixture := buildArchive(t, Options{})
	store := openIndex(t, filepath.Join(t.TempDir(), "occupied"))
	defer store.Close()
	engine := newTestIndexer(t, store, localindex.NewIndexedPolicyAuthorizerWithFetcher(fixture.fetcher, []string{relayA}, store), nil)
	if _, err := engine.Ingest(ctx, envelopeFor(t, fixture.corpus.shared[0], relayA)); err != nil {
		t.Fatal(err)
	}
	_, err := Restore(ctx, bytes.NewReader(fixture.archive), RestoreDependencies{
		Store: store,
		Authorizer: func(_ Header, records []AuthorityRecord) (indexer.Authorizer, error) {
			fetcher, buildErr := NewArchivePolicyFetcher(records, nil, nil)
			if buildErr != nil {
				return nil, buildErr
			}
			return localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{ArchiveRelay}, store), nil
		},
	}, RestoreOptions{})
	if !errors.Is(err, ErrIndexNotEmpty) {
		t.Fatalf("err=%v, want a refusal to restore over existing history", err)
	}
}

// An archive for another repository must not load into this workspace.
func TestRestoreRefusesAnotherRepositorysArchive(t *testing.T) {
	fixture := buildArchive(t, Options{})
	other := buildTestCorpus(t)
	_, err := restoreInto(t, fixture.archive, other.repository)
	if !errors.Is(err, ErrRepositoryMismatch) {
		t.Fatalf("err=%v, want a repository mismatch refusal", err)
	}
}

// A relay named as expected coverage that contributed nothing is a gap the
// archive declares and the restore surfaces, rather than a smaller archive
// nobody was told about.
func TestUnreachableRelayCoverageGapSurfacesAtRestore(t *testing.T) {
	const absent = "wss://relay-c.example"
	fixture := buildArchive(t, Options{ExpectedRelays: []string{relayA, relayB, absent}})

	if fixture.report.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("archive completeness=%s, want bounded_incomplete for an unmet expected relay", fixture.report.Completeness)
	}
	declared := false
	for _, gap := range fixture.report.DeclaredGaps {
		if gap.Kind == GapRelayExpectedNotObserved && gap.Relay == absent {
			declared = true
			if gap.Reason != indexstore.ReasonRelayUnreachable {
				t.Fatalf("gap reason=%s, want %s", gap.Reason, indexstore.ReasonRelayUnreachable)
			}
		}
	}
	if !declared {
		t.Fatalf("no gap declares that %s contributed nothing: %#v", absent, fixture.report.DeclaredGaps)
	}

	restored, err := restoreInto(t, fixture.archive, fixture.corpus.repository)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("restore completeness=%s reasons=%v, want bounded_incomplete",
			restored.Completeness, restored.CompletenessReasons)
	}
	if restored.Coverage.State == indexstore.CompletenessComplete {
		t.Fatal("the restored index claims complete coverage the archive never had")
	}
	// The gap has to be readable from the reconstructed index itself, not only
	// from the report an operator may never keep.
	found := false
	for _, gap := range restored.Coverage.OpenGaps {
		if gap.Key.Relay == absent && gap.Reason == indexstore.ReasonRelayUnreachable {
			found = true
		}
	}
	if !found {
		t.Fatalf("restored index holds no open gap for %s: %#v", absent, restored.Coverage.OpenGaps)
	}
	// The history itself is still whole: a coverage gap qualifies the answer, it
	// does not discard the events.
	if restored.EventCount != len(fixture.corpus.all()) {
		t.Fatalf("restored %d events, archive carried %d", restored.EventCount, len(fixture.corpus.all()))
	}
}

// Without a policy resolver the archive carries no authority, says so, and the
// restore that reads it is bounded_incomplete rather than silently unauthorized.
func TestArchiveWithoutAuthorityDeclaresTheGap(t *testing.T) {
	ctx := context.Background()
	corpus := buildTestCorpus(t)
	fetcher := &staticPolicyFetcher{events: []*gonostr.Event{corpus.policy}}
	store := openIndex(t, filepath.Join(t.TempDir(), "source"))
	defer store.Close()
	engine := newTestIndexer(t, store, localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, []string{relayA}, store), nil)
	seedSourceIndex(t, ctx, corpus, store, engine)
	if _, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto}); err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	report, err := Create(ctx, Source{Store: store, Repository: corpus.repository}, &buffer, Options{
		ProtocolVersion: "3", MaterializerVersion: "backup-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.AuthorityRecordCount != 0 {
		t.Fatalf("authority records=%d, want none without a resolver", report.AuthorityRecordCount)
	}
	if report.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s, want bounded_incomplete without captured policy", report.Completeness)
	}
	declared := false
	for _, gap := range report.DeclaredGaps {
		if gap.Kind == GapAuthorityUnresolved {
			declared = true
		}
	}
	if !declared {
		t.Fatalf("no authority gap declared: %#v", report.DeclaredGaps)
	}

	restored, err := restoreInto(t, buffer.Bytes(), corpus.repository)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("restore completeness=%s, want bounded_incomplete", restored.Completeness)
	}
	// Fail-closed, not fail-open: with no policy reachable the events are
	// retained and left unresolved rather than applied on trust.
	if len(restored.UnresolvedEvents) == 0 {
		t.Fatal("an offline restore with no policy resolved every event, which would be fail-open")
	}
}

// Swapping a whole payload for other well-formed bytes must refuse on the
// payload digest, before the chain is even consulted: a substitution is not a
// corruption an archive gets to reinterpret.
func TestSubstitutedChunkPayloadIsRefused(t *testing.T) {
	fixture := buildArchive(t, Options{})
	lines := bytes.Split(bytes.TrimRight(fixture.archive, "\n"), []byte("\n"))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(lines[1], &raw); err != nil {
		t.Fatal(err)
	}
	raw["payload"] = json.RawMessage(`"` + base64.StdEncoding.EncodeToString([]byte("not the archived history")) + `"`)
	rewritten, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	lines[1] = rewritten
	_, err = restoreInto(t, append(bytes.Join(lines, []byte("\n")), '\n'), fixture.corpus.repository)
	if !errors.Is(err, ErrArchiveIntegrity) {
		t.Fatalf("err=%v, want an integrity refusal", err)
	}
}
