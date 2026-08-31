package hygiene

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// OrphanReferenceKind distinguishes a canonical identity match from an alias
// match. Canonical matches are always preferred.
type OrphanReferenceKind string

const (
	OrphanCanonicalIDReference OrphanReferenceKind = "canonical_id_reference"
	OrphanAliasReference       OrphanReferenceKind = "alias_reference"
)

// orphanQualifyingStatuses is the frozen candidate set. Blocked and deferred
// work is intentionally excluded: it is knowingly parked, not forgotten.
var orphanQualifyingStatuses = map[string]struct{}{
	"open":        {},
	"active":      {},
	"in_progress": {},
}

// OrphansRequest selects one repository and one Git working tree.
type OrphansRequest struct {
	Repository      string    `json:"repository"`
	GitRoot         string    `json:"git_root"`
	MaxCommits      int       `json:"max_commits,omitempty"`
	ObservedAt      time.Time `json:"observed_at"`
	AllowIncomplete bool      `json:"allow_incomplete,omitempty"`
}

// OrphanFinding is one still-open task referenced by reachable Git history.
type OrphanFinding struct {
	TaskID      string              `json:"task_id"`
	Status      string              `json:"status"`
	Kind        OrphanReferenceKind `json:"kind"`
	Identifier  string              `json:"identifier"`
	Commits     []string            `json:"commits"`
	Severity    Severity            `json:"severity"`
	Remediation RemediationCode     `json:"remediation"`
}

// OrphanReport is the complete deterministic orphan result. Git observation
// evidence is separate from the index proof because the two are observed at
// different instants and can never be presented as transaction-atomic.
type OrphanReport struct {
	Status         ReportStatus    `json:"status"`
	Repository     string          `json:"repository"`
	GitRoot        string          `json:"git_root"`
	ScanComplete   bool            `json:"scan_complete"`
	ScanReason     ScanReason      `json:"scan_reason,omitempty"`
	ScanDetail     string          `json:"scan_detail,omitempty"`
	Shallow        bool            `json:"shallow"`
	ScannedCommits int             `json:"scanned_commits"`
	ObservedAt     time.Time       `json:"observed_at"`
	CandidateTasks int             `json:"candidate_tasks"`
	Evidence       ReportEvidence  `json:"evidence"`
	Findings       []OrphanFinding `json:"findings"`
	Diagnostics    []Diagnostic    `json:"diagnostics"`
}

// identifierTarget maps one scannable identifier onto at most one task.
type identifierTarget struct {
	taskID    string
	kind      OrphanReferenceKind
	candidate bool
	ambiguous bool
}

// Orphans cross-references reachable Git history against still-open work.
func (s Service) Orphans(ctx context.Context, request OrphansRequest) (OrphanReport, error) {
	if s.GitScanner == nil {
		return OrphanReport{}, fmt.Errorf("git history scanner is required")
	}
	if request.ObservedAt.IsZero() {
		return OrphanReport{}, fmt.Errorf("orphan observation time is required")
	}
	snapshot, err := s.loadRepositorySnapshot(ctx, request.Repository)
	if err != nil {
		return OrphanReport{}, err
	}
	root := strings.TrimSpace(request.GitRoot)
	if root == "" {
		root = "."
	}
	plan := planOrphanScan(snapshot)
	scan, err := s.GitScanner.Scan(ctx, GitScanRequest{
		Root: root, Identifiers: plan.identifiers,
		MaxCommits: request.MaxCommits, MaxOutputBytes: s.Limits.normalized().MaxGitOutputBytes,
	})
	if err != nil {
		return OrphanReport{}, err
	}
	return evaluateOrphans(snapshot, plan, scan, root, request.ObservedAt.UTC()), nil
}

// orphanScanPlan is the identifier work list derived from one snapshot. It is
// computed before the scan so Preflight can share a single Git observation
// across components.
type orphanScanPlan struct {
	index       map[string]*identifierTarget
	identifiers []string
	candidates  int
	ambiguous   bool
	diagnostics []Diagnostic
}

// planOrphanScan resolves the identifier namespace and the scannable subset.
// Only identifiers that could produce a finding are scanned, but ambiguity is
// resolved against every recognized task so a candidate never inherits an
// identifier that a second task also claims.
func planOrphanScan(snapshot repositorySnapshot) orphanScanPlan {
	index, candidates := buildIdentifierIndex(snapshot.Tasks)
	plan := orphanScanPlan{index: index, candidates: candidates,
		identifiers: make([]string, 0, len(index)), diagnostics: []Diagnostic{}}
	for identifier, target := range index {
		if !target.candidate {
			continue
		}
		if target.ambiguous {
			plan.ambiguous = true
			plan.diagnostics = append(plan.diagnostics, Diagnostic{
				Code: "ambiguous_alias_reference", TaskID: target.taskID, Severity: SeverityWarning,
				Remediation: RemediationReviewCommittedOpenTask,
				Message:     fmt.Sprintf("alias %q is claimed by more than one task and resolves to none", identifier),
			})
			continue
		}
		plan.identifiers = append(plan.identifiers, identifier)
	}
	sort.Strings(plan.identifiers)
	return plan
}

