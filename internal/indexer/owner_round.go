package indexer

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// beginRepositoryRound binds one ingest pass to the projection generation that
// is active for the whole of that pass.
//
// Resolving the generation and taking the repository gate are one step because
// they were two: an owner that read the active generation first and took the
// read lock afterwards could be descheduled in between, have a rebuild activate
// a new generation under the write lock, and then write a whole fold into the
// generation that had just stopped being the answer -- reporting success for
// rows no reader would ever see. The generation is therefore re-read inside the
// read lock, which activation cannot enter, so the identifier the caller holds
// is the active one for as long as it holds the round.
//
// ensureActiveGeneration still runs first and outside the read lock, because it
// takes the same gate for writing when a repository has no generation at all.
// Nesting the two would deadlock.
//
// The returned function releases the round and must be deferred by the caller.
func (i *Indexer) beginRepositoryRound(ctx context.Context, repository string) (string, func(), error) {
	// Two passes, not a loop: the first pass creates the generation if the
	// repository has none, and the second exists only for the narrow window in
	// which a rebuild activated a different generation between the two steps --
	// which still leaves a generation active, so a third pass could not find
	// anything a second one did not.
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := i.ensureActiveGeneration(ctx, repository); err != nil {
			return "", nil, err
		}
		gate := i.repositoryGate(repository)
		gate.RLock()
		var generation string
		var found bool
		if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
			var e error
			generation, found, e = tx.ActiveGeneration(ctx, repository)
			return e
		}); err != nil {
			gate.RUnlock()
			return "", nil, err
		}
		if found {
			return generation, gate.RUnlock, nil
		}
		gate.RUnlock()
	}
	return "", nil, errIntegrity("active generation disappeared for " + repository)
}

// beginExclusiveRepositoryRound is beginRepositoryRound for a pass that rewrites
// a whole repository's projections rather than one identity's, and so must
// exclude concurrent ingests as well as activation.
//
// The generation is resolved inside the exclusive hold for the same reason the
// shared round resolves it inside the read hold: a generation read before the
// gate is a generation that may already have been replaced by the time the pass
// writes anything.
func (i *Indexer) beginExclusiveRepositoryRound(ctx context.Context, repository string) (string, func(), error) {
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := i.ensureActiveGeneration(ctx, repository); err != nil {
			return "", nil, err
		}
		gate := i.repositoryGate(repository)
		gate.Lock()
		var generation string
		var found bool
		if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
			var e error
			generation, found, e = tx.ActiveGeneration(ctx, repository)
			return e
		}); err != nil {
			gate.Unlock()
			return "", nil, err
		}
		if found {
			return generation, gate.Unlock, nil
		}
		gate.Unlock()
	}
	return "", nil, errIntegrity("active generation disappeared for " + repository)
}

// eventStanding is how one pass classifies one verified event: the disposition
// the index persists for it, and the reason code that qualifies it.
type eventStanding struct {
	disposition indexstore.EventDisposition
	reason      indexstore.ReasonCode
}

// status maps a standing onto the ingest vocabulary a caller sees.
func (s eventStanding) status() IngestStatus {
	switch s.disposition {
	case indexstore.DispositionPendingParent:
		return IngestQuarantined
	case indexstore.DispositionRejectedMaterializer:
		return IngestRejected
	default:
		return IngestApplied
	}
}

// settled reports whether the standing is one that no longer waits on evidence.
func (s eventStanding) settled() bool {
	return s.disposition != indexstore.DispositionPendingParent
}

// foldStanding is the standing every retained event of one folded unit has
// after the fold that just ran.
//
// It exists because a fold is not an incremental edit of one row: admitting one
// arrival can release, or invalidate, events that were classified rounds ago.
// An owner that persisted only the arriving event's disposition would leave the
// released ones recorded as still waiting for a parent they now have -- an
// audit trail that contradicts the projection it is supposed to explain.
type foldStanding struct {
	// order is deterministic so two runs that reclassify the same set write the
	// same rows in the same sequence.
	order    []string
	standing map[string]eventStanding
}

