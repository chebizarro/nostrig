package intake

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

// Duplicate suggestion is a HINT a triager reads, and nothing else.
//
// It is not a decision, it is not stored on the intake, and no code path acts
// on it. The signed decision that says "this request is a duplicate" is an
// ordinary triage/merge operation carrying protocol.IntakeReasonDuplicate and
// naming its merge target; that operation is authored by a person, is
// authorized, and is folded by FoldIntake like every other decision. This file
// produces something a person may look at before writing one. Conflating the
// two would let a score cancel somebody's request.
//
// Nothing here scores anything either. The score comes from
// search.CompareDuplicateDocuments -- the same frozen lexical-duplicate-v1
// comparison the task-to-task duplicate services use -- and this file only
// adapts one intake request into the document that comparison expects, then
// bounds and orders what comes back. A second scorer living here would be two
// algorithms answering one question, and the day they disagreed neither answer
// would mean anything.

const (
	// DefaultDuplicateSuggestionThresholdPPM is the similarity a task must
	// reach before it is worth showing a triager.
	//
	// It is deliberately stricter than the task-to-task default (0.5), and the
	// reason is structural rather than a preference. The scorer weights five
	// fields -- title 8, description 4, design 3, notes 2, comments 1 -- and an
	// intake request has words for only the first two. The comparison's
	// denominator is the sum of BOTH documents' total weight, so every score
	// computed against a task that has accumulated design, notes, or comments
	// is pushed down by material the intake side structurally cannot have. A
	// threshold tuned for two mature tasks would therefore not mean the same
	// thing here.
	//
	// Given that, the choice is between a lower threshold that restores recall
	// and a higher one that keeps precision. This picks precision. A false
	// positive at triage time is worse than silence twice over: it costs the
	// triager the read of an unrelated task, and it invites a merge that
	// destroys an outside contributor's request in favour of something that was
	// never the same issue. Silence costs a duplicate that gets filed. The
	// asymmetry is not close.
	DefaultDuplicateSuggestionThresholdPPM = int32(750_000)

	// DefaultDuplicateSuggestionLimit is how many candidates a triager is shown
	// by default. A hint that needs scrolling is not a hint.
	DefaultDuplicateSuggestionLimit = 5

	// MaxDuplicateSuggestionLimit bounds what any caller may ask for, so a
	// suggestion surface cannot be turned into an unbounded repository dump by
	// naming a large number.
	MaxDuplicateSuggestionLimit = 25
)

// DuplicateCandidate is one retained task offered for comparison.
//
// The document is supplied rather than derived, because the caller that holds
// the task corpus has already built it: the index stores each task's canonical
// search document, and rebuilding it here would be a second tokenization of the
// same words that could disagree with the stored one.
type DuplicateCandidate struct {
	TaskID   string          `json:"task_id"`
	Document search.Document `json:"document"`
}

// DuplicateSuggestion is one task a triager may want to look at before deciding.
//
// Advisory is not a field. Every value of this type is advisory, and a boolean
// that is always true is an invitation to write code that branches on the day
// somebody sets it false.
type DuplicateSuggestion struct {
	TaskID         string                         `json:"task_id"`
	ScorePPM       int32                          `json:"score_ppm"`
	Classification search.DuplicateClassification `json:"classification"`
	SharedTerms    int                            `json:"shared_terms"`
}

// DuplicateSuggestionOptions bound what a suggestion pass returns. The zero
// value asks for the documented defaults.
type DuplicateSuggestionOptions struct {
	ThresholdPPM int32 `json:"threshold_ppm,omitempty"`
	Limit        int   `json:"limit,omitempty"`
}

// Normalized resolves the defaults and refuses values outside the bounds.
func (o DuplicateSuggestionOptions) Normalized() (DuplicateSuggestionOptions, error) {
	out := o
	if out.ThresholdPPM == 0 {
		out.ThresholdPPM = DefaultDuplicateSuggestionThresholdPPM
	}
	if out.ThresholdPPM < 1 || out.ThresholdPPM > search.DuplicateScoreMaxPPM {
		return DuplicateSuggestionOptions{}, fmt.Errorf("duplicate suggestion threshold must be between 1 and %d ppm", search.DuplicateScoreMaxPPM)
	}
	if out.Limit == 0 {
		out.Limit = DefaultDuplicateSuggestionLimit
	}
	if out.Limit < 1 || out.Limit > MaxDuplicateSuggestionLimit {
		return DuplicateSuggestionOptions{}, fmt.Errorf("duplicate suggestion limit must be between 1 and %d", MaxDuplicateSuggestionLimit)
	}
	return out, nil
}

