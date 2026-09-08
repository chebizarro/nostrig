package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskReadEvidence qualifies an active-generation read with the repository and
// task completeness facts observed in the same store snapshot.
type TaskReadEvidence struct {
	Repository            string                     `json:"repository"`
	GenerationID          string                     `json:"generation_id"`
	CoverageState         indexstore.Completeness    `json:"coverage_state"`
	CoverageReason        indexstore.ReasonCode      `json:"coverage_reason,omitempty"`
	CoverageRecords       []indexstore.Coverage      `json:"coverage_records"`
	OpenGaps              []indexstore.CoverageGap   `json:"open_gaps"`
	Completeness          indexstore.Completeness    `json:"completeness"`
	MissingSeedProvenance bool                       `json:"missing_seed_provenance"`
	PendingCount          int                        `json:"pending_count"`
	HierarchyProof        *indexstore.HierarchyProof `json:"hierarchy_proof,omitempty"`
	Authoritative         bool                       `json:"authoritative"`
}

// TaskHistorySummary is a compact audit-corpus summary for task show. Full
// timelines remain owned by the history service.
type TaskHistorySummary struct {
	Total             int                         `json:"total"`
	Allowed           int                         `json:"allowed"`
	Denied            int                         `json:"denied"`
	Unresolved        int                         `json:"unresolved"`
	Applied           int                         `json:"applied"`
	Pending           int                         `json:"pending"`
	Rejected          int                         `json:"rejected"`
	LatestEventID     string                      `json:"latest_event_id,omitempty"`
	LatestOccurredAt  int64                       `json:"latest_occurred_at,omitempty"`
	LatestDisposition indexstore.EventDisposition `json:"latest_disposition,omitempty"`
}

type TaskShowResult struct {
	Key                indexstore.TaskKey   `json:"key"`
	Task               protocol.TaskStateV3 `json:"task"`
	Frontier           []string             `json:"frontier"`
	ProjectionRevision string               `json:"projection_revision"`
	// CompatibilityRevision is the material revision of this task's V2
	// projection, as the winning checkpoint published it. It is the identity a
	// coordinator can recompute from its own authoritative state, so it is what
	// a mutation cites as the revision it is editing; ProjectionRevision is
	// this index's own integrity digest and means nothing to anyone else.
	CompatibilityRevision string `json:"compatibility_revision"`
	// FrontierDigest is the causal frontier digest the winning checkpoint
	// published. Unlike CompatibilityRevision it moves on every operation,
	// including operations that write only V3-only state, so it is the token a
	// V3-native writer cites to get the compare-and-set the compatibility
	// revision cannot give it (docs/designs/compatibility-revision-cas-contract.md).
	FrontierDigest string                         `json:"frontier_digest"`
	Dependencies   []indexstore.DependencyRecord  `json:"dependencies"`
	Conflicts      []indexstore.ConflictRecord    `json:"conflicts"`
	Comments       []indexstore.CommentProjection `json:"comments"`
	History        TaskHistorySummary             `json:"history"`
	Evidence       TaskReadEvidence               `json:"evidence"`
}

type TaskQueryResult struct {
	Tasks      []indexstore.TaskRecord `json:"tasks"`
	NextCursor string                  `json:"next_cursor,omitempty"`
	Evidence   TaskReadEvidence        `json:"evidence"`
}

type TaskSearchResult struct {
	Terms      []string               `json:"terms"`
	Hits       []indexstore.SearchHit `json:"hits"`
	NextCursor string                 `json:"next_cursor,omitempty"`
	Evidence   TaskReadEvidence       `json:"evidence"`
}

