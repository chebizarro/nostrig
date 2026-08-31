package hygiene

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Grouping sentinels. Absent values get an explicit reserved key rather than an
// empty string, so "no assignee" is never confused with a missing grouping.
const (
	StatsUnsetKey      = "<unset>"
	StatsUnassignedKey = "unassigned"
	StatsNoPriorityKey = "none"
)

// Recent-activity bucket names. The buckets are mutually exclusive and ordered
// newest-first; every evaluated task lands in exactly one.
const (
	ActivityBucketFuture    = "future"
	ActivityBucketWithin24h = "within_24h"
	ActivityBucketWithin7d  = "within_7d"
	ActivityBucketWithin30d = "within_30d"
	ActivityBucketOlder     = "older"
	ActivityBucketUnknown   = "unknown"
)

// activityBucketOrder freezes report ordering independently of map iteration.
var activityBucketOrder = []string{
	ActivityBucketFuture, ActivityBucketWithin24h, ActivityBucketWithin7d,
	ActivityBucketWithin30d, ActivityBucketOlder, ActivityBucketUnknown,
}

// Count is one grouping bucket. Groupings are always emitted as sorted slices,
// never JSON maps, so consumers get stable ordering and stable diffs.
type Count struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// StatsRequest selects one repository summary.
type StatsRequest struct {
	Repository      string    `json:"repository"`
	EvaluatedAt     time.Time `json:"evaluated_at"`
	AllowIncomplete bool      `json:"allow_incomplete,omitempty"`
}

// StatsReport is the complete deterministic repository summary.
type StatsReport struct {
	Status           ReportStatus   `json:"status"`
	Repository       string         `json:"repository"`
	EvaluatedAt      time.Time      `json:"evaluated_at"`
	Evidence         ReportEvidence `json:"evidence"`
	SnapshotDrift    bool           `json:"snapshot_drift"`
	GraphToken       string         `json:"graph_snapshot_token,omitempty"`
	PolicyRevision   string         `json:"policy_revision,omitempty"`
	TotalTasks       int            `json:"total_tasks"`
	ByStatus         []Count        `json:"by_status"`
	ByStatusCategory []Count        `json:"by_status_category"`
	ByPriority       []Count        `json:"by_priority"`
	ByIssueType      []Count        `json:"by_issue_type"`
	ByAssignee       []Count        `json:"by_assignee"`
	RecentActivity   []Count        `json:"recent_activity"`
	ReadyCount       *int           `json:"ready_count,omitempty"`
	ExcludedCount    *int           `json:"excluded_count,omitempty"`
	Diagnostics      []Diagnostic   `json:"diagnostics"`
}

// Stats summarizes the repository and derives the ready count from the
// dependency engine. Readiness is never inferred from a status string: a task
// is ready only when the engine says so over the same proven graph.
func (s Service) Stats(ctx context.Context, request StatsRequest) (StatsReport, error) {
	if request.EvaluatedAt.IsZero() {
		return StatsReport{}, fmt.Errorf("stats evaluation time is required")
	}
	snapshot, err := s.loadRepositorySnapshot(ctx, request.Repository)
	if err != nil {
		return StatsReport{}, err
	}
	report := evaluateStats(snapshot, request.EvaluatedAt.UTC())
	if err := s.attachReadiness(ctx, snapshot, &report); err != nil {
		return StatsReport{}, err
	}
	finalizeStatsStatus(&report, snapshot)
	return report, nil
}

