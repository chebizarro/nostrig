package hygiene

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	// DefaultStaleDays is the frozen default cutoff: 30 exact 24-hour days.
	DefaultStaleDays = 30
	// MaxStaleDays bounds the cutoff at roughly one century of exact days.
	MaxStaleDays = 36_500
	// staleDay is an exact 24-hour day. Staleness never depends on calendars,
	// locales, or leap seconds.
	staleDay = 24 * time.Hour
)

// StaleReason is the closed vocabulary explaining why a task is stale.
type StaleReason string

const (
	// StaleOlderThanCutoff means the derived last activity is at or before the
	// evaluation-time cutoff. The comparison is inclusive.
	StaleOlderThanCutoff StaleReason = "older_than_cutoff"
	// StaleActivityUnknown means no canonical timestamp exists at all. Unknown
	// activity is reported as stale under a distinct reason so operators can
	// tell missing evidence from genuine idleness.
	StaleActivityUnknown StaleReason = "activity_unknown"
)

// staleQualifyingStatuses is the exact frozen qualifying set. Normalization
// maps `in-progress` onto `in_progress` before the lookup.
var staleQualifyingStatuses = map[string]struct{}{
	"open":        {},
	"active":      {},
	"in_progress": {},
	"blocked":     {},
	"deferred":    {},
}

// StaleRequest selects one deterministic staleness evaluation. EvaluatedAt is
// mandatory: the caller captures exactly one UTC evaluation instant so every
// finding in one report shares one cutoff.
type StaleRequest struct {
	Repository      string    `json:"repository"`
	EvaluatedAt     time.Time `json:"evaluated_at"`
	Days            int       `json:"days,omitempty"`
	AllowIncomplete bool      `json:"allow_incomplete,omitempty"`
}

// StaleFinding is one stale task. Findings are sorted by task ID.
type StaleFinding struct {
	TaskID         string                  `json:"task_id"`
	Status         string                  `json:"status"`
	StatusCategory protocol.StatusCategory `json:"status_category,omitempty"`
	IssueType      string                  `json:"issue_type,omitempty"`
	Assignee       string                  `json:"assignee,omitempty"`
	Reason         StaleReason             `json:"reason"`
	Severity       Severity                `json:"severity"`
	Remediation    RemediationCode         `json:"remediation"`
	LastActivityAt *int64                  `json:"last_activity_at,omitempty"`
	ActivitySource ActivitySource          `json:"activity_source"`
	IdleSeconds    *int64                  `json:"idle_seconds,omitempty"`
}

// StaleReport is the complete deterministic staleness result.
type StaleReport struct {
	Status         ReportStatus   `json:"status"`
	Repository     string         `json:"repository"`
	EvaluatedAt    time.Time      `json:"evaluated_at"`
	Days           int            `json:"days"`
	CutoffAt       int64          `json:"cutoff_at"`
	EvaluatedTasks int            `json:"evaluated_tasks"`
	Evidence       ReportEvidence `json:"evidence"`
	Findings       []StaleFinding `json:"findings"`
	Diagnostics    []Diagnostic   `json:"diagnostics"`
}

// normalizeStaleRequest validates the request and resolves the single cutoff
// every finding in one report is measured against.
func normalizeStaleRequest(request StaleRequest) (days int, evaluatedAt time.Time, cutoff int64, err error) {
	days = request.Days
	if days == 0 {
		days = DefaultStaleDays
	}
	if days < 1 || days > MaxStaleDays {
		return 0, time.Time{}, 0, fmt.Errorf("stale days must be between 1 and %d", MaxStaleDays)
	}
	if request.EvaluatedAt.IsZero() {
		return 0, time.Time{}, 0, fmt.Errorf("stale evaluation time is required")
	}
	evaluatedAt = request.EvaluatedAt.UTC()
	return days, evaluatedAt, evaluatedAt.Add(-time.Duration(days) * staleDay).Unix(), nil
}

