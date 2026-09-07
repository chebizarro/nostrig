package indexer

import "time"

// BoundedFutureAdmissionSkew is the default bound on how far ahead of this
// index's own clock a replaceable event's created_at may sit and still be
// retained.
//
// Five minutes is not a fresh number. It is the same window
// protocol.MaxSecurityClockSkewSeconds gives a live command and
// taskfabric.DefaultTriageSkew gives a triage decision, so an honest signer
// whose clock runs fast is tolerated by exactly as much here as everywhere
// else, and an operator reading three refusals does not have to hold three
// numbers.
const BoundedFutureAdmissionSkew = 5 * time.Minute

// supersededByCreatedAt reports whether a kind resolves to one winner per
// coordinate, with created_at deciding which revision that is.
//
// That is the whole precondition for the guard. A replaceable coordinate's
// current revision is the retained one with the highest created_at (event ID
// breaking ties) -- see foldSavedViewLineage, selectCheckpointCandidate,
// formulaOwner, and every other per-coordinate fold in this package. So a
// signer who dates an event a year ahead does not merely publish a stale
// revision; they publish one that NOTHING CAN EVER SUPERSEDE, including the
// legitimate owner, for a year. The instant is the weapon.
//
// A regular kind carries no such claim. A kind-1900 operation dated in the far
// future is one point in a causal chain that the materializer orders by parent
// links, not by clock: it wins nothing by being late, and refusing it would
// throw away a signed fact for no gain.
//
// The test is written against NIP-01's replaceable ranges rather than against
// the two kinds Manifest currently mints -- KindCollaborationEntity (30910) and
// KindTaskCheckpoint (30911) -- deliberately. A replaceable kind minted later
// should inherit this guard by default and have to argue its way out, rather
// than escape it by nobody remembering to add it here.
func supersededByCreatedAt(kind int) bool {
	switch {
	case kind == 0 || kind == 3:
		return true
	case kind >= 10000 && kind < 20000:
		return true
	case kind >= 30000 && kind < 40000:
		return true
	default:
		return false
	}
}

// refuseFarFutureInstant reports whether admission must refuse to RETAIN an
// event because its signed instant is further ahead of this index's clock than
// the admission bound allows.
//
// This is the residual nostrig-sx5v could not close and said so. That change
// split "was this signer authorized at the instant it signed?" from "may this
// signer act now?", and made the fold ask only the first -- correctly, because
// a fold that consults the wall clock makes two readers of the same corpus
// disagree, which is the bug it fixed. But `CommandAt` is the signer's own
// created_at, so after the split nothing refused a far-future-dated event, and
// for a replaceable coordinate that is an unsupersedable claim.
//
// It cannot be fixed in the resolver, and this is the layer where it can be:
//
//   - ADMISSION decides whether to retain an event at all. It happens once, at
//     the moment the event arrives, and a clock comparison is meaningful here
//     precisely because "now" is a fact about the arrival rather than about the
//     event. Two indexes that admitted the same event agree about it forever
//     afterwards, whatever their clocks later say.
//
//   - The FOLD decides what a retained corpus means. It must reach the same
//     answer on every reader at every future instant, so it reads no clock, and
//     the index must keep accepting historical events forever.
//
// The consequence that matters, and is pinned by test: a REBUILD replays events
// that are already retained. It reads them from the store as ReplayInputs and
// never re-enters this path, so a rebuild ten years after ingest -- or on a
// machine whose clock is wrong in either direction -- re-derives the same
// projections from the same corpus. Admission is a gate on the way in, not a
// filter re-run on the way through.
//
// The refusal is also not permanent. A rejected input is recorded with its raw
// bytes and its reason, and the same event presented again once the clock has
// reached its instant is admitted normally: a signer whose clock is merely
// wrong loses nothing but time, while a signer who dated an event a year ahead
// waits a year to be believed, which is the point.
func (i *Indexer) refuseFarFutureInstant(kind int, createdAt int64) bool {
	if !supersededByCreatedAt(kind) {
		return false
	}
	skew := i.options.BoundedFutureAdmissionSkew
	if skew <= 0 {
		skew = BoundedFutureAdmissionSkew
	}
	return time.Unix(createdAt, 0).UTC().After(i.now().Add(skew))
}
