// Package hygiene is the read-only application service behind the native
// Manifest hygiene reports. It composes landed index, history, dependency, and
// operational services; it owns no durable storage, publishes no events, and
// never mutates task state.
package hygiene

import (
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ReportStatus is the closed, single-valued outcome vocabulary shared by every
// hygiene report. Incomplete evidence always dominates: a report derived from
// unproven evidence can never claim pass.
type ReportStatus string

const (
	ReportPass       ReportStatus = "pass"
	ReportWarn       ReportStatus = "warn"
	ReportFail       ReportStatus = "fail"
	ReportIncomplete ReportStatus = "incomplete"
	ReportError      ReportStatus = "error"
)

// Severity is the closed per-finding severity vocabulary.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityError    Severity = "error"
	SeverityCritical Severity = "critical"
)

// DiagnosticStatus is the closed per-check vocabulary used by doctor-style
// diagnostics. It is declared with the rest of the shared contract so later
// reports extend it additively rather than redefining it.
type DiagnosticStatus string

const (
	DiagnosticPass DiagnosticStatus = "pass"
	DiagnosticWarn DiagnosticStatus = "warn"
	DiagnosticFail DiagnosticStatus = "fail"
	DiagnosticErr  DiagnosticStatus = "error"
	DiagnosticSkip DiagnosticStatus = "skip"
)

// RemediationCode is the closed, stable operator-action vocabulary. Codes are
// additive-extensible; existing codes never change meaning.
type RemediationCode string

const (
	RemediationMigrateIndex                RemediationCode = "migrate_index"
	RemediationUpgradeBinary               RemediationCode = "upgrade_binary"
	RemediationRebuildIndex                RemediationCode = "rebuild_index"
	RemediationRestoreFromEvents           RemediationCode = "restore_from_events"
	RemediationResolveCoverageGap          RemediationCode = "resolve_coverage_gap"
	RemediationRetryAuthorization          RemediationCode = "retry_authorization"
	RemediationRestoreMissingParents       RemediationCode = "restore_missing_parents"
	RemediationConfigureDependencyPolicy   RemediationCode = "configure_dependency_policy"
	RemediationRepairDependencyGraph       RemediationCode = "repair_dependency_graph"
	RemediationConfigureRelays             RemediationCode = "configure_relays"
	RemediationRetryRelayProbe             RemediationCode = "retry_relay_probe"
	RemediationInspectTaskClock            RemediationCode = "inspect_task_clock"
	RemediationReviewStaleTask             RemediationCode = "review_stale_task"
	RemediationCompleteDescriptionTemplate RemediationCode = "complete_description_template"
	RemediationReviewCommittedOpenTask     RemediationCode = "review_committed_open_task"
	RemediationFetchCompleteGitHistory     RemediationCode = "fetch_complete_git_history"
	RemediationRetryReport                 RemediationCode = "retry_report"
)

// ReportEvidence is the common proof block carried by every hygiene report. It
// describes exactly one index transaction: the active generation, its coverage
// and completeness facts, and a canonical digest over the observed projection
// identities. External probes must publish their own observation timestamps
// rather than being folded into this token.
type ReportEvidence struct {
	Repository            string                   `json:"repository"`
	GenerationID          string                   `json:"generation_id"`
	IndexProofToken       string                   `json:"index_proof_token"`
	GraphSnapshotToken    string                   `json:"graph_snapshot_token,omitempty"`
	PolicyRevision        string                   `json:"policy_revision,omitempty"`
	CoverageState         indexstore.Completeness  `json:"coverage_state"`
	CoverageReason        indexstore.ReasonCode    `json:"coverage_reason,omitempty"`
	CoverageRecords       []indexstore.Coverage    `json:"coverage_records"`
	OpenGaps              []indexstore.CoverageGap `json:"open_gaps"`
	Completeness          indexstore.Completeness  `json:"completeness"`
	MissingSeedProvenance bool                     `json:"missing_seed_provenance"`
	PendingCount          int                      `json:"pending_count"`
	TaskCount             int                      `json:"task_count"`
	Authoritative         bool                     `json:"authoritative"`
}

// Diagnostic is one structured, non-finding observation attached to a report.
// Diagnostics never silently upgrade a report to pass.
type Diagnostic struct {
	Code        string          `json:"code"`
	TaskID      string          `json:"task_id,omitempty"`
	Severity    Severity        `json:"severity"`
	Remediation RemediationCode `json:"remediation,omitempty"`
	Message     string          `json:"message"`
}

// statusForFindings folds finding severities into a report status. Incomplete
// evidence is applied by the caller and always wins.
func statusForFindings(errorCount, warningCount int) ReportStatus {
	switch {
	case errorCount > 0:
		return ReportFail
	case warningCount > 0:
		return ReportWarn
	default:
		return ReportPass
	}
}

// countDiagnostics splits diagnostics into failing and warning populations.
func countDiagnostics(diagnostics []Diagnostic) (errorCount, warningCount int) {
	for _, diagnostic := range diagnostics {
		switch diagnostic.Severity {
		case SeverityError, SeverityCritical:
			errorCount++
		case SeverityWarning:
			warningCount++
		}
	}
	return errorCount, warningCount
}
