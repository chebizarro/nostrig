package hygiene

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// indexProofSchema versions the canonical digest body. Changing any field in
// the proof body requires a new schema string so old and new tokens can never
// be compared as if they proved the same facts.
const indexProofSchema = "manifest.hygiene-index-proof.v1"

// snapshotTask is one canonical task fact set captured inside the single
// repository read transaction.
type snapshotTask struct {
	Key                   indexstore.TaskKey
	State                 protocol.TaskStateV3
	ProjectionRevision    string
	FrontierDigest        string
	Completeness          indexstore.Completeness
	MissingSeedProvenance bool
	PendingCount          int
	Activity              TaskActivity
}

// repositorySnapshot is everything a hygiene report may derive from the index.
// All of it is captured in exactly one generation-consistent transaction, so
// no report ever combines facts observed in different states.
type repositorySnapshot struct {
	Repository   string
	GenerationID string
	Tasks        []snapshotTask
	Evidence     ReportEvidence
}

type proofTask struct {
	TaskID                string                  `json:"task_id"`
	ProjectionRevision    string                  `json:"projection_revision"`
	FrontierDigest        string                  `json:"frontier_digest"`
	Completeness          indexstore.Completeness `json:"completeness"`
	MissingSeedProvenance bool                    `json:"missing_seed_provenance"`
	PendingCount          int                     `json:"pending_count"`
}

type proofGap struct {
	ID            string                `json:"id"`
	Reason        indexstore.ReasonCode `json:"reason"`
	DetailsDigest string                `json:"details_digest"`
}

type proofBody struct {
	Schema         string                  `json:"schema"`
	Repository     string                  `json:"repository"`
	GenerationID   string                  `json:"generation_id"`
	CoverageState  indexstore.Completeness `json:"coverage_state"`
	CoverageReason indexstore.ReasonCode   `json:"coverage_reason"`
	Tasks          []proofTask             `json:"tasks"`
	Gaps           []proofGap              `json:"gaps"`
}

// loadRepositorySnapshot captures the active generation, every task projection,
// repository-wide activity, and coverage evidence in one store transaction.
func (s Service) loadRepositorySnapshot(ctx context.Context, repository string) (repositorySnapshot, error) {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return repositorySnapshot{}, fmt.Errorf("repository is required")
	}
	if s.Store == nil {
		return repositorySnapshot{}, fmt.Errorf("index store is required")
	}
	limits := s.Limits.normalized()
	snapshot := repositorySnapshot{Repository: repository, Tasks: []snapshotTask{}}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
		}
		record, found, err := tx.Generation(ctx, repository, generation)
		if err != nil {
			return err
		}
		if !found || record.Status != indexstore.GenerationActive {
			return fmt.Errorf("%w: active generation %s is not usable", indexstore.ErrRevisionUnavailable, generation)
		}
		snapshot.GenerationID = generation

		projection, err := tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		if err != nil {
			return err
		}
		if len(projection.Tasks) > limits.MaxTasks {
			return fmt.Errorf("%w: repository %s has %d task projections", indexstore.ErrHygieneScanLimit, repository, len(projection.Tasks))
		}
		activity, err := tx.ListTaskActivity(ctx, repository, generation, limits.MaxTasks)
		if err != nil {
			return err
		}
		if len(activity) != len(projection.Tasks) {
			return fmt.Errorf("%w: %d activity rows disagree with %d task projections",
				indexstore.ErrIntegrityViolation, len(activity), len(projection.Tasks))
		}

		tasks := make([]snapshotTask, 0, len(projection.Tasks))
		for index, task := range projection.Tasks {
			row := activity[index]
			if row.TaskKey != task.Key || row.ProjectionRevision != task.ProjectionRevision {
				return fmt.Errorf("%w: activity identity disagrees with task projection for %s",
					indexstore.ErrIntegrityViolation, task.Key.TaskID)
			}
			state, err := decodeTaskState(task)
			if err != nil {
				return err
			}
			tasks = append(tasks, snapshotTask{
				Key: task.Key, State: state, ProjectionRevision: task.ProjectionRevision,
				FrontierDigest: task.FrontierDigest, Completeness: task.MaterializerCompleteness,
				MissingSeedProvenance: task.MissingSeedProvenance, PendingCount: task.PendingCount,
				Activity: deriveActivity(state.UpdatedAt, row.LatestAppliedOperationAt, state.CreatedAt),
			})
		}
		snapshot.Tasks = tasks

		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		snapshot.Evidence, err = buildEvidence(repository, generation, tasks, coverage, gaps)
		return err
	})
	if err != nil {
		return repositorySnapshot{}, err
	}
	return snapshot, nil
}

