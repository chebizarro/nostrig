package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Source is where Create reads canonical history from. Authority is optional and
// its absence is declared rather than hidden: without it the archive carries no
// repository policy and a restore needs relays to authorize what it replays.
type Source struct {
	Store      indexstore.Store
	Repository string
	Authority  coordination.RepositoryPolicyResolver
}

// Options are the caller-owned bounds and claims for one archive.
type Options struct {
	ChunkBytes  int
	ChunkEvents int
	PageSize    int
	// ExpectedRelays is the relay set the caller claims this archive covers.
	// Naming a relay that contributed nothing declares a gap rather than
	// silently producing a narrower archive than the operator asked for.
	ExpectedRelays      []string
	ProtocolVersion     string
	MaterializerVersion string
	Now                 func() time.Time
}

// CreateReport is the evidence one backup run produced.
type CreateReport struct {
	Schema               string                  `json:"schema"`
	Repository           string                  `json:"repository"`
	Header               Header                  `json:"header"`
	Trailer              Trailer                 `json:"trailer"`
	ChunkCount           int                     `json:"chunk_count"`
	EventCount           int                     `json:"event_count"`
	ObservationCount     int                     `json:"observation_count"`
	AuthorityRecordCount int                     `json:"authority_record_count"`
	ArchiveBytes         int64                   `json:"archive_bytes"`
	ArchiveDigest        string                  `json:"archive_digest"`
	Completeness         indexstore.Completeness `json:"completeness"`
	CompletenessReasons  []string                `json:"completeness_reasons"`
	DeclaredGaps         []DeclaredGap           `json:"declared_gaps"`
}

// countingWriter measures and digests the emitted stream so an operator can
// record what was written without re-reading the file.
type countingWriter struct {
	out    io.Writer
	digest hash.Hash
	bytes  int64
}

func (w *countingWriter) Write(payload []byte) (int, error) {
	written, err := w.out.Write(payload)
	w.bytes += int64(written)
	w.digest.Write(payload[:written])
	return written, err
}

