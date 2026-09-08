package indexer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

// DefaultDuplicateThresholdPPM is the similarity a pair must reach to be
// reported when the caller supplies no threshold.
//
// Scores are parts per million of the frozen lexical similarity, so this is
// 0.5. It is deliberately mid-range: low enough that near-duplicates surface,
// high enough that two tasks merely sharing common vocabulary do not. A caller
// that wants a different trade-off sets one explicitly; an unset threshold is a
// request for the documented default, not an error.
const DefaultDuplicateThresholdPPM = int32(500_000)

const (
	defaultFindDuplicatesLimit = 100
	maxFindDuplicatesLimit     = 500
	maxDuplicateCandidateTasks = 10_000
	maxDuplicateOverlapPairs   = 250_000
)

type DuplicateLinkMode string

const (
	DuplicateLinkMark  DuplicateLinkMode = "mark"
	DuplicateLinkMerge DuplicateLinkMode = "merge"
)

type TaskDuplicateLink struct {
	Source       indexstore.TaskRecord `json:"source"`
	TargetTaskID string                `json:"target_task_id"`
	Mode         DuplicateLinkMode     `json:"mode"`
}

type TaskDuplicatesResult struct {
	Target     indexstore.TaskRecord `json:"target"`
	Links      []TaskDuplicateLink   `json:"links"`
	NextCursor string                `json:"next_cursor,omitempty"`
	Evidence   TaskReadEvidence      `json:"evidence"`
}

type FindDuplicatesQuery struct {
	Repository     string `json:"repository"`
	ThresholdPPM   int32  `json:"threshold_ppm"`
	IncludeLinked  bool   `json:"include_linked,omitempty"`
	IncludeDeleted bool   `json:"include_deleted,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
}

type TaskDuplicatePair struct {
	Left           indexstore.TaskRecord          `json:"left"`
	Right          indexstore.TaskRecord          `json:"right"`
	ScorePPM       int32                          `json:"score_ppm"`
	Classification search.DuplicateClassification `json:"classification"`
	SharedTerms    int                            `json:"shared_terms"`
}

type TaskFindDuplicatesResult struct {
	ScoringVersion string              `json:"scoring_version"`
	ThresholdPPM   int32               `json:"threshold_ppm"`
	Pairs          []TaskDuplicatePair `json:"pairs"`
	NextCursor     string              `json:"next_cursor,omitempty"`
	Evidence       TaskReadEvidence    `json:"evidence"`
}

type duplicateScanLimits struct {
	Tasks int
	Pairs int
}

type duplicateCorpusTask struct {
	record   indexstore.TaskRecord
	document indexstore.TaskQueryDocument
	state    protocol.TaskStateV3
}

type duplicatePairIndex struct {
	left  int
	right int
}

type findDuplicatesCursor struct {
	Version     string `json:"version"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	ScorePPM    int32  `json:"score_ppm"`
	LeftTaskID  string `json:"left_task_id"`
	RightTaskID string `json:"right_task_id"`
}

// ListTaskDuplicates returns direct reverse duplicate links from one active
// generation snapshot. It does not recursively traverse duplicate graphs.
func ListTaskDuplicates(ctx context.Context, store indexstore.Store, query indexstore.DuplicateQuery) (TaskDuplicatesResult, error) {
	if store == nil {
		return TaskDuplicatesResult{}, fmt.Errorf("index store is required")
	}
	query.Repository = strings.TrimSpace(query.Repository)
	query.TargetTaskID = strings.TrimSpace(query.TargetTaskID)
	if query.Repository == "" || query.TargetTaskID == "" {
		return TaskDuplicatesResult{}, fmt.Errorf("repository and target task ID are required")
	}
	result := TaskDuplicatesResult{Links: []TaskDuplicateLink{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Repository)
		if err != nil {
			return err
		}
		page, err := tx.ListDuplicates(ctx, generation, query)
		if err != nil {
			return err
		}
		target, err := canonicalReadTask(page.Target)
		if err != nil {
			return err
		}
		targetState, err := decodeTaskState(target)
		if err != nil {
			return err
		}
		if isPurgedDuplicateState(targetState) {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, target.Key.TaskID)
		}
		result.Target = target
		evidenceTasks := []indexstore.TaskRecord{target}
		for _, link := range page.Links {
			source, err := canonicalReadTask(link.Source)
			if err != nil {
				return err
			}
			state, err := decodeTaskState(source)
			if err != nil {
				return err
			}
			if state.DuplicateOf != target.Key.TaskID || link.DuplicateOf != target.Key.TaskID {
				return fmt.Errorf("%w: duplicate source %s target mismatch", indexstore.ErrIntegrityViolation, source.Key.TaskID)
			}
			if isPurgedDuplicateState(state) {
				continue
			}
			mode := DuplicateLinkMark
			if strings.EqualFold(strings.TrimSpace(state.Status), "duplicate") && state.StatusCategory == protocol.StatusCanceled {
				mode = DuplicateLinkMerge
			}
			result.Links = append(result.Links, TaskDuplicateLink{Source: source, TargetTaskID: target.Key.TaskID, Mode: mode})
			evidenceTasks = append(evidenceTasks, source)
		}
		result.NextCursor = page.NextCursor
		result.Evidence, err = taskReadEvidence(ctx, tx, query.Repository, generation, evidenceTasks)
		return err
	})
	return result, err
}