func buildEvidence(repository, generation string, tasks []snapshotTask,
	coverage []indexstore.Coverage, gaps []indexstore.CoverageGap) (ReportEvidence, error) {
	state, reason := indexstore.AggregateCoverage(coverage, gaps)
	evidence := ReportEvidence{
		Repository: repository, GenerationID: generation,
		CoverageState: state, CoverageReason: reason,
		CoverageRecords: append([]indexstore.Coverage{}, coverage...),
		OpenGaps:        append([]indexstore.CoverageGap{}, gaps...),
		Completeness:    state, TaskCount: len(tasks),
	}
	for _, task := range tasks {
		if completenessRank(task.Completeness) > completenessRank(evidence.Completeness) {
			evidence.Completeness = task.Completeness
		}
		if task.MissingSeedProvenance {
			evidence.MissingSeedProvenance = true
			if completenessRank(indexstore.CompletenessBoundedIncomplete) > completenessRank(evidence.Completeness) {
				evidence.Completeness = indexstore.CompletenessBoundedIncomplete
			}
		}
		evidence.PendingCount += task.PendingCount
	}
	evidence.Authoritative = evidence.CoverageState == indexstore.CompletenessComplete &&
		evidence.Completeness == indexstore.CompletenessComplete &&
		!evidence.MissingSeedProvenance && evidence.PendingCount == 0
	token, err := indexProofToken(evidence, tasks, gaps)
	if err != nil {
		return ReportEvidence{}, err
	}
	evidence.IndexProofToken = token
	return evidence, nil
}

// indexProofToken digests exactly the facts a hygiene report is entitled to
// combine. Two reports sharing a token observed the same repository state.
func indexProofToken(evidence ReportEvidence, tasks []snapshotTask, gaps []indexstore.CoverageGap) (string, error) {
	body := proofBody{
		Schema: indexProofSchema, Repository: evidence.Repository, GenerationID: evidence.GenerationID,
		CoverageState: evidence.CoverageState, CoverageReason: evidence.CoverageReason,
		Tasks: make([]proofTask, 0, len(tasks)), Gaps: make([]proofGap, 0, len(gaps)),
	}
	for _, task := range tasks {
		body.Tasks = append(body.Tasks, proofTask{
			TaskID: task.Key.TaskID, ProjectionRevision: task.ProjectionRevision,
			FrontierDigest: task.FrontierDigest, Completeness: task.Completeness,
			MissingSeedProvenance: task.MissingSeedProvenance, PendingCount: task.PendingCount,
		})
	}
	for _, gap := range gaps {
		canonical, err := indexstore.CanonicalJSON(gap.DetailsJSON)
		if err != nil {
			return "", fmt.Errorf("%w: canonicalize coverage gap %s: %v", indexstore.ErrIntegrityViolation, gap.ID, err)
		}
		body.Gaps = append(body.Gaps, proofGap{ID: gap.ID, Reason: gap.Reason, DetailsDigest: indexstore.DigestBytes(canonical)})
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	canonical, err := indexstore.CanonicalJSON(encoded)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(canonical), nil
}

func decodeTaskState(task indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task checkpoint for %s: %v",
			indexstore.ErrCorruptCanonicalJSON, task.Key.TaskID, err)
	}
	if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Repository != task.Key.Repository ||
		checkpoint.Task.ID != task.Key.TaskID {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: task checkpoint identity disagrees with projection for %s",
			indexstore.ErrIntegrityViolation, task.Key.TaskID)
	}
	return checkpoint.Task, nil
}

func completenessRank(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessComplete:
		return 1
	default:
		return 4
	}
}
