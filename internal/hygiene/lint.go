package hygiene

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// LintRuleSetVersion names the frozen description rule set. Any change to the
// required-section table requires a new version string so historical lint
// results remain interpretable.
const LintRuleSetVersion = "manifest-description-lint-v1"

// Lint finding codes. The vocabulary is closed and stable.
const (
	// LintMissingDescription is emitted once for a known issue type whose
	// description is absent or whitespace-only. It deliberately replaces the
	// per-section findings it would otherwise imply.
	LintMissingDescription = "missing_description"
	// LintMissingSection is emitted per required level-2 section with no
	// matching heading.
	LintMissingSection = "missing_section"
	// LintEmptySection is emitted per required heading that carries no
	// non-whitespace content before the next level-1 or level-2 heading.
	LintEmptySection = "empty_section"
	// LintUnknownIssueType is a warning: unknown, empty, and custom issue types
	// never receive an implicit template.
	LintUnknownIssueType = "unknown_issue_type"
)

// lintRules is the frozen minimal, type-specific rule table. Keys are
// normalized issue types; values are required level-2 section headings in
// canonical display order.
var lintRules = map[string][]string{
	"bug":       {"Reproduction", "Expected Behavior"},
	"feature":   {"Problem", "Acceptance Criteria"},
	"story":     {"Problem", "Acceptance Criteria"},
	"task":      {"Acceptance Criteria"},
	"chore":     {"Acceptance Criteria"},
	"epic":      {"Outcome", "Scope"},
	"milestone": {"Outcome", "Scope"},
	"decision":  {"Context", "Decision"},
	"spike":     {"Question", "Exit Criteria"},
}

// LintRequest selects one deterministic description lint pass.
type LintRequest struct {
	Repository string `json:"repository"`
	// EvaluatedAt is recorded for provenance only. Description rules are
	// time-independent, but every hygiene command accepts one evaluation
	// instant so an aggregate run can stamp all of its components identically.
	EvaluatedAt     time.Time `json:"evaluated_at"`
	AllowIncomplete bool      `json:"allow_incomplete,omitempty"`
}

// LintFinding is one description-template violation.
type LintFinding struct {
	TaskID      string          `json:"task_id"`
	IssueType   string          `json:"issue_type,omitempty"`
	Code        string          `json:"code"`
	Section     string          `json:"section,omitempty"`
	Severity    Severity        `json:"severity"`
	Remediation RemediationCode `json:"remediation"`
	Message     string          `json:"message"`
}

// LintReport is the complete deterministic lint result.
type LintReport struct {
	Status         ReportStatus   `json:"status"`
	Repository     string         `json:"repository"`
	EvaluatedAt    *time.Time     `json:"evaluated_at,omitempty"`
	RuleSetVersion string         `json:"rule_set_version"`
	EvaluatedTasks int            `json:"evaluated_tasks"`
	Evidence       ReportEvidence `json:"evidence"`
	Findings       []LintFinding  `json:"findings"`
	Diagnostics    []Diagnostic   `json:"diagnostics"`
}

// Lint applies the frozen issue-type description template rules to every
// non-deleted, non-archived, non-purged task, including closed tasks: a closed
// task with an unusable description is still unusable as a historical record.
func (s Service) Lint(ctx context.Context, request LintRequest) (LintReport, error) {
	snapshot, err := s.loadRepositorySnapshot(ctx, request.Repository)
	if err != nil {
		return LintReport{}, err
	}
	report := evaluateLint(snapshot)
	if !request.EvaluatedAt.IsZero() {
		evaluatedAt := request.EvaluatedAt.UTC()
		report.EvaluatedAt = &evaluatedAt
	}
	return report, nil
}

// evaluateLint applies the frozen rule set to an already-captured snapshot.
func evaluateLint(snapshot repositorySnapshot) LintReport {
	report := LintReport{
		Repository: snapshot.Repository, RuleSetVersion: LintRuleSetVersion, Evidence: snapshot.Evidence,
		Findings: []LintFinding{}, Diagnostics: []Diagnostic{},
	}
	for _, task := range snapshot.Tasks {
		if excludedFromHygiene(task.State) {
			continue
		}
		report.EvaluatedTasks++
		issueType := normalizeIssueType(task.State.IssueType)
		required, known := lintRules[issueType]
		if !known {
			report.Findings = append(report.Findings, LintFinding{
				TaskID: task.Key.TaskID, IssueType: task.State.IssueType, Code: LintUnknownIssueType,
				Severity: SeverityWarning, Remediation: RemediationCompleteDescriptionTemplate,
				Message: fmt.Sprintf("issue type %q has no description template in %s", task.State.IssueType, LintRuleSetVersion),
			})
			continue
		}
		if strings.TrimSpace(task.State.Description) == "" {
			report.Findings = append(report.Findings, LintFinding{
				TaskID: task.Key.TaskID, IssueType: task.State.IssueType, Code: LintMissingDescription,
				Severity: SeverityError, Remediation: RemediationCompleteDescriptionTemplate,
				Message: fmt.Sprintf("%s tasks require a description with sections %s", issueType, strings.Join(required, ", ")),
			})
			continue
		}
		sections := scanMarkdownSections(task.State.Description)
		for _, section := range required {
			populated, present := sections[foldHeading(section)]
			switch {
			case !present:
				report.Findings = append(report.Findings, LintFinding{
					TaskID: task.Key.TaskID, IssueType: task.State.IssueType, Code: LintMissingSection, Section: section,
					Severity: SeverityError, Remediation: RemediationCompleteDescriptionTemplate,
					Message: fmt.Sprintf("required section %q is absent", section),
				})
			case !populated:
				report.Findings = append(report.Findings, LintFinding{
					TaskID: task.Key.TaskID, IssueType: task.State.IssueType, Code: LintEmptySection, Section: section,
					Severity: SeverityError, Remediation: RemediationCompleteDescriptionTemplate,
					Message: fmt.Sprintf("required section %q has no content", section),
				})
			}
		}
	}

	sort.SliceStable(report.Findings, func(i, j int) bool {
		left, right := report.Findings[i], report.Findings[j]
		if left.TaskID != right.TaskID {
			return left.TaskID < right.TaskID
		}
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		return foldHeading(left.Section) < foldHeading(right.Section)
	})

	errorCount, warningCount := 0, 0
	for _, finding := range report.Findings {
		switch finding.Severity {
		case SeverityError, SeverityCritical:
			errorCount++
		case SeverityWarning:
			warningCount++
		}
	}
	diagnosticErrors, diagnosticWarnings := countDiagnostics(report.Diagnostics)
	report.Status = statusForFindings(errorCount+diagnosticErrors, warningCount+diagnosticWarnings)
	if !snapshot.Evidence.Authoritative {
		report.Status = ReportIncomplete
	}
	return report
}

