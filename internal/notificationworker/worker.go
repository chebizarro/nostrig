package notificationworker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultMaxEvents bounds one pass. A run is a bounded amount of work by
// construction: an unbounded one would hold a snapshot open across an arbitrary
// backlog and report nothing until it finished.
const DefaultMaxEvents = 512

// SourceFeed is the worker's view of the index's source rows.
type SourceFeed interface {
	// ActiveGeneration reports the generation sources and facts are read from.
	ActiveGeneration(ctx context.Context, repository string) (string, bool, error)
	// ScanArrivals returns sources that arrived after a watermark, in arrival
	// order, so late evidence is discovered rather than skipped.
	ScanArrivals(ctx context.Context, repository, generation string, afterSequence uint64, limit int) ([]indexstore.NotificationSourceRecord, error)
	// ScanSemantic returns sources at or after a tuple, in semantic order.
	ScanSemantic(ctx context.Context, repository, generation string, from indexstore.NotificationSourceCursor, limit int) ([]indexstore.NotificationSourceRecord, error)
	// Cursor and SaveCursor own the worker's position under CAS.
	Cursor(ctx context.Context, repository, generation, workerIdentity string) (indexstore.NotificationWorkerCursor, bool, error)
	SaveCursor(ctx context.Context, cursor indexstore.NotificationWorkerCursor, expected uint64) (uint64, error)
	// Pending records and clears work that could not be settled.
	SavePending(ctx context.Context, pending indexstore.NotificationPendingDerivation) error
	ClearPending(ctx context.Context, repository, generation, workerIdentity, sourceEventID string) error
	// StageAdapterJob records post-publication external delivery.
	StageAdapterJob(ctx context.Context, job indexstore.NotificationAdapterJob) error
}

// CommandSubmitter publishes one derived notification.
//
// It is an interface because publication is somebody else's durable machinery:
// the command journal already knows how to sign, stage, retry, and recover, and
// a worker that reimplemented any of that would be a second answer to a
// question the journal has already settled.
type CommandSubmitter interface {
	SubmitNotificationDelivery(ctx context.Context, candidate notification.Candidate) (SubmitResult, error)
}

// SubmitResult reports what publication did with one candidate.
type SubmitResult struct {
	// Unchanged reports that this exact notification was already submitted.
	// At-least-once delivery makes repeats ordinary, so a repeat is a normal
	// outcome rather than an error.
	Unchanged bool
	// InnerEventID and WrapEventID are the signed rumor and the wrap.
	InnerEventID string
	WrapEventID  string
}

// RunRequest is one bounded pass.
type RunRequest struct {
	Repository     string
	WorkerIdentity string
	Policy         notification.PolicyPin
	// Now is the explicit evaluation instant. It is supplied rather than read
	// from a clock so a replay of one pass produces the same evidence.
	Now       time.Time
	MaxEvents int
}

// RunResult is what one pass did, in enough detail to be checked.
type RunResult struct {
	Repository     string                              `json:"repository"`
	WorkerIdentity string                              `json:"worker_identity"`
	Generation     string                              `json:"generation"`
	Rewound        bool                                `json:"rewound"`
	From           indexstore.NotificationSourceCursor `json:"from"`
	Through        indexstore.NotificationSourceCursor `json:"through"`
	SourcesScanned int                                 `json:"sources_scanned"`
	Candidates     int                                 `json:"candidates"`
	Submitted      int                                 `json:"submitted"`
	Duplicates     int                                 `json:"duplicates"`
	Omissions      int                                 `json:"omissions"`
	Pending        int                                 `json:"pending"`
	AdapterJobs    int                                 `json:"adapter_jobs"`
}

// Worker derives notifications from one repository's source feed.
type Worker struct {
	Feed      SourceFeed
	Facts     FactRepository
	Submitter CommandSubmitter

	// Timers and TimerFacts form an independent durable due-time lane. They are
	// optional for the event-source Run method and required by RunDueTimers.
	Timers     TimerStore
	TimerFacts TimerFactRepository
}