// FindTaskDuplicates performs bounded deterministic lexical duplicate
// detection in one active-generation snapshot.
func FindTaskDuplicates(ctx context.Context, store indexstore.Store, query FindDuplicatesQuery) (TaskFindDuplicatesResult, error) {
	return findTaskDuplicatesWithLimits(ctx, store, query, duplicateScanLimits{Tasks: maxDuplicateCandidateTasks, Pairs: maxDuplicateOverlapPairs})
}

func findTaskDuplicatesWithLimits(ctx context.Context, store indexstore.Store, query FindDuplicatesQuery, limits duplicateScanLimits) (TaskFindDuplicatesResult, error) {
	if store == nil {
		return TaskFindDuplicatesResult{}, fmt.Errorf("index store is required")
	}
	normalized, digest, err := normalizeFindDuplicatesQuery(query)
	if err != nil {
		return TaskFindDuplicatesResult{}, err
	}
	if limits.Tasks < 1 || limits.Pairs < 1 {
		return TaskFindDuplicatesResult{}, fmt.Errorf("duplicate scan limits must be positive")
	}
	result := TaskFindDuplicatesResult{ScoringVersion: search.DuplicateScoringVersion, ThresholdPPM: normalized.ThresholdPPM, Pairs: []TaskDuplicatePair{}}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, normalized.Repository)
		if err != nil {
			return err
		}
		corpus, evidenceTasks, err := scanDuplicateCorpus(ctx, tx, generation, normalized, limits.Tasks)
		if err != nil {
			return err
		}
		pairIndexes, err := overlappingDuplicatePairs(corpus, limits.Pairs)
		if err != nil {
			return err
		}
		pairs := make([]TaskDuplicatePair, 0)
		for _, pair := range pairIndexes {
			left, right := corpus[pair.left], corpus[pair.right]
			if !normalized.IncludeLinked && directlyLinkedDuplicatePair(left, right) {
				continue
			}
			similarity, err := search.CompareDuplicateDocuments(left.document.Search, right.document.Search)
			if err != nil {
				return fmt.Errorf("%w: score duplicate pair %s/%s: %v", indexstore.ErrIntegrityViolation, left.record.Key.TaskID, right.record.Key.TaskID, err)
			}
			if !similarity.Eligible || similarity.ScorePPM < normalized.ThresholdPPM {
				continue
			}
			pairs = append(pairs, TaskDuplicatePair{Left: left.record, Right: right.record, ScorePPM: similarity.ScorePPM,
				Classification: similarity.Classification, SharedTerms: similarity.SharedTerms})
		}
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].ScorePPM != pairs[j].ScorePPM {
				return pairs[i].ScorePPM > pairs[j].ScorePPM
			}
			if pairs[i].Left.Key.TaskID != pairs[j].Left.Key.TaskID {
				return pairs[i].Left.Key.TaskID < pairs[j].Left.Key.TaskID
			}
			return pairs[i].Right.Key.TaskID < pairs[j].Right.Key.TaskID
		})
		start, err := findDuplicatesCursorStart(normalized.Cursor, generation, digest, pairs)
		if err != nil {
			return err
		}
		end := start + normalized.Limit
		if end > len(pairs) {
			end = len(pairs)
		}
		result.Pairs = append(result.Pairs, pairs[start:end]...)
		if end < len(pairs) {
			last := pairs[end-1]
			result.NextCursor, err = encodeFindDuplicatesCursor(findDuplicatesCursor{Version: "v1", Generation: generation,
				QueryDigest: digest, ScorePPM: last.ScorePPM, LeftTaskID: last.Left.Key.TaskID, RightTaskID: last.Right.Key.TaskID})
			if err != nil {
				return err
			}
		}
		result.Evidence, err = taskReadEvidence(ctx, tx, normalized.Repository, generation, evidenceTasks)
		return err
	})
	return result, err
}

