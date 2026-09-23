package notificationworker

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// AdapterJobID is a stable, opaque handle for one dead-lettered adapter job.
//
// An adapter job's identity is the six-column primary key of the outbox
// (repository, generation, recipient, idempotency key, channel, target ref).
// None of those is a convenient thing to type at a prompt, and the recipient in
// particular is exactly the identifier this layer works never to disclose. The
// handle is a digest over that key, so it is deterministic across runs and
// stable for as long as the row exists, yet reveals nothing an operator could
// use to address the recipient. Two distinct jobs cannot collide on it short of
// a SHA-256 preimage break.
func AdapterJobID(job indexstore.NotificationAdapterJob) string {
	hasher := sha256.New()
	for _, field := range []string{
		job.Repository, job.ProjectionGeneration, job.Recipient,
		job.IdempotencyKey, string(job.Channel), job.TargetRef,
	} {
		// Length-prefix each field so ("a","bc") and ("ab","c") cannot hash to
		// the same digest.
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(field)))
		_, _ = hasher.Write(length[:])
		_, _ = hasher.Write([]byte(field))
	}
	return hex.EncodeToString(hasher.Sum(nil))[:32]
}

// ListDeadAdapterJobs returns the dead-lettered adapter jobs in a repository's
// active generation. It mirrors ListDueAdapterJobs -- the drain lane's own read
// -- but selects the dead state and does not filter by due time, because a dead
// letter is terminal and has no next attempt until an operator asks for one.
func (f IndexSourceFeed) ListDeadAdapterJobs(ctx context.Context, repository string, limit int) ([]indexstore.NotificationAdapterJob, error) {
	generation, found, err := f.ActiveGeneration(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("repository %s has no active generation", repository)
	}
	if limit <= 0 {
		limit = DefaultMaxAdapterJobs
	}
	var jobs []indexstore.NotificationAdapterJob
	err = f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		jobs, readErr = tx.ListNotificationAdapterJobs(ctx, generation, indexstore.NotificationAdapterQuery{
			Repository: repository, State: indexstore.NotificationAdapterDead, Limit: limit,
		})
		return readErr
	})
	return jobs, err
}

// ReplayOutcome reports what one replay pass did.
type ReplayOutcome struct {
	// Selected is how many dead letters this pass tried to revive.
	Selected int `json:"selected"`
	// Delivered succeeded on the re-attempt and are now terminal.
	Delivered int `json:"delivered"`
	// Requeued failed retryably and re-entered the ordinary drain lane with
	// budget left; the daemon will pick them up.
	Requeued int `json:"requeued"`
	// Dead failed again terminally, or permanently, and stay dead-lettered.
	Dead int `json:"dead"`
}

// ReplayDeadLetters re-attempts delivery of dead-lettered adapter jobs through
// the ordinary outbound path.
//
// This is the one carve-out from the adapter-SDK-only boundary that ships as a
// command, so it reuses the normal machinery rather than inventing a second
// delivery path: each selected job is revived to pending and handed to
// DrainAdapterJobs, which signs, posts, and records terminal state exactly as
// the daemon's adapter lane does.
//
// Idempotency has two layers. Within one pass each entry is attempted exactly
// once, and DrainAdapterJobs moves it dead->delivered atomically on success, so
// a single replay never double-delivers an entry that succeeds on its first
// re-attempt. Across passes -- the stale case where the original POST actually
// reached the endpoint but was recorded as a failure -- every re-post carries
// the notification's original X-Manifest-Webhook-Idempotency-Key, so a
// conformant receiver recognises and drops the repeat.
//
// The attempt counter is deliberately not reset. The outbox upsert only lands a
// write whose attempts do not decrease -- its crash-safety guard against a
// restarted retry budget -- so resetting to zero would silently drop the very
// state transition this command needs to persist. A replay therefore grants one
// further monotonic attempt rather than a fresh budget, and the terminal state
// of that attempt is what persists; run the command again for another attempt.
func ReplayDeadLetters(ctx context.Context, feed SourceFeed, registry *AdapterRegistry, jobs []indexstore.NotificationAdapterJob, now time.Time) (ReplayOutcome, error) {
	if ctx == nil {
		return ReplayOutcome{}, errors.New("notification replay context is required")
	}
	if err := ctx.Err(); err != nil {
		return ReplayOutcome{}, err
	}
	if feed == nil {
		return ReplayOutcome{}, errors.New("notification replay feed is required")
	}
	revived := make([]indexstore.NotificationAdapterJob, 0, len(jobs))
	for _, job := range jobs {
		if job.State != indexstore.NotificationAdapterDead {
			// Replay only resurrects dead letters. A pending job is already on
			// the drain lane and a delivered one is done; re-posting either
			// would be the double delivery this command exists to avoid.
			continue
		}
		job.State = indexstore.NotificationAdapterPending
		revived = append(revived, job)
	}
	delivered, dead, err := DrainAdapterJobs(ctx, feed, registry, revived, now)
	outcome := ReplayOutcome{
		Selected:  len(revived),
		Delivered: delivered,
		Dead:      dead,
		Requeued:  len(revived) - delivered - dead,
	}
	return outcome, err
}