// ReadTaskShow joins one active task with its child rows and evidence in one
// read transaction.
func ReadTaskShow(ctx context.Context, store indexstore.Store, key indexstore.TaskKey) (TaskShowResult, bool, error) {
	if store == nil {
		return TaskShowResult{}, false, fmt.Errorf("index store is required")
	}
	if strings.TrimSpace(key.Repository) == "" || strings.TrimSpace(key.TaskID) == "" {
		return TaskShowResult{}, false, fmt.Errorf("repository and task ID are required")
	}
	result := TaskShowResult{Key: key, Dependencies: []indexstore.DependencyRecord{}, Conflicts: []indexstore.ConflictRecord{}, Comments: []indexstore.CommentProjection{}}
	found := false
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, key.Repository)
		if err != nil {
			return err
		}
		task, ok, err := tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		if ok {
			canonical, comments, err := validatedTaskComments(ctx, tx, key, generation, task)
			if err != nil {
				return err
			}
			state, err := decodeTaskState(canonical)
			if err != nil {
				return err
			}
			compatibility, frontierDigest, err := decodeCheckpointRevisions(canonical)
			if err != nil {
				return err
			}
			inputs, err := tx.ListTaskAuditInputs(ctx, key, generation)
			if err != nil {
				return err
			}
			result.Task = state
			result.Frontier = append([]string(nil), canonical.Frontier...)
			result.ProjectionRevision = canonical.ProjectionRevision
			result.CompatibilityRevision = compatibility
			result.FrontierDigest = frontierDigest
			result.Dependencies = append([]indexstore.DependencyRecord(nil), canonical.Dependencies...)
			result.Conflicts = append([]indexstore.ConflictRecord(nil), canonical.Conflicts...)
			result.Comments = comments
			result.History = summarizeTaskAudit(inputs)
			task = canonical
			result.Evidence, err = taskReadEvidence(ctx, tx, key.Repository, generation, []indexstore.TaskRecord{task})
			if err != nil {
				return err
			}
			found = true
			return nil
		}
		result.Evidence, err = taskReadEvidence(ctx, tx, key.Repository, generation, nil)
		return err
	})
	return result, found, err
}

// ReadTasks queries the active generation and qualifies the page in the same snapshot.
func ReadTasks(ctx context.Context, store indexstore.Store, query indexstore.TaskQuery) (TaskQueryResult, error) {
	if store == nil {
		return TaskQueryResult{}, fmt.Errorf("index store is required")
	}
	result := TaskQueryResult{Tasks: []indexstore.TaskRecord{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Repository)
		if err != nil {
			return err
		}
		page, err := tx.QueryTasks(ctx, generation, query)
		if err != nil {
			return err
		}
		result.Tasks = make([]indexstore.TaskRecord, 0, len(page.Tasks))
		for _, task := range page.Tasks {
			canonical, err := canonicalReadTask(task)
			if err != nil {
				return err
			}
			result.Tasks = append(result.Tasks, canonical)
		}
		result.NextCursor = page.NextCursor
		result.Evidence, err = taskReadEvidence(ctx, tx, query.Repository, generation, result.Tasks)
		return err
	})
	return result, err
}

// CountTasks counts the active generation without opening a second snapshot.
func CountTasks(ctx context.Context, store indexstore.Store, query indexstore.TaskQuery) (indexstore.TaskCountResult, error) {
	if store == nil {
		return indexstore.TaskCountResult{}, fmt.Errorf("index store is required")
	}
	var result indexstore.TaskCountResult
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Repository)
		if err != nil {
			return err
		}
		result.Count, err = tx.CountTasks(ctx, generation, query)
		return err
	})
	return result, err
}

// SearchTasks searches the active generation and qualifies all selected tasks.
func SearchTasks(ctx context.Context, store indexstore.Store, query indexstore.SearchQuery) (TaskSearchResult, error) {
	if store == nil {
		return TaskSearchResult{}, fmt.Errorf("index store is required")
	}
	result := TaskSearchResult{Terms: []string{}, Hits: []indexstore.SearchHit{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Filter.Repository)
		if err != nil {
			return err
		}
		page, err := tx.SearchTasks(ctx, generation, query)
		if err != nil {
			return err
		}
		result.Terms = append([]string(nil), page.Terms...)
		result.Hits = make([]indexstore.SearchHit, 0, len(page.Hits))
		tasks := make([]indexstore.TaskRecord, 0, len(page.Hits))
		for _, hit := range page.Hits {
			canonical, err := canonicalReadTask(hit.Task)
			if err != nil {
				return err
			}
			hit.Task = canonical
			hit.MatchedFields = append(hit.MatchedFields[:0:0], hit.MatchedFields...)
			result.Hits = append(result.Hits, hit)
			tasks = append(tasks, canonical)
		}
		result.NextCursor = page.NextCursor
		result.Evidence, err = taskReadEvidence(ctx, tx, query.Filter.Repository, generation, tasks)
		return err
	})
	return result, err
}

