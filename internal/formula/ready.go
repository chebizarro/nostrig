package formula

import (
	"context"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

type MoleculeReadyResult struct {
	Schema         string                    `json:"schema"`
	Repository     string                    `json:"repository"`
	GenerationID   string                    `json:"generation_id"`
	SnapshotToken  string                    `json:"snapshot_token"`
	PolicyRevision string                    `json:"policy_revision"`
	RunEventID     string                    `json:"run_event_id"`
	RunRevision    uint64                    `json:"run_revision"`
	EvaluatedAt    string                    `json:"evaluated_at"`
	Completeness   indexstore.Completeness   `json:"completeness"`
	Gaps           []dependency.ReadinessGap `json:"gaps"`
	RunID          string                    `json:"run_id"`
	PlanDigest     string                    `json:"plan_digest"`
	Ready          []MoleculeStepProgress    `json:"ready"`
	Excluded       []MoleculeStepProgress    `json:"excluded"`
}

func (s RunService) Ready(ctx context.Context, request MoleculeProgressRequest) (MoleculeReadyResult, error) {
	progress, err := s.Progress(ctx, request)
	if err != nil {
		return MoleculeReadyResult{}, err
	}
	result := MoleculeReadyResult{Schema: "nostrig.molecule-ready.v1", Repository: progress.Repository,
		GenerationID: progress.GenerationID, SnapshotToken: progress.SnapshotToken, PolicyRevision: progress.PolicyRevision,
		RunEventID: progress.RunEventID, RunRevision: progress.RunRevision, EvaluatedAt: progress.EvaluatedAt.Format("2006-01-02T15:04:05Z07:00"),
		Completeness: progress.Completeness, Gaps: append([]dependency.ReadinessGap{}, progress.Gaps...), RunID: progress.RunID,
		PlanDigest: progress.PlanDigest, Ready: []MoleculeStepProgress{}, Excluded: []MoleculeStepProgress{}}
	for _, step := range progress.Steps {
		if step.Ready && progress.State != MoleculeStatePreparing && progress.State != MoleculeStatePartial && progress.State != MoleculeStateExpired && progress.State != MoleculeStateBurning && progress.State != MoleculeStateBurned && progress.State != MoleculeStateInvalid {
			result.Ready = append(result.Ready, step)
		} else {
			result.Excluded = append(result.Excluded, step)
		}
	}
	return result, nil
}
