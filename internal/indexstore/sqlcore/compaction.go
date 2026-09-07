package sqlcore

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// compactionDependents are the tables that hold rows keyed to one retained
// event, in the order they must be removed.
//
// Every one of them is declared ON DELETE RESTRICT against valid_events, and
// that is deliberate: retained history and the evidence about it are durable,
// and no ordinary write may remove either. Compaction is the single exception,
// so it names the tables explicitly rather than relaxing the constraint --
// a RESTRICT that some other writer could trip over by accident would stop
// being a guarantee.
//
// The list is the FINAL schema's tables. `event_relay_observations_v4` appears
// in migration 0004 but only as the scratch name in a table rewrite; it is
// renamed away in the same migration and never exists afterwards.
//
// Deleting an event necessarily deletes the evidence about it. After a
// compaction the index can no longer say which relay served a pruned event or
// what this workspace decided about it. That loss is real, it is why a
// compaction is itself a signed record, and it is stated in
// docs/designs/relay-history-gc.md rather than discovered.
var compactionDependents = []string{
	"event_generation_dispositions",
	"event_quarantine",
	"event_relay_observations",
	"authorization_evidence",
}

// compactionBlockers are tables whose presence means an event must NOT be
// deleted, because something still depends on it as a seed.
//
// A checkpoint is what makes its own history prunable; pruning the checkpoint
// would remove the basis on which everything under it was removed, leaving a
// task that cannot be folded from anything.
var compactionBlockers = []string{
	"checkpoint_candidates",
	"memory_snapshot_candidates",
}

// DeleteRetainedEvents removes retained events and the evidence keyed to them.
//
// It is the only write in this package that destroys durable history, and it is
// deliberately narrow: it refuses any event that is a checkpoint or memory
// snapshot seed, and it refuses an event outside the named repository, so a
// caller cannot use it to reach across a tenant boundary.
//
// It does not decide WHETHER an event may be deleted. That is the indexer's
// question, answered by folding the corpus without the event and proving the
// projection unchanged; this is only the mechanism.
func (w *writeTx) DeleteRetainedEvents(ctx context.Context, repository string, eventIDs []string) (int, error) {
	if repository == "" {
		return 0, fmt.Errorf("repository is required")
	}
	deleted := 0
	for _, eventID := range eventIDs {
		if eventID == "" {
			return deleted, fmt.Errorf("%w: empty event id in compaction set", indexstore.ErrIntegrityViolation)
		}
		var owner string
		if err := w.q.QueryRowContext(ctx, `SELECT repository FROM valid_events WHERE event_id=?`, eventID).Scan(&owner); err != nil {
			// An event already absent is not an error: a compaction re-run
			// after a partial failure must be able to finish.
			continue
		}
		if owner != repository {
			return deleted, fmt.Errorf("%w: event %s belongs to %s, not %s", indexstore.ErrIntegrityViolation, eventID, owner, repository)
		}
		for _, table := range compactionBlockers {
			var count int
			if err := w.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE event_id=?`, eventID).Scan(&count); err != nil {
				return deleted, mapSQLError(err)
			}
			if count != 0 {
				return deleted, fmt.Errorf("%w: event %s is a seed in %s and may not be compacted",
					indexstore.ErrIntegrityViolation, eventID, table)
			}
		}
		for _, table := range compactionDependents {
			if _, err := w.q.ExecContext(ctx, `DELETE FROM `+table+` WHERE event_id=?`, eventID); err != nil {
				return deleted, mapSQLError(err)
			}
		}
		result, err := w.q.ExecContext(ctx, `DELETE FROM valid_events WHERE event_id=? AND repository=?`, eventID, repository)
		if err != nil {
			return deleted, mapSQLError(err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += int(affected)
	}
	return deleted, nil
}
