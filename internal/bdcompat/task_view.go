package bdcompat

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Status is the closed set of Beads-presentable task states. Pinned and hooked
// are deliberately absent: they are orthogonal boolean fields, not states.
type Status string

const (
	StatusOpen       Status = "open"
	StatusInProgress Status = "in_progress"
	StatusBlocked    Status = "blocked"
	StatusDeferred   Status = "deferred"
	StatusClosed     Status = "closed"
)

// Statuses returns the accepted Beads status inputs in presentation order.
func Statuses() []Status {
	return []Status{StatusOpen, StatusInProgress, StatusBlocked, StatusDeferred, StatusClosed}
}

// ParseStatus accepts only the five Beads statuses. bd's hyphenated spelling of
// in_progress is accepted because it appears in inventoried bd invocations.
func ParseStatus(value string) (Status, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "open":
		return StatusOpen, nil
	case "in_progress", "in-progress":
		return StatusInProgress, nil
	case "blocked":
		return StatusBlocked, nil
	case "deferred":
		return StatusDeferred, nil
	case "closed":
		return StatusClosed, nil
	default:
		return "", cliapp.Usage("status_invalid", fmt.Errorf(
			"invalid status %q: expected one of open, in_progress, blocked, deferred, closed", value))
	}
}

// StatusPresentation is how a Manifest task state is shown through the Beads
// surface. Representable is false when the projection has no honest Beads
// equivalent; callers then qualify the result as incomplete instead of guessing.
type StatusPresentation struct {
	Status         Status                  `json:"status"`
	ManifestStatus string                  `json:"manifest_status"`
	Category       protocol.StatusCategory `json:"manifest_status_category,omitempty"`
	Canceled       bool                    `json:"canceled"`
	Representable  bool                    `json:"-"`
	Reason         string                  `json:"-"`
}

// PresentStatus maps a Manifest raw status plus lifecycle category onto the
// Beads status vocabulary.
//
// The raw status wins whenever it is already a Beads status, so a custom
// started state is never presented as blocked. Only the category is consulted
// for Manifest-specific states, and the canceled category is presented as
// closed with an explicit canceled marker rather than being hidden.
func PresentStatus(rawStatus string, category protocol.StatusCategory) StatusPresentation {
	raw := strings.ToLower(strings.TrimSpace(rawStatus))
	presentation := StatusPresentation{ManifestStatus: raw, Category: category}

	switch raw {
	case "open", "in_progress", "blocked", "deferred", "closed":
		presentation.Status = Status(raw)
		presentation.Representable = true
		if category == protocol.StatusCanceled {
			presentation.Status = StatusClosed
			presentation.Canceled = true
		}
		return presentation
	}

	switch category {
	case protocol.StatusTriage, protocol.StatusBacklog, protocol.StatusUnstarted:
		presentation.Status = StatusOpen
		presentation.Representable = true
	case protocol.StatusStarted:
		presentation.Status = StatusInProgress
		presentation.Representable = true
	case protocol.StatusCompleted:
		presentation.Status = StatusClosed
		presentation.Representable = true
	case protocol.StatusCanceled:
		presentation.Status = StatusClosed
		presentation.Canceled = true
		presentation.Representable = true
	default:
		presentation.Reason = fmt.Sprintf(
			"task status %q with category %q has no Beads equivalent", rawStatus, string(category))
	}
	return presentation
}

// PriorityPresentation is how a Manifest priority is shown through the Beads
// surface. Manifest's P9 has no Beads equivalent, so Number stays nil and the
// result is not representable.
type PriorityPresentation struct {
	Number           *int   `json:"priority"`
	Label            string `json:"priority_label,omitempty"`
	ManifestPriority string `json:"manifest_priority,omitempty"`
	Representable    bool   `json:"-"`
	Reason           string `json:"-"`
}

// ParsePriority accepts bd's 0..4 and P0..P4 spellings and normalizes both to
// the canonical Manifest P-level. Manifest's P9 is not accepted as bd input.
func ParsePriority(value string) (string, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(value))
	if trimmed == "" {
		return "", cliapp.Usage("priority_invalid", fmt.Errorf("priority must not be empty"))
	}
	digits := strings.TrimPrefix(trimmed, "P")
	number, err := strconv.Atoi(digits)
	if err != nil || number < 0 || number > 4 {
		return "", cliapp.Usage("priority_invalid", fmt.Errorf(
			"invalid priority %q: expected 0..4 or P0..P4", value))
	}
	return fmt.Sprintf("P%d", number), nil
}