// Create streams one archive of the repository's retained canonical history.
//
// It reads the corpus twice. The first pass computes the header -- an evidence
// frontier and a per-relay contribution manifest cannot be stated before the
// corpus has been seen -- and the second emits the bodies. The arrival watermark
// captured by the first pass bounds the second, so the two passes observe one
// input set even though the index stays open for writing between them: an event
// admitted in the interval necessarily has a higher input sequence, and retained
// events are never deleted.
func Create(ctx context.Context, source Source, out io.Writer, options Options) (CreateReport, error) {
	if ctx == nil {
		return CreateReport{}, fmt.Errorf("context is required")
	}
	if source.Store == nil {
		return CreateReport{}, fmt.Errorf("index store is required")
	}
	if out == nil {
		return CreateReport{}, fmt.Errorf("archive output is required")
	}
	// The fold identity is required rather than defaulted. The header states a
	// projection digest, and a digest produced by an unnamed fold is not
	// comparable: a restore running a different materializer would either match
	// by luck or mismatch for a reason nobody could attribute.
	if strings.TrimSpace(options.ProtocolVersion) == "" || strings.TrimSpace(options.MaterializerVersion) == "" {
		return CreateReport{}, fmt.Errorf("protocol and materializer versions are required to state a comparable projection digest")
	}
	coordinate, err := nip34.ParseRepositoryAddress(strings.TrimSpace(source.Repository))
	if err != nil {
		return CreateReport{}, err
	}
	repository := nip34.RepoAddress(coordinate.Owner, coordinate.RepoID)
	options, err = normalizeOptions(options)
	if err != nil {
		return CreateReport{}, err
	}

	scan, err := scanCorpus(ctx, source.Store, repository, options)
	if err != nil {
		return CreateReport{}, err
	}
	authority, authorityGaps := captureAuthority(ctx, source.Authority, repository, scan.policyEventIDs)

	header := Header{
		Frame: frameHeader, Schema: ArchiveSchema, Source: SourceVerifiedLocalIndex,
		Repository: repository, RepositoryOwner: coordinate.Owner, RepositoryID: coordinate.RepoID,
		IndexSchemaVersion: scan.schemaVersion, ProtocolVersion: options.ProtocolVersion,
		MaterializerVersion: options.MaterializerVersion, CreatedAt: options.Now().UTC(),
		ChunkBytes: options.ChunkBytes, ChunkEvents: options.ChunkEvents,
		Frontier:       scan.frontier(),
		ExpectedRelays: sortedUnique(options.ExpectedRelays),
		Contributions:  scan.contributions(),
		Coverage:       scan.coverage, Cursors: scan.cursors,
		Authority: authority.summary,
	}
	header.Gaps = declareGaps(scan, authorityGaps, header.ExpectedRelays)
	header.Completeness, header.CompletenessReasons = qualifyArchive(scan, header.Gaps)

	stream := &countingWriter{out: out, digest: sha256.New()}
	writer, err := newArchiveWriter(stream, header, options.ChunkBytes, options.ChunkEvents)
	if err != nil {
		return CreateReport{}, err
	}
	for _, record := range authority.records {
		if err := writer.addAuthority(record); err != nil {
			return CreateReport{}, err
		}
	}
	if err := streamHistory(ctx, source.Store, repository, scan.watermark, options, writer); err != nil {
		return CreateReport{}, err
	}
	trailer, err := writer.close()
	if err != nil {
		return CreateReport{}, err
	}
	if trailer.EventCount != scan.eventCount {
		// The two passes disagreed. Refusing is the only safe answer: the header
		// an operator will read states a frontier the body does not carry.
		return CreateReport{}, fmt.Errorf("%w: header states %d events, archive carried %d",
			ErrArchiveIntegrity, scan.eventCount, trailer.EventCount)
	}
	return CreateReport{
		Schema: ArchiveSchema, Repository: repository, Header: header, Trailer: trailer,
		ChunkCount: trailer.ChunkCount, EventCount: trailer.EventCount,
		ObservationCount: trailer.ObservationCount, AuthorityRecordCount: trailer.AuthorityRecordCount,
		ArchiveBytes: stream.bytes, ArchiveDigest: hex.EncodeToString(stream.digest.Sum(nil)),
		Completeness: header.Completeness, CompletenessReasons: header.CompletenessReasons,
		DeclaredGaps: header.Gaps,
	}, nil
}

// normalizeOptions defaults absent bounds and refuses impossible ones. An
// out-of-range chunk budget is an error rather than a silent clamp: an operator
// who asked for 64 MiB chunks and received 1 MiB ones would have been told
// nothing, and the archive they got would not be the one they configured.
func normalizeOptions(options Options) (Options, error) {
	if options.ChunkBytes > maxFrameBytes/2 {
		return Options{}, fmt.Errorf("chunk size %d exceeds the %d-byte bound one archive frame may carry",
			options.ChunkBytes, maxFrameBytes/2)
	}
	if options.ChunkBytes <= 0 {
		options.ChunkBytes = DefaultChunkBytes
	}
	if options.ChunkEvents <= 0 {
		options.ChunkEvents = DefaultChunkEvents
	}
	if options.PageSize <= 0 {
		options.PageSize = DefaultPageSize
	}
	if options.Now == nil {
		options.Now = func() time.Time { return time.Now().UTC() }
	}
	return options, nil
}

// relayTally accumulates one relay's contribution across a paged scan.
type relayTally struct {
	events      int
	exclusive   int
	observed    int
	streams     map[string]struct{}
	firstSeenAt time.Time
	lastSeenAt  time.Time
}

// corpusScan is the first pass's answer: everything the header states, plus the
// watermark the second pass is bounded by.
type corpusScan struct {
	schemaVersion    int
	eventCount       int
	observationCount int
	unattributed     int
	watermark        uint64
	maxCreatedAt     int64
	corpusDigest     string
	relays           map[string]*relayTally
	policyEventIDs   []string
	coverage         []indexstore.Coverage
	openGaps         []indexstore.CoverageGap
	cursors          []indexstore.RelayCursor
	activeGeneration string
	projectionDigest string
}

