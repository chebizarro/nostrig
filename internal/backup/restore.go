package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// AuthorizerFactory builds the authorizer a restore replays under, given the
// archive's header and the policy revisions it carried.
//
// It is a factory rather than a value because a restore's authority comes out of
// the archive it is reading: the caller cannot construct the authorizer before
// the authority section has been verified, and a restore that fell back to a
// live policy lookup without being asked to would quietly reintroduce the
// hosted dependency this whole path exists to remove.
type AuthorizerFactory func(Header, []AuthorityRecord) (indexer.Authorizer, error)

// RestoreDependencies are the injected collaborators one restore uses.
type RestoreDependencies struct {
	Store      indexstore.Store
	Authorizer AuthorizerFactory
	// Relay is optional. A restore needs no relay; one is accepted only so a
	// caller can hand the same indexer a live source afterwards.
	Relay indexer.RelaySource
	Now   func() time.Time
}

// RestoreOptions are the caller-owned bounds for one restore.
type RestoreOptions struct {
	// Repository, when set, must match the archive. It exists so an operator
	// restoring into a named workspace cannot silently load another team's
	// history into it.
	Repository          string
	MaxEvents           int
	ProtocolVersion     string
	MaterializerVersion string
}

// RestoreReport is the evidence one restore produced.
type RestoreReport struct {
	Schema              string                         `json:"schema"`
	Repository          string                         `json:"repository"`
	Header              Header                         `json:"header"`
	Trailer             Trailer                        `json:"trailer"`
	ArchiveBytes        int64                          `json:"archive_bytes"`
	AuthorityRecords    int                            `json:"authority_records"`
	EventCount          int                            `json:"event_count"`
	ObservationCount    int                            `json:"observation_count"`
	Outcomes            map[indexer.IngestStatus]int   `json:"outcomes"`
	Rebuild             indexer.RebuildResult          `json:"rebuild"`
	ActiveGeneration    string                         `json:"active_generation"`
	Coverage            indexer.RepositoryCoverage     `json:"coverage"`
	Projection          ProjectionFingerprint          `json:"projection"`
	FrontierMatches     bool                           `json:"frontier_matches"`
	ProjectionMatches   bool                           `json:"projection_matches"`
	InheritedGaps       []DeclaredGap                  `json:"inherited_gaps"`
	Completeness        indexstore.Completeness        `json:"completeness"`
	CompletenessReasons []string                       `json:"completeness_reasons"`
	CorpusDigest        string                         `json:"corpus_digest"`
	Compaction          CompactionSummary              `json:"compaction"`
	CompactionRecords   int                            `json:"compaction_records"`
	SeedBasesInstalled  int                            `json:"seed_bases_installed"`
	SeedBasesRederived  int                            `json:"seed_bases_rederived"`
	PrunedEvents        int                            `json:"pruned_events"`
	UnresolvedEvents    []string                       `json:"unresolved_events,omitempty"`
	Streams             map[indexstore.RelayStream]int `json:"streams"`
	Contributions       map[string]int                 `json:"contributions"`
}

