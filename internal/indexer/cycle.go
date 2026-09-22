package indexer

import (
	"context"
	"sort"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// cycleOwner serializes one cycle scope. The unit is the scope rather than the
// cycle because sequence eligibility crosses coordinates: admitting cycle 7
// requires reading cycle 6, which is a different identity in the same scope, and
// two concurrent ingests folding overlapping views of one chain could otherwise
// write two disagreeing answers. The repository gate remains the outer boundary,
// so a generation cannot activate while a scope is mid-fold.
type cycleOwner struct{ mu sync.Mutex }

// processCycle projects one caller-signed cycle.
//
// The projection is a fold over every retained authorized revision in the whole
// scope, not an incremental edit of one row. That is what makes it independent
// of arrival order in both dimensions: a revision whose declared predecessor
// revision has not been observed is retained and left pending, and a cycle whose
// numbered predecessor has not been observed is retained and left pending, and
// either one's later arrival releases everything behind it without a special
// replay path.
func (i *Indexer) processCycle(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.CycleV1, attempt uint64) (IngestResult, error) {
	decision := i.decideCycle(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key, err := indexstore.CycleKeyForCoordinate(payload.CycleCoordinate)
	if err != nil {
		return IngestResult{}, err
	}
	if key.Repository != event.Repository || entity.Type != protocol.EntityCycle {
		return IngestResult{}, errIntegrity("cycle identity disagrees with its entity")
	}
	if entity.Scope != key.Scope {
		return IngestResult{}, errIntegrity("cycle entity scope disagrees with its coordinate")
	}
	owner := i.cycleOwner(key.Repository, key.Scope)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: generation, Cycle: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions, projected []indexstore.CycleRecord
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{
			Repository: key.Repository, Scope: key.Scope, IncludeClosed: true,
		})
		if e != nil {
			return e
		}
		projected, e = tx.ListCycles(ctx, generation, indexstore.CycleQuery{
			Repository: key.Repository, Scope: key.Scope, IncludeClosed: true,
		})
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldCycleScope(replaceCycleRevision(revisions, candidate), candidate)
	class, err := i.classifyIngest(ctx, generation, event, cycleStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()
	current := map[indexstore.CycleKey]indexstore.CycleRecord{}
	for _, record := range projected {
		current[record.Key] = record
	}

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutCycleRevision(ctx, revision); err != nil {
				return err
			}
		}
		// Every winner in the scope is written, not only the incoming cycle's:
		// one arrival can release or invalidate every cycle numbered after it,
		// and a projection that updated only the row that arrived would leave
		// the rest of the chain describing evidence that no longer holds.
		for _, winner := range fold.winners {
			existing, found := current[winner.Key]
			expected := uint64(0)
			if found {
				if existing.ProjectionDigest == winner.ProjectionDigest {
					continue
				}
				expected = existing.RowRevision
			}
			if _, err := tx.ReplaceCycleProjection(ctx, winner, expected); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	for _, winner := range fold.winners {
		if winner.Key == key {
			projectionDigest = winner.ProjectionDigest
		}
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

// cycleScopeFold is the deterministic result of reducing one scope's retained
// revisions: the current revision of each identity, qualified by both its own
// lineage and the scope's sequence chain.
type cycleScopeFold struct {
	// winners is ordered by (sequence, coordinate) so a caller writing them back
	// touches rows in one stable order.
	winners  []indexstore.CycleRecord
	retained []indexstore.CycleRecord
	pending  map[string]struct{}
	rejected map[string]indexstore.ReasonCode
}

// foldCycleScope reduces every retained revision of one cycle scope.
//
// It runs in two stages because a cycle has two independent ways of being
// unsettled. Stage one is per identity and is exactly the lineage fold every
// other replaceable entity family uses: a root declares no predecessor
// revision, and any other revision is eligible only if the revision it replaces
// is itself eligible, is superseded by it in replaceable order, and permits the
// succession. Stage two is per scope: the winners of stage one are placed in
// the sequence chain, which is what makes cycle numbering an event-expressible
// fact rather than a database counter.
//
// Keeping them separate is what lets the projection say which one is missing. A
// cycle can be a perfectly good successor of its own previous revision and still
// sit behind a gap in its scope's numbering, and an operator told only
// "incomplete" could not act on either.
func foldCycleScope(revisions []indexstore.CycleRecord, incoming indexstore.CycleRecord) cycleScopeFold {
	unique := map[string]indexstore.CycleRecord{}
	for _, revision := range revisions {
		unique[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		unique[incoming.EventID] = incoming
	}
	byKey := map[indexstore.CycleKey][]indexstore.CycleRecord{}
	for _, revision := range unique {
		byKey[revision.Key] = append(byKey[revision.Key], revision)
	}

	fold := cycleScopeFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	lineage := map[indexstore.CycleKey]cycleLineageFold{}
	for _, key := range sortedCycleKeys(byKey) {
		lineage[key] = foldCycleLineage(byKey[key])
	}

	// Stage two runs over the lineage winners in ascending sequence order, so a
	// cycle's predecessor is always decided before the cycle that pins it.
	standings := resolveCycleChain(lineage, unique)

	for _, key := range sortedCycleKeys(byKey) {
		identity := lineage[key]
		standing := standings[key]
		for _, revision := range identity.retained {
			qualified := revision
			if identity.hasWinner && revision.EventID == identity.winner.EventID {
				qualified = applyCycleStanding(revision, standing)
			}
			canonical, err := indexstore.CanonicalCycleRecord(qualified)
			if err != nil {
				fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
				continue
			}
			canonical.RowRevision = revision.RowRevision
			fold.retained = append(fold.retained, canonical)
		}
		for eventID := range identity.pending {
			fold.pending[eventID] = struct{}{}
		}
		for eventID, reason := range identity.rejected {
			fold.rejected[eventID] = reason
		}
		if !identity.hasWinner {
			continue
		}
		winner := applyCycleStanding(identity.winner, standing)
		canonical, err := indexstore.CanonicalCycleRecord(winner)
		if err != nil {
			fold.rejected[identity.winner.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = identity.winner.RowRevision
		fold.winners = append(fold.winners, canonical)
		// The chain's verdict is reported for the winning event, because that is
		// the revision the chain was evaluated against.
		switch standing.disposition {
		case cycleChainPending:
			fold.pending[identity.winner.EventID] = struct{}{}
		case cycleChainRejected:
			fold.rejected[identity.winner.EventID] = standing.reason
		}
	}
	sort.Slice(fold.winners, func(a, b int) bool {
		if fold.winners[a].Cycle.Sequence != fold.winners[b].Cycle.Sequence {
			return fold.winners[a].Cycle.Sequence < fold.winners[b].Cycle.Sequence
		}
		return fold.winners[a].Coordinate < fold.winners[b].Coordinate
	})
	sort.Slice(fold.retained, func(a, b int) bool {
		if fold.retained[a].CreatedAt != fold.retained[b].CreatedAt {
			return fold.retained[a].CreatedAt < fold.retained[b].CreatedAt
		}
		return fold.retained[a].EventID < fold.retained[b].EventID
	})
	return fold
}

// cycleLineageFold is stage one's result for one cycle identity.
type cycleLineageFold struct {
	winner    indexstore.CycleRecord
	hasWinner bool
	retained  []indexstore.CycleRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
	// eligible records which of this identity's revisions could legitimately be
	// current. A superseded revision stays eligible -- it was simply outranked --
	// which is what lets a sequence pin name an older revision and still resolve.
	eligible map[string]struct{}
}

// foldCycleLineage reduces the retained revisions of one cycle identity.
//
// Two revisions may legitimately extend the same predecessor -- that is
// ordinary concurrent editing -- and the winner is the one a relay would keep.
// Two roots are different: they are two authors claiming one identity, and only
// one of them can be the cycle every task's cycle_id resolves to. The loser is
// retained and marked rather than dropped, because a caller holding the loser's
// coordinate needs to be told its cycle is not canonical, not that it does not
// exist.
func foldCycleLineage(revisions []indexstore.CycleRecord) cycleLineageFold {
	byEvent := map[string]indexstore.CycleRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	ordered := make([]indexstore.CycleRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	// The canonical root is decided before eligibility so a lineage hanging off
	// a losing root is refused for the identity conflict rather than for a
	// missing predecessor it does have.
	rootCoordinate := ""
	for _, revision := range ordered {
		if revision.PreviousEventID != "" {
			continue
		}
		if rootCoordinate == "" || revision.Coordinate < rootCoordinate {
			// Roots are compared by coordinate, not by time: the coordinate is
			// what every task's cycle_id names, so which root wins must not
			// depend on which one a workspace happened to see first.
			rootCoordinate = revision.Coordinate
		}
	}

	fold := cycleLineageFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
		eligible: map[string]struct{}{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := cycleRevisionEligibility(revision, byEvent, eligible, rootCoordinate)
		qualified := revision
		switch reason {
		case "":
			eligible[revision.EventID] = true
			fold.eligible[revision.EventID] = struct{}{}
			qualified.Completeness = indexstore.CompletenessComplete
			qualified.Reason = ""
			qualified.ChainReason = ""
		case indexstore.ReasonMissingParent:
			fold.pending[revision.EventID] = struct{}{}
			qualified.Completeness = indexstore.CompletenessPendingParents
			qualified.Reason = reason
		default:
			fold.rejected[revision.EventID] = reason
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = reason
		}
		fold.retained = append(fold.retained, qualified)
		if reason != "" {
			continue
		}
		if !fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, qualified.CreatedAt, qualified.EventID) {
			fold.winner, fold.hasWinner = qualified, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		// A revision waiting for its predecessor could still supersede the
		// current winner once that predecessor arrives, so the projection is
		// qualified rather than reported as settled.
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
	}
	return fold
}

// cycleRevisionEligibility reports why a revision cannot be its identity's
// current revision, or "" when it can.
func cycleRevisionEligibility(revision indexstore.CycleRecord, all map[string]indexstore.CycleRecord, eligible map[string]bool, rootCoordinate string) indexstore.ReasonCode {
	if rootCoordinate != "" && revision.Coordinate != rootCoordinate {
		return indexstore.ReasonCycleIdentityConflict
	}
	if revision.PreviousEventID == "" {
		return ""
	}
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		// The predecessor is pending, rejected, or from a losing root; a
		// successor cannot be more settled than the revision it replaces.
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		// A revision that loses replaceable resolution to the revision it claims
		// to replace could never be observed as current.
		return indexstore.ReasonCycleSuccessionInvalid
	}
	if err := protocol.ValidateCycleRevisionSuccession(predecessor.Cycle, revision.Cycle); err != nil {
		return indexstore.ReasonCycleSuccessionInvalid
	}
	return ""
}

// cycleChainDisposition is stage two's verdict for one identity.
type cycleChainDisposition string

const (
	cycleChainSettled  cycleChainDisposition = "settled"
	cycleChainPending  cycleChainDisposition = "pending"
	cycleChainRejected cycleChainDisposition = "rejected"
)

type cycleChainStanding struct {
	disposition cycleChainDisposition
	reason      indexstore.ReasonCode
}

// resolveCycleChain places every identity's winning revision in its scope's
// sequence chain.
//
// The chain is resolved in three passes rather than one because a conflict is
// only visible after every candidate has been placed. Pass one asks whether each
// cycle's own pin resolves; pass two finds sequences claimed by more than one
// eligible cycle; pass three propagates any non-settled verdict forward, because
// a cycle whose predecessor is contested or missing is not settled either, no
// matter how well-formed its own pin is.
func resolveCycleChain(lineage map[indexstore.CycleKey]cycleLineageFold, revisions map[string]indexstore.CycleRecord) map[indexstore.CycleKey]cycleChainStanding {
	type candidate struct {
		key    indexstore.CycleKey
		record indexstore.CycleRecord
	}
	candidates := make([]candidate, 0, len(lineage))
	byCoordinate := map[string]indexstore.CycleKey{}
	// pinnable is every revision a successor may legitimately name: one that its
	// own identity's lineage found eligible. A pin at a losing root's revision,
	// or at one that lost succession, names a revision no reader will ever treat
	// as that cycle -- so it can never be the predecessor a chain rests on.
	pinnable := map[string]struct{}{}
	pendingRevisions := map[string]struct{}{}
	for key, identity := range lineage {
		for eventID := range identity.eligible {
			pinnable[eventID] = struct{}{}
		}
		for eventID := range identity.pending {
			pendingRevisions[eventID] = struct{}{}
		}
		if !identity.hasWinner {
			continue
		}
		candidates = append(candidates, candidate{key: key, record: identity.winner})
		byCoordinate[identity.winner.Coordinate] = key
	}
	sort.Slice(candidates, func(a, b int) bool {
		if candidates[a].record.Cycle.Sequence != candidates[b].record.Cycle.Sequence {
			return candidates[a].record.Cycle.Sequence < candidates[b].record.Cycle.Sequence
		}
		return candidates[a].record.Coordinate < candidates[b].record.Coordinate
	})

	standings := map[indexstore.CycleKey]cycleChainStanding{}
	for _, entry := range candidates {
		standings[entry.key] = cycleChainEligibility(entry.record, revisions, pinnable, pendingRevisions)
	}

	// Two eligible cycles claiming one sequence are two equally signed
	// statements. A deterministic order keeps readers agreeing on what to show,
	// but neither is authoritative: choosing one would make a fork invisible.
	settledBySequence := map[uint32][]indexstore.CycleKey{}
	contestedSequences := map[uint32]bool{}
	for _, entry := range candidates {
		switch standings[entry.key].disposition {
		case cycleChainSettled:
			settledBySequence[entry.record.Cycle.Sequence] = append(settledBySequence[entry.record.Cycle.Sequence], entry.key)
		case cycleChainPending:
			// A pending claimant has not been refused -- its predecessor simply
			// has not arrived. If it later resolves it will contest this number,
			// so a settled claimant sharing it is not settled either. This is the
			// sequence-level form of the lineage rule that a pending revision
			// qualifies the winner it might yet supersede.
			contestedSequences[entry.record.Cycle.Sequence] = true
		}
	}
	for sequence, keys := range settledBySequence {
		if len(keys) < 2 && !contestedSequences[sequence] {
			continue
		}
		for _, key := range keys {
			if len(keys) > 1 {
				standings[key] = cycleChainStanding{
					disposition: cycleChainRejected, reason: indexstore.ReasonCycleSequenceConflict,
				}
				continue
			}
			standings[key] = cycleChainStanding{
				disposition: cycleChainPending, reason: indexstore.ReasonCyclePredecessorUnresolved,
			}
		}
	}

	for _, entry := range candidates {
		if standings[entry.key].disposition != cycleChainSettled {
			continue
		}
		predecessor := entry.record.Cycle.PredecessorCycle
		if predecessor == "" {
			continue
		}
		predecessorKey, known := byCoordinate[predecessor]
		if !known {
			continue
		}
		switch standings[predecessorKey].disposition {
		case cycleChainSettled:
		case cycleChainRejected:
			// A cycle behind a contested or invalid predecessor inherits the
			// predecessor's verdict rather than reporting itself settled: the
			// number it claims depends on a number nobody has agreed on.
			standings[entry.key] = cycleChainStanding{
				disposition: cycleChainRejected, reason: standings[predecessorKey].reason,
			}
		default:
			standings[entry.key] = cycleChainStanding{
				disposition: cycleChainPending, reason: indexstore.ReasonCyclePredecessorUnresolved,
			}
		}
	}
	return standings
}

// cycleChainEligibility reports whether one cycle's own sequence pin resolves
// against the retained revision it names.
//
// The pinned revision is looked up by exact event ID rather than by the
// predecessor's current revision, because the pin is a statement about what the
// author read. That the two agree at all is guaranteed by the succession rules:
// a cycle's schedule, zone, cooldown, and sequence are immutable across its own
// revisions, so any retained revision of the predecessor answers the adjacency
// question identically.
func cycleChainEligibility(record indexstore.CycleRecord, revisions map[string]indexstore.CycleRecord, pinnable, pendingRevisions map[string]struct{}) cycleChainStanding {
	payload := record.Cycle
	if payload.Sequence == protocol.MinCycleSequence {
		return cycleChainStanding{disposition: cycleChainSettled}
	}
	pinned, ok := revisions[payload.PredecessorEventID]
	if !ok {
		return cycleChainStanding{
			disposition: cycleChainPending, reason: indexstore.ReasonCyclePredecessorUnresolved,
		}
	}
	if _, pending := pendingRevisions[payload.PredecessorEventID]; pending {
		// The pinned revision exists but its own lineage has not settled, so it
		// is not yet a revision of anything. Waiting is the honest answer.
		return cycleChainStanding{
			disposition: cycleChainPending, reason: indexstore.ReasonCyclePredecessorUnresolved,
		}
	}
	if _, eligible := pinnable[payload.PredecessorEventID]; !eligible {
		// The pinned revision lost its own identity: a losing root, or a
		// succession the lineage refused. No reader will ever treat it as that
		// cycle, so a chain resting on it can never settle.
		return cycleChainStanding{
			disposition: cycleChainRejected, reason: indexstore.ReasonCycleChainInvalid,
		}
	}
	if pinned.Coordinate != payload.PredecessorCycle {
		return cycleChainStanding{
			disposition: cycleChainRejected, reason: indexstore.ReasonCycleChainInvalid,
		}
	}
	if pinned.Cycle.Sequence+1 != payload.Sequence {
		return cycleChainStanding{
			disposition: cycleChainRejected, reason: indexstore.ReasonCycleSequenceGap,
		}
	}
	if err := protocol.ValidateCycleSequenceSuccessor(pinned.Cycle, payload); err != nil {
		return cycleChainStanding{
			disposition: cycleChainRejected, reason: indexstore.ReasonCycleChainInvalid,
		}
	}
	return cycleChainStanding{disposition: cycleChainSettled}
}

// applyCycleStanding qualifies a lineage winner with the scope chain's verdict.
// A lineage qualification is never overwritten by a settled chain: a revision
// waiting for its own predecessor stays pending even when its number is
// uncontested.
func applyCycleStanding(record indexstore.CycleRecord, standing cycleChainStanding) indexstore.CycleRecord {
	out := record
	out.ChainReason = ""
	switch standing.disposition {
	case cycleChainPending:
		out.ChainReason = standing.reason
		if out.Completeness == indexstore.CompletenessComplete {
			out.Completeness = indexstore.CompletenessPendingParents
			out.Reason = standing.reason
		}
	case cycleChainRejected:
		out.ChainReason = standing.reason
		if out.Completeness == indexstore.CompletenessComplete {
			out.Completeness = indexstore.CompletenessBoundedIncomplete
			out.Reason = standing.reason
		}
	}
	return out
}

// cycleStanding is the scope fold reduced to the shared classification every
// entity owner persists: what this fold now says about every revision it
// retained, not only about the one that arrived.
func cycleStanding(fold cycleScopeFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func cycleDisposition(fold cycleScopeFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := cycleStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// replaceCycleRevision drops any stored copy of the incoming revision so the
// freshly canonicalized record is the one folded.
func replaceCycleRevision(revisions []indexstore.CycleRecord, incoming indexstore.CycleRecord) []indexstore.CycleRecord {
	out := make([]indexstore.CycleRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == incoming.EventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

func sortedCycleKeys[T any](values map[indexstore.CycleKey]T) []indexstore.CycleKey {
	keys := make([]indexstore.CycleKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Scope != keys[b].Scope {
			return keys[a].Scope < keys[b].Scope
		}
		return keys[a].ID < keys[b].ID
	})
	return keys
}