// lineageFoldStanding builds the standing of a lineage fold, which is the shape
// every replaceable entity family reduces to: a retained revision set, the
// subset waiting on an unobserved predecessor, and the subset that can never
// apply.
func lineageFoldStanding(retained []string, pending map[string]struct{}, rejected map[string]indexstore.ReasonCode) foldStanding {
	fold := foldStanding{standing: map[string]eventStanding{}}
	add := func(eventID string) {
		if eventID == "" {
			return
		}
		if _, seen := fold.standing[eventID]; seen {
			return
		}
		fold.order = append(fold.order, eventID)
		fold.standing[eventID] = lineageEventStanding(eventID, pending, rejected)
	}
	for _, eventID := range retained {
		add(eventID)
	}
	// A revision a fold refused can be absent from the retained set -- refusing
	// to canonicalize one is exactly the case where nothing is kept -- and its
	// classification still has to be recorded, so the qualified sets are walked
	// too rather than assumed to be subsets of what was retained.
	for eventID := range pending {
		add(eventID)
	}
	for eventID := range rejected {
		add(eventID)
	}
	sort.Strings(fold.order)
	return fold
}

// lineageEventStanding is the single classification rule every lineage family
// shares. It is one function so a new family cannot quietly disagree about what
// a pending or rejected revision means.
func lineageEventStanding(eventID string, pending map[string]struct{}, rejected map[string]indexstore.ReasonCode) eventStanding {
	if reason, isRejected := rejected[eventID]; isRejected {
		return eventStanding{disposition: indexstore.DispositionRejectedMaterializer, reason: reason}
	}
	if _, isPending := pending[eventID]; isPending {
		return eventStanding{disposition: indexstore.DispositionPendingParent, reason: indexstore.ReasonMissingParent}
	}
	return eventStanding{disposition: indexstore.DispositionApplied}
}

// withStanding records an explicitly classified event, for the families whose
// fold speaks its own outcome vocabulary rather than a pending/rejected pair.
func (f foldStanding) withStanding(eventID string, standing eventStanding) foldStanding {
	if eventID == "" {
		return f
	}
	if f.standing == nil {
		f.standing = map[string]eventStanding{}
	}
	if _, seen := f.standing[eventID]; !seen {
		f.order = append(f.order, eventID)
		sort.Strings(f.order)
	}
	f.standing[eventID] = standing
	return f
}

// of returns the standing of one event, defaulting to applied for an event the
// fold retained without qualifying.
func (f foldStanding) of(eventID string) eventStanding {
	if standing, found := f.standing[eventID]; found {
		return standing
	}
	return eventStanding{disposition: indexstore.DispositionApplied}
}

// ingestClassification is everything one owner pass decided about the events it
// re-qualified: the arriving event, and every other retained event whose
// standing this arrival may have changed.
//
// Owners that interpret exactly one event carry no siblings; the type is the
// same either way so the persistence step cannot be written to handle only one
// of the two cases.
type ingestClassification struct {
	incoming eventStanding
	siblings []indexstore.DispositionRecord
}

// classifyIngest resolves one fold's standing into the records the write step
// persists.
//
// Sibling verified inputs are read here rather than reconstructed from the
// retained projection rows because a disposition is bound to the repository and
// team the signed event declared, and a fold's reduced view of a revision does
// not carry either. Reading them is cheap: the retained set is one identity's
// or one scope's revisions, which is the same set the fold already walked.
func (i *Indexer) classifyIngest(ctx context.Context, generation string, event indexstore.ValidEventRecord, fold foldStanding, appliedAt time.Time) (ingestClassification, error) {
	class := ingestClassification{incoming: fold.of(event.EventID)}
	siblings := make([]string, 0, len(fold.order))
	for _, eventID := range fold.order {
		if eventID != event.EventID {
			siblings = append(siblings, eventID)
		}
	}
	if len(siblings) == 0 {
		return class, nil
	}
	records := make([]indexstore.ValidEventRecord, 0, len(siblings))
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		records = records[:0]
		for _, eventID := range siblings {
			record, found, err := tx.ValidEvent(ctx, eventID)
			if err != nil {
				return err
			}
			if !found {
				// A retained revision with no verified input is the incoming
				// event's own first appearance in some families, and nothing to
				// reclassify in any of them.
				continue
			}
			records = append(records, record)
		}
		return nil
	}); err != nil {
		return ingestClassification{}, err
	}
	for _, record := range records {
		standing := fold.of(record.EventID)
		class.siblings = append(class.siblings, indexstore.DispositionRecord{
			Repository: record.Repository, GenerationID: generation, EventID: record.EventID,
			Team: record.TeamCoordinate, Disposition: standing.disposition, Reason: standing.reason,
			AppliedAt: appliedAt,
		})
	}
	return class, nil
}