// Restore replays an archive into an empty index and drives the ordinary
// materializer through the ordinary rebuild.
//
// Nothing here is a shortcut past verification. Every archived event goes
// through indexer.Ingest, which re-hashes the raw bytes, re-checks the NIP-01 ID
// and signature, re-validates the closed protocol schema, and obtains a fresh
// fail-closed authorization decision. An archive can therefore only ever
// reintroduce history some principal actually signed; it cannot grant itself
// authority, and a tampered event that survived the chunk chain would still be
// refused as a rejected input.
func Restore(ctx context.Context, in io.Reader, dependencies RestoreDependencies, options RestoreOptions) (RestoreReport, error) {
	if ctx == nil {
		return RestoreReport{}, fmt.Errorf("context is required")
	}
	if dependencies.Store == nil {
		return RestoreReport{}, fmt.Errorf("index store is required")
	}
	if dependencies.Authorizer == nil {
		return RestoreReport{}, fmt.Errorf("authorizer factory is required")
	}
	reader, err := NewReader(in)
	if err != nil {
		return RestoreReport{}, err
	}
	header := reader.Header()
	if want := strings.TrimSpace(options.Repository); want != "" {
		coordinate, parseErr := nip34.ParseRepositoryAddress(want)
		if parseErr != nil {
			return RestoreReport{}, parseErr
		}
		if canonical := nip34.RepoAddress(coordinate.Owner, coordinate.RepoID); canonical != header.Repository {
			return RestoreReport{}, fmt.Errorf("%w: archive holds %s, restore target is %s",
				ErrRepositoryMismatch, header.Repository, canonical)
		}
	}
	if err := requireEmptyIndex(ctx, dependencies.Store, header.Repository); err != nil {
		return RestoreReport{}, err
	}

	report := RestoreReport{
		Schema: ArchiveSchema, Repository: header.Repository, Header: header,
		Outcomes: map[indexer.IngestStatus]int{}, Streams: map[indexstore.RelayStream]int{},
		Contributions: map[string]int{}, InheritedGaps: header.Gaps,
	}

	report.Compaction = header.Compaction

	var authority []AuthorityRecord
	var bases []SeedBasisRecord
	var engine *indexer.Indexer
	corpus := newCorpusDigest()
	observations := 0

	for {
		chunk, chunkErr := reader.Next()
		if chunkErr != nil {
			return report, chunkErr
		}
		if chunk == nil {
			break
		}
		switch chunk.Frame.Section {
		case SectionAuthority:
			if engine != nil || len(bases) != 0 {
				return report, fmt.Errorf("%w: authority chunk %d follows history", ErrArchiveIntegrity, chunk.Frame.Index)
			}
			for _, raw := range chunk.Records {
				var record AuthorityRecord
				if err := json.Unmarshal(raw, &record); err != nil {
					return report, fmt.Errorf("%w: decode authority record in chunk %d: %v", ErrArchiveIntegrity, chunk.Frame.Index, err)
				}
				authority = append(authority, record)
			}
		case SectionHistory:
			if len(bases) != 0 {
				return report, fmt.Errorf("%w: history chunk %d follows a seed-basis chunk", ErrArchiveIntegrity, chunk.Frame.Index)
			}
			if engine == nil {
				engine, err = newRestoreIndexer(dependencies, options, header, authority)
				if err != nil {
					return report, err
				}
			}
			for _, raw := range chunk.Records {
				var record EventRecord
				if err := json.Unmarshal(raw, &record); err != nil {
					return report, fmt.Errorf("%w: decode history record in chunk %d: %v", ErrArchiveIntegrity, chunk.Frame.Index, err)
				}
				if err := replayEvent(ctx, engine, record, &report); err != nil {
					return report, err
				}
				corpus.add(record.EventID)
				observations += len(record.Observations)
			}
		case SectionSeedBasis:
			// Buffered, never applied here. A seed basis is resolved against the
			// checkpoint candidate the history replay created and against the
			// compaction records the history replay authorized, and neither exists
			// until the whole history section has been read.
			for _, raw := range chunk.Records {
				var record SeedBasisRecord
				if err := json.Unmarshal(raw, &record); err != nil {
					return report, fmt.Errorf("%w: decode seed-basis record in chunk %d: %v", ErrArchiveIntegrity, chunk.Frame.Index, err)
				}
				bases = append(bases, record)
			}
		}
	}
	trailer, err := reader.Trailer()
	if err != nil {
		return report, err
	}
	report.Trailer = trailer
	report.ArchiveBytes = reader.BytesRead()
	report.AuthorityRecords = len(authority)
	report.ObservationCount = observations
	// The relay-provenance count is checked here rather than in the reader: only
	// a consumer that decoded the records knows it, and an archive whose header
	// and trailer agree on a provenance total the bodies do not carry has lost
	// exactly the coverage evidence the archive exists to preserve.
	if trailer.ObservationCount != observations || header.Frontier.ObservationCount != observations {
		return report, fmt.Errorf("%w: header states %d and trailer %d relay observations, stream carried %d",
			ErrArchiveIntegrity, header.Frontier.ObservationCount, trailer.ObservationCount, observations)
	}
	report.CorpusDigest = corpus.sum()
	if report.CorpusDigest != header.Frontier.CorpusDigest {
		return report, fmt.Errorf("%w: replayed corpus digest %s does not match the header's %s",
			ErrArchiveIntegrity, shortDigest(report.CorpusDigest), shortDigest(header.Frontier.CorpusDigest))
	}
	if engine == nil {
		engine, err = newRestoreIndexer(dependencies, options, header, authority)
		if err != nil {
			return report, err
		}
	}

	if err := inheritCoverage(ctx, dependencies.Store, header, dependencies.Now); err != nil {
		return report, err
	}
	// The retention domain folds HERE: after every event it depends on is in the
	// corpus, and before the fold that turns the corpus into projections.
	//
	// Both halves of that placement are load-bearing. It cannot be earlier: a
	// compaction record is authorized like any other operation, against the
	// repository policy the authority section carried, but a seed basis is
	// resolved against the record AND against the checkpoint candidate that the
	// checkpoint event's own ingest created, so it needs the history section
	// finished. It cannot be later: RebuildRepository is where a checkpoint
	// becomes a seed, and a basis installed after the generation was activated
	// would be a basis the active projections were not folded from.
	if err := replayRetentionDomain(ctx, dependencies.Store, engine, header, bases, &report); err != nil {
		return report, err
	}
	report.Rebuild, err = engine.RebuildRepository(ctx, header.Repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto})
	if err != nil {
		return report, err
	}
	report.ActiveGeneration = report.Rebuild.Generation
	report.Coverage, err = engine.Coverage(ctx, header.Repository)
	if err != nil {
		return report, err
	}
	report.Projection, err = Fingerprint(ctx, dependencies.Store, header.Repository)
	if err != nil {
		return report, err
	}
	report.FrontierMatches = report.EventCount == header.Frontier.EventCount &&
		report.CorpusDigest == header.Frontier.CorpusDigest
	report.ProjectionMatches = header.Frontier.ProjectionDigest != "" &&
		header.Frontier.ProjectionDigest == report.Projection.Digest
	report.Completeness, report.CompletenessReasons = qualifyRestore(header, report)
	return report, nil
}