// evaluateStats derives every grouped count from one already-captured snapshot.
func evaluateStats(snapshot repositorySnapshot, evaluatedAt time.Time) StatsReport {
	report := StatsReport{
		Repository: snapshot.Repository, EvaluatedAt: evaluatedAt, Evidence: snapshot.Evidence,
		Diagnostics: []Diagnostic{},
	}
	status := map[string]int{}
	category := map[string]int{}
	priority := map[string]int{}
	issueType := map[string]int{}
	assignee := map[string]int{}
	activity := map[string]int{}
	now := evaluatedAt.Unix()

	for _, task := range snapshot.Tasks {
		if excludedFromHygiene(task.State) {
			continue
		}
		report.TotalTasks++
		status[orUnset(normalizeStatus(task.State.Status))]++
		category[orUnset(string(task.State.StatusCategory))]++
		if task.State.Priority == nil {
			priority[StatsNoPriorityKey]++
		} else {
			priority[strconv.FormatInt(int64(*task.State.Priority), 10)]++
		}
		issueType[orUnset(normalizeIssueType(task.State.IssueType))]++
		if task.State.Assignee == "" {
			assignee[StatsUnassignedKey]++
		} else {
			assignee[task.State.Assignee]++
		}
		activity[activityBucket(task.Activity, now)]++
	}

	report.ByStatus = sortedCounts(status)
	report.ByStatusCategory = sortedCounts(category)
	report.ByPriority = sortedPriorityCounts(priority)
	report.ByIssueType = sortedCounts(issueType)
	report.ByAssignee = sortedCounts(assignee)
	report.RecentActivity = orderedCounts(activity, activityBucketOrder)
	return report
}

// activityBucket assigns one task to exactly one mutually exclusive bucket. A
// timestamp exactly on a lower boundary belongs to the newer bucket, and the
// evaluation instant itself is inclusive.
func activityBucket(activity TaskActivity, now int64) string {
	if activity.Source == ActivityUnknown || activity.LastActivityAt == nil {
		return ActivityBucketUnknown
	}
	last := *activity.LastActivityAt
	switch {
	case last > now:
		return ActivityBucketFuture
	case last >= now-int64((24*time.Hour)/time.Second):
		return ActivityBucketWithin24h
	case last >= now-int64((7*24*time.Hour)/time.Second):
		return ActivityBucketWithin7d
	case last >= now-int64((30*24*time.Hour)/time.Second):
		return ActivityBucketWithin30d
	default:
		return ActivityBucketOlder
	}
}

// attachReadiness evaluates readiness over the same proven graph. A graph that
// disagrees with the index snapshot is reported as drift instead of being
// silently composed into the summary.
func (s Service) attachReadiness(ctx context.Context, snapshot repositorySnapshot, report *StatsReport) error {
	if s.GraphSource == nil || s.ReadinessEngine == nil {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeDependencyPolicyUnconfigured, Severity: SeverityWarning,
			Remediation: RemediationConfigureDependencyPolicy,
			Message:     "no dependency policy was configured; the ready count could not be derived",
		})
		return nil
	}
	graph, err := s.GraphSource.Load(ctx, snapshot.Repository)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeDependencyPolicyUnresolved, Severity: SeverityError,
			Remediation: RemediationConfigureDependencyPolicy, Message: err.Error(),
		})
		return nil
	}
	report.GraphToken, report.PolicyRevision = graph.SnapshotToken, graph.PolicyRevision
	if drift := graphDrift(snapshot, graph); drift != "" {
		report.SnapshotDrift = true
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeSnapshotDrift, Severity: SeverityError, Remediation: RemediationRetryReport, Message: drift,
		})
		return nil
	}
	// Task identity can match while the graph's own coverage is unproven, so
	// completeness is checked separately from drift. A provisional graph must
	// never yield a ready count that reads as authoritative.
	if graph.Completeness != indexstore.CompletenessComplete {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeCoverageIncomplete, Severity: SeverityError, Remediation: RemediationResolveCoverageGap,
			Message: fmt.Sprintf("dependency graph completeness is %s (%s); the ready count was not derived",
				graph.Completeness, graph.CompletenessReason),
		})
		return nil
	}
	// Only the tasks this report counted are classified, so the ready count can
	// never describe a different population than the groupings above.
	selected := make([]string, 0, report.TotalTasks)
	for _, task := range snapshot.Tasks {
		if excludedFromHygiene(task.State) {
			continue
		}
		selected = append(selected, task.Key.TaskID)
	}
	sort.Strings(selected)
	if len(selected) == 0 {
		// An empty selection means "no counted tasks", never "every task": the
		// readiness API treats an empty ID list as select-all.
		zero := 0
		report.ReadyCount, report.ExcludedCount = &zero, new(int)
		return nil
	}
	result, err := s.ReadinessEngine.EvaluateSnapshot(ctx, graph, dependency.ReadinessRequest{
		Repository: snapshot.Repository, At: report.EvaluatedAt, TaskIDs: selected})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeDependencyPolicyUnresolved, Severity: SeverityError,
			Remediation: RemediationConfigureDependencyPolicy, Message: err.Error(),
		})
		return nil
	}
	if result.SnapshotToken != graph.SnapshotToken || result.PolicyRevision != graph.PolicyRevision {
		report.SnapshotDrift = true
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeSnapshotDrift, Severity: SeverityError, Remediation: RemediationRetryReport,
			Message: "readiness result proof coordinates disagree with the evaluated graph",
		})
		return nil
	}
	if result.Completeness != indexstore.CompletenessComplete {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeCoverageIncomplete, Severity: SeverityError, Remediation: RemediationResolveCoverageGap,
			Message: fmt.Sprintf("readiness completeness is %s; the ready count was not derived", result.Completeness),
		})
		return nil
	}
	ready, excluded := len(result.Ready), len(result.Excluded)
	if ready+excluded != len(selected) {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Code: CodeSnapshotDrift, Severity: SeverityError, Remediation: RemediationRetryReport,
			Message: fmt.Sprintf("readiness classified %d of %d counted tasks", ready+excluded, len(selected)),
		})
		return nil
	}
	report.ReadyCount, report.ExcludedCount = &ready, &excluded
	return nil
}