func scanDuplicateCorpus(ctx context.Context, tx indexstore.ReadTx, generation string, query FindDuplicatesQuery, maxTasks int) ([]duplicateCorpusTask, []indexstore.TaskRecord, error) {
	corpus := make([]duplicateCorpusTask, 0)
	evidenceTasks := make([]indexstore.TaskRecord, 0)
	cursor := ""
	lastTaskID := ""
	encountered := 0
	for {
		page, err := tx.ScanDuplicateCandidates(ctx, generation, indexstore.DuplicateCandidateQuery{
			Repository: query.Repository, IncludeDeleted: query.IncludeDeleted, Limit: maxFindDuplicatesLimit, Cursor: cursor,
		})
		if err != nil {
			return nil, nil, err
		}
		if len(page.Candidates) == 0 && page.NextCursor != "" {
			return nil, nil, fmt.Errorf("%w: empty duplicate candidate page has a cursor", indexstore.ErrIntegrityViolation)
		}
		for _, candidate := range page.Candidates {
			encountered++
			if encountered > maxTasks {
				return nil, nil, fmt.Errorf("%w: candidate tasks exceed %d", indexstore.ErrDuplicateScanLimit, maxTasks)
			}
			canonical, document, state, err := canonicalDuplicateCandidate(candidate)
			if err != nil {
				return nil, nil, err
			}
			if canonical.Key.TaskID <= lastTaskID {
				return nil, nil, fmt.Errorf("%w: duplicate candidates are not in ascending task-ID order", indexstore.ErrIntegrityViolation)
			}
			lastTaskID = canonical.Key.TaskID
			evidenceTasks = append(evidenceTasks, canonical)
			if isPurgedDuplicateState(state) {
				continue
			}
			corpus = append(corpus, duplicateCorpusTask{record: canonical, document: document, state: state})
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			return nil, nil, fmt.Errorf("%w: duplicate candidate cursor did not advance", indexstore.ErrIntegrityViolation)
		}
		cursor = page.NextCursor
	}
	return corpus, evidenceTasks, nil
}

func canonicalDuplicateCandidate(candidate indexstore.DuplicateCandidate) (indexstore.TaskRecord, indexstore.TaskQueryDocument, protocol.TaskStateV3, error) {
	canonical, err := canonicalReadTask(candidate.Task)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, protocol.TaskStateV3{}, err
	}
	document, expectedJSON, digest, err := indexstore.CanonicalTaskQueryDocument(canonical)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, protocol.TaskStateV3{}, err
	}
	actualBody, err := json.Marshal(candidate.Document)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, protocol.TaskStateV3{}, err
	}
	actualJSON, err := indexstore.CanonicalJSON(actualBody)
	if err != nil {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, protocol.TaskStateV3{}, err
	}
	if digest != canonical.QueryDigest || !bytes.Equal(expectedJSON, actualJSON) {
		return indexstore.TaskRecord{}, indexstore.TaskQueryDocument{}, protocol.TaskStateV3{}, fmt.Errorf("%w: duplicate candidate document disagrees for %s", indexstore.ErrIntegrityViolation, canonical.Key.TaskID)
	}
	state, err := decodeTaskState(canonical)
	return canonical, document, state, err
}