// scanMarkdownSections returns every level-2 ATX heading in the description
// mapped to whether it carries non-whitespace content before the next level-1
// or level-2 heading. Headings inside fenced code blocks are literal text and
// never satisfy a required section.
func scanMarkdownSections(description string) map[string]bool {
	sections := make(map[string]bool)
	var fenceChar byte
	fenceLength := 0
	current := ""
	for _, line := range strings.Split(description, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if fenceLength != 0 {
			if closes, _ := fenceMarker(trimmed); closes == fenceChar && fenceRunLength(trimmed) >= fenceLength && fenceIsBare(trimmed) {
				fenceLength, fenceChar = 0, 0
			} else if current != "" && strings.TrimSpace(trimmed) != "" {
				sections[current] = true
			}
			continue
		}
		if marker, length := fenceMarker(trimmed); length >= 3 {
			fenceChar, fenceLength = marker, length
			continue
		}
		level, heading, isHeading := atxHeading(trimmed)
		if isHeading && level <= 2 {
			current = ""
			if level == 2 {
				folded := foldHeading(heading)
				if _, seen := sections[folded]; !seen {
					sections[folded] = false
				}
				current = folded
			}
			continue
		}
		if isHeading {
			// Deeper headings are ordinary content inside the current section.
			if current != "" && strings.TrimSpace(trimmed) != "" {
				sections[current] = true
			}
			continue
		}
		if current != "" && strings.TrimSpace(trimmed) != "" {
			sections[current] = true
		}
	}
	return sections
}

// atxHeading recognizes CommonMark ATX headings: at most three leading spaces,
// one to six `#` characters, and either end of line or whitespace.
func atxHeading(line string) (int, string, bool) {
	body := strings.TrimLeft(line, " ")
	if len(line)-len(body) > 3 {
		return 0, "", false
	}
	level := 0
	for level < len(body) && body[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, "", false
	}
	rest := body[level:]
	if rest != "" && !strings.ContainsAny(rest[:1], " \t") {
		return 0, "", false
	}
	return level, strings.TrimSpace(rest), true
}

// fenceMarker returns the fence character and run length of a fenced code block
// delimiter, or a zero length when the line is not a fence. A backtick fence
// whose info string contains a backtick is not a valid opener in CommonMark, so
// it must not be allowed to swallow the headings that follow it.
func fenceMarker(line string) (byte, int) {
	body := strings.TrimLeft(line, " ")
	if len(line)-len(body) > 3 || body == "" {
		return 0, 0
	}
	marker := body[0]
	if marker != '`' && marker != '~' {
		return 0, 0
	}
	length := fenceRunLength(line)
	if length < 3 {
		return 0, 0
	}
	if marker == '`' && strings.ContainsRune(body[length:], '`') {
		return 0, 0
	}
	return marker, length
}

func fenceRunLength(line string) int {
	body := strings.TrimLeft(line, " ")
	if body == "" {
		return 0
	}
	marker := body[0]
	length := 0
	for length < len(body) && body[length] == marker {
		length++
	}
	return length
}

// fenceIsBare reports whether a closing fence carries no info string, as
// required by CommonMark.
func fenceIsBare(line string) bool {
	body := strings.TrimLeft(line, " ")
	length := fenceRunLength(line)
	return strings.TrimSpace(body[length:]) == ""
}

// foldHeading normalizes a heading for comparison: optional trailing `#`
// characters are removed, surrounding and repeated internal whitespace is
// collapsed, and the result is Unicode case-folded to lowercase.
func foldHeading(heading string) string {
	trimmed := strings.TrimSpace(heading)
	if stripped := strings.TrimRight(trimmed, "#"); stripped != trimmed {
		if stripped == "" || unicode.IsSpace(rune(stripped[len(stripped)-1])) {
			trimmed = strings.TrimSpace(stripped)
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
}