// evaluateOrphans attributes one Git observation to an already-captured snapshot.
func evaluateOrphans(snapshot repositorySnapshot, plan orphanScanPlan, scan GitScanResult,
	root string, observedAt time.Time) OrphanReport {
	report := OrphanReport{
		Repository: snapshot.Repository, GitRoot: root, ObservedAt: observedAt,
		Evidence: snapshot.Evidence, Findings: []OrphanFinding{},
		Diagnostics:    append([]Diagnostic{}, plan.diagnostics...),
		CandidateTasks: plan.candidates,
	}
	index, ambiguous := plan.index, plan.ambiguous
	statuses := make(map[string]string, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		statuses[task.Key.TaskID] = task.State.Status
	}
	report.ScanComplete = scan.Complete && !ambiguous
	report.Shallow = scan.Shallow
	report.ScannedCommits = scan.ScannedCommits
	report.ScanReason, report.ScanDetail = scan.Reason, scan.Detail
	if scan.Complete && ambiguous {
		report.ScanReason = ScanAmbiguousIdentifier
		report.ScanDetail = "one or more candidate aliases are claimed by multiple tasks"
	}

	for identifier, commits := range scan.Matches {
		target, known := index[identifier]
		if !known || target.ambiguous || !target.candidate || len(commits) == 0 {
			continue
		}
		sorted := append([]string(nil), commits...)
		sort.Strings(sorted)
		report.Findings = append(report.Findings, OrphanFinding{
			TaskID: target.taskID, Status: statuses[target.taskID], Kind: target.kind,
			Identifier: identifier, Commits: sorted, Severity: SeverityError,
			Remediation: RemediationReviewCommittedOpenTask,
		})
	}

	sort.SliceStable(report.Findings, func(i, j int) bool {
		left, right := report.Findings[i], report.Findings[j]
		if left.TaskID != right.TaskID {
			return left.TaskID < right.TaskID
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		if left.Identifier != right.Identifier {
			return left.Identifier < right.Identifier
		}
		return strings.Join(left.Commits, ",") < strings.Join(right.Commits, ",")
	})
	sort.SliceStable(report.Diagnostics, func(i, j int) bool {
		if report.Diagnostics[i].Code != report.Diagnostics[j].Code {
			return report.Diagnostics[i].Code < report.Diagnostics[j].Code
		}
		return report.Diagnostics[i].TaskID < report.Diagnostics[j].TaskID
	})

	diagnosticErrors, diagnosticWarnings := countDiagnostics(report.Diagnostics)
	report.Status = statusForFindings(len(report.Findings)+diagnosticErrors, diagnosticWarnings)
	// Missing Git, a shallow clone, a truncated scan, ambiguity, or unproven
	// index evidence can never produce an empty clean report.
	if !report.ScanComplete || !snapshot.Evidence.Authoritative {
		report.Status = ReportIncomplete
	}
	return report
}

// buildIdentifierIndex maps canonical IDs, `task:` identifiers, and current
// aliases onto tasks. Canonical identity always wins over an alias mapping, and
// an identifier claimed by more than one task resolves to none.
//
// The namespace deliberately spans every task the repository still recognizes,
// including completed and canceled work. Only candidates can produce findings,
// but a terminal task must still reserve its own canonical identity: otherwise
// an open task carrying a closed task's ID as an alias would capture that
// closed task's commits and produce an authoritative false finding.
func buildIdentifierIndex(tasks []snapshotTask) (map[string]*identifierTarget, int) {
	index := make(map[string]*identifierTarget, len(tasks)*3)
	candidates := 0
	live := make([]snapshotTask, 0, len(tasks))
	for _, task := range tasks {
		if excludedFromHygiene(task.State) {
			continue
		}
		live = append(live, task)
	}
	isCandidate := func(task snapshotTask) bool {
		if terminalCategory(task.State.StatusCategory) {
			return false
		}
		_, qualifies := orphanQualifyingStatuses[normalizeStatus(task.State.Status)]
		return qualifies
	}
	for _, task := range live {
		candidate := isCandidate(task)
		if candidate {
			candidates++
		}
		for _, identifier := range []string{task.Key.TaskID, "task:" + task.Key.TaskID} {
			if identifier == "" || identifier == "task:" {
				continue
			}
			existing, seen := index[identifier]
			if seen && existing.kind == OrphanCanonicalIDReference && existing.taskID != task.Key.TaskID {
				existing.ambiguous = true
				existing.candidate = existing.candidate || candidate
				continue
			}
			index[identifier] = &identifierTarget{taskID: task.Key.TaskID, kind: OrphanCanonicalIDReference, candidate: candidate}
		}
	}
	for _, task := range live {
		candidate := isCandidate(task)
		for _, alias := range task.State.Aliases {
			alias = strings.TrimSpace(alias)
			if alias == "" {
				continue
			}
			existing, seen := index[alias]
			if !seen {
				index[alias] = &identifierTarget{taskID: task.Key.TaskID, kind: OrphanAliasReference, candidate: candidate}
				continue
			}
			if existing.kind == OrphanCanonicalIDReference {
				// A canonical identity is never displaced by an alias.
				continue
			}
			if existing.taskID != task.Key.TaskID {
				existing.ambiguous = true
				existing.candidate = existing.candidate || candidate
			}
		}
	}
	return index, candidates
}
