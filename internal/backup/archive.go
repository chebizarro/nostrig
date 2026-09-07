package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ArchiveSchema is the versioned archive contract. A reader that does not know
// this exact string refuses rather than guessing at a layout.
const ArchiveSchema = "manifest-backup-archive.v1"

const (
	frameHeader  = "header"
	frameChunk   = "chunk"
	frameTrailer = "trailer"
)

// Section names the class of canonical history one chunk carries. Authority
// chunks always precede history chunks so a restore can resolve the policy that
// authorizes the history before it replays any of it.
type Section string

const (
	SectionAuthority Section = "authority"
	SectionHistory   Section = "history"
)

// SourceKind states, in the archive, where its bytes were read from. It is a
// closed vocabulary because "which source" decides what a missing event means.
type SourceKind string

// SourceVerifiedLocalIndex is the only source Create supports today: the
// retained, signature-verified local corpus and its recorded relay provenance.
const SourceVerifiedLocalIndex SourceKind = "verified_local_index"

// GapKind classifies a declared incompleteness. Each value is a different
// question an operator would ask, so they are never collapsed into one.
type GapKind string

const (
	// GapRelayCoverage is a coverage row the source index itself qualified as
	// anything other than complete.
	GapRelayCoverage GapKind = "relay_coverage"
	// GapRelayOpen is a coverage gap the source index had open at backup time.
	GapRelayOpen GapKind = "relay_open_gap"
	// GapRelayExpectedNotObserved is a relay the caller named as expected which
	// contributed nothing to this archive: either it was unreachable, or this
	// workspace never queried it. Both mean the archive cannot claim that relay's
	// history, which is exactly the case the criterion cares about.
	GapRelayExpectedNotObserved GapKind = "relay_expected_not_observed"
	// GapAuthorityUnresolved is a pinned or current policy revision that could not
	// be captured, so a restore cannot authorize offline.
	GapAuthorityUnresolved GapKind = "authority_unresolved"
	// GapEventUnattributed is retained history with no relay observation at all.
	// The bytes are archived and verifiable; what is missing is the evidence of
	// which relay would serve them again.
	GapEventUnattributed GapKind = "event_unattributed_to_relay"
)

// Bounds the writer applies so a repository of any size streams.
const (
	DefaultChunkBytes  = 1 << 20
	DefaultChunkEvents = 256
	DefaultPageSize    = 512
	// maxFrameBytes bounds one decoded line. A hostile archive must not be able
	// to make a reader allocate without limit before it has verified anything.
	maxFrameBytes = 16 << 20
)

var (
	// ErrArchiveSchema reports an archive this binary does not know how to read.
	ErrArchiveSchema = errors.New("unsupported backup archive schema")
	// ErrArchiveIntegrity reports an archive whose bytes do not agree with the
	// integrity evidence it carries.
	ErrArchiveIntegrity = errors.New("backup archive integrity violation")
	// ErrArchiveTruncated reports an archive that ended before its trailer.
	ErrArchiveTruncated = errors.New("backup archive is truncated")
	// ErrIndexNotEmpty reports a restore target that already holds history. A
	// restore is a reconstruction, not a merge.
	ErrIndexNotEmpty = errors.New("restore target index is not empty")
	// ErrRepositoryMismatch reports an archive for a different repository.
	ErrRepositoryMismatch = errors.New("backup archive names a different repository")
)

// ChainBreak is the stated chunk-chain failure. It names the exact frame whose
// recomputed link disagreed, because "this archive is corrupt" is not an
// actionable statement and "chunk 41 of 900 broke" is.
type ChainBreak struct {
	Frame    string
	Index    int
	Expected string
	Actual   string
}

func (e *ChainBreak) Error() string {
	// The digests are printed in FULL.
	//
	// They were truncated to a 16-character prefix, and the acceptance walk
	// caught what that costs: a real break printed "states 2f09edae364457b0...,
	// recomputed 2f09edae364457b0..." -- two values that differ somewhere past
	// the truncation and therefore read as identical. A refusal an operator
	// cannot tell apart from a no-op is not a refusal they can act on.
	return fmt.Sprintf("backup archive integrity violation: chunk chain break at %s %d: archive states %s, recomputed %s",
		e.Frame, e.Index, describeDigest(e.Expected), describeDigest(e.Actual))
}