func finalizeStatsStatus(report *StatsReport, snapshot repositorySnapshot) {
	sort.SliceStable(report.Diagnostics, func(i, j int) bool {
		if report.Diagnostics[i].Code != report.Diagnostics[j].Code {
			return report.Diagnostics[i].Code < report.Diagnostics[j].Code
		}
		return report.Diagnostics[i].TaskID < report.Diagnostics[j].TaskID
	})
	errorCount, warningCount := countDiagnostics(report.Diagnostics)
	report.Status = statusForFindings(errorCount, warningCount)
	if report.SnapshotDrift || !snapshot.Evidence.Authoritative || report.ReadyCount == nil {
		// A summary without a proven ready count, or derived from unproven
		// evidence, must never present itself as a complete picture.
		report.Status = ReportIncomplete
	}
}

func orUnset(value string) string {
	if value == "" {
		return StatsUnsetKey
	}
	return value
}

func sortedCounts(values map[string]int) []Count {
	counts := make([]Count, 0, len(values))
	for key, count := range values {
		counts = append(counts, Count{Key: key, Count: count})
	}
	sort.Slice(counts, func(i, j int) bool { return counts[i].Key < counts[j].Key })
	return counts
}

// sortedPriorityCounts orders numeric priorities numerically so P10 follows P9
// rather than P1, and keeps the `none` sentinel last.
func sortedPriorityCounts(values map[string]int) []Count {
	counts := sortedCounts(values)
	sort.SliceStable(counts, func(i, j int) bool {
		left, leftErr := strconv.ParseInt(counts[i].Key, 10, 64)
		right, rightErr := strconv.ParseInt(counts[j].Key, 10, 64)
		switch {
		case leftErr == nil && rightErr == nil:
			return left < right
		case leftErr == nil:
			return true
		case rightErr == nil:
			return false
		default:
			return counts[i].Key < counts[j].Key
		}
	})
	return counts
}

// orderedCounts emits every declared bucket, including empty ones, so a
// consumer never has to guess whether a missing bucket means zero.
func orderedCounts(values map[string]int, order []string) []Count {
	counts := make([]Count, 0, len(order))
	for _, key := range order {
		counts = append(counts, Count{Key: key, Count: values[key]})
	}
	return counts
}
