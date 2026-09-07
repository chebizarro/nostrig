package indexer

import (
	"context"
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
	// MaxRebuildEvents and MaxRebuildBytes bound the corpus one rebuild will
	// fold. They are LOCAL resource bounds -- this host's memory -- and are
	// deliberately not signed state: two coordinators on different hardware must
	// be allowed different answers, and a ceiling that can only refuse grants
	// nothing for a verifier to check. The per-repository ceiling an owner sets
	// on how OFTEN a rebuild may run is the abuse budget, which is signed.
	//
	// Zero means unbounded. An operator who configured no ceiling has not asked
	// for their rebuilds to start failing.
	MaxRebuildEvents int64               `json:"max_rebuild_events"`
	MaxRebuildBytes  int64               `json:"max_rebuild_bytes"`
	Materializer     materializer.Config `json:"materializer"`
	// Now supplies the evaluation instant derived projections are judged
	// against -- today only the intake SLA. It is injectable because an SLA
	// breach must be reproducible in a test rather than depending on when the
	// test ran.
	Now func() time.Time `json:"-"`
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
	Activated          bool                      `json:"activated"`
}