func scanCorpus(ctx context.Context, store indexstore.Store, repository string, options Options) (corpusScan, error) {
	scan := corpusScan{relays: map[string]*relayTally{}}
	corpus := sha256.New()
	policyIDs := map[string]struct{}{}

	version, err := store.SchemaVersion(ctx)
	if err != nil {
		return corpusScan{}, err
	}
	scan.schemaVersion = version

	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if found {
			scan.activeGeneration = generation
		}
		query := indexstore.ValidEventQuery{Limit: options.PageSize}
		for {
			events, err := tx.ListValidEvents(ctx, repository, query)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				break
			}
			observations, err := tx.ListValidEventObservations(ctx, repository, query)
			if err != nil {
				return err
			}
			grouped := groupObservations(observations)
			for _, event := range events {
				scan.eventCount++
				corpus.Write([]byte(event.EventID))
				corpus.Write([]byte("\n"))
				if event.InputSequence > scan.watermark {
					scan.watermark = event.InputSequence
				}
				if event.CreatedAt > scan.maxCreatedAt {
					scan.maxCreatedAt = event.CreatedAt
				}
				for _, id := range pinnedPolicyEventIDs(event) {
					policyIDs[id] = struct{}{}
				}
				attributed := grouped[event.EventID]
				scan.observationCount += len(attributed)
				if len(attributed) == 0 {
					scan.unattributed++
					continue
				}
				// Event counts are per distinct relay and observation counts per
				// observation. One relay can hold two observations of one event --
				// the primary key admits a second raw encoding -- and counting rows
				// as events would overstate what that relay contributed.
				relays := distinctRelays(attributed)
				exclusive := len(relays) == 1
				for relay := range relays {
					scan.tallyEvent(relay, exclusive)
				}
				for _, observation := range attributed {
					scan.tallyObservation(observation)
				}
			}
			last := events[len(events)-1]
			query.AfterCreatedAt, query.AfterEventID = last.CreatedAt, last.EventID
			if len(events) < options.PageSize {
				break
			}
		}
		scan.coverage, err = tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		scan.openGaps, err = tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		for _, record := range scan.coverage {
			cursor, found, err := tx.Cursor(ctx, record.Key)
			if err != nil {
				return err
			}
			if found {
				scan.cursors = append(scan.cursors, cursor)
			}
		}
		return nil
	})
	if err != nil {
		return corpusScan{}, err
	}
	scan.corpusDigest = hex.EncodeToString(corpus.Sum(nil))
	scan.policyEventIDs = sortedKeys(policyIDs)
	sort.Slice(scan.cursors, func(i, j int) bool { return cursorKeyLess(scan.cursors[i].Key, scan.cursors[j].Key) })

	fingerprint, err := Fingerprint(ctx, store, repository)
	if err != nil {
		return corpusScan{}, err
	}
	scan.projectionDigest = fingerprint.Digest
	return scan, nil
}

func (s *corpusScan) entryFor(relay string) *relayTally {
	entry := s.relays[relay]
	if entry == nil {
		entry = &relayTally{streams: map[string]struct{}{}}
		s.relays[relay] = entry
	}
	return entry
}

func (s *corpusScan) tallyEvent(relay string, exclusive bool) {
	entry := s.entryFor(relay)
	entry.events++
	if exclusive {
		entry.exclusive++
	}
}

func (s *corpusScan) tallyObservation(observation indexstore.ValidEventObservation) {
	entry := s.entryFor(observation.Relay)
	entry.observed++
	entry.streams[string(observation.Stream)] = struct{}{}
	if entry.firstSeenAt.IsZero() || observation.FirstSeenAt.Before(entry.firstSeenAt) {
		entry.firstSeenAt = observation.FirstSeenAt
	}
	if observation.LastSeenAt.After(entry.lastSeenAt) {
		entry.lastSeenAt = observation.LastSeenAt
	}
}