// replayRetentionDomain folds the retention domain's effects into the restored
// index: what an owner-signed compaction record pruned, and the exact replay
// bases that pruning made non-re-derivable.
//
// It deletes nothing and it re-admits nothing. The exclusion a record implies is
// applied by the fold itself -- indexer.loadRebuildCorpusExcluding subtracts
// every accepted record's pruned set from every rebuild, so a restored workspace
// that later meets a relay still serving a pruned event still folds the corpus
// its source folded. What is left for a restore to do is the one thing the fold
// cannot do for itself: put back the seed provenance the deletion destroyed.
func replayRetentionDomain(ctx context.Context, store indexstore.Store, engine *indexer.Indexer, header Header, bases []SeedBasisRecord, report *RestoreReport) error {
	records, err := engine.AcceptedCompactionRecords(ctx, header.Repository)
	if err != nil {
		return err
	}
	pruned := map[string]struct{}{}
	for _, record := range records {
		for _, eventID := range record.Record.PrunedEvents {
			pruned[eventID] = struct{}{}
		}
	}
	report.CompactionRecords = len(records)
	report.PrunedEvents = len(pruned)
	if len(bases) == 0 {
		return nil
	}
	// An archive offering a replay basis while carrying no accepted compaction
	// record is refused before any of them is examined. Without a record there is
	// no authority under which any event could be missing, so every basis in the
	// section is unjustifiable and the archive is asking to seed folds from bytes
	// nobody authorized. Saying so once, here, is clearer than saying it once per
	// record further down.
	if len(records) == 0 {
		return fmt.Errorf("%w: %d replay bases with no accepted compaction record to authorize them",
			ErrSeedBasisUnauthorized, len(bases))
	}
	for _, record := range bases {
		installed, err := installSeedBasis(ctx, store, header, record, pruned)
		if err != nil {
			return err
		}
		if installed {
			report.SeedBasesInstalled++
			continue
		}
		report.SeedBasesRederived++
	}
	return nil
}

