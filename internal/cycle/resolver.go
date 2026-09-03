package cycle

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Resolver answers cycle questions from one index.
type Resolver struct{ store indexstore.Store }

// NewResolver builds a resolver over a store.
func NewResolver(store indexstore.Store) (*Resolver, error) {
	if store == nil {
		return nil, fmt.Errorf("cycle resolver requires an index store")
	}
	return &Resolver{store: store}, nil
}

// ResolveCurrent returns the cycle a stable coordinate names now, together with
// the evidence its record and its place in the scope's chain rest on.
func (r *Resolver) ResolveCurrent(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	return r.resolve(ctx, request, false, time.Time{})
}

// ResolveRevision returns one exact retained revision and proves it belongs to
// the requested cycle. A revision that resolves but names another cycle is an
// integrity failure, not a miss.
//
// It is the lookup a sequence pin is verified with: a successor names the exact
// revision of its predecessor that its author read, and that revision stays
// answerable after the predecessor has been revised.
func (r *Resolver) ResolveRevision(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	if strings.TrimSpace(request.EventID) == "" {
		return ResolutionDecision{}, fmt.Errorf("cycle revision lookup requires an event id")
	}
	return r.resolve(ctx, request, true, time.Time{})
}

// resolve reads one cycle from a single transaction snapshot.
func (r *Resolver) resolve(ctx context.Context, request ResolutionRequest, exact bool, at time.Time) (ResolutionDecision, error) {
	if r == nil || r.store == nil {
		return ResolutionDecision{}, fmt.Errorf("cycle resolver is unavailable")
	}
	repository := strings.TrimSpace(request.Repository)
	coordinate := strings.TrimSpace(request.Coordinate)
	if repository == "" || coordinate == "" {
		return ResolutionDecision{}, fmt.Errorf("cycle resolution requires a repository and a cycle coordinate")
	}
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		return ResolutionDecision{}, err
	}
	if key.Repository != repository {
		return ResolutionDecision{}, fmt.Errorf("cycle %s is not anchored in repository %s", coordinate, repository)
	}

	decision := ResolutionDecision{Repository: repository, Coordinate: coordinate}
	var record indexstore.CycleRecord
	var found, active bool
	var generation string
	err = r.store.View(ctx, func(tx indexstore.ReadTx) error {
		var viewErr error
		generation, active, viewErr = tx.ActiveGeneration(ctx, repository)
		if viewErr != nil || !active {
			return viewErr
		}
		if exact {
			record, found, viewErr = tx.CycleRevision(ctx, repository, generation, strings.TrimSpace(request.EventID))
			return viewErr
		}
		record, found, viewErr = tx.Cycle(ctx, key, generation)
		return viewErr
	})
	if err != nil {
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence = Evidence{
			RecordCompleteness: indexstore.CompletenessStale, SequenceCompleteness: indexstore.CompletenessStale,
			Reason: indexstore.ReasonProjectionUnavailable, Detail: err.Error(),
		}
		return decision, err
	}
	if !active {
		// A repository with no projection generation has answered nothing yet.
		// Saying so keeps it distinguishable from one that has been indexed and
		// holds no such cycle.
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence = Evidence{
			RecordCompleteness: indexstore.CompletenessStale, SequenceCompleteness: indexstore.CompletenessStale,
			Reason: indexstore.ReasonProjectionUnavailable, Detail: "repository has no active projection generation",
		}
		return decision, nil
	}
	decision.Evidence.Generation = generation
	if !found {
		decision.Resolution = indexstore.AuthorizationDenied
		decision.Evidence.RecordCompleteness = indexstore.CompletenessComplete
		decision.Evidence.SequenceCompleteness = indexstore.CompletenessComplete
		decision.Evidence.Reason = ReasonCycleAbsent
		decision.Evidence.Detail = "no cycle is projected for that coordinate"
		if exact {
			decision.Evidence.Reason = ReasonCycleRevisionUnknown
			decision.Evidence.Detail = "this workspace has not retained that cycle revision"
		}
		return decision, nil
	}
	if record.Coordinate != coordinate {
		// The row exists but belongs to a different root. A caller holding the
		// losing coordinate must be told its cycle is not canonical, not that it
		// does not exist.
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence.RecordCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.SequenceCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.Reason = ReasonCycleIdentityConflict
		decision.Evidence.Detail = fmt.Sprintf("the canonical cycle for this identity is %s", record.Coordinate)
		return decision, nil
	}

	decision.Found = true
	decision.Cycle = record.Cycle
	decision.EventID = record.EventID
	decision.PreviousEventID = record.PreviousEventID
	decision.Author, decision.CreatedAt = record.Author, record.CreatedAt
	decision.Phase = phaseAt(record.Cycle, at)
	decision.Evidence = evidenceFor(record, generation)
	if request.RequireComplete && !decision.Complete() {
		// A caller that is about to authorize something asked for settled
		// evidence, so partially authoritative data is unresolved rather than
		// returned with a qualification it might not read.
		decision.Resolution = indexstore.AuthorizationUnresolved
		if decision.Evidence.Reason == "" {
			decision.Evidence.Reason = indexstore.ReasonIncompleteCycleEvidence
		}
		if decision.Evidence.Detail == "" {
			decision.Evidence.Detail = "cycle evidence has not settled"
		}
		return decision, nil
	}
	decision.Resolution = indexstore.AuthorizationAllowed
	return decision, nil
}