// PresentPriority maps a canonical Manifest priority onto the Beads surface.
func PresentPriority(manifestPriority string) PriorityPresentation {
	trimmed := strings.ToUpper(strings.TrimSpace(manifestPriority))
	presentation := PriorityPresentation{ManifestPriority: trimmed}
	if trimmed == "" {
		presentation.Representable = true
		return presentation
	}
	digits := strings.TrimPrefix(trimmed, "P")
	number, err := strconv.Atoi(digits)
	if err != nil || number < 0 || number > 4 {
		presentation.Reason = fmt.Sprintf("Manifest priority %q has no Beads equivalent", trimmed)
		return presentation
	}
	value := number
	presentation.Number = &value
	presentation.Label = trimmed
	presentation.Representable = true
	return presentation
}

// TaskView is the Beads-facing projection of one task. Canonical IDs never
// change, so both the canonical ID and the display alias are always reported.
type TaskView struct {
	CanonicalID    string   `json:"canonical_id"`
	DisplayID      string   `json:"display_id"`
	Aliases        []string `json:"aliases"`
	Title          string   `json:"title,omitempty"`
	Status         Status   `json:"status"`
	ManifestStatus string   `json:"manifest_status,omitempty"`
	Category       string   `json:"manifest_status_category,omitempty"`
	Canceled       bool     `json:"canceled"`
	Priority       *int     `json:"priority"`
	PriorityLabel  string   `json:"priority_label,omitempty"`
	ManifestPrio   string   `json:"manifest_priority,omitempty"`
	Pinned         bool     `json:"pinned"`
	Hooked         bool     `json:"hooked"`
	// IncompleteReasons is non-empty when part of the projection could not be
	// represented honestly. Callers must qualify such output and exit with
	// ExitIncomplete unless --allow-incomplete was supplied.
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
}

// TaskProjection is the CLI-neutral input to the Beads presentation mapping.
type TaskProjection struct {
	CanonicalID      string
	PermanentAlias   string
	ProvisionalAlias string
	Aliases          []string
	Title            string
	Status           string
	Category         protocol.StatusCategory
	ManifestPriority string
	Pinned           bool
	Hooked           bool
}

// PresentTask maps a Manifest task projection onto the Beads surface without
// touching the index, the network, or any renderer.
func PresentTask(projection TaskProjection) TaskView {
	status := PresentStatus(projection.Status, projection.Category)
	priority := PresentPriority(projection.ManifestPriority)

	view := TaskView{
		CanonicalID:    strings.TrimSpace(projection.CanonicalID),
		Aliases:        normalizeAliases(projection),
		Title:          projection.Title,
		Status:         status.Status,
		ManifestStatus: status.ManifestStatus,
		Category:       string(projection.Category),
		Canceled:       status.Canceled,
		Priority:       priority.Number,
		PriorityLabel:  priority.Label,
		ManifestPrio:   priority.ManifestPriority,
		Pinned:         projection.Pinned,
		Hooked:         projection.Hooked,
	}
	view.DisplayID = DisplayIdentifier(view.CanonicalID, projection.PermanentAlias, projection.ProvisionalAlias)
	if !status.Representable {
		view.IncompleteReasons = append(view.IncompleteReasons, status.Reason)
	}
	if !priority.Representable {
		view.IncompleteReasons = append(view.IncompleteReasons, priority.Reason)
	}
	return view
}

// DisplayIdentifier prefers a permanent display alias, then an imported or
// provisional alias, and otherwise falls back to the canonical ID.
func DisplayIdentifier(canonicalID, permanentAlias, provisionalAlias string) string {
	if value := strings.TrimSpace(permanentAlias); value != "" {
		return value
	}
	if value := strings.TrimSpace(provisionalAlias); value != "" {
		return value
	}
	return strings.TrimSpace(canonicalID)
}

func normalizeAliases(projection TaskProjection) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(projection.Aliases)+2)
	for _, alias := range append([]string{projection.PermanentAlias, projection.ProvisionalAlias}, projection.Aliases...) {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		if _, ok := seen[alias]; ok {
			continue
		}
		seen[alias] = struct{}{}
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}
