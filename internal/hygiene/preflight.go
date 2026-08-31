package hygiene

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Preflight component names. The order is frozen: storage health is reported
// before content findings, because a failing index invalidates the rest.
const (
	PreflightDoctor  = "doctor"
	PreflightLint    = "lint"
	PreflightOrphans = "orphans"
	PreflightStale   = "stale"
)

var preflightComponentOrder = []string{PreflightDoctor, PreflightLint, PreflightOrphans, PreflightStale}

// PreflightRequest is the union of every component's configuration, captured
// once. There is exactly one evaluation instant for the whole aggregate.
type PreflightRequest struct {
	Repository      string        `json:"repository"`
	EvaluatedAt     time.Time     `json:"evaluated_at"`
	Days            int           `json:"days,omitempty"`
	GitRoot         string        `json:"git_root,omitempty"`
	MaxCommits      int           `json:"max_commits,omitempty"`
	Relays          []string      `json:"relays,omitempty"`
	ProbeTimeout    time.Duration `json:"probe_timeout,omitempty"`
	AllowIncomplete bool          `json:"allow_incomplete,omitempty"`
}

// PreflightComponent is one aggregated report's outcome.
type PreflightComponent struct {
	Name        string       `json:"name"`
	Status      ReportStatus `json:"status"`
	Findings    int          `json:"findings"`
	Detail      string       `json:"detail,omitempty"`
	NotExecuted bool         `json:"not_executed,omitempty"`
}

// PreflightReport aggregates every hygiene check over one shared observation.
type PreflightReport struct {
	Status      ReportStatus         `json:"status"`
	Repository  string               `json:"repository"`
	EvaluatedAt time.Time            `json:"evaluated_at"`
	Evidence    ReportEvidence       `json:"evidence"`
	Components  []PreflightComponent `json:"components"`
	Doctor      *DoctorReport        `json:"doctor,omitempty"`
	Lint        *LintReport          `json:"lint,omitempty"`
	Orphans     *OrphanReport        `json:"orphans,omitempty"`
	Stale       *StaleReport         `json:"stale,omitempty"`
}

// Preflight aggregates doctor, lint, orphans, and stale over exactly one
// repository snapshot, one graph snapshot, one Git scan, and one set of
// external probes. It calls the internal evaluators directly rather than the
// public methods, so no component reopens the store.
//
// Preflight never mutates anything and never offers an automatic fix.
func (s Service) Preflight(ctx context.Context, request PreflightRequest) (PreflightReport, error) {
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		return PreflightReport{}, fmt.Errorf("repository is required")
	}
	days, evaluatedAt, cutoff, err := normalizeStaleRequest(StaleRequest{
		Repository: repository, EvaluatedAt: request.EvaluatedAt, Days: request.Days})
	if err != nil {
		return PreflightReport{}, err
	}
	report := PreflightReport{Repository: repository, EvaluatedAt: evaluatedAt, Components: []PreflightComponent{}}

	// One storage observation: schema, integrity, and the repository snapshot.
	session, err := s.beginDoctor(ctx, repository, evaluatedAt)
	if err != nil {
		return PreflightReport{}, err
	}
	// One graph load and one external probe set, inside Doctor.
	doctorReport := s.finishDoctor(ctx, DoctorRequest{
		Repository: repository, Relays: request.Relays, ProbeTimeout: request.ProbeTimeout,
		ObservedAt: evaluatedAt, AllowIncomplete: request.AllowIncomplete}, session)
	report.Doctor = &doctorReport
	report.Evidence = doctorReport.Evidence

	components := map[string]PreflightComponent{
		PreflightDoctor: {Name: PreflightDoctor, Status: doctorReport.Status,
			Findings: doctorReport.FailedChecks, Detail: preflightDoctorDetail(doctorReport)},
	}

	if session.snapshot == nil {
		// Without a proven snapshot the content checks were not executed at
		// all. Reporting them as passing would be a lie.
		for _, name := range []string{PreflightLint, PreflightOrphans, PreflightStale} {
			components[name] = PreflightComponent{Name: name, Status: ReportIncomplete, NotExecuted: true,
				Detail: "the repository snapshot could not be captured"}
		}
	} else {
		snapshot := *session.snapshot
		lintReport := evaluateLint(snapshot)
		lintReport.EvaluatedAt = &evaluatedAt
		report.Lint = &lintReport
		components[PreflightLint] = PreflightComponent{Name: PreflightLint, Status: lintReport.Status,
			Findings: len(lintReport.Findings), Detail: fmt.Sprintf("rule set %s", lintReport.RuleSetVersion)}

		staleReport := evaluateStale(snapshot, days, evaluatedAt, cutoff)
		report.Stale = &staleReport
		components[PreflightStale] = PreflightComponent{Name: PreflightStale, Status: staleReport.Status,
			Findings: len(staleReport.Findings), Detail: fmt.Sprintf("%d day cutoff", staleReport.Days)}

		orphanReport, err := s.preflightOrphans(ctx, snapshot, request, evaluatedAt)
		if err != nil {
			return PreflightReport{}, err
		}
		report.Orphans = orphanReport
		components[PreflightOrphans] = PreflightComponent{Name: PreflightOrphans, Status: orphanReport.Status,
			Findings: len(orphanReport.Findings), Detail: preflightOrphanDetail(*orphanReport)}
	}

	for _, name := range preflightComponentOrder {
		report.Components = append(report.Components, components[name])
	}
	report.Status = aggregatePreflightStatus(report.Components)
	return report, nil
}