// DuplicateRequestDocument adapts one intake request into the document the
// frozen scorer compares.
//
// The mapping is stated rather than clever, and where it does not fit it says
// so instead of inventing a fit:
//
//   - title -> title, body -> description. Both are free text a requester wrote,
//     and they are the only two the scorer's weighting has an obvious home for.
//   - design, notes, and comments are EMPTY. An intake request has no such
//     fields. Filling them with something else -- the form answers, the source,
//     the requester -- would give the intake side weight the scorer would read
//     as prose, and would make two requests that differ only in provenance look
//     more alike than they are.
//   - the structured form answers are deliberately NOT folded into description.
//     They are often where the real detail lives, and leaving them out costs
//     recall. It is still the right call here: which answers are prose and which
//     are enumerations is a per-template judgement this package cannot make
//     without reading a template revision it is not given, and guessing wrong
//     adds terms that raise scores. Raising scores is the direction that
//     produces false positives.
//
// The consequence is worth naming plainly: an intake request is a structurally
// lighter document than a task, so scores computed against a task that has
// grown design notes and a comment thread are lower than the same words would
// score task-to-task. This surface is quieter than the task-to-task one by
// construction, and that is the intended trade rather than an accident.
func DuplicateRequestDocument(request protocol.IntakeRequestV1) (search.Document, error) {
	if isSentinelTitle(request.Title) {
		return search.Document{}, fmt.Errorf("cannot build duplicate document for sentinel title")
	}
	document, err := search.Build(request.Title, request.Body, "", "", nil)
	if err != nil {
		return search.Document{}, fmt.Errorf("intake duplicate document: %w", err)
	}
	return document, nil
}

// SuggestDuplicates ranks the supplied candidates against one intake request.
//
// It is pure: candidates are handed in, no index is consulted, no clock is
// read, and the same inputs produce the same output in the same order. That is
// what lets a relay-direct client reach the same hint a server-side triage
// console shows, and it is why the candidate corpus is the caller's problem.
func SuggestDuplicates(request protocol.IntakeRequestV1, candidates []DuplicateCandidate, options DuplicateSuggestionOptions) ([]DuplicateSuggestion, error) {
	bounds, err := options.Normalized()
	if err != nil {
		return nil, err
	}
	document, err := DuplicateRequestDocument(request)
	if err != nil {
		return nil, err
	}
	suggestions := make([]DuplicateSuggestion, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate.TaskID == "" {
			return nil, fmt.Errorf("duplicate candidate is missing its task ID")
		}
		if _, duplicate := seen[candidate.TaskID]; duplicate {
			return nil, fmt.Errorf("duplicate candidate task %q was offered twice", candidate.TaskID)
		}
		seen[candidate.TaskID] = struct{}{}
		similarity, err := search.CompareDuplicateDocuments(document, candidate.Document)
		if err != nil {
			return nil, fmt.Errorf("score intake against task %s: %w", candidate.TaskID, err)
		}
		if !similarity.Eligible || similarity.ScorePPM < bounds.ThresholdPPM {
			continue
		}
		suggestions = append(suggestions, DuplicateSuggestion{TaskID: candidate.TaskID, ScorePPM: similarity.ScorePPM,
			Classification: similarity.Classification, SharedTerms: similarity.SharedTerms})
	}
	// Highest score first, then task ID. The tiebreak is on the identity rather
	// than on arrival order, so two workspaces holding the same tasks in
	// different insertion orders show a triager the same list.
	sort.Slice(suggestions, func(a, b int) bool {
		if suggestions[a].ScorePPM != suggestions[b].ScorePPM {
			return suggestions[a].ScorePPM > suggestions[b].ScorePPM
		}
		return suggestions[a].TaskID < suggestions[b].TaskID
	})
	if len(suggestions) > bounds.Limit {
		suggestions = suggestions[:bounds.Limit]
	}
	return suggestions, nil
}

// isSentinelTitle mirrors taskmodel.IsSentinelTitle so the intake suggestion
// surface remains self-contained. When a new sentinel is added to taskmodel it
// must be duplicated here.
func isSentinelTitle(s string) bool {
	return strings.TrimSpace(s) == "[purged]"
}