func activeGeneration(ctx context.Context, tx indexstore.ReadTx, repository string) (string, error) {
	if strings.TrimSpace(repository) == "" {
		return "", fmt.Errorf("repository is required")
	}
	generation, found, err := tx.ActiveGeneration(ctx, repository)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
	}
	return generation, nil
}

func taskReadEvidence(ctx context.Context, tx indexstore.ReadTx, repository, generation string, tasks []indexstore.TaskRecord) (TaskReadEvidence, error) {
	return taskReadEvidenceWithHierarchy(ctx, tx, repository, generation, tasks, nil)
}

func taskReadEvidenceWithHierarchy(ctx context.Context, tx indexstore.ReadTx, repository, generation string, tasks []indexstore.TaskRecord, proof *indexstore.HierarchyProof) (TaskReadEvidence, error) {
	records, err := tx.Coverage(ctx, repository)
	if err != nil {
		return TaskReadEvidence{}, err
	}
	gaps, err := tx.OpenGaps(ctx, repository)
	if err != nil {
		return TaskReadEvidence{}, err
	}
	coverage, reason := indexstore.AggregateCoverage(records, gaps)
	evidence := TaskReadEvidence{Repository: repository, GenerationID: generation, CoverageState: coverage, CoverageReason: reason,
		CoverageRecords: append([]indexstore.Coverage(nil), records...), OpenGaps: append([]indexstore.CoverageGap(nil), gaps...), Completeness: coverage}
	for _, task := range tasks {
		if coverageRank(task.MaterializerCompleteness) > coverageRank(evidence.Completeness) {
			evidence.Completeness = task.MaterializerCompleteness
		}
		if task.MissingSeedProvenance {
			evidence.MissingSeedProvenance = true
			if coverageRank(indexstore.CompletenessBoundedIncomplete) > coverageRank(evidence.Completeness) {
				evidence.Completeness = indexstore.CompletenessBoundedIncomplete
			}
		}
		evidence.PendingCount += task.PendingCount
	}
	if proof != nil {
		cloned := *proof
		evidence.HierarchyProof = &cloned
		if coverageRank(proof.Completeness) > coverageRank(evidence.Completeness) {
			evidence.Completeness = proof.Completeness
		}
		evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || proof.MissingSeedProvenance
		evidence.PendingCount += int(proof.PendingCount)
	}
	evidence.Authoritative = evidence.CoverageState == indexstore.CompletenessComplete &&
		evidence.Completeness == indexstore.CompletenessComplete && !evidence.MissingSeedProvenance && evidence.PendingCount == 0
	return evidence, nil
}

func canonicalReadTask(task indexstore.TaskRecord) (indexstore.TaskRecord, error) {
	canonical, err := indexstore.CanonicalTaskRecord(task)
	if err != nil {
		return indexstore.TaskRecord{}, fmt.Errorf("%w: canonicalize task projection: %v", indexstore.ErrIntegrityViolation, err)
	}
	mismatches := make([]string, 0, 11)
	for _, comparison := range []struct {
		name, actual, expected string
	}{
		{"snapshot", canonical.SnapshotDigest, task.SnapshotDigest},
		{"replay_basis", canonical.ReplayBasisDigest, task.ReplayBasisDigest},
		{"frontier", canonical.FrontierDigest, task.FrontierDigest},
		{"conflicts", canonical.ConflictsDigest, task.ConflictsDigest},
		{"dependencies", canonical.DependenciesDigest, task.DependenciesDigest},
		{"pending", canonical.PendingDigest, task.PendingDigest},
		{"comments", canonical.CommentsDigest, task.CommentsDigest},
		{"comment_revisions", canonical.CommentRevisionsDigest, task.CommentRevisionsDigest},
		{"query", canonical.QueryDigest, task.QueryDigest},
		{"projection_revision", canonical.ProjectionRevision, task.ProjectionRevision},
	} {
		if comparison.actual != comparison.expected {
			mismatches = append(mismatches, comparison.name)
		}
	}
	if !bytes.Equal(canonical.CheckpointJSON, task.CheckpointJSON) {
		mismatches = append(mismatches, "checkpoint_json")
	}
	if !equivalentReplayBasisJSON(canonical.ReplayBasisJSON, task.ReplayBasisJSON) {
		mismatches = append(mismatches, "replay_basis_json")
	}
	if len(mismatches) != 0 {
		return indexstore.TaskRecord{}, fmt.Errorf("%w: task projection fields disagree: %s", indexstore.ErrIntegrityViolation, strings.Join(mismatches, ", "))
	}
	return canonical, nil
}

