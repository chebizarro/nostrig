package hygiene

import (
	"strings"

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
	MaxTasks int `json:"max_tasks,omitempty"`
}

func (l Limits) normalized() Limits {
	if l.MaxTasks <= 0 {
		l.MaxTasks = DefaultMaxTasks
	}
	return l
}

// Service owns injected dependencies and no mutable state. Every method is
// read-only, synchronous from the caller's perspective, and reports
// report-level failures inside the result rather than as errors. Unexpected
// decoding, integrity, or I/O failures are returned as errors.
type Service struct {
	Store  indexstore.Store
	Limits Limits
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
