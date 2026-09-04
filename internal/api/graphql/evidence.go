package graphql

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// IndexGapV1 is one open coverage gap as the API reports it.
type IndexGapV1 struct {
	ID       string
	Reason   string
	OpenedAt Long
}

// IndexEvidenceV1 is the single top-level qualification every result carries.
type IndexEvidenceV1 struct {
	Repository   string
	GenerationID string
	// IndexRevision equals GenerationID in v1. It is a separate field because
	// the contract promises an index revision, and inventing a second digest
	// for a thing the index already names would be a semantic model this facade
	// has no business owning.
	IndexRevision         string
	InputSetDigest        string
	GenerationStatus      string
	GenerationMode        string
	Coverage              string
	CoverageReason        string
	Completeness          string
	MissingSeedProvenance bool
	PendingCount          int32
	OpenGaps              []IndexGapV1
	Authoritative         bool
}

// IndexSnapshotV1 is the active-generation observation a read is bracketed by.
type IndexSnapshotV1 struct {
	Repository     string
	GenerationID   string
	Record         indexstore.GenerationRecord
	RecordFound    bool
	Coverage       indexstore.Completeness
	CoverageReason indexstore.ReasonCode
	OpenGaps       []indexstore.CoverageGap
}

// ResultEvidence is what one landed service proved about its own answer.
type ResultEvidence struct {
	// GenerationID is the generation the service named, when it named one. An
	// empty value means the service does not report a generation, not that it
	// agreed with the snapshot.
	GenerationID          string
	Completeness          indexstore.Completeness
	MissingSeedProvenance bool
	PendingCount          int
	Authoritative         bool
	// AuthoritativeKnown distinguishes "the service said not authoritative"
	// from "the service does not report authority", so a family that reports
	// nothing cannot be rendered as having reported false.
	AuthoritativeKnown bool
}

// TaskResultEvidence lifts the indexer's own read evidence into the shape the
// consistency guard merges.
func TaskResultEvidence(evidence indexer.TaskReadEvidence) ResultEvidence {
	return ResultEvidence{
		GenerationID: evidence.GenerationID, Completeness: evidence.Completeness,
		MissingSeedProvenance: evidence.MissingSeedProvenance, PendingCount: evidence.PendingCount,
		Authoritative: evidence.Authoritative, AuthoritativeKnown: true,
	}
}

// ReadConsistencyGuard brackets one resolver with an active-generation
// observation before and after the landed service runs.
//
// It exists because the landed services each open their own transaction. A
// resolver that called two of them, or that called one while a rebuild
// activated a new generation, could otherwise assemble one result out of two
// projections and report it beside evidence describing only one. Rewriting
// every landed service around a shared transaction abstraction would be a far
// larger change with the same effect on the wire; discarding a result that
// spans generations achieves it here.
type ReadConsistencyGuard struct {
	Store indexstore.Store
}

// Begin observes the active generation and its coverage in one snapshot.
func (g ReadConsistencyGuard) Begin(ctx context.Context, repository string) (IndexSnapshotV1, error) {
	if g.Store == nil {
		return IndexSnapshotV1{}, apiError(CodeUnavailable, "this deployment has no index store")
	}
	snapshot := IndexSnapshotV1{Repository: repository, OpenGaps: []indexstore.CoverageGap{}}
	err := g.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return apiError(CodeUnavailable,
				fmt.Sprintf("repository %s has no active projection generation", repository))
		}
		snapshot.GenerationID = generation
		record, recordFound, err := tx.Generation(ctx, repository, generation)
		if err != nil {
			return err
		}
		snapshot.Record, snapshot.RecordFound = record, recordFound
		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		snapshot.Coverage, snapshot.CoverageReason = indexstore.AggregateCoverage(coverage, gaps)
		snapshot.OpenGaps = append([]indexstore.CoverageGap(nil), gaps...)
		return nil
	})
	if err != nil {
		return IndexSnapshotV1{}, classify(err)
	}
	return snapshot, nil
}