func equivalentReplayBasisJSON(canonical, stored []byte) bool {
	if len(canonical) != 0 {
		return bytes.Equal(canonical, stored)
	}
	trimmed := bytes.TrimSpace(stored)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// DecodeTaskState decodes one projected task checkpoint and validates that its
// identity agrees with the projection row. It is exported so shared CLI
// application services decode task state through exactly this path instead of
// unmarshalling checkpoints themselves.
func DecodeTaskState(task indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	return decodeTaskState(task)
}

func decodeTaskState(task indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Repository != task.Key.Repository || checkpoint.Task.ID != task.Key.TaskID {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: task checkpoint identity disagrees with projection", indexstore.ErrIntegrityViolation)
	}
	return checkpoint.Task, nil
}

// decodeCompatibilityRevision reports the V2 material revision the winning
// checkpoint published for this task.
// decodeCheckpointRevisions reads the two revisions the winning checkpoint
// published: the V2 compatibility revision, and the causal frontier digest.
//
// Both are read straight off the checkpoint rather than recomputed from the
// projection, because both are compared against values a coordinator derives
// from its own authoritative state. A digest this index recomputed from its
// own normalised copy of the frontier would be a different value under any
// normalisation disagreement, and would refuse as stale a mutation that is not.
func decodeCheckpointRevisions(task indexstore.TaskRecord) (compatibility string, frontierDigest string, err error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		return "", "", fmt.Errorf("%w: decode task checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	return strings.TrimSpace(checkpoint.CompatibilityRevision), strings.TrimSpace(checkpoint.FrontierDigest), nil
}

func summarizeTaskAudit(inputs []indexstore.TaskAuditInput) TaskHistorySummary {
	summary := TaskHistorySummary{Total: len(inputs)}
	for _, input := range inputs {
		if input.Authorization == nil {
			summary.Unresolved++
		} else {
			switch input.Authorization.Resolution {
			case indexstore.AuthorizationAllowed:
				summary.Allowed++
			case indexstore.AuthorizationDenied:
				summary.Denied++
			default:
				summary.Unresolved++
			}
		}
		if input.Disposition != nil {
			switch input.Disposition.Disposition {
			case indexstore.DispositionApplied:
				summary.Applied++
			case indexstore.DispositionPendingParent:
				summary.Pending++
			default:
				summary.Rejected++
			}
		}
		if input.Event.CreatedAt > summary.LatestOccurredAt ||
			(input.Event.CreatedAt == summary.LatestOccurredAt && input.Event.EventID > summary.LatestEventID) {
			summary.LatestEventID = input.Event.EventID
			summary.LatestOccurredAt = input.Event.CreatedAt
			if input.Disposition != nil {
				summary.LatestDisposition = input.Disposition.Disposition
			} else {
				summary.LatestDisposition = ""
			}
		}
	}
	return summary
}

// ShowTask reads an enriched active task.
func (i *Indexer) ShowTask(ctx context.Context, key indexstore.TaskKey) (TaskShowResult, bool, error) {
	return ReadTaskShow(ctx, i.store, key)
}

// Tasks queries active task projections.
func (i *Indexer) Tasks(ctx context.Context, query indexstore.TaskQuery) (TaskQueryResult, error) {
	return ReadTasks(ctx, i.store, query)
}

// CountTasks counts active task projections.
func (i *Indexer) CountTasks(ctx context.Context, query indexstore.TaskQuery) (indexstore.TaskCountResult, error) {
	return CountTasks(ctx, i.store, query)
}

// SearchTasks searches active task projections.
func (i *Indexer) SearchTasks(ctx context.Context, query indexstore.SearchQuery) (TaskSearchResult, error) {
	return SearchTasks(ctx, i.store, query)
}