func (e *ChainBreak) Unwrap() error { return ErrArchiveIntegrity }

// describeDigest renders a digest for an operator comparing two of them.
func describeDigest(value string) string {
	if value == "" {
		return "(absent)"
	}
	return value
}

func shortDigest(value string) string {
	if len(value) <= 16 {
		if value == "" {
			return "(absent)"
		}
		return value
	}
	return value[:16] + "..."
}

// EvidenceFrontier is what a restored workspace must reproduce. It is evidence
// about signed inputs only: a count, an arrival watermark, and a digest over the
// exact event identities in canonical order. ProjectionDigest is recorded as the
// source's own answer so a restore can compare, never as an input to a fold.
type EvidenceFrontier struct {
	EventCount       int    `json:"event_count"`
	ObservationCount int    `json:"observation_count"`
	InputWatermark   uint64 `json:"input_watermark"`
	MaxCreatedAt     int64  `json:"max_created_at"`
	CorpusDigest     string `json:"corpus_digest"`
	ActiveGeneration string `json:"active_generation,omitempty"`
	ProjectionDigest string `json:"projection_digest,omitempty"`
}

// RelayContribution is the honest per-relay answer to "what did this relay give
// us". ExclusiveEventCount is the part that matters for a multi-relay backup: it
// is how much of this archive exists only because that relay answered.
type RelayContribution struct {
	Relay               string    `json:"relay"`
	EventCount          int       `json:"event_count"`
	ExclusiveEventCount int       `json:"exclusive_event_count"`
	ObservationCount    int       `json:"observation_count"`
	Streams             []string  `json:"streams"`
	FirstObservedAt     time.Time `json:"first_observed_at"`
	LastObservedAt      time.Time `json:"last_observed_at"`
}

// DeclaredGap is one stated incompleteness. The archive declares it; a restore
// re-declares it in the reconstructed index rather than starting clean, because
// an index that forgot an inherited gap would report coverage it never had.
type DeclaredGap struct {
	Kind         GapKind                 `json:"kind"`
	Relay        string                  `json:"relay,omitempty"`
	Stream       indexstore.RelayStream  `json:"stream,omitempty"`
	FilterDigest string                  `json:"filter_digest,omitempty"`
	Reason       indexstore.ReasonCode   `json:"reason"`
	Detail       string                  `json:"detail,omitempty"`
	Gap          *indexstore.CoverageGap `json:"gap,omitempty"`
}

// AuthoritySummary states what policy evidence the archive captured, and
// crucially what it failed to capture.
type AuthoritySummary struct {
	PolicyEventCount         int      `json:"policy_event_count"`
	CurrentPolicyEventID     string   `json:"current_policy_event_id,omitempty"`
	PinnedPolicyEventIDs     []string `json:"pinned_policy_event_ids,omitempty"`
	UnresolvedPolicyEventIDs []string `json:"unresolved_policy_event_ids,omitempty"`
	ResolverConfigured       bool     `json:"resolver_configured"`
}