// Finish rereads the active generation and renders the evidence for the result.
//
// A generation change between Begin and Finish, or a result naming a generation
// other than the observed one, discards the data: a page half of which came
// from a replaced projection is not a slightly stale page, it is two answers
// spliced together.
func (g ReadConsistencyGuard) Finish(ctx context.Context, snapshot IndexSnapshotV1, result ResultEvidence) (IndexEvidenceV1, error) {
	if g.Store == nil {
		return IndexEvidenceV1{}, apiError(CodeUnavailable, "this deployment has no index store")
	}
	if result.GenerationID != "" && result.GenerationID != snapshot.GenerationID {
		return IndexEvidenceV1{}, apiError(CodeStaleIndexSnapshot, fmt.Sprintf(
			"result was read from generation %s but the query was opened against %s; retry the query",
			result.GenerationID, snapshot.GenerationID))
	}
	var current string
	err := g.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, snapshot.Repository)
		if err != nil {
			return err
		}
		if !found {
			return apiError(CodeUnavailable, fmt.Sprintf(
				"repository %s lost its active projection generation during this query", snapshot.Repository))
		}
		current = generation
		return nil
	})
	if err != nil {
		return IndexEvidenceV1{}, classify(err)
	}
	if current != snapshot.GenerationID {
		return IndexEvidenceV1{}, apiError(CodeStaleIndexSnapshot, fmt.Sprintf(
			"the active generation changed from %s to %s during this query; retry the query",
			snapshot.GenerationID, current))
	}
	return renderEvidence(snapshot, result)
}

func renderEvidence(snapshot IndexSnapshotV1, result ResultEvidence) (IndexEvidenceV1, error) {
	evidence := IndexEvidenceV1{
		Repository: snapshot.Repository, GenerationID: snapshot.GenerationID,
		IndexRevision: snapshot.GenerationID, InputSetDigest: snapshot.Record.InputSetDigest,
		GenerationStatus: string(snapshot.Record.Status), GenerationMode: string(snapshot.Record.Mode),
		Coverage: string(snapshot.Coverage), CoverageReason: string(snapshot.CoverageReason),
		Completeness:          string(snapshot.Coverage),
		MissingSeedProvenance: result.MissingSeedProvenance,
		PendingCount:          int32(result.PendingCount),
		OpenGaps:              make([]IndexGapV1, 0, len(snapshot.OpenGaps)),
	}
	for _, gap := range snapshot.OpenGaps {
		evidence.OpenGaps = append(evidence.OpenGaps, IndexGapV1{
			ID: gap.ID, Reason: string(gap.Reason), OpenedAt: Long(gap.OpenedAt.UTC().Unix()),
		})
	}
	if result.Completeness != "" && completenessRank(result.Completeness) > completenessRank(snapshot.Coverage) {
		evidence.Completeness = string(result.Completeness)
	}
	evidence.Authoritative = snapshot.Coverage == indexstore.CompletenessComplete &&
		indexstore.Completeness(evidence.Completeness) == indexstore.CompletenessComplete &&
		!evidence.MissingSeedProvenance && evidence.PendingCount == 0
	if result.AuthoritativeKnown && !result.Authoritative {
		evidence.Authoritative = false
	}
	if !snapshot.RecordFound {
		// The generation is active but its record is absent, so this projection
		// cannot say which durable input set it was built from. Reporting the
		// data with the digest silently blank would be a claim of provenance
		// this service cannot make.
		evidence.Authoritative = false
		return evidence, apiError(CodeIntegrityViolation, fmt.Sprintf(
			"generation %s of repository %s has no generation record, so its input set cannot be proven",
			snapshot.GenerationID, snapshot.Repository))
	}
	return evidence, nil
}

// completenessRank orders the shared completeness vocabulary from settled to
// least settled, so merging two qualifications always keeps the weaker one.
func completenessRank(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessComplete:
		return 0
	case indexstore.CompletenessPendingParents:
		return 1
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessBoundedIncomplete:
		return 3
	default:
		return 1
	}
}