// installSeedBasis upgrades one restored checkpoint candidate to the exact basis
// the archive carried, or reports that the corpus already re-derived it.
//
// Every refusal here is about AUTHORITY, not damage: the chunk chain already
// proved these bytes are the ones the writer emitted. What is checked is that
// the archive is allowed to hand a fold a basis at all -- that the checkpoint it
// names is one the archive carried, that the basis is internally consistent with
// its own digest, and that every event it names which the restored corpus does
// not hold is one an owner-signed compaction record authorized deleting.
//
// It never overwrites a basis the restore derived for itself. A candidate that
// already reached exact_basis did so by folding the signed events, which is
// strictly better evidence than anything a file can carry, and preferring the
// archive's copy would make an archive able to change a projection it had no
// business changing.
func installSeedBasis(ctx context.Context, store indexstore.Store, header Header, record SeedBasisRecord, pruned map[string]struct{}) (bool, error) {
	if record.TaskID == "" || record.CheckpointEventID == "" {
		return false, fmt.Errorf("%w: seed-basis record names no checkpoint", ErrArchiveIntegrity)
	}
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(record.ReplayBasis, &basis); err != nil {
		return false, fmt.Errorf("%w: decode replay basis for checkpoint %s: %v", ErrArchiveIntegrity, record.CheckpointEventID, err)
	}
	// The row digest is over the canonical basis bytes, and it is checked here
	// rather than left to the materializer because it is the value the rebuild
	// folds into its InputSetDigest. A restored index that installed the right
	// basis under the wrong digest would fold the same corpus and still report a
	// different input set than its source, which is the one claim the archive
	// proof makes that is not about rows. The basis's own internal digest, its
	// pairing to the checkpoint, and its ability to reconstruct that checkpoint
	// are all re-checked by materializer.RestoreTask when the fold seeds from it.
	if digest := indexstore.DigestBytes(record.ReplayBasis); digest != record.ReplayBasisDigest {
		return false, fmt.Errorf("%w: seed-basis record for checkpoint %s states digest %s, its basis bytes digest %s",
			ErrArchiveIntegrity, record.CheckpointEventID, shortDigest(record.ReplayBasisDigest), shortDigest(digest))
	}
	if basis.Digest == "" {
		return false, fmt.Errorf("%w: replay basis for checkpoint %s carries no self-digest",
			ErrArchiveIntegrity, record.CheckpointEventID)
	}
	task := indexstore.TaskKey{Repository: header.Repository, TaskID: record.TaskID}
	var candidate indexstore.CheckpointCandidate
	var found bool
	var missing []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		candidates, err := tx.ListCheckpointCandidates(ctx, task)
		if err != nil {
			return err
		}
		for _, entry := range candidates {
			if entry.EventID == record.CheckpointEventID {
				candidate, found = entry, true
				break
			}
		}
		// A basis for a checkpoint the archive did not carry has nothing signed to
		// validate it against, so it could assert any task state at all.
		if !found {
			return fmt.Errorf("%w: replay basis names checkpoint %s, which this archive did not carry",
				ErrSeedBasisUnauthorized, record.CheckpointEventID)
		}
		if candidate.CheckpointDigest != record.CheckpointDigest {
			return fmt.Errorf("%w: replay basis for checkpoint %s is paired to digest %s, the restored checkpoint digests to %s",
				ErrSeedBasisUnauthorized, record.CheckpointEventID,
				shortDigest(record.CheckpointDigest), shortDigest(candidate.CheckpointDigest))
		}
		missing = make([]string, 0, len(record.PrunedNodes))
		for _, node := range basis.Nodes {
			_, present, err := tx.ValidEvent(ctx, node.Context.EventID)
			if err != nil {
				return err
			}
			if present {
				continue
			}
			if _, authorized := pruned[node.Context.EventID]; !authorized {
				return fmt.Errorf("%w: replay basis for checkpoint %s names absent event %s, which no accepted compaction record pruned",
					ErrSeedBasisUnauthorized, record.CheckpointEventID, node.Context.EventID)
			}
			missing = append(missing, node.Context.EventID)
		}
		sort.Strings(missing)
		// The record's own justification has to be the true one. An archive whose
		// stated pruned set is narrower than the events it actually needs seeded is
		// describing a smaller intervention than it is making.
		if strings.Join(missing, "\n") != strings.Join(record.PrunedNodes, "\n") {
			return fmt.Errorf("%w: replay basis for checkpoint %s states %d pruned nodes, the restored corpus is missing %d",
				ErrSeedBasisUnauthorized, record.CheckpointEventID, len(record.PrunedNodes), len(missing))
		}
		// Nothing was pruned here, so the corpus can derive this basis and the
		// archive had no business carrying it.
		if len(missing) == 0 {
			return fmt.Errorf("%w: replay basis for checkpoint %s names no pruned event, so the restored corpus derives it",
				ErrSeedBasisUnauthorized, record.CheckpointEventID)
		}
		return nil
	}); err != nil {
		return false, err
	}
	if candidate.SeedQuality == indexstore.SeedQualityExactBasis && len(candidate.ReplayBasisJSON) != 0 {
		return false, nil
	}
	candidate.SeedQuality = indexstore.SeedQualityExactBasis
	candidate.ReplayBasisJSON = record.ReplayBasis
	candidate.ReplayBasisDigest = record.ReplayBasisDigest
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCheckpointCandidate(ctx, candidate)
	}); err != nil {
		return false, err
	}
	return true, nil
}