// Header is the first frame. It pins the repository coordinate, the creation
// instant, the evidence frontier, and the per-relay contribution manifest, and
// it seeds the chunk chain with its own bytes.
type Header struct {
	Frame               string                   `json:"frame"`
	Schema              string                   `json:"schema"`
	Source              SourceKind               `json:"source"`
	Repository          string                   `json:"repository"`
	RepositoryOwner     string                   `json:"repository_owner"`
	RepositoryID        string                   `json:"repository_id"`
	IndexSchemaVersion  int                      `json:"index_schema_version"`
	ProtocolVersion     string                   `json:"protocol_version"`
	MaterializerVersion string                   `json:"materializer_version"`
	CreatedAt           time.Time                `json:"created_at"`
	ChunkBytes          int                      `json:"chunk_bytes"`
	ChunkEvents         int                      `json:"chunk_events"`
	Frontier            EvidenceFrontier         `json:"evidence_frontier"`
	ExpectedRelays      []string                 `json:"expected_relays,omitempty"`
	Contributions       []RelayContribution      `json:"relay_contributions"`
	Coverage            []indexstore.Coverage    `json:"coverage"`
	Cursors             []indexstore.RelayCursor `json:"cursors"`
	Gaps                []DeclaredGap            `json:"declared_gaps"`
	Authority           AuthoritySummary         `json:"authority"`
	Completeness        indexstore.Completeness  `json:"completeness"`
	CompletenessReasons []string                 `json:"completeness_reasons"`
	HeaderDigest        string                   `json:"header_digest"`
}

// ChunkFrame is one bounded, chained unit of the stream.
type ChunkFrame struct {
	Frame         string  `json:"frame"`
	Index         int     `json:"index"`
	Section       Section `json:"section"`
	RecordCount   int     `json:"record_count"`
	PayloadBytes  int     `json:"payload_bytes"`
	PayloadDigest string  `json:"payload_digest"`
	Chain         string  `json:"chain"`
	Payload       []byte  `json:"payload"`
}

// Trailer terminates the stream. Its presence is what distinguishes a complete
// archive from a truncated one, and its counts are what distinguish a complete
// archive from one whose chunks all verified but which lost a whole chunk.
type Trailer struct {
	Frame                string `json:"frame"`
	ChunkCount           int    `json:"chunk_count"`
	AuthorityRecordCount int    `json:"authority_record_count"`
	EventCount           int    `json:"event_count"`
	ObservationCount     int    `json:"observation_count"`
	Chain                string `json:"chain"`
	TrailerDigest        string `json:"trailer_digest"`
}

// EventRecord is one retained signed event and the relay provenance recorded
// for it. Raw is the exact stored representation, and Encoding states whether
// that is relay wire bytes or a canonical re-encoding, so a restore never has to
// guess which bytes an event ID was computed over.
type EventRecord struct {
	EventID      string                             `json:"event_id"`
	Kind         int                                `json:"kind"`
	CreatedAt    int64                              `json:"created_at"`
	Encoding     indexstore.RawEncoding             `json:"encoding"`
	RawDigest    string                             `json:"raw_digest"`
	Raw          []byte                             `json:"raw"`
	Observations []indexstore.ValidEventObservation `json:"observations,omitempty"`
}

// AuthorityRecord is one signed repository-policy revision.
type AuthorityRecord struct {
	PolicyEventID    string `json:"policy_event_id"`
	PolicyCoordinate string `json:"policy_coordinate,omitempty"`
	Usage            string `json:"usage"`
	Raw              []byte `json:"raw"`
}

// Authority usage values.
const (
	AuthorityUsageCurrent = "current"
	AuthorityUsagePinned  = "pinned"
)

// seedLink starts the chain from the header's exact serialized bytes, so a
// flipped byte in the header breaks the first chunk rather than passing.
func seedLink(headerLine []byte) string {
	sum := sha256.Sum256(headerLine)
	return hex.EncodeToString(sum[:])
}

// chainLink extends the chain with one chunk's exact payload bytes.
func chainLink(previous string, payload []byte) string {
	digest := sha256.New()
	digest.Write([]byte(previous))
	digest.Write(payload)
	return hex.EncodeToString(digest.Sum(nil))
}

func payloadDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func headerDigest(header Header) (string, error) {
	header.HeaderDigest = ""
	raw, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("encode backup archive header: %w", err)
	}
	return payloadDigest(raw), nil
}

func trailerDigest(trailer Trailer) (string, error) {
	trailer.TrailerDigest = ""
	raw, err := json.Marshal(trailer)
	if err != nil {
		return "", fmt.Errorf("encode backup archive trailer: %w", err)
	}
	return payloadDigest(raw), nil
}