// List returns projected cycles for one repository or scope in (scope,
// sequence, coordinate) order.
func (r *Resolver) List(ctx context.Context, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error) {
	if r == nil || r.store == nil {
		return nil, fmt.Errorf("cycle resolver is unavailable")
	}
	var records []indexstore.CycleRecord
	active := false
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		active = true
		records, e = tx.ListCycles(ctx, generation, query)
		return e
	})
	if err != nil {
		return nil, err
	}
	if !active {
		// An unprojected repository has answered nothing yet. Returning an empty
		// slice would report an authoritative empty schedule, which is the one
		// answer this workstream exists to keep distinguishable.
		return nil, fmt.Errorf("cycle projection is unavailable: repository %s has no active projection generation", query.Repository)
	}
	if records == nil {
		records = []indexstore.CycleRecord{}
	}
	return records, nil
}

// CurrentForScope returns the one cycle a scope is currently running.
//
// "Currently" is derived from the signed dates in each cycle's own time zone at
// the evaluation instant, so no event is published when a cycle starts and two
// readers of one generation agree.
//
// The answer is refused unless the whole scope has settled. That is stricter
// than looking at the current cycle alone, and deliberately so: an unresolved
// predecessor or a contested sequence anywhere in the chain means a cycle that
// would be current may not have arrived yet, and "there is no current cycle" and
// "the current cycle has not reached this workspace" are answers a caller about
// to assign work must not confuse.
func (r *Resolver) CurrentForScope(ctx context.Context, repository, team string, at time.Time, requireComplete bool) (ResolutionDecision, error) {
	if r == nil || r.store == nil {
		return ResolutionDecision{}, fmt.Errorf("cycle resolver is unavailable")
	}
	scope, err := protocol.CycleScope(strings.TrimSpace(repository), strings.TrimSpace(team))
	if err != nil {
		return ResolutionDecision{}, err
	}
	query := indexstore.CycleQuery{Repository: repository, Scope: scope, IncludeClosed: true}
	var records, pending []indexstore.CycleRecord
	var generation string
	active := false
	if err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		active = true
		records, e = tx.ListCycles(ctx, generation, query)
		if e != nil {
			return e
		}
		// Retained revisions are read too, because an identity whose only
		// revision is waiting for the revision it replaces has no projected
		// winner at all. Judging the scope by its projection alone would call it
		// settled while holding a signed cycle it cannot yet place.
		pending, e = tx.ListCycleRevisions(ctx, generation, query)
		return e
	}); err != nil {
		return ResolutionDecision{}, err
	}
	decision := ResolutionDecision{Repository: repository}
	decision.Evidence.Generation = generation
	decision.Evidence.RecordCompleteness = indexstore.CompletenessComplete
	decision.Evidence.SequenceCompleteness = indexstore.CompletenessComplete
	if !active {
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence.RecordCompleteness = indexstore.CompletenessStale
		decision.Evidence.SequenceCompleteness = indexstore.CompletenessStale
		decision.Evidence.Reason = indexstore.ReasonProjectionUnavailable
		decision.Evidence.Detail = "repository has no active projection generation"
		return decision, nil
	}

	unsettled := indexstore.ReasonCode("")
	for _, record := range records {
		if record.Completeness != indexstore.CompletenessComplete && unsettled == "" {
			unsettled = record.Reason
			if unsettled == "" {
				unsettled = record.ChainReason
			}
			if unsettled == "" {
				unsettled = indexstore.ReasonIncompleteCycleEvidence
			}
		}
	}
	for _, revision := range pending {
		// A rejected revision is a decided no and never settles, so it does not
		// qualify the scope. A pending one is evidence that has not arrived, and
		// it could still become a cycle current at this instant.
		if revision.Completeness == indexstore.CompletenessPendingParents && unsettled == "" {
			unsettled = revision.Reason
			if unsettled == "" {
				unsettled = indexstore.ReasonMissingParent
			}
		}
	}
	if unsettled != "" && requireComplete {
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence.RecordCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.SequenceCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.Reason = unsettled
		decision.Evidence.Detail = fmt.Sprintf("scope %s has not settled", scope)
		return decision, nil
	}

	var current []indexstore.CycleRecord
	for _, record := range records {
		if phaseAt(record.Cycle, at) == protocol.CyclePhaseCurrent {
			current = append(current, record)
		}
	}
	switch len(current) {
	case 0:
		decision.Resolution = indexstore.AuthorizationDenied
		decision.Evidence.Reason = ReasonCycleAbsent
		decision.Evidence.Detail = fmt.Sprintf("scope %s is running no cycle at that instant", scope)
		return decision, nil
	case 1:
	default:
		// Overlapping current cycles cannot happen in a settled chain, because
		// adjacency is enforced. Reaching this means the scope holds two chains,
		// so the question has no single answer and must not be given one.
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence.RecordCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.SequenceCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.Reason = ReasonCycleSequenceConflict
		decision.Evidence.Detail = fmt.Sprintf("scope %s has %d cycles current at that instant", scope, len(current))
		return decision, nil
	}

	record := current[0]
	decision.Found = true
	decision.Coordinate = record.Coordinate
	decision.Cycle = record.Cycle
	decision.EventID = record.EventID
	decision.Phase = protocol.CyclePhaseCurrent
	decision.Evidence = evidenceFor(record, record.ProjectionGeneration)
	if requireComplete && !decision.Complete() {
		decision.Resolution = indexstore.AuthorizationUnresolved
		if decision.Evidence.Reason == "" {
			decision.Evidence.Reason = indexstore.ReasonIncompleteCycleEvidence
		}
		return decision, nil
	}
	decision.Resolution = indexstore.AuthorizationAllowed
	return decision, nil
}

