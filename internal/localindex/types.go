package localindex

import (
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

const ReportSchemaV1 = "manifest.local-sync.v1"

const (
	DefaultProtocolVersion     = "3"
	DefaultMaterializerVersion = "nostrig-v3-v1"
	DefaultMaxEvents           = 100_000
)

// Config contains one bounded verified refresh. UpperBound is captured once
// when omitted so every relay/stream scans the same time horizon.
type Config struct {
	Repository          string
	Relays              []string
	IndexPath           string
	UpperBound          int64
	MaxEvents           int
	ProtocolVersion     string
	MaterializerVersion string
	AllowIncomplete     bool
}

// CompatibilityState is the closed status vocabulary for legacy projections.
type CompatibilityState string

const (
	CompatibilityUpdated              CompatibilityState = "updated"
	CompatibilityNotRequested         CompatibilityState = "not_requested"
	CompatibilityNotUpdatedIncomplete CompatibilityState = "not_updated_incomplete"
	CompatibilityFailed               CompatibilityState = "failed"
)

// CompatibilityReport summarizes the unchanged taskfabric compatibility path.
type CompatibilityReport struct {
	State          CompatibilityState `json:"state"`
	TaskCount      int                `json:"task_count,omitempty"`
	EventCount     int                `json:"event_count,omitempty"`
	CachePath      string             `json:"cache_path,omitempty"`
	ConflictCount  int                `json:"conflict_count,omitempty"`
	PublishedCount int                `json:"published_count,omitempty"`
	Error          string             `json:"error,omitempty"`
}

// ScanReport is a bounded per-relay/per-stream summary; raw events are never
// copied into the command report.
type ScanReport struct {
	Relay          string                       `json:"relay"`
	Stream         indexstore.RelayStream       `json:"stream"`
	FilterDigest   string                       `json:"filter_digest"`
	ScanGeneration string                       `json:"scan_generation"`
	LowerBound     int64                        `json:"lower_bound"`
	UpperBound     int64                        `json:"upper_bound"`
	EventCount     int                          `json:"event_count"`
	Outcomes       map[indexer.IngestStatus]int `json:"outcomes"`
	Cursor         indexstore.RelayCursor       `json:"cursor"`
	Coverage       indexstore.Coverage          `json:"coverage"`
	Truncated      bool                         `json:"truncated"`
	Reason         indexstore.ReasonCode        `json:"reason,omitempty"`
	Error          string                       `json:"error,omitempty"`
}

// SyncReport is stable evidence for both success and qualified partial refresh.
type SyncReport struct {
	Schema             string       `json:"schema"`
	Repository         string       `json:"repository"`
	IndexPath          string       `json:"index_path"`
	IndexSchemaVersion int          `json:"index_schema_version"`
	FTS5Available      bool         `json:"fts5_available"`
	FTS5Enabled        bool         `json:"fts5_enabled"`
	UpperBound         int64        `json:"upper_bound"`
	StartedAt          time.Time    `json:"started_at"`
	CompletedAt        time.Time    `json:"completed_at"`
	PreviousGeneration string       `json:"previous_generation,omitempty"`
	ActiveGeneration   string       `json:"active_generation,omitempty"`
	Scans              []ScanReport `json:"scans"`
	// EntityScopes are the organization and team coordinates the staged entity
	// bootstrap discovered and then queried. They are reported because a plan
	// that discovered no team is indistinguishable in its scan list from one
	// that discovered a team and found it empty.
	EntityScopes  indexer.EntityScopes       `json:"entity_scopes,omitempty"`
	Coverage      indexer.RepositoryCoverage `json:"coverage"`
	Rebuild       indexer.RebuildResult      `json:"rebuild"`
	Compatibility CompatibilityReport        `json:"compatibility"`
	Incomplete    bool                       `json:"incomplete"`
}