// requireEmptyIndex refuses a target that already holds history for this
// repository. A restore is a reconstruction; merging an archive into a live
// index would mix two coverage stories under one generation with no way to tell
// afterwards which evidence came from where.
func requireEmptyIndex(ctx context.Context, store indexstore.Store, repository string) error {
	return store.View(ctx, func(tx indexstore.ReadTx) error {
		events, err := tx.ListValidEvents(ctx, repository, indexstore.ValidEventQuery{Limit: 1})
		if err != nil {
			return err
		}
		if len(events) != 0 {
			return fmt.Errorf("%w: %s already holds retained history", ErrIndexNotEmpty, repository)
		}
		if _, found, err := tx.ActiveGeneration(ctx, repository); err != nil {
			return err
		} else if found {
			return fmt.Errorf("%w: %s already has an active projection generation", ErrIndexNotEmpty, repository)
		}
		return nil
	})
}

func newRestoreIndexer(dependencies RestoreDependencies, options RestoreOptions, header Header, authority []AuthorityRecord) (*indexer.Indexer, error) {
	authorizer, err := dependencies.Authorizer(header, authority)
	if err != nil {
		return nil, err
	}
	protocolVersion := options.ProtocolVersion
	if protocolVersion == "" {
		protocolVersion = header.ProtocolVersion
	}
	materializerVersion := options.MaterializerVersion
	if materializerVersion == "" {
		materializerVersion = header.MaterializerVersion
	}
	return indexer.New(dependencies.Store, authorizer, dependencies.Relay, indexer.Options{
		MaxBackfillEvents: options.MaxEvents,
		Materializer: materializer.Config{
			ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
		},
	})
}

// replayEvent drives one archived event through the ordinary ingest path once
// per recorded relay observation.
//
// Replaying per observation is what preserves multi-relay provenance: ingest is
// idempotent on the event and records the observation regardless, so an event
// two relays served arrives in the restored index attributed to both. An event
// with no observation is replayed once with no relay, which keeps it in the
// corpus while honestly attributing it to nobody.
func replayEvent(ctx context.Context, engine *indexer.Indexer, record EventRecord, report *RestoreReport) error {
	if digest := indexstore.DigestBytes(record.Raw); digest != record.RawDigest {
		return fmt.Errorf("%w: archived event %s states raw digest %s, bytes digest %s",
			ErrArchiveIntegrity, record.EventID, shortDigest(record.RawDigest), shortDigest(digest))
	}
	var event gonostr.Event
	if err := json.Unmarshal(record.Raw, &event); err != nil {
		return fmt.Errorf("%w: archived event %s is not a decodable Nostr event: %v", ErrArchiveIntegrity, record.EventID, err)
	}
	envelopes := make([]indexer.SourceEnvelope, 0, len(record.Observations))
	if len(record.Observations) == 0 {
		envelopes = append(envelopes, indexer.SourceEnvelope{
			Event: &event, Raw: record.Raw, Encoding: record.Encoding,
			Stream: indexstore.RelayStreamOperations, ReceivedAt: time.Unix(record.CreatedAt, 0).UTC(),
		})
	}
	for _, observation := range record.Observations {
		envelopes = append(envelopes, indexer.SourceEnvelope{
			Relay: observation.Relay, Event: &event, Raw: record.Raw, Encoding: record.Encoding,
			Stream: observation.Stream, FilterDigest: observation.FilterDigest,
			ScanGeneration: observation.ScanGeneration, ReceivedAt: observation.FirstSeenAt,
		})
		report.Streams[observation.Stream]++
		report.Contributions[observation.Relay]++
	}
	for index, envelope := range envelopes {
		outcome, err := engine.Ingest(ctx, envelope)
		if err != nil {
			return fmt.Errorf("replay %s: %w", record.EventID, err)
		}
		// Only the first delivery's outcome is a statement about the event; the
		// rest are duplicates by construction and would inflate the tally.
		if index == 0 {
			report.Outcomes[outcome.Status]++
			if outcome.Status == indexer.IngestQuarantined || outcome.Status == indexer.IngestRejected {
				report.UnresolvedEvents = append(report.UnresolvedEvents, record.EventID)
			}
		}
	}
	report.EventCount++
	return nil
}