// evidenceFor separates the two ways a cycle row can be qualified.
//
// A cycle can be a well-formed successor of its own previous revision and still
// sit behind a gap in its scope's numbering. Reporting one number for both would
// leave a caller unable to tell which piece of evidence is missing, and
// therefore unable to tell whether waiting would help.
func evidenceFor(record indexstore.CycleRecord, generation string) Evidence {
	evidence := Evidence{
		Generation:           generation,
		RecordCompleteness:   indexstore.CompletenessComplete,
		SequenceCompleteness: indexstore.CompletenessComplete,
	}
	if record.ChainReason != "" {
		evidence.SequenceReason = record.ChainReason
		// The chain verdict decides its own completeness rather than inheriting
		// the row's. The row reports whichever qualification came first, so a
		// revision that is both waiting for its own predecessor and sitting
		// behind a rejected chain would otherwise report the rejection as
		// pending -- telling an operator to wait for something that will not
		// arrive.
		evidence.SequenceCompleteness = indexstore.CompletenessBoundedIncomplete
		if record.ChainReason == ReasonCyclePredecessorUnresolved {
			evidence.SequenceCompleteness = indexstore.CompletenessPendingParents
		}
	}
	if record.Reason != "" && record.Reason != record.ChainReason {
		evidence.RecordCompleteness = record.Completeness
		evidence.Reason = record.Reason
	}
	return evidence
}

// phaseAt derives a phase at an instant, defaulting to now when the caller
// supplied no evaluation time.
func phaseAt(payload protocol.CycleV1, at time.Time) protocol.CyclePhase {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return protocol.CyclePhaseAt(payload, at)
}

// PhaseAt is the exported evaluation used by readers so a CLI, an RPC, and the
// resolver cannot drift on what "current" means.
func PhaseAt(payload protocol.CycleV1, at time.Time) protocol.CyclePhase { return phaseAt(payload, at) }
