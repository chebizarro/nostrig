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

	var authority []AuthorityRecord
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
			if engine != nil {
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