// Run performs one bounded pass.
//
// The algorithm is deliberately boring, because the interesting part is what it
// refuses to do. It reads its position, discovers whether anything arrived
// behind that position, derives forward in semantic order, and advances only
// through work it actually settled. Nothing is ever skipped quietly: a source
// whose evidence is incomplete becomes a pending row with the evaluator's own
// reasons, and the cursor stops before it.
func (w *Worker) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	if ctx == nil {
		return RunResult{}, fmt.Errorf("notification run context is required")
	}
	if err := ctx.Err(); err != nil {
		return RunResult{}, err
	}
	if w == nil || w.Feed == nil || w.Facts == nil || w.Submitter == nil {
		return RunResult{}, fmt.Errorf("notification worker is not configured")
	}
	if request.Repository == "" || request.WorkerIdentity == "" {
		return RunResult{}, fmt.Errorf("a notification run requires a repository and a worker identity")
	}
	now := request.Now.UTC()
	if now.IsZero() {
		return RunResult{}, fmt.Errorf("a notification run requires an explicit instant")
	}
	limit := request.MaxEvents
	if limit <= 0 {
		limit = DefaultMaxEvents
	}

	generation, ok, err := w.Feed.ActiveGeneration(ctx, request.Repository)
	if err != nil {
		return RunResult{}, err
	}
	if !ok {
		// No active generation is not an empty backlog: there is nothing to
		// derive against, and deriving against nothing would notify nobody
		// while reporting success.
		return RunResult{}, fmt.Errorf("repository %s has no active generation", request.Repository)
	}
	result := RunResult{
		Repository: request.Repository, WorkerIdentity: request.WorkerIdentity, Generation: generation,
	}

	cursor, found, err := w.Feed.Cursor(ctx, request.Repository, generation, request.WorkerIdentity)
	if err != nil {
		return RunResult{}, err
	}
	if !found {
		// A generation swap resets the cursor with it, and that is safe: every
		// notification re-derived carries the same idempotency key and coalesces
		// into the item that is already there.
		cursor = indexstore.NotificationWorkerCursor{
			Repository: request.Repository, ProjectionGeneration: generation,
			WorkerIdentity: request.WorkerIdentity,
		}
	}
	expected := cursor.RowRevision

	// Arrival scan first: a source that arrived after the last pass but is
	// semantically older than the evaluated watermark means the world changed
	// behind us, and the interval it lands in has to be derived again.
	arrivals, err := w.Feed.ScanArrivals(ctx, request.Repository, generation, cursor.InspectedSequence, limit)
	if err != nil {
		return RunResult{}, err
	}
	for _, arrival := range arrivals {
		if err := ctx.Err(); err != nil {
			return RunResult{}, err
		}
		if arrival.InputSequence > cursor.InspectedSequence {
			cursor.InspectedSequence = arrival.InputSequence
		}
		position := arrival.Cursor()
		if !cursor.Evaluated.Zero() && position.Before(cursor.Evaluated) {
			if cursor.Dirty.Zero() || position.Before(cursor.Dirty) {
				cursor.Dirty = position
			}
		}
	}

	from, rewound := cursor.Resume()
	result.From, result.Rewound = from, rewound
	sources, err := w.Feed.ScanSemantic(ctx, request.Repository, generation, from, limit)
	if err != nil {
		return RunResult{}, err
	}
	// A resume that is not a rewind starts strictly after the evaluated tuple;
	// a rewind starts at the dirty tuple inclusive, because that source's own
	// derivation is what a late neighbour invalidated.
	if !rewound && !from.Zero() {
		sources = dropThrough(sources, from)
	}

	through := cursor.Evaluated
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return RunResult{}, err
		}
		result.SourcesScanned++
		settled, outcome, err := w.deriveOne(ctx, request, generation, source, now)
		if err != nil {
			return RunResult{}, err
		}
		result.Candidates += outcome.candidates
		result.Submitted += outcome.submitted
		result.Duplicates += outcome.duplicates
		result.Omissions += outcome.omissions
		result.AdapterJobs += outcome.adapterJobs
		if !settled {
			result.Pending++
			// The cursor stops here. Advancing past unsettled work would turn a
			// retryable gap into a notification nobody will ever be sent.
			break
		}
		through = source.Cursor()
	}

	cursor.Evaluated = through
	if result.Pending == 0 {
		// Everything the rewind was for has been re-derived.
		cursor.Dirty = indexstore.NotificationSourceCursor{}
	}
	cursor.UpdatedAt = now.Unix()
	if _, err := w.Feed.SaveCursor(ctx, cursor, expected); err != nil {
		return RunResult{}, err
	}
	result.Through = through
	return result, nil
}