func (s corpusScan) frontier() EvidenceFrontier {
	return EvidenceFrontier{
		EventCount: s.eventCount, ObservationCount: s.observationCount,
		InputWatermark: s.watermark, MaxCreatedAt: s.maxCreatedAt, CorpusDigest: s.corpusDigest,
		ActiveGeneration: s.activeGeneration, ProjectionDigest: s.projectionDigest,
	}
}

func (s corpusScan) contributions() []RelayContribution {
	output := make([]RelayContribution, 0, len(s.relays))
	for relay, entry := range s.relays {
		output = append(output, RelayContribution{
			Relay: relay, EventCount: entry.events, ExclusiveEventCount: entry.exclusive,
			ObservationCount: entry.observed, Streams: sortedKeys(entry.streams),
			FirstObservedAt: entry.firstSeenAt.UTC(), LastObservedAt: entry.lastSeenAt.UTC(),
		})
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Relay < output[j].Relay })
	return output
}

// declareGaps turns every incompleteness the scan can see into a stated one.
func declareGaps(scan corpusScan, authorityGaps []DeclaredGap, expected []string) []DeclaredGap {
	gaps := make([]DeclaredGap, 0, len(scan.openGaps)+len(authorityGaps)+len(expected))
	for _, record := range scan.coverage {
		if record.NetworkState == indexstore.CompletenessComplete && record.SemanticState == indexstore.CompletenessComplete {
			continue
		}
		state := record.NetworkState
		if completenessSeverity(record.SemanticState) > completenessSeverity(state) {
			state = record.SemanticState
		}
		gaps = append(gaps, DeclaredGap{
			Kind: GapRelayCoverage, Relay: record.Key.Relay, Stream: record.Key.Stream,
			FilterDigest: record.Key.FilterDigest, Reason: record.Reason,
			Detail: fmt.Sprintf("source index qualified this relay stream as %s", state),
		})
	}
	for _, gap := range scan.openGaps {
		record := gap
		gaps = append(gaps, DeclaredGap{
			Kind: GapRelayOpen, Relay: gap.Key.Relay, Stream: gap.Key.Stream,
			FilterDigest: gap.Key.FilterDigest, Reason: gap.Reason,
			Detail: "open at backup time in the source index", Gap: &record,
		})
	}
	observed := map[string]struct{}{}
	for relay := range scan.relays {
		observed[relay] = struct{}{}
	}
	for _, record := range scan.coverage {
		observed[record.Key.Relay] = struct{}{}
	}
	for _, relay := range expected {
		if _, found := observed[relay]; found {
			continue
		}
		gaps = append(gaps, DeclaredGap{
			Kind: GapRelayExpectedNotObserved, Relay: relay, Reason: indexstore.ReasonRelayUnreachable,
			Detail: "named as expected coverage and contributed no event or coverage evidence",
		})
	}
	if scan.unattributed != 0 {
		gaps = append(gaps, DeclaredGap{
			Kind: GapEventUnattributed, Reason: indexstore.ReasonRelayUnreachable,
			Detail: fmt.Sprintf("%d retained event(s) carry no relay observation, so no relay is known to serve them again", scan.unattributed),
		})
	}
	gaps = append(gaps, authorityGaps...)
	sort.SliceStable(gaps, func(i, j int) bool {
		if gaps[i].Kind != gaps[j].Kind {
			return gaps[i].Kind < gaps[j].Kind
		}
		if gaps[i].Relay != gaps[j].Relay {
			return gaps[i].Relay < gaps[j].Relay
		}
		if gaps[i].Stream != gaps[j].Stream {
			return gaps[i].Stream < gaps[j].Stream
		}
		return gaps[i].Detail < gaps[j].Detail
	})
	return gaps
}

