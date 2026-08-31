package beads

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

type RecordType string

const (
	RecordTypeIssue         RecordType = "issue"
	RecordTypeMemory        RecordType = "memory"
	RecordTypeDependency    RecordType = "manifest.dependency"
	RecordTypeLabel         RecordType = "manifest.label"
	RecordTypeComment       RecordType = "manifest.comment"
	RecordTypeImportBatch   RecordType = "manifest.import-batch"
	RecordTypeHistory       RecordType = "manifest.history"
	LegacyTypeDependency    RecordType = "dependency"
	LegacyTypeLabel         RecordType = "label"
	LegacyTypeComment       RecordType = "comment"
	InterchangeExportSchema            = "nostrig.interchange-export.v1"
	ImportBatchSchema                  = "nostrig.import-batch.v1"
	AliasMetadataKey                   = "manifest.aliases"
)

const (
	DefaultMaxInterchangeRecordBytes int64 = 4 << 20
	DefaultMaxInterchangeRecords           = 100_000
	DefaultMaxInterchangeStreamBytes int64 = 512 << 20
	DefaultMaxPlannedOperations            = 250_000
)

// InterchangeLimits are part of the v1 contract. Callers may lower them for
// tests or local policy, but zero selects the frozen defaults.
type InterchangeLimits struct {
	MaxRecordBytes       int64 `json:"max_record_bytes"`
	MaxRecords           int   `json:"max_records"`
	MaxStreamBytes       int64 `json:"max_stream_bytes"`
	MaxPlannedOperations int   `json:"max_planned_operations"`
}

func DefaultInterchangeLimits() InterchangeLimits {
	return InterchangeLimits{
		MaxRecordBytes:       DefaultMaxInterchangeRecordBytes,
		MaxRecords:           DefaultMaxInterchangeRecords,
		MaxStreamBytes:       DefaultMaxInterchangeStreamBytes,
		MaxPlannedOperations: DefaultMaxPlannedOperations,
	}
}

func (l InterchangeLimits) normalized() (InterchangeLimits, error) {
	defaults := DefaultInterchangeLimits()
	if l.MaxRecordBytes == 0 {
		l.MaxRecordBytes = defaults.MaxRecordBytes
	}
	if l.MaxRecords == 0 {
		l.MaxRecords = defaults.MaxRecords
	}
	if l.MaxStreamBytes == 0 {
		l.MaxStreamBytes = defaults.MaxStreamBytes
	}
	if l.MaxPlannedOperations == 0 {
		l.MaxPlannedOperations = defaults.MaxPlannedOperations
	}
	if l.MaxRecordBytes < 0 || l.MaxRecords < 0 || l.MaxStreamBytes < 0 || l.MaxPlannedOperations < 0 {
		return InterchangeLimits{}, fmt.Errorf("interchange limits must be positive")
	}
	return l, nil
}

// DependencyRecord is the namespaced full-export duplicate of one embedded
// Beads dependency. The embedded issue remains the portable carrier.
type DependencyRecord struct {
	RecordType  RecordType `json:"_type"`
	IssueID     string     `json:"issue_id"`
	DependsOnID string     `json:"depends_on_id"`
	Type        string     `json:"type"`
	CreatedAt   string     `json:"created_at,omitempty"`
	CreatedBy   string     `json:"created_by,omitempty"`
	Metadata    string     `json:"metadata,omitempty"`
}

type LabelRecord struct {
	RecordType RecordType `json:"_type"`
	IssueID    string     `json:"issue_id"`
	Label      string     `json:"label"`
}

type CommentRecord struct {
	RecordType RecordType `json:"_type"`
	ID         string     `json:"id"`
	IssueID    string     `json:"issue_id"`
	Author     string     `json:"author,omitempty"`
	Text       string     `json:"text"`
	CreatedAt  string     `json:"created_at,omitempty"`
	Mode       string     `json:"mode,omitempty"`
}