// inheritCoverage transfers the archive's relay evidence into the restored
// index, verbatim.
//
// It is transferred rather than re-dated or re-asserted. Each row keeps the
// relay, filter digest, scan generation, and observation instant the source
// recorded, so a reader of the restored workspace sees exactly how old the
// evidence is and can refresh it; nothing here claims the restoring machine
// performed a scan. Not transferring it was the alternative, and it is worse: an
// index with no coverage rows aggregates to stale, so every read of a faithfully
// reconstructed workspace would be non-authoritative for want of evidence the
// archive was carrying all along. Declared gaps are re-opened for the same
// reason: an inherited incompleteness that the restore forgot would let the
// reconstruction claim coverage the backup never had.
func inheritCoverage(ctx context.Context, store indexstore.Store, header Header, now func() time.Time) error {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	opened := now().UTC()
	return store.Write(ctx, func(tx indexstore.WriteTx) error {
		// Every inherited key is re-anchored at the repository the header names.
		// The header digest already proves the rows arrived unaltered; this stops
		// an archive built by a buggy or hostile writer from landing one
		// repository's coverage evidence under another's identity.
		for _, cursor := range header.Cursors {
			cursor.Key.Repository = header.Repository
			if err := tx.PutCursor(ctx, cursor); err != nil {
				return err
			}
		}
		for _, record := range header.Coverage {
			record.Key.Repository = header.Repository
			record.Cursor.Key.Repository = header.Repository
			if err := tx.PutCoverage(ctx, record); err != nil {
				return err
			}
		}
		for _, gap := range header.Gaps {
			record := restoredGap(gap, header, opened)
			if record == nil {
				continue
			}
			if err := tx.OpenGap(ctx, *record); err != nil {
				return err
			}
		}
		return nil
	})
}

// restoredGap renders one declared gap as an index gap. An archived open gap is
// re-opened with its original identity so it closes when the same evidence
// arrives; a synthesized declaration gets a backup-scoped identity so it is
// visibly the archive's statement rather than a scan's.
func restoredGap(gap DeclaredGap, header Header, opened time.Time) *indexstore.CoverageGap {
	if gap.Gap != nil {
		record := *gap.Gap
		record.Key.Repository = header.Repository
		return &record
	}
	details, err := json.Marshal(struct {
		Kind      GapKind   `json:"declared_gap_kind"`
		Detail    string    `json:"detail,omitempty"`
		Archive   string    `json:"archive_schema"`
		ArchivedA time.Time `json:"archive_created_at"`
	}{gap.Kind, gap.Detail, header.Schema, header.CreatedAt})
	if err != nil {
		return nil
	}
	stream := gap.Stream
	if stream == "" {
		stream = indexstore.RelayStreamOperations
	}
	identity := fmt.Sprintf("%s\n%s\n%s\n%s\n%s", header.Repository, gap.Kind, gap.Relay, stream, gap.Detail)
	return &indexstore.CoverageGap{
		ID: "backup-gap:" + indexstore.DigestBytes([]byte(identity)),
		Key: indexstore.CursorKey{
			Repository: header.Repository, Relay: gap.Relay, Stream: stream, FilterDigest: gap.FilterDigest,
		},
		Reason: gap.Reason, DetailsJSON: details,
		ScanGeneration: "restore-" + shortDigest(header.Frontier.CorpusDigest), OpenedAt: opened,
	}
}

// qualifyRestore states what the reconstruction is worth. It inherits the
// archive's completeness -- a restore can never be more complete than what it
// read -- and downgrades further on the restored index's own evidence.
func qualifyRestore(header Header, report RestoreReport) (indexstore.Completeness, []string) {
	state := header.Completeness
	if state == "" {
		state = indexstore.CompletenessComplete
	}
	reasons := map[string]struct{}{}
	for _, reason := range header.CompletenessReasons {
		reasons[reason] = struct{}{}
	}
	downgrade := func(candidate indexstore.Completeness, reason string) {
		if completenessSeverity(candidate) > completenessSeverity(state) {
			state = candidate
		}
		if reason != "" {
			reasons[reason] = struct{}{}
		}
	}
	if completenessSeverity(report.Coverage.State) > completenessSeverity(state) {
		downgrade(report.Coverage.State, string(report.Coverage.Reason))
	}
	if len(report.UnresolvedEvents) != 0 {
		downgrade(indexstore.CompletenessBoundedIncomplete, string(indexstore.ReasonAuthorizationUnresolved))
	}
	if !report.FrontierMatches {
		downgrade(indexstore.CompletenessBoundedIncomplete, "frontier_mismatch")
	}
	if header.Frontier.ProjectionDigest != "" && !report.ProjectionMatches {
		downgrade(indexstore.CompletenessBoundedIncomplete, "projection_mismatch")
	}
	output := make([]string, 0, len(reasons))
	for reason := range reasons {
		if reason == "" {
			continue
		}
		output = append(output, reason)
	}
	sort.Strings(output)
	return state, output
}