type deriveOutcome struct {
	candidates  int
	submitted   int
	duplicates  int
	omissions   int
	adapterJobs int
}

// deriveOne evaluates and publishes one source's notifications.
func (w *Worker) deriveOne(ctx context.Context, request RunRequest, generation string, source indexstore.NotificationSourceRecord, now time.Time) (bool, deriveOutcome, error) {
	outcome := deriveOutcome{}
	input, err := w.Facts.BuildEvaluationInput(ctx, FactRequest{
		Repository: request.Repository, Generation: generation, Source: source,
		Policy: request.Policy, EvaluatedAt: now.Unix(),
	})
	if err != nil {
		return false, outcome, err
	}
	evaluation, err := notification.Evaluate(input)
	if err != nil {
		if !errors.Is(err, notification.ErrIncompleteEvidence) {
			return false, outcome, err
		}
		// Incomplete evidence produces nothing and is remembered. The reasons
		// are the evaluator's own, so an operator sees which kind of evidence
		// is missing rather than that something was.
		pending := indexstore.NotificationPendingDerivation{
			Repository: request.Repository, ProjectionGeneration: generation,
			WorkerIdentity: request.WorkerIdentity, SourceEventID: source.EventID,
			SourceCreatedAt: source.CreatedAt, Reasons: evaluation.Evidence.IncompleteReasons,
			Attempts: 1, FirstSeenAt: now.Unix(), UpdatedAt: now.Unix(),
		}
		if err := w.Feed.SavePending(ctx, pending); err != nil {
			return false, outcome, err
		}
		return false, outcome, nil
	}

	outcome.candidates = len(evaluation.Candidates)
	outcome.omissions = len(evaluation.Omissions)
	for _, candidate := range evaluation.Candidates {
		if err := ctx.Err(); err != nil {
			return false, outcome, err
		}
		submission, err := w.Submitter.SubmitNotificationDelivery(ctx, candidate)
		if err != nil {
			return false, outcome, err
		}
		if submission.Unchanged {
			outcome.duplicates++
		} else {
			outcome.submitted++
		}
		if candidate.Channel == protocol.NotificationChannelInbox {
			// The canonical inbox route has no external adapter: the gift wrap
			// is the delivery. Staging a job for it would duplicate the thing
			// it is meant to notify about.
			continue
		}
		job := indexstore.NotificationAdapterJob{
			Repository: request.Repository, ProjectionGeneration: generation,
			Recipient: candidate.Recipient, IdempotencyKey: candidate.IdempotencyKey,
			Channel: candidate.Channel, TargetRef: candidate.TargetRef, Rule: candidate.Rule,
			SourceEventID: candidate.SourceEventID, OccurredAt: candidate.SourceCreatedAt,
			State: indexstore.NotificationAdapterPending, NextAttemptAt: now.Unix(),
			CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
		}
		if err := w.Feed.StageAdapterJob(ctx, job); err != nil {
			return false, outcome, err
		}
		outcome.adapterJobs++
	}
	if err := w.Feed.ClearPending(ctx, request.Repository, generation, request.WorkerIdentity, source.EventID); err != nil {
		return false, outcome, err
	}
	return true, outcome, nil
}

