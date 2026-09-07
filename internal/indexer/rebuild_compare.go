package indexer

import (
	"bytes"
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ProjectionComparison is the operational-metadata-free deterministic view of one task projection.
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
	QueryDigest            string                  `json:"query_digest,omitempty"`
	ProjectionRevision     string                  `json:"projection_revision,omitempty"`
	Completeness           indexstore.Completeness `json:"completeness,omitempty"`
	MissingSeedProvenance  bool                    `json:"missing_seed_provenance,omitempty"`
}

type TaskRebuildComparison struct {
	Task    indexstore.TaskKey   `json:"task"`
	Active  ProjectionComparison `json:"active"`
	Staging ProjectionComparison `json:"staging"`
	// ActiveUnreadable records that the SERVED row could not be read as
	// canonical, which is a different fact from it being absent or different.
	// A rebuild proceeds anyway -- that is how a corrupt projection is repaired
	// -- and the nondeterminism guard cannot fire on a comparison where one side
	// was never readable.
	ActiveUnreadable bool `json:"active_unreadable,omitempty"`
	Equivalent       bool `json:"equivalent"`
}

type MemoryProjectionComparison struct {
	Present               bool                    `json:"present"`
	SnapshotDigest        string                  `json:"snapshot_digest,omitempty"`
	FrontierDigest        string                  `json:"frontier_digest,omitempty"`
	ReplayBasisDigest     string                  `json:"replay_basis_digest,omitempty"`
	PendingDigest         string                  `json:"pending_digest,omitempty"`
	ProjectionDigest      string                  `json:"projection_digest,omitempty"`
	Deleted               bool                    `json:"deleted,omitempty"`
	StateDigest           string                  `json:"state_digest,omitempty"`
	Completeness          indexstore.Completeness `json:"completeness,omitempty"`
	MissingSeedProvenance bool                    `json:"missing_seed_provenance,omitempty"`
}

type MemoryRebuildComparison struct {
	Memory     indexstore.MemoryKey       `json:"memory"`
	Active     MemoryProjectionComparison `json:"active"`
	Staging    MemoryProjectionComparison `json:"staging"`
	Equivalent bool                       `json:"equivalent"`
}

func projectionComparison(record indexstore.TaskRecord, present bool) ProjectionComparison {
	if !present {
		return ProjectionComparison{}
	}
	return ProjectionComparison{Present: true, SnapshotDigest: record.SnapshotDigest, ConflictsDigest: record.ConflictsDigest,
		FrontierDigest: record.FrontierDigest, ReplayBasisDigest: record.ReplayBasisDigest,
		DependenciesDigest: record.DependenciesDigest, PendingDigest: record.PendingDigest,
		CommentsDigest: record.CommentsDigest, CommentRevisionsDigest: record.CommentRevisionsDigest,
		QueryDigest: record.QueryDigest, ProjectionRevision: record.ProjectionRevision, Completeness: record.MaterializerCompleteness,
		MissingSeedProvenance: record.MissingSeedProvenance}
}

func memoryProjectionComparison(record indexstore.MemoryRecord, present bool) MemoryProjectionComparison {
	if !present {
		return MemoryProjectionComparison{}
	}
	return MemoryProjectionComparison{Present: true, SnapshotDigest: record.SnapshotDigest,
		FrontierDigest: record.FrontierDigest, ReplayBasisDigest: record.ReplayBasisDigest,
		PendingDigest: record.PendingDigest, ProjectionDigest: record.ProjectionDigest,
		Deleted: record.Snapshot.Deleted, StateDigest: record.Snapshot.StateDigest,
		Completeness: record.Completeness, MissingSeedProvenance: record.MissingSeedProvenance}
}

func compareTaskProjection(key indexstore.TaskKey, active indexstore.TaskRecord, activeFound bool, staging indexstore.TaskRecord, stagingFound bool) TaskRebuildComparison {
	left, right := projectionComparison(active, activeFound), projectionComparison(staging, stagingFound)
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return TaskRebuildComparison{Task: key, Active: left, Staging: right, Equivalent: bytes.Equal(leftJSON, rightJSON)}
}

func compareMemoryProjection(key indexstore.MemoryKey, active indexstore.MemoryRecord, activeFound bool, staging indexstore.MemoryRecord, stagingFound bool) MemoryRebuildComparison {
	left, right := memoryProjectionComparison(active, activeFound), memoryProjectionComparison(staging, stagingFound)
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return MemoryRebuildComparison{Memory: key, Active: left, Staging: right, Equivalent: bytes.Equal(leftJSON, rightJSON)}
}

// IntakeProjectionComparison is one generation's answer about one intake, with
// operational metadata removed.
//
// The applied policy revision is part of the comparison rather than excluded
// from it. Two generations that reached different dispositions because they
// derived admission against different policy revisions have not shown
// nondeterminism -- they have shown a mixed policy epoch, which is a different
// bug and must be attributable rather than blamed on the fold.
type IntakeProjectionComparison struct {
	Present              bool   `json:"present"`
	ProjectionDigest     string `json:"projection_digest,omitempty"`
	State                string `json:"state,omitempty"`
	Disposition          string `json:"disposition,omitempty"`
	BaselineDisposition  string `json:"baseline_disposition,omitempty"`
	AppliedPolicyEventID string `json:"applied_policy_event_id,omitempty"`
	Completeness         string `json:"completeness,omitempty"`
}

// IntakeRebuildComparison is the activation-blocking equivalence result for one
// intake coordinate.
type IntakeRebuildComparison struct {
	Coordinate string                     `json:"coordinate"`
	Active     IntakeProjectionComparison `json:"active"`
	Staging    IntakeProjectionComparison `json:"staging"`
	Equivalent bool                       `json:"equivalent"`
}