// preflightOrphans performs the single Git observation shared by the aggregate.
func (s Service) preflightOrphans(ctx context.Context, snapshot repositorySnapshot,
	request PreflightRequest, observedAt time.Time) (*OrphanReport, error) {
	root := strings.TrimSpace(request.GitRoot)
	if root == "" {
		root = "."
	}
	if s.GitScanner == nil {
		report := OrphanReport{Status: ReportIncomplete, Repository: snapshot.Repository, GitRoot: root,
			ObservedAt: observedAt, Evidence: snapshot.Evidence, ScanReason: ScanGitUnavailable,
			ScanDetail: "no Git history scanner was configured",
			Findings:   []OrphanFinding{}, Diagnostics: []Diagnostic{}}
		return &report, nil
	}
	plan := planOrphanScan(snapshot)
	scan, err := s.GitScanner.Scan(ctx, GitScanRequest{Root: root, Identifiers: plan.identifiers,
		MaxCommits: request.MaxCommits, MaxOutputBytes: s.Limits.normalized().MaxGitOutputBytes})
	if err != nil {
		return nil, err
	}
	report := evaluateOrphans(snapshot, plan, scan, root, observedAt)
	return &report, nil
}

// aggregatePreflightStatus folds component outcomes. The precedence is frozen
// as error > incomplete > fail > warn > pass. Incomplete dominates failure
// because an unproven aggregate cannot authoritatively fail any more than it
// can authoritatively pass; an internal execution error outranks even that,
// because a run that broke did not produce evidence to qualify at all.
func aggregatePreflightStatus(components []PreflightComponent) ReportStatus {
	status := ReportPass
	for _, component := range components {
		switch component.Status {
		case ReportError:
			return ReportError
		case ReportIncomplete:
			status = ReportIncomplete
		case ReportFail:
			if status != ReportIncomplete {
				status = ReportFail
			}
		case ReportWarn:
			if status == ReportPass {
				status = ReportWarn
			}
		}
	}
	return status
}

func preflightDoctorDetail(report DoctorReport) string {
	return fmt.Sprintf("passed=%d warned=%d failed=%d skipped=%d",
		report.PassedChecks, report.WarningChecks, report.FailedChecks, report.SkippedChecks)
}

func preflightOrphanDetail(report OrphanReport) string {
	if report.ScanComplete {
		return fmt.Sprintf("%d commit(s) scanned", report.ScannedCommits)
	}
	return fmt.Sprintf("incomplete scan: %s", report.ScanReason)
}