// qualifyArchive states the archive's own completeness. It starts from the
// source index's aggregate -- an archive can never be more complete than the
// index it was read from -- and is downgraded by every declared gap.
func qualifyArchive(scan corpusScan, gaps []DeclaredGap) (indexstore.Completeness, []string) {
	state, reason := indexstore.AggregateCoverage(scan.coverage, scan.openGaps)
	reasons := map[string]struct{}{}
	if reason != "" {
		reasons[string(reason)] = struct{}{}
	}
	for _, gap := range gaps {
		if completenessSeverity(indexstore.CompletenessBoundedIncomplete) > completenessSeverity(state) {
			state = indexstore.CompletenessBoundedIncomplete
		}
		reasons[string(gap.Kind)] = struct{}{}
	}
	if len(scan.coverage) == 0 && scan.eventCount != 0 {
		reasons["relay_coverage_absent"] = struct{}{}
	}
	return state, sortedKeys(reasons)
}

func completenessSeverity(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessComplete:
		return 1
	default:
		return 4
	}
}

// streamHistory is the second pass: it emits bodies without ever holding more
// than one page of events and one chunk payload.
func streamHistory(ctx context.Context, store indexstore.Store, repository string, watermark uint64, options Options, writer *archiveWriter) error {
	query := indexstore.ValidEventQuery{Limit: options.PageSize, ThroughInputSequence: watermark}
	return store.View(ctx, func(tx indexstore.ReadTx) error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			events, err := tx.ListValidEvents(ctx, repository, query)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				return nil
			}
			observations, err := tx.ListValidEventObservations(ctx, repository, query)
			if err != nil {
				return err
			}
			grouped := groupObservations(observations)
			for _, event := range events {
				if err := writer.addEvent(EventRecord{
					EventID: event.EventID, Kind: event.Kind, CreatedAt: event.CreatedAt,
					Encoding: event.Encoding, RawDigest: event.RawDigest, Raw: event.Raw,
					Observations: grouped[event.EventID],
				}); err != nil {
					return err
				}
			}
			last := events[len(events)-1]
			query.AfterCreatedAt, query.AfterEventID = last.CreatedAt, last.EventID
			if len(events) < options.PageSize {
				return nil
			}
		}
	})
}

func groupObservations(observations []indexstore.ValidEventObservation) map[string][]indexstore.ValidEventObservation {
	grouped := make(map[string][]indexstore.ValidEventObservation, len(observations))
	for _, observation := range observations {
		grouped[observation.EventID] = append(grouped[observation.EventID], observation)
	}
	return grouped
}

func distinctRelays(observations []indexstore.ValidEventObservation) map[string]struct{} {
	relays := make(map[string]struct{}, len(observations))
	for _, observation := range observations {
		relays[observation.Relay] = struct{}{}
	}
	return relays
}

// pinnedPolicyEventIDs reads the exact policy revision an operation was signed
// against. Entities resolve current policy instead, so they pin nothing here.
func pinnedPolicyEventIDs(record indexstore.ValidEventRecord) []string {
	if record.Kind != protocol.KindOperation || len(record.Raw) == 0 {
		return nil
	}
	var event gonostr.Event
	if json.Unmarshal(record.Raw, &event) != nil {
		return nil
	}
	var probe struct {
		PolicyEventID string `json:"policy_event_id"`
	}
	if json.Unmarshal([]byte(event.Content), &probe) != nil {
		return nil
	}
	if len(probe.PolicyEventID) != 64 {
		return nil
	}
	return []string{probe.PolicyEventID}
}

func cursorKeyLess(left, right indexstore.CursorKey) bool {
	if left.Relay != right.Relay {
		return left.Relay < right.Relay
	}
	if left.Stream != right.Stream {
		return left.Stream < right.Stream
	}
	return left.FilterDigest < right.FilterDigest
}

func sortedKeys[T any](values map[string]T) []string {
	output := make([]string, 0, len(values))
	for key := range values {
		output = append(output, key)
	}
	sort.Strings(output)
	return output
}

func sortedUnique(values []string) []string {
	seen := map[string]struct{}{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		seen[value] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	return sortedKeys(seen)
}