// ImportBatchRecord is metadata-only. Work item 2 will populate these records
// from immutable accepted-operation provenance; no mutable batch authority is
// introduced by the export contract.
type ImportBatchRecord struct {
	RecordType            RecordType     `json:"_type"`
	Schema                string         `json:"schema"`
	Repository            string         `json:"repository"`
	BatchID               string         `json:"batch_id"`
	Source                string         `json:"source"`
	SourceDigest          string         `json:"source_digest,omitempty"`
	FirstAcceptedAt       string         `json:"first_accepted_at"`
	LastAcceptedAt        string         `json:"last_accepted_at"`
	Actors                []string       `json:"actors"`
	OperationIDs          []string       `json:"operation_ids"`
	TaskOperationCount    int            `json:"task_operation_count"`
	CommentOperationCount int            `json:"comment_operation_count"`
	MemoryOperationCount  int            `json:"memory_operation_count"`
	RevertOperationCount  int            `json:"revert_operation_count"`
	Evidence              ExportEvidence `json:"evidence"`
}

// ExportEvidence qualifies every exported byte with one active-generation
// snapshot and the most conservative repository/projection completeness.
type ExportEvidence struct {
	ActiveGeneration      string                  `json:"active_generation"`
	CoverageState         indexstore.Completeness `json:"coverage_state"`
	CoverageReason        indexstore.ReasonCode   `json:"coverage_reason,omitempty"`
	Completeness          indexstore.Completeness `json:"completeness"`
	MissingSeedProvenance bool                    `json:"missing_seed_provenance"`
	PendingCount          int                     `json:"pending_count"`
	Authoritative         bool                    `json:"authoritative"`
}

type ExportDiagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ExportReport struct {
	Schema          string             `json:"schema"`
	Repository      string             `json:"repository"`
	Full            bool               `json:"full"`
	EvaluatedAt     string             `json:"evaluated_at"`
	Output          string             `json:"output"`
	IssueCount      int                `json:"issue_count"`
	DependencyCount int                `json:"dependency_count"`
	LabelCount      int                `json:"label_count"`
	CommentCount    int                `json:"comment_count"`
	MemoryCount     int                `json:"memory_count"`
	BatchCount      int                `json:"batch_count"`
	HistoryCount    int                `json:"history_count"`
	RecordCount     int                `json:"record_count"`
	ByteCount       int64              `json:"byte_count"`
	SHA256          string             `json:"sha256"`
	Evidence        ExportEvidence     `json:"evidence"`
	Diagnostics     []ExportDiagnostic `json:"diagnostics"`
}

type ExportOptions struct {
	Repository  string
	Full        bool
	EvaluatedAt time.Time
	Limits      InterchangeLimits
	Extensions  []FullExportExtension
}

// ExportSnapshot is a generation-consistent, normalized material snapshot.
// Batch metadata is empty until work item 2 supplies its provenance index.
type ExportSnapshot struct {
	Repository    string
	GenerationID  string
	Evidence      ExportEvidence
	Issues        []taskmodel.IssueDocument
	TaskRevisions map[string]string
	TaskDeleted   map[string]bool
	Dependencies  []DependencyRecord
	Labels        []LabelRecord
	Comments      []CommentRecord
	Memories      []MemoryDocument
	Batches       []ImportBatchRecord
}

type ExportSource interface {
	Snapshot(context.Context, string, time.Time, bool) (ExportSnapshot, error)
}

type ExportSourceFunc func(context.Context, string, time.Time, bool) (ExportSnapshot, error)

func (f ExportSourceFunc) Snapshot(ctx context.Context, repository string, evaluatedAt time.Time, full bool) (ExportSnapshot, error) {
	return f(ctx, repository, evaluatedAt, full)
}

// FullExportExtension reserves namespaced, post-core record groups without
// inventing a history format. Stream must emit only the declared record type.
type FullExportExtension interface {
	RecordType() string
	Stream(context.Context, string, func(any) error) error
}

func validateExportOptions(options ExportOptions) (ExportOptions, error) {
	options.Repository = strings.TrimSpace(options.Repository)
	if options.Repository == "" {
		return ExportOptions{}, fmt.Errorf("repository is required")
	}
	if options.EvaluatedAt.IsZero() {
		options.EvaluatedAt = time.Now().UTC().Truncate(time.Second)
	} else {
		options.EvaluatedAt = options.EvaluatedAt.UTC().Truncate(time.Second)
	}
	limits, err := options.Limits.normalized()
	if err != nil {
		return ExportOptions{}, err
	}
	options.Limits = limits
	return options, nil
}