// writeClassification persists one pass's whole classification: the arriving
// event and every sibling it re-qualified.
func writeClassification(ctx context.Context, tx indexstore.WriteTx, event indexstore.ValidEventRecord, generation string, appliedAt time.Time, class ingestClassification) error {
	if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
		Repository: event.Repository, GenerationID: generation, EventID: event.EventID,
		Team: event.TeamCoordinate, Disposition: class.incoming.disposition,
		Reason: class.incoming.reason, AppliedAt: appliedAt,
	}); err != nil {
		return err
	}
	for _, sibling := range class.siblings {
		if sibling.EventID == event.EventID {
			continue
		}
		if err := tx.SetDisposition(ctx, sibling); err != nil {
			return err
		}
	}
	return nil
}

// persistFoldStandings writes the disposition of every event one fold
// classified, for the owners whose fold necessarily runs after its inputs are
// already retained.
//
// It exists so that a refold triggered by something other than an arrival --
// a dependent coordinate released by a revision that named it, a whole
// repository re-derived after its policy changed -- keeps the recorded
// dispositions in step with the projection it just rewrote. A refold that
// updated rows and left dispositions behind would leave the audit trail saying
// one thing and the projection another, which is the same defect whichever
// event triggered it.
func (i *Indexer) persistFoldStandings(ctx context.Context, generation string, fold foldStanding, appliedAt time.Time) ([]indexstore.DispositionRecord, error) {
	if len(fold.order) == 0 {
		return nil, nil
	}
	records := make([]indexstore.DispositionRecord, 0, len(fold.order))
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		records = records[:0]
		for _, eventID := range fold.order {
			event, found, err := tx.ValidEvent(ctx, eventID)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			standing := fold.of(eventID)
			records = append(records, indexstore.DispositionRecord{
				Repository: event.Repository, GenerationID: generation, EventID: event.EventID,
				Team: event.TeamCoordinate, Disposition: standing.disposition, Reason: standing.reason,
				AppliedAt: appliedAt,
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, record := range records {
			if err := tx.SetDisposition(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return records, nil
}

// closeStandingGaps closes the coverage gaps of every event a refold settled.
//
// closeGap already treats a gap that was never opened as success, so any error
// returned here is a real write failure that left a gap open. Because open gaps
// feed the repository completeness verdict, it is surfaced rather than dropped.
func (i *Indexer) closeStandingGaps(ctx context.Context, records []indexstore.DispositionRecord) error {
	var err error
	for _, record := range records {
		if record.Disposition == indexstore.DispositionPendingParent {
			continue
		}
		err = errors.Join(err,
			i.closeGap(ctx, eventGapID(record.EventID, "authorization")),
			i.closeGap(ctx, eventGapID(record.EventID, "pending")))
	}
	return err
}

// singleEventClassification is the classification of an owner that interprets
// exactly one event and folds no retained set.
func singleEventClassification(disposition indexstore.EventDisposition) ingestClassification {
	return ingestClassification{incoming: eventStanding{disposition: disposition}}
}

// closeSettledGaps closes the coverage gaps of every event this pass settled.
//
// The arriving event and the siblings it released are treated alike: a gap is
// an open question about one event, and the question is answered the moment the
// fold stops waiting on evidence for it -- whether that happened because the
// event just arrived or because the evidence it was waiting for did.
//
// Gaps are closed after the projection transaction commits, not inside it,
// because closing a gap that was never opened is not an error here and must not
// roll back the projection.
func (i *Indexer) closeSettledGaps(ctx context.Context, eventID string, class ingestClassification) error {
	var err error
	if class.incoming.settled() {
		err = errors.Join(err, i.closeGap(ctx, eventGapID(eventID, "authorization")))
	}
	for _, sibling := range class.siblings {
		if sibling.Disposition == indexstore.DispositionPendingParent {
			continue
		}
		err = errors.Join(err,
			i.closeGap(ctx, eventGapID(sibling.EventID, "authorization")),
			i.closeGap(ctx, eventGapID(sibling.EventID, "pending")))
	}
	return err
}
