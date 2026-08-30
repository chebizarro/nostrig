package indexer

import (
	"bytes"
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ProjectionComparison is the operational-metadata-free deterministic view of
// one task projection.
type ProjectionComparison struct {
	Present                bool                    `json:"present"`
	SnapshotDigest         string                  `json:"snapshot_digest,omitempty"`
	ConflictsDigest        string                  `json:"conflicts_digest,omitempty"`
	FrontierDigest         string                  `json:"frontier_digest,omitempty"`
	ReplayBasisDigest      string                  `json:"replay_basis_digest,omitempty"`
	DependenciesDigest     string                  `json:"dependencies_digest,omitempty"`
	PendingDigest          string                  `json:"pending_digest,omitempty"`
	CommentsDigest         string                  `json:"comments_digest,omitempty"`
	CommentRevisionsDigest string                  `json:"comment_revisions_digest,omitempty"`
	ProjectionRevision     string                  `json:"projection_revision,omitempty"`
	Completeness           indexstore.Completeness `json:"completeness,omitempty"`
	MissingSeedProvenance  bool                    `json:"missing_seed_provenance,omitempty"`
}

// TaskRebuildComparison compares active and staging deterministic projections.
type TaskRebuildComparison struct {
	Task       indexstore.TaskKey   `json:"task"`
	Active     ProjectionComparison `json:"active"`
	Staging    ProjectionComparison `json:"staging"`
	Equivalent bool                 `json:"equivalent"`
}

func projectionComparison(record indexstore.TaskRecord, present bool) ProjectionComparison {
	if !present {
		return ProjectionComparison{}
	}
	return ProjectionComparison{
		Present: true, SnapshotDigest: record.SnapshotDigest,
		ConflictsDigest: record.ConflictsDigest, FrontierDigest: record.FrontierDigest,
		ReplayBasisDigest: record.ReplayBasisDigest, DependenciesDigest: record.DependenciesDigest,
		PendingDigest: record.PendingDigest, CommentsDigest: record.CommentsDigest,
		CommentRevisionsDigest: record.CommentRevisionsDigest, ProjectionRevision: record.ProjectionRevision,
		Completeness: record.MaterializerCompleteness, MissingSeedProvenance: record.MissingSeedProvenance,
	}
}

func compareTaskProjection(key indexstore.TaskKey, active indexstore.TaskRecord, activeFound bool, staging indexstore.TaskRecord, stagingFound bool) TaskRebuildComparison {
	left := projectionComparison(active, activeFound)
	right := projectionComparison(staging, stagingFound)
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return TaskRebuildComparison{Task: key, Active: left, Staging: right, Equivalent: bytes.Equal(leftJSON, rightJSON)}
}
