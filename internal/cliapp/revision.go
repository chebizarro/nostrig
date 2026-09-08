package cliapp

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ResolvedRevision is one task's canonical identity plus the revision a
// mutation must be built on.
type ResolvedRevision struct {
	Identifier ResolvedTaskIdentifier
	// BaseEventID is the revision a mutation is based on, as the coordinator
	// identifies it. A mutation that omits it cannot be checked for concurrent
	// writes.
	BaseEventID string
	// FrontierDigest is the causal frontier digest the winning checkpoint
	// published. It is the second, optional concurrency token: BaseEventID is
	// normally the compatibility revision, which is deliberately blind to
	// V3-only state, so a mutation that writes a V3-only field must cite this
	// as well or it has no concurrency protection at all
	// (docs/designs/compatibility-revision-cas-contract.md).
	//
	// It is empty for a projection with no checkpoint, in which case there is
	// no V3 state to protect and no token to send.
	FrontierDigest string
	Evidence       indexer.TaskReadEvidence
}

// ResolveRevisionRequest asks for the current revision of one task.
type ResolveRevisionRequest struct {
	Repository string
	Identifier string
	// Asserted, when non-empty, must equal the revision the index reports.
	// It lets a caller state the revision it believes it is editing, so a
	// stale assumption fails locally instead of racing at the coordinator.
	Asserted string
}

// ResolveRevision resolves an identifier and loads its current revision.
//
// Revision acquisition deliberately requires authoritative evidence and offers
// no --allow-incomplete escape: basing a write on an index that is known to be
// missing operations would silently discard whatever it has not yet seen. An
// incomplete index therefore fails before anything is published.
func (r *Runtime) ResolveRevision(ctx context.Context, store indexstore.Store, request ResolveRevisionRequest) (ResolvedRevision, error) {
	resolved, err := r.ResolveTaskIdentifier(ctx, store, ResolveTaskIdentifierRequest{
		Repository: request.Repository, Identifier: request.Identifier,
	})
	if err != nil {
		return ResolvedRevision{}, err
	}
	show, found, err := indexer.ReadTaskShow(ctx, store, resolved.Key)
	if err != nil {
		return ResolvedRevision{}, err
	}
	if !found {
		return ResolvedRevision{}, NotFound("task_not_found",
			fmt.Errorf("task %s is not present in the active generation", resolved.Key.TaskID))
	}
	if err := QualifyEvidence(show.Evidence, false); err != nil {
		return ResolvedRevision{}, Incomplete("revision_evidence_incomplete",
			"sync the index; a mutation must not be based on incomplete evidence",
			fmt.Errorf("cannot resolve the current revision of %s: %w", resolved.Key.TaskID, err))
	}
	revision := strings.TrimSpace(show.ProjectionRevision)
	if revision == "" {
		return ResolvedRevision{}, Incomplete("revision_unavailable",
			"sync the index so the task has a projected revision",
			fmt.Errorf("task %s has no projection revision", resolved.Key.TaskID))
	}
	// An explicit assertion is checked locally so a caller editing a revision
	// it has already seen move on cannot publish against the newer one.
	if asserted := strings.TrimSpace(request.Asserted); asserted != "" && asserted != revision {
		return ResolvedRevision{}, Conflict(ReasonRevisionMismatch, fmt.Errorf(
			"task %s is at revision %s, not the asserted %s", resolved.Key.TaskID, revision, asserted))
	}
	// The base a mutation carries is the compatibility revision the winning
	// checkpoint published, not this index's own projection digest. The two
	// identify the same state, but only the first is one a coordinator can
	// recompute from its authoritative V2 projection: a coordinator asked to
	// check a digest over V3 completeness, protocol, and materializer versions
	// could only ever refuse it as stale. A projection with no checkpoint has
	// no such revision to cite and keeps the index revision.
	base := revision
	if compatibility := strings.TrimSpace(show.CompatibilityRevision); compatibility != "" {
		base = compatibility
	}
	return ResolvedRevision{
		Identifier:     resolved,
		BaseEventID:    base,
		FrontierDigest: strings.TrimSpace(show.FrontierDigest),
		Evidence:       show.Evidence,
	}, nil
}

// ResolveEdgeRemoval finds the single edge a bd `dep remove` refers to.
//
// An ambiguous match fails closed rather than removing an arbitrary edge: the
// caller named a relationship, and silently picking one of several would drop a
// dependency the operator still believes exists.
func (r *Runtime) ResolveEdgeRemoval(ctx context.Context, store indexstore.Store, repository, source, target, relation, edgeID string) (ResolvedRevision, string, error) {
	revision, err := r.ResolveRevision(ctx, store, ResolveRevisionRequest{
		Repository: repository, Identifier: source,
	})
	if err != nil {
		return ResolvedRevision{}, "", err
	}
	if explicit := strings.TrimSpace(edgeID); explicit != "" {
		return revision, explicit, nil
	}

	show, found, err := indexer.ReadTaskShow(ctx, store, revision.Identifier.Key)
	if err != nil {
		return ResolvedRevision{}, "", err
	}
	if !found {
		return ResolvedRevision{}, "", NotFound("task_not_found",
			fmt.Errorf("task %s is not present in the active generation", revision.Identifier.Key.TaskID))
	}

	// The target is resolved through the same alias machinery as the source so
	// `bd dep remove bd-1 bd-2` works with either identifier form.
	wantTarget := strings.TrimPrefix(strings.TrimSpace(target), "task:")
	if wantTarget != "" {
		if resolvedTarget, targetErr := r.ResolveTaskIdentifier(ctx, store, ResolveTaskIdentifierRequest{
			Repository: repository, Generation: revision.Identifier.Generation, Identifier: wantTarget,
		}); targetErr == nil {
			wantTarget = resolvedTarget.Key.TaskID
		}
	}
	wantRelation := strings.ToLower(strings.TrimSpace(relation))

	var matches []string
	for _, edge := range show.Task.Dependencies {
		if wantTarget != "" && strings.TrimPrefix(edge.Target, "task:") != wantTarget {
			continue
		}
		if wantRelation != "" && strings.ToLower(edge.Type) != wantRelation {
			continue
		}
		matches = append(matches, edge.EdgeID)
	}
	switch len(matches) {
	case 0:
		return ResolvedRevision{}, "", NotFound("edge_not_found", fmt.Errorf(
			"no dependency edge on %s matches target %q and type %q",
			revision.Identifier.Key.TaskID, target, relation))
	case 1:
		return revision, matches[0], nil
	default:
		return ResolvedRevision{}, "", &OutcomeError{
			Kind: ErrorConflict, Code: "ambiguous_edge", Ambiguous: true,
			Remediation: "pass --edge-id to name exactly one edge",
			Err: fmt.Errorf("%d dependency edges on %s match target %q and type %q",
				len(matches), revision.Identifier.Key.TaskID, target, relation),
		}
	}
}