// Stale evaluates repository staleness against one explicit evaluation-time
// cutoff. It reads exactly one index transaction and never mutates state.
func (s Service) Stale(ctx context.Context, request StaleRequest) (StaleReport, error) {
	days, evaluatedAt, cutoff, err := normalizeStaleRequest(request)
	if err != nil {
		return StaleReport{}, err
	}
	snapshot, err := s.loadRepositorySnapshot(ctx, request.Repository)
	if err != nil {
		return StaleReport{}, err
	}
	return evaluateStale(snapshot, days, evaluatedAt, cutoff), nil
}

// evaluateStale applies every staleness rule to an already-captured snapshot.
// Preflight reuses it so one repository transaction serves every component.
func evaluateStale(snapshot repositorySnapshot, days int, evaluatedAt time.Time, cutoff int64) StaleReport {
	report := StaleReport{
		Repository: snapshot.Repository, EvaluatedAt: evaluatedAt, Days: days, CutoffAt: cutoff,
		Evidence: snapshot.Evidence, Findings: []StaleFinding{}, Diagnostics: []Diagnostic{},
	}
	now := evaluatedAt.Unix()
	for _, task := range snapshot.Tasks {
		if excludedFromHygiene(task.State) || terminalCategory(task.State.StatusCategory) {
			continue
		}
		if _, qualifies := staleQualifyingStatuses[normalizeStatus(task.State.Status)]; !qualifies {
			continue
		}
		report.EvaluatedTasks++
		if task.Activity.Source == ActivityUnknown {
			report.Findings = append(report.Findings, staleFinding(task, StaleActivityUnknown, RemediationInspectTaskClock, nil))
			continue
		}
		last := *task.Activity.LastActivityAt
		if last > now {
			// A future timestamp is valid but unusable as idleness evidence, so
			// it is surfaced as a warning instead of being counted as fresh proof.
			report.Diagnostics = append(report.Diagnostics, Diagnostic{
				Code: "activity_in_future", TaskID: task.Key.TaskID, Severity: SeverityWarning,
				Remediation: RemediationInspectTaskClock,
				Message:     fmt.Sprintf("last activity %d is after the evaluation time %d", last, now),
			})
			continue
		}
		if last <= cutoff {
			idle := now - last
			report.Findings = append(report.Findings, staleFinding(task, StaleOlderThanCutoff, RemediationReviewStaleTask, &idle))
		}
	}

	sort.SliceStable(report.Findings, func(i, j int) bool { return report.Findings[i].TaskID < report.Findings[j].TaskID })
	sort.SliceStable(report.Diagnostics, func(i, j int) bool {
		if report.Diagnostics[i].Code != report.Diagnostics[j].Code {
			return report.Diagnostics[i].Code < report.Diagnostics[j].Code
		}
		return report.Diagnostics[i].TaskID < report.Diagnostics[j].TaskID
	})

	diagnosticErrors, diagnosticWarnings := countDiagnostics(report.Diagnostics)
	report.Status = statusForFindings(len(report.Findings)+diagnosticErrors, diagnosticWarnings)
	if !snapshot.Evidence.Authoritative {
		// Unproven evidence can never claim pass or clean, and it dominates a
		// finding-derived failure because the finding set itself is unproven.
		report.Status = ReportIncomplete
	}
	return report
}

func staleFinding(task snapshotTask, reason StaleReason, remediation RemediationCode, idleSeconds *int64) StaleFinding {
	return StaleFinding{
		TaskID: task.Key.TaskID, Status: task.State.Status, StatusCategory: task.State.StatusCategory,
		IssueType: task.State.IssueType, Assignee: task.State.Assignee,
		Reason: reason, Severity: SeverityError, Remediation: remediation,
		LastActivityAt: cloneInt64(task.Activity.LastActivityAt), ActivitySource: task.Activity.Source,
		IdleSeconds: cloneInt64(idleSeconds),
	}
}
