package indexer

import (
	"context"
	"log/slog"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
)

// SourceEnvelope preserves relay and raw-representation provenance.
type SourceEnvelope struct {
	Relay          string                 `json:"relay"`
	Event          *gonostr.Event         `json:"-"`
	Raw            []byte                 `json:"raw"`
	Encoding       indexstore.RawEncoding `json:"encoding"`
	Stream         indexstore.RelayStream `json:"stream"`
	FilterDigest   string                 `json:"filter_digest"`
	ScanGeneration string                 `json:"scan_generation"`
	ReceivedAt     time.Time              `json:"received_at"`
}

// IngestStatus is the caller-facing closed ingestion outcome vocabulary.
type IngestStatus string

const (
	IngestApplied            IngestStatus = "applied"
	IngestPendingParent      IngestStatus = "pending_parent"
	IngestQuarantined        IngestStatus = "quarantined"
	IngestRejected           IngestStatus = "rejected"
	IngestDuplicate          IngestStatus = "duplicate"
	IngestCheckpointRetained IngestStatus = "checkpoint_retained"
	IngestIgnoredEphemeral   IngestStatus = "ignored_ephemeral"
)

// IngestResult reports identity and projection effects without exposing a backend.
type IngestResult struct {
	Status             IngestStatus                `json:"status"`
	EventID            string                      `json:"event_id,omitempty"`
	RawDigest          string                      `json:"raw_digest,omitempty"`
	Task               indexstore.TaskKey          `json:"task"`
	Memory             indexstore.MemoryKey        `json:"memory"`
	Disposition        indexstore.EventDisposition `json:"disposition,omitempty"`
	Reason             indexstore.ReasonCode       `json:"reason,omitempty"`
	ProjectionRevision string                      `json:"projection_revision,omitempty"`
	ReleasedPendingIDs []string                    `json:"released_pending_ids"`
}

// Options contains only local resource bounds owned by the indexer.
type Options struct {
	MaxRawBytes            int64 `json:"max_raw_bytes"`
	MaxRejectedAuditBytes  int64 `json:"max_rejected_audit_bytes"`
	SubscriptionBufferSize int   `json:"subscription_buffer_size"`
	MaxBackfillEvents      int   `json:"max_backfill_events"`
	// MaxRebuildEvents and MaxRebuildBytes are LOCAL advisory ceilings on the
	// size of a corpus. They are deliberately not signed state: two
	// coordinators on different hardware must be allowed different answers, and
	// a ceiling that can only refuse grants nothing for a verifier to check.
	//
	// They no longer refuse. They bounded memory when the fold materialized the
	// corpus; the fold streams now, so passing one is reported on the rebuild
	// result and logged, and the rebuild proceeds. The ceiling that still
	// REFUSES a high-cost operation is the signed abuse budget, which bounds how
	// OFTEN a rebuild may run rather than how large one may be -- a different
	// question, answered by signed state because a verifier can check it.
	//
	// Zero means unbounded. An operator who configured no ceiling has not asked
	// to be warned.
	MaxRebuildEvents int64               `json:"max_rebuild_events"`
	MaxRebuildBytes  int64               `json:"max_rebuild_bytes"`
	Materializer     materializer.Config `json:"materializer"`
	// Now supplies the evaluation instant derived projections are judged
	// against -- the intake SLA, and the bounded future-instant admission guard
	// (see BoundedFutureAdmissionSkew). It is injectable because an SLA breach,
	// and a refusal of a far-future-dated event, must be reproducible in a test
	// rather than depending on when the test ran.
	Now func() time.Time `json:"-"`
	// BoundedFutureAdmissionSkew bounds how far ahead of this index's own clock
	// a REPLACEABLE event's created_at may sit and still be retained. Zero takes
	// the package constant of the same name, which is the five minutes
	// protocol.MaxSecurityClockSkewSeconds and taskfabric.DefaultTriageSkew
	// already bound a live command by.
	//
	// Unlike the resolver's skew this one may be widened as well as narrowed. It
	// is a local retention policy rather than signed state: two indexes on
	// different hardware are allowed different answers about how much clock drift
	// they tolerate from their peers, and neither answer changes what any event
	// means. Narrowing it costs nothing permanent -- a refused event is admitted
	// on re-presentation once the clock reaches its instant.
	BoundedFutureAdmissionSkew time.Duration `json:"bounded_future_admission_skew,omitempty"`
	// Logger receives the advisory line when a corpus passes a local ceiling.
	// A nil logger discards it; the same fact is always on the rebuild result,
	// so nothing is only ever observable through a log.
	Logger *slog.Logger `json:"-"`
	// ReplayPageSize overrides how many replay inputs one streaming scan page
	// holds. Zero uses the default. It is configurable so a test can force many
	// page boundaries, which is where a streaming fold breaks if it is wrong.
	ReplayPageSize int `json:"replay_page_size,omitempty"`
}

// RebuildOptions controls one caller-owned crash-safe repository rebuild.
type RebuildOptions struct {
	Mode             indexstore.RebuildMode              `json:"mode"`
	Streams          []RepositoryStream                  `json:"streams,omitempty"`
	BeforeActivation func(context.Context, string) error `json:"-"`
}

// RebuildResult identifies the immutable staging evidence and atomic activation.
type RebuildResult struct {
	Repository         string                    `json:"repository"`
	PreviousGeneration string                    `json:"previous_generation"`
	Generation         string                    `json:"generation"`
	Mode               indexstore.RebuildMode    `json:"mode"`
	InputWatermark     uint64                    `json:"input_watermark"`
	InputSetDigest     string                    `json:"input_set_digest"`
	Comparisons        []TaskRebuildComparison   `json:"comparisons"`
	MemoryComparisons  []MemoryRebuildComparison `json:"memory_comparisons"`
	IntakeComparisons  []IntakeRebuildComparison `json:"intake_comparisons,omitempty"`
	Scans              []ScanResult              `json:"scans,omitempty"`
	// CeilingAdvisories names every local advisory ceiling this corpus passed.
	// It is reported rather than enforced: the fold streams, so a large corpus
	// is a fact an operator should see, not a reason to refuse the operation
	// that repairs their index.
	CeilingAdvisories []CeilingAdvisory `json:"ceiling_advisories,omitempty"`
	// PeakEntityInputs and RetainedEntityInputs are what the fold actually held.
	// They state the memory bound rather than leaving it to a comment: a
	// streaming rebuild holds the largest single entity's history plus the
	// inputs no per-entity fold consumes, never the corpus.
	PeakEntityInputs     int  `json:"peak_entity_inputs"`
	RetainedEntityInputs int  `json:"retained_entity_inputs"`
	Activated            bool `json:"activated"`
}
