package cycle

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// IndexstoreTaskSnapshotSource enumerates a cycle's members from the active
// generation of one index.
//
// Membership lives only in each task's own scalar cycle_id, so this is a query
// over tasks rather than a read of anything the cycle stores. That is the whole
// point: there is no member list to disagree with the tasks.
type IndexstoreTaskSnapshotSource struct{ Store indexstore.Store }

func (s IndexstoreTaskSnapshotSource) CycleMembers(ctx context.Context, repository, coordinate string) ([]MemberTask, string, bool, error) {
	if s.Store == nil {
		return nil, "", false, fmt.Errorf("cycle task evidence is unavailable")
	}
	var members []MemberTask
	var generation string
	complete := false
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		complete = true
		// The scan is paged because MaxCycleMemberScan is a bound on the whole
		// snapshot, not on one query: a store enforces its own page size, and
		// asking for the whole bound in a single call is a request no store has
		// to honour. Reading page by page keeps the bound meaning what it says
		// while leaving the refusal below in place.
		cursor := ""
		for {
			page, e := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{
				Repository: repository, CycleIDs: []string{coordinate},
				// Deleted tasks are read deliberately. A task deleted inside a
				// cycle is an exclusion the velocity record has to state, and a
				// query that hid it would silently shrink the denominator.
				IncludeDeleted: true, Limit: cycleMemberPageSize, Cursor: cursor,
			})
			if e != nil {
				return e
			}
			for _, record := range page.Tasks {
				state, decodeErr := TaskStateFromRecord(record)
				if decodeErr != nil {
					return decodeErr
				}
				members = append(members, MemberTask{
					TaskID: record.Key.TaskID, State: state,
					FrontierDigest: record.FrontierDigest,
					Frontier:       append([]string(nil), record.Frontier...),
					Completeness:   record.MaterializerCompleteness,
				})
			}
			if page.NextCursor == "" {
				return nil
			}
			if len(members) >= MaxCycleMemberScan {
				// More members than a close snapshot can carry means the answer
				// would be a prefix of the truth, and a prefix signed as a
				// velocity fact is worse than no answer.
				complete = false
				members = nil
				return nil
			}
			cursor = page.NextCursor
		}
	})
	if err != nil {
		return nil, "", false, err
	}
	sort.Slice(members, func(a, b int) bool { return members[a].TaskID < members[b].TaskID })
	return members, generation, complete, nil
}

// ClosePlan is the decided close of one cycle: the revision to sign and the
// evidence it was derived from.
type ClosePlan struct {
	// Revision is the terminal cycle payload, ready to be canonicalized, built
	// into an entity, and signed by the caller.
	Revision protocol.CycleV1
	Snapshot Snapshot
	// StartScope is the start-instant companion reading, present when the
	// evidence source can replay membership at a past instant.
	//
	// It is beside the revision and not inside it. §5.3.3 fixes every aggregate
	// a close signs at one cutoff, so folding a start-instant measurement into
	// close_snapshot would change what manifest.cycle.v1 means for readers who
	// were promised the cutoff reading. The extension travels under its own
	// schema, and a workspace that ignores it still gets exactly the close it
	// got before.
	StartScope *protocol.CycleStartScopeV1
}

// PlanClose derives the terminal revision of one cycle from authoritative
// evidence.
//
// The caller signs what this returns and the service re-derives it from its own
// index before publishing, so a velocity record is a statement both sides
// computed rather than one side asserted. Unproven coverage refuses here, before
// anything is signed: a close is terminal, and a number signed over partial
// evidence could never be corrected.
func PlanClose(ctx context.Context, source TaskSnapshotSource, current protocol.CycleV1, currentEventID string, closedAt time.Time, at time.Time) (ClosePlan, error) {
	if current.Closed() {
		return ClosePlan{}, fmt.Errorf("cycle %s is already closed", current.CycleCoordinate)
	}
	phase := protocol.CyclePhaseAt(current, at)
	if phase == protocol.CyclePhaseUpcoming {
		// Closing a cycle that has not started would sign a velocity record for
		// a timebox in which no work could have happened.
		return ClosePlan{}, fmt.Errorf("cycle %s has not started yet", current.CycleCoordinate)
	}
	snapshot, err := ReadSnapshot(ctx, source, current.Repository, current.CycleCoordinate)
	if err != nil {
		return ClosePlan{}, err
	}
	facts, err := CloseSnapshot(snapshot, closedAt.UTC().Unix())
	if err != nil {
		return ClosePlan{}, err
	}
	revision := current
	revision.Action = protocol.CycleActionClose
	revision.PreviousEventID = currentEventID
	revision.CloseSnapshot = &facts
	revision.RolloverIntent = nil
	canonical, err := protocol.CanonicalCycleV1(revision)
	if err != nil {
		return ClosePlan{}, err
	}
	plan := ClosePlan{Revision: canonical, Snapshot: snapshot}
	// A source that can replay membership answers the start-instant question
	// too. A source that cannot closes the cycle exactly as it always did:
	// the start scope is an additional reading, never a precondition for
	// signing the close.
	if replay, ok := source.(StartScopeSource); ok {
		start, err := ReadStartScope(ctx, replay, current, snapshot.Members)
		if err != nil {
			return ClosePlan{}, err
		}
		record, err := StartScopeRecord(start, currentEventID, snapshot.Members)
		if err != nil {
			return ClosePlan{}, err
		}
		plan.StartScope = &record
	}
	return plan, nil
}

// VerifyCloseFacts proves a submitted close revision states the same facts this
// workspace derives from its own evidence.
//
// It compares the digests rather than the numbers because the digest covers the
// facts and every aggregate derived from them, so a snapshot whose totals were
// adjusted after the fact cannot present itself as the same reading. The closed
// instant is excluded from the comparison: it is the author's, not the index's.
//
// The submitter's evidence_generation is excluded too, and for a stronger
// reason than convenience. A coordinator maintains its own index and rebuilds
// it on its own schedule, so its generation identifier never equals the
// caller's -- not occasionally, but never, because the identifier ends in the
// nanosecond the rebuild started. Requiring equality here meant every
// caller-signed close was refused by every coordinator that did not happen to
// share the caller's workspace. What must agree is the evidence: the frontier
// the numbers were read at, and the facts digest over the numbers themselves.
// Those are content, and two workspaces holding the same signed events derive
// them identically.
func VerifyCloseFacts(derived, submitted protocol.CycleCloseSnapshotV1) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("close snapshot pins a different evidence frontier than this workspace observes")
	}
	// The submitted digest is recomputed over the submitted snapshot before it is
	// compared. Comparing the two digests alone would accept inflated aggregates
	// carrying an honest digest copied from somewhere else -- the digest has to
	// be proven to describe the numbers it travels with, not just to match. It
	// covers every derived field, so an edited exclusion tally or a trimmed
	// frontier is caught here too.
	recomputed, err := factsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("close snapshot's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("close snapshot states velocity facts this workspace does not derive from the same evidence")
	}
	return nil
}
