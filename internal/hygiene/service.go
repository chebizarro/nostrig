package hygiene

import (
	"context"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultMaxTasks bounds one repository-wide hygiene scan. Exceeding it is
// reported as indexstore.ErrHygieneScanLimit rather than silently truncated,
// because a truncated hygiene report would read as "clean".
const DefaultMaxTasks = 100_000

// Limits bounds every repository-wide hygiene scan. Zero values take the
// documented defaults.
type Limits struct {
	MaxTasks          int           `json:"max_tasks,omitempty"`
	MaxCommits        int           `json:"max_commits,omitempty"`
	MaxGitOutputBytes int64         `json:"max_git_output_bytes,omitempty"`
	RelayConcurrency  int           `json:"relay_concurrency,omitempty"`
	ProbeTimeout      time.Duration `json:"probe_timeout,omitempty"`
}

func (l Limits) normalized() Limits {
	if l.MaxTasks <= 0 {
		l.MaxTasks = DefaultMaxTasks
	}
	if l.MaxCommits <= 0 {
		l.MaxCommits = DefaultMaxCommits
	}
	if l.MaxGitOutputBytes <= 0 {
		l.MaxGitOutputBytes = DefaultMaxGitOutputBytes
	}
	if l.RelayConcurrency <= 0 {
		l.RelayConcurrency = DefaultRelayConcurrency
	}
	if l.ProbeTimeout <= 0 {
		l.ProbeTimeout = DefaultProbeTimeout
	}
	return l
}

// SchemaState is the closed diagnostic classification of an index database's
// migration state. It mirrors the storage backend's vocabulary without
// importing a concrete store: hygiene stays backend-neutral.
type SchemaState string

const (
	SchemaStateCurrent           SchemaState = "current"
	SchemaStateMigrationRequired SchemaState = "migration_required"
	SchemaStateTooNew            SchemaState = "too_new"
	SchemaStateChecksumMismatch  SchemaState = "checksum_mismatch"
	SchemaStateCorrupt           SchemaState = "corrupt"
)

// SchemaInspection is a read-only migration-state observation.
type SchemaInspection struct {
	State            SchemaState `json:"state"`
	FoundVersion     int         `json:"found_version"`
	SupportedVersion int         `json:"supported_version"`
	DriftedVersions  []int       `json:"drifted_versions,omitempty"`
	Detail           string      `json:"detail,omitempty"`
}

// RepositoryPolicyEvidence is the immutable coordination-policy observation.
type RepositoryPolicyEvidence struct {
	EventID          string `json:"event_id"`
	PolicyCoordinate string `json:"policy_coordinate"`
	RepositoryOwner  string `json:"repository_owner"`
}

// RelayProbeRequest is one bounded connectivity observation.
type RelayProbeRequest struct {
	Repository  string        `json:"repository"`
	Relays      []string      `json:"relays"`
	Timeout     time.Duration `json:"timeout"`
	Concurrency int           `json:"concurrency"`
}

// RelayProbeResult is one relay's connectivity outcome.
type RelayProbeResult struct {
	Relay     string `json:"relay"`
	Connected bool   `json:"connected"`
	Events    int    `json:"events"`
	Detail    string `json:"detail,omitempty"`
}

// The narrow adapter seams Doctor composes. Every one of them is optional:
// a nil adapter produces an explicit `skip` diagnostic rather than a silent
// pass, so an unconfigured probe can never be mistaken for a healthy one.
type (
	// SchemaInspector reads migration state without applying migrations.
	SchemaInspector interface {
		InspectSchema(context.Context) (SchemaInspection, error)
	}
	// PhysicalIntegrityChecker runs the storage engine's own structural checks.
	PhysicalIntegrityChecker interface {
		CheckPhysicalIntegrity(context.Context) error
	}
	// IntegrityChecker runs logical projection and digest verification.
	IntegrityChecker interface {
		CheckIntegrity(context.Context) error
	}
	// GraphSource loads one generation-consistent dependency graph.
	GraphSource interface {
		Load(context.Context, string) (dependency.GraphSnapshot, error)
	}
	// DependencyValidator owns all graph shape and cycle semantics. Doctor
	// composes it and never reimplements cycle detection. The snapshot-scoped
	// entry point is deliberate: findings must describe the same graph the
	// drift check already proved, not a second load of it.
	DependencyValidator interface {
		CheckHygieneSnapshot(context.Context, dependency.GraphSnapshot) (dependency.HygieneReport, error)
	}
	// ReadinessEngine owns readiness semantics. Stats derives its ready count
	// from an already-loaded graph and never infers readiness from a status.
	ReadinessEngine interface {
		EvaluateSnapshot(context.Context, dependency.GraphSnapshot, dependency.ReadinessRequest) (dependency.ReadinessResult, error)
	}
	// RepositoryPolicyProbe resolves the current coordination policy.
	RepositoryPolicyProbe interface {
		ResolveCurrent(context.Context, string) (RepositoryPolicyEvidence, error)
	}
	// RelayConnectivityProbe performs bounded per-relay reachability queries.
	RelayConnectivityProbe interface {
		Probe(context.Context, RelayProbeRequest) ([]RelayProbeResult, error)
	}
)

// Service owns injected dependencies and no mutable state. Every method is
// read-only, synchronous from the caller's perspective, and reports
// report-level failures inside the result rather than as errors. Unexpected
// decoding, integrity, or I/O failures are returned as errors.
type Service struct {
	Store                    indexstore.Store
	GitScanner               GitHistoryScanner
	SchemaInspector          SchemaInspector
	PhysicalIntegrityChecker PhysicalIntegrityChecker
	IntegrityChecker         IntegrityChecker
	GraphSource              GraphSource
	DependencyValidator      DependencyValidator
	ReadinessEngine          ReadinessEngine
	RepositoryPolicyProbe    RepositoryPolicyProbe
	RelayProbe               RelayConnectivityProbe
	Limits                   Limits
}

// normalizeStatus applies the frozen status normalization used by every
// hygiene rule: trimmed, lowercased, and with hyphens mapped to underscores.
func normalizeStatus(status string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(status)), "-", "_")
}

// normalizeIssueType applies the same normalization to declared issue types so
// `In-Progress`, `in_progress`, and `in progress` cannot select different rules.
func normalizeIssueType(issueType string) string { return normalizeStatus(issueType) }

// excludedFromHygiene reports tasks that no hygiene rule may evaluate at all:
// soft-deleted, archived, and purged projections are administrative state, not
// outstanding work.
func excludedFromHygiene(state protocol.TaskStateV3) bool {
	return state.DeletedAt != nil || state.ArchivedAt != nil || normalizeStatus(state.Status) == "purged"
}

// terminalCategory reports lifecycle categories that end work.
func terminalCategory(category protocol.StatusCategory) bool {
	return category == protocol.StatusCompleted || category == protocol.StatusCanceled
}