// dropThrough removes sources at or before a cursor, so a resume that already
// derived a tuple does not derive it again in the same position.
func dropThrough(sources []indexstore.NotificationSourceRecord, through indexstore.NotificationSourceCursor) []indexstore.NotificationSourceRecord {
	out := make([]indexstore.NotificationSourceRecord, 0, len(sources))
	for _, source := range sources {
		position := source.Cursor()
		if position == through || position.Before(through) {
			continue
		}
		out = append(out, source)
	}
	return out
}

// IndexSourceFeed adapts an index store to the worker's feed.
type IndexSourceFeed struct{ Store indexstore.Store }

func (f IndexSourceFeed) ActiveGeneration(ctx context.Context, repository string) (string, bool, error) {
	var generation string
	var found bool
	err := f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		generation, found, e = tx.ActiveGeneration(ctx, repository)
		return e
	})
	return generation, found, err
}

func (f IndexSourceFeed) ScanArrivals(ctx context.Context, repository, generation string, afterSequence uint64, limit int) ([]indexstore.NotificationSourceRecord, error) {
	var out []indexstore.NotificationSourceRecord
	err := f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		out, e = tx.ListNotificationSources(ctx, generation, indexstore.NotificationSourceQuery{
			Repository: repository, AfterSequence: afterSequence, Limit: limit,
		})
		return e
	})
	return out, err
}

func (f IndexSourceFeed) ScanSemantic(ctx context.Context, repository, generation string, from indexstore.NotificationSourceCursor, limit int) ([]indexstore.NotificationSourceRecord, error) {
	var out []indexstore.NotificationSourceRecord
	err := f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		query := indexstore.NotificationSourceQuery{Repository: repository, Limit: limit}
		if !from.Zero() {
			query.From = &from
		}
		var e error
		out, e = tx.ListNotificationSources(ctx, generation, query)
		return e
	})
	return out, err
}

func (f IndexSourceFeed) Cursor(ctx context.Context, repository, generation, workerIdentity string) (indexstore.NotificationWorkerCursor, bool, error) {
	var cursor indexstore.NotificationWorkerCursor
	var found bool
	err := f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		cursor, found, e = tx.NotificationWorkerCursor(ctx, repository, generation, workerIdentity)
		return e
	})
	return cursor, found, err
}

func (f IndexSourceFeed) SaveCursor(ctx context.Context, cursor indexstore.NotificationWorkerCursor, expected uint64) (uint64, error) {
	var revision uint64
	err := f.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		var e error
		revision, e = tx.ReplaceNotificationWorkerCursor(ctx, cursor, expected)
		return e
	})
	return revision, err
}

func (f IndexSourceFeed) SavePending(ctx context.Context, pending indexstore.NotificationPendingDerivation) error {
	return f.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutNotificationPendingDerivation(ctx, pending)
	})
}

func (f IndexSourceFeed) ClearPending(ctx context.Context, repository, generation, workerIdentity, sourceEventID string) error {
	return f.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.ClearNotificationPendingDerivation(ctx, repository, generation, workerIdentity, sourceEventID)
	})
}

func (f IndexSourceFeed) StageAdapterJob(ctx context.Context, job indexstore.NotificationAdapterJob) error {
	return f.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutNotificationAdapterJob(ctx, job)
	})
}

// SortedPendingReasons is exported for reporting; a run's output names the
// reasons in a stable order so two runs are comparable.
func SortedPendingReasons(pending []indexstore.NotificationPendingDerivation) []string {
	seen := map[string]struct{}{}
	for _, row := range pending {
		for _, reason := range row.Reasons {
			seen[reason] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for reason := range seen {
		out = append(out, reason)
	}
	sort.Strings(out)
	return out
}
