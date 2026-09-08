package indexer

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/search"
)

// The triage-time duplicate hint.
//
// A triager reading an incoming request has no way, today, to be told "this
// looks like task X you already have". They find out by remembering, or they do
// not find out. This is the read that answers it, and it is deliberately built
// out of parts that already exist:
//
//   - the score is search.CompareDuplicateDocuments, the frozen
//     lexical-duplicate-v1 comparison, unchanged;
//   - the intake side of that comparison is intake.DuplicateRequestDocument,
//     which maps title and body and leaves the rest empty;
//   - the candidate corpus and its blocking come from the same
//     ScanDuplicateCandidates page and the same per-task UniqueTerms the
//     task-to-task finder already reads.
//
// What this file adds is the one-sided shape: one request against many tasks,
// rather than every task against every other. Nothing here computes a
// similarity, and nothing here decides anything.

// IntakeDuplicateSuggestionQuery asks what one intake request resembles.
type IntakeDuplicateSuggestionQuery struct {
	Repository string `json:"repository"`
	// Intake is the request coordinate, as intake/show names it.
	Intake       string `json:"intake"`
	ThresholdPPM int32  `json:"threshold_ppm,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	// IncludeDeleted widens the corpus to soft-deleted tasks. It is off by
	// default: suggesting that a request duplicates something already deleted
	// is an invitation to close it against nothing.
	IncludeDeleted bool `json:"include_deleted,omitempty"`
}

// IntakeDuplicateCandidate is one suggested task and the evidence for it.
type IntakeDuplicateCandidate struct {
	Task           indexstore.TaskRecord          `json:"task"`
	ScorePPM       int32                          `json:"score_ppm"`
	Classification search.DuplicateClassification `json:"classification"`
	SharedTerms    int                            `json:"shared_terms"`
}

// IntakeDuplicateSuggestionResult is what one suggestion pass proved.
//
// Found and RequestObserved are separate answers because they fail differently:
// an intake this workspace has never projected is a different fact from one
// whose triage row exists while the request revision it points at has not
// arrived, and a caller that cannot tell them apart cannot act on either.
type IntakeDuplicateSuggestionResult struct {
	Repository      string `json:"repository"`
	Intake          string `json:"intake"`
	Found           bool   `json:"found"`
	RequestObserved bool   `json:"request_observed"`
	IntakeEventID   string `json:"intake_event_id,omitempty"`

	ScoringVersion string `json:"scoring_version"`
	ThresholdPPM   int32  `json:"threshold_ppm"`
	Limit          int    `json:"limit"`

	Candidates []IntakeDuplicateCandidate `json:"candidates"`
	Evidence   TaskReadEvidence           `json:"evidence"`
}

// SuggestIntakeDuplicates reads one active-generation snapshot and returns the
// tasks one intake request most resembles.
//
// The result is a SUGGESTION. It changes nothing, is stored nowhere, and is not
// protocol.IntakeReasonDuplicate: that reason belongs to a signed triage/merge
// operation a person authors after looking at exactly this list. Returning the
// two from one function, or letting this one write, is the failure this comment
// exists to prevent.
func SuggestIntakeDuplicates(ctx context.Context, store indexstore.Store, query IntakeDuplicateSuggestionQuery) (IntakeDuplicateSuggestionResult, error) {
	if store == nil {
		return IntakeDuplicateSuggestionResult{}, fmt.Errorf("index store is required")
	}
	repository := strings.TrimSpace(query.Repository)
	coordinate := strings.TrimSpace(query.Intake)
	if repository == "" || coordinate == "" {
		return IntakeDuplicateSuggestionResult{}, fmt.Errorf("repository and intake coordinate are required")
	}
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		return IntakeDuplicateSuggestionResult{}, err
	}
	if key.Repository != repository {
		return IntakeDuplicateSuggestionResult{}, fmt.Errorf("intake %s does not belong to repository %s", coordinate, repository)
	}
	bounds, err := intake.DuplicateSuggestionOptions{ThresholdPPM: query.ThresholdPPM, Limit: query.Limit}.Normalized()
	if err != nil {
		return IntakeDuplicateSuggestionResult{}, err
	}

	result := IntakeDuplicateSuggestionResult{
		Repository: repository, Intake: coordinate,
		ScoringVersion: search.DuplicateScoringVersion, ThresholdPPM: bounds.ThresholdPPM, Limit: bounds.Limit,
		Candidates: []IntakeDuplicateCandidate{},
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, repository)
		if err != nil {
			return err
		}
		triage, found, err := tx.IntakeTriage(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			// Evidence is still returned. "This workspace holds no such intake"
			// is only meaningful beside what the workspace actually holds.
			result.Evidence, err = taskReadEvidence(ctx, tx, repository, generation, nil)
			return err
		}
		result.Found = true
		if !triage.HasRequest || triage.CurrentEventID == "" {
			result.Evidence, err = taskReadEvidence(ctx, tx, repository, generation, nil)
			return err
		}
		revision, observed, err := tx.IntakeRequestRevision(ctx, repository, generation, triage.CurrentEventID)
		if err != nil {
			return err
		}
		if !observed {
			result.Evidence, err = taskReadEvidence(ctx, tx, repository, generation, nil)
			return err
		}
		if revision.Coordinate != coordinate {
			return fmt.Errorf("%w: intake revision %s belongs to %s", indexstore.ErrIntegrityViolation, revision.EventID, revision.Coordinate)
		}
		result.RequestObserved, result.IntakeEventID = true, revision.EventID

		corpus, evidenceTasks, err := scanDuplicateCorpus(ctx, tx, generation,
			FindDuplicatesQuery{Repository: repository, IncludeDeleted: query.IncludeDeleted}, maxDuplicateCandidateTasks)
		if err != nil {
			return err
		}
		// The adapted document is built here only for its term set, which is
		// what narrows the corpus. The ranking below derives its own from the
		// same request rather than being handed this one, because a pure
		// function that accepted a pre-built document could be handed one that
		// does not correspond to the request it claims to be about.
		document, err := intake.DuplicateRequestDocument(revision.Request)
		if err != nil {
			return err
		}
		excluded := alreadyDecidedTasks(triage)
		candidates := make([]intake.DuplicateCandidate, 0, len(corpus))
		byTaskID := make(map[string]indexstore.TaskRecord, len(corpus))
		for _, index := range blockedDuplicateCandidates(corpus, document.UniqueTerms) {
			task := corpus[index]
			if _, skip := excluded[task.record.Key.TaskID]; skip {
				continue
			}
			candidates = append(candidates, intake.DuplicateCandidate{TaskID: task.record.Key.TaskID, Document: task.document.Search})
			byTaskID[task.record.Key.TaskID] = task.record
		}
		suggestions, err := intake.SuggestDuplicates(revision.Request, candidates, bounds)
		if err != nil {
			return fmt.Errorf("%w: suggest duplicates for intake %s: %v", indexstore.ErrIntegrityViolation, coordinate, err)
		}
		for _, suggestion := range suggestions {
			record, ok := byTaskID[suggestion.TaskID]
			if !ok {
				return fmt.Errorf("%w: suggested task %s is not in the scanned corpus", indexstore.ErrIntegrityViolation, suggestion.TaskID)
			}
			result.Candidates = append(result.Candidates, IntakeDuplicateCandidate{Task: record, ScorePPM: suggestion.ScorePPM,
				Classification: suggestion.Classification, SharedTerms: suggestion.SharedTerms})
		}
		result.Evidence, err = taskReadEvidence(ctx, tx, repository, generation, evidenceTasks)
		return err
	})
	return result, err
}

// alreadyDecidedTasks is the set a suggestion must not name.
//
// A request that was already accepted into a task, or already merged into one,
// has had that question answered by a signed decision. Offering the answer back
// as a hint would invite a triager to merge a request into the task it already
// became.
func alreadyDecidedTasks(triage indexstore.IntakeTriageRecord) map[string]struct{} {
	excluded := make(map[string]struct{}, 2)
	if linked := strings.TrimSpace(triage.LinkedTask); linked != "" {
		excluded[strings.TrimPrefix(linked, "task:")] = struct{}{}
	}
	if target := triage.MergeTarget; target != nil {
		if task := strings.TrimSpace(target.Task); task != "" {
			excluded[strings.TrimPrefix(task, "task:")] = struct{}{}
		}
	}
	return excluded
}

// blockedDuplicateCandidates narrows the corpus to the tasks that share at
// least one term with the request.
//
// This is the same blocking the task-to-task finder performs, read one-sidedly:
// it consults each task's stored UniqueTerms -- the canonical term set the index
// already built -- rather than tokenizing anything again. A task sharing no term
// with the request cannot reach a non-zero overlap, so scoring it would be
// arithmetic with a known answer.
//
// The returned indexes are ascending, and the corpus scan is asserted to be in
// ascending task-ID order, so the candidate order is fixed before any ranking
// runs.
func blockedDuplicateCandidates(corpus []duplicateCorpusTask, terms []string) []int {
	if len(terms) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(terms))
	for _, term := range terms {
		wanted[term] = struct{}{}
	}
	blocked := make([]int, 0, len(corpus))
	for index := range corpus {
		for _, term := range corpus[index].document.Search.UniqueTerms {
			if _, ok := wanted[term]; ok {
				blocked = append(blocked, index)
				break
			}
		}
	}
	return blocked
}

// SuggestIntakeDuplicates returns triage-time duplicate hints for one intake.
func (i *Indexer) SuggestIntakeDuplicates(ctx context.Context, query IntakeDuplicateSuggestionQuery) (IntakeDuplicateSuggestionResult, error) {
	return SuggestIntakeDuplicates(ctx, i.store, query)
}