func overlappingDuplicatePairs(corpus []duplicateCorpusTask, maxPairs int) ([]duplicatePairIndex, error) {
	inverted := make(map[string][]int)
	seen := make(map[duplicatePairIndex]struct{})
	pairs := make([]duplicatePairIndex, 0)
	for current := range corpus {
		for _, term := range corpus[current].document.Search.UniqueTerms {
			for _, prior := range inverted[term] {
				pair := duplicatePairIndex{left: prior, right: current}
				if _, exists := seen[pair]; exists {
					continue
				}
				seen[pair] = struct{}{}
				if len(seen) > maxPairs {
					return nil, fmt.Errorf("%w: overlapping pairs exceed %d", indexstore.ErrDuplicateScanLimit, maxPairs)
				}
				pairs = append(pairs, pair)
			}
			inverted[term] = append(inverted[term], current)
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		leftI, leftJ := corpus[pairs[i].left].record.Key.TaskID, corpus[pairs[j].left].record.Key.TaskID
		if leftI != leftJ {
			return leftI < leftJ
		}
		return corpus[pairs[i].right].record.Key.TaskID < corpus[pairs[j].right].record.Key.TaskID
	})
	return pairs, nil
}

func directlyLinkedDuplicatePair(left, right duplicateCorpusTask) bool {
	return left.state.DuplicateOf == right.record.Key.TaskID || right.state.DuplicateOf == left.record.Key.TaskID
}

func normalizeFindDuplicatesQuery(input FindDuplicatesQuery) (FindDuplicatesQuery, string, error) {
	query := input
	query.Repository = strings.TrimSpace(query.Repository)
	query.Cursor = strings.TrimSpace(query.Cursor)
	if query.Repository == "" {
		return query, "", fmt.Errorf("repository is required")
	}
	if query.ThresholdPPM == 0 {
		query.ThresholdPPM = DefaultDuplicateThresholdPPM
	}
	if query.ThresholdPPM < 1 || query.ThresholdPPM > search.DuplicateScoreMaxPPM {
		return query, "", fmt.Errorf("duplicate threshold must be between 1 and %d ppm", search.DuplicateScoreMaxPPM)
	}
	if query.Limit == 0 {
		query.Limit = defaultFindDuplicatesLimit
	}
	if query.Limit < 1 || query.Limit > maxFindDuplicatesLimit {
		return query, "", fmt.Errorf("duplicate result limit must be between 1 and %d", maxFindDuplicatesLimit)
	}
	identity := struct {
		ScoringVersion string `json:"scoring_version"`
		Repository     string `json:"repository"`
		ThresholdPPM   int32  `json:"threshold_ppm"`
		IncludeLinked  bool   `json:"include_linked"`
		IncludeDeleted bool   `json:"include_deleted"`
	}{
		ScoringVersion: search.DuplicateScoringVersion, Repository: query.Repository, ThresholdPPM: query.ThresholdPPM,
		IncludeLinked: query.IncludeLinked, IncludeDeleted: query.IncludeDeleted,
	}
	body, err := json.Marshal(identity)
	if err != nil {
		return query, "", err
	}
	return query, indexstore.DigestBytes(body), nil
}

func findDuplicatesCursorStart(value, generation, digest string, pairs []TaskDuplicatePair) (int, error) {
	if value == "" {
		return 0, nil
	}
	cursor, err := decodeFindDuplicatesCursor(value)
	if err != nil || cursor.Version != "v1" || cursor.Generation != generation || cursor.QueryDigest != digest {
		return 0, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
	}
	for i, pair := range pairs {
		if pair.ScorePPM == cursor.ScorePPM && pair.Left.Key.TaskID == cursor.LeftTaskID && pair.Right.Key.TaskID == cursor.RightTaskID {
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
}

func encodeFindDuplicatesCursor(cursor findDuplicatesCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeFindDuplicatesCursor(value string) (findDuplicatesCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return findDuplicatesCursor{}, err
	}
	var cursor findDuplicatesCursor
	err = json.Unmarshal(raw, &cursor)
	return cursor, err
}

func isPurgedDuplicateState(state protocol.TaskStateV3) bool {
	if strings.EqualFold(strings.TrimSpace(state.Status), "purged") {
		return true
	}
	return taskmodel.IsSentinelTitle(strings.TrimSpace(state.Title))
}

// Duplicates returns direct reverse duplicate links from the active generation.
func (i *Indexer) Duplicates(ctx context.Context, query indexstore.DuplicateQuery) (TaskDuplicatesResult, error) {
	return ListTaskDuplicates(ctx, i.store, query)
}

// FindDuplicates performs bounded lexical duplicate detection in the active generation.
func (i *Indexer) FindDuplicates(ctx context.Context, query FindDuplicatesQuery) (TaskFindDuplicatesResult, error) {
	return FindTaskDuplicates(ctx, i.store, query)
}
