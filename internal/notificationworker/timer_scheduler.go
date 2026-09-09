package notificationworker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	DefaultMaxDueTimers = 512
	DefaultTimerLease   = 5 * time.Minute
)

// TimerRunRequest is one bounded, deterministic reconciliation and due pass.
type TimerRunRequest struct {
	Repository     string
	WorkerIdentity string
	Policy         notification.PolicyPin
	Now            time.Time
	MaxIntakes     int
	MaxDueTimers   int
	Lease          time.Duration
}

// TimerRunResult names the exact breach set as well as operational counters.
type TimerRunResult struct {
	Repository     string   `json:"repository"`
	WorkerIdentity string   `json:"worker_identity"`
	Generation     string   `json:"generation"`
	EvaluatedAt    int64    `json:"evaluated_at"`
	Sources        int      `json:"sources"`
	Scheduled      int      `json:"scheduled"`
	Cancelled      int      `json:"cancelled"`
	Claimed        int      `json:"claimed"`
	Blocked        int      `json:"blocked"`
	Breaches       []string `json:"breaches,omitempty"`
	Candidates     int      `json:"candidates"`
	Submitted      int      `json:"submitted"`
	Duplicates     int      `json:"duplicates"`
	AdapterJobs    int      `json:"adapter_jobs"`
	Settled        int      `json:"settled"`
}

// RunDueTimers reconciles current n75 deadlines, claims every timer due at the
// explicit instant, freezes its complete candidate set, and publishes through
// the same idempotent submitter as event-driven notifications.
func (w *Worker) RunDueTimers(ctx context.Context, request TimerRunRequest) (TimerRunResult, error) {
	if ctx == nil {
		return TimerRunResult{}, fmt.Errorf("notification timer context is required")
	}
	if err := ctx.Err(); err != nil {
		return TimerRunResult{}, err
	}
	if w == nil || w.Feed == nil || w.TimerFacts == nil || w.Timers == nil || w.Submitter == nil {
		return TimerRunResult{}, fmt.Errorf("notification timer worker is not configured")
	}
	if request.Repository == "" || request.WorkerIdentity == "" {
		return TimerRunResult{}, fmt.Errorf("a notification timer run requires a repository and worker identity")
	}
	now := request.Now.UTC()
	if now.IsZero() {
		return TimerRunResult{}, fmt.Errorf("a notification timer run requires an explicit instant")
	}
	maxIntakes := request.MaxIntakes
	if maxIntakes <= 0 {
		maxIntakes = DefaultMaxTimerIntakes
	}
	maxDue := request.MaxDueTimers
	if maxDue <= 0 {
		maxDue = DefaultMaxDueTimers
	}
	lease := request.Lease
	if lease <= 0 {
		lease = DefaultTimerLease
	}

	generation, ok, err := w.Feed.ActiveGeneration(ctx, request.Repository)
	if err != nil {
		return TimerRunResult{}, err
	}
	if !ok {
		return TimerRunResult{}, fmt.Errorf("repository %s has no active generation", request.Repository)
	}
	result := TimerRunResult{
		Repository: request.Repository, WorkerIdentity: request.WorkerIdentity,
		Generation: generation, EvaluatedAt: now.Unix(),
	}
	sources, err := w.TimerFacts.SnapshotSLATimers(ctx, request.Repository, generation, maxIntakes)
	if err != nil {
		return TimerRunResult{}, err
	}
	result.Sources = len(sources)
	reconciled, err := w.Timers.Reconcile(ctx, request.Repository, generation, sources, now.Unix())
	if err != nil {
		return TimerRunResult{}, err
	}
	result.Scheduled, result.Cancelled = reconciled.Scheduled, reconciled.Cancelled

	jobs, err := w.Timers.ClaimDue(ctx, request.Repository, request.WorkerIdentity, now.Unix(), lease, maxDue)
	if err != nil {
		return TimerRunResult{}, err
	}
	result.Claimed = len(jobs)
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, job.State, err.Error(), now.Unix())
			return result, err
		}
		candidates := job.Evaluation
		if job.State == TimerJobReady {
			result.Candidates += len(candidates)
			if len(candidates) != 0 {
				result.Breaches = append(result.Breaches, job.Source.TimerID)
			}
		}
		if job.State != TimerJobReady {
			input, current, err := w.TimerFacts.BuildSLATimerEvaluationInput(ctx, TimerFactRequest{
				Repository: request.Repository, Generation: generation, Source: job.Source,
				Policy: request.Policy, EvaluatedAt: now.Unix(),
			})
			if err != nil {
				_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, TimerJobScheduled, err.Error(), now.Unix())
				return result, err
			}
			if !current {
				if err := w.Timers.Release(ctx, job.Source.TimerID, request.WorkerIdentity, TimerJobCancelled, "source-no-longer-current", now.Unix()); err != nil {
					return result, err
				}
				result.Cancelled++
				continue
			}
			evaluation, err := notification.Evaluate(input)
			if err != nil {
				if errors.Is(err, notification.ErrIncompleteEvidence) {
					reason := strings.Join(evaluation.Evidence.IncompleteReasons, ",")
					if releaseErr := w.Timers.Release(ctx, job.Source.TimerID, request.WorkerIdentity, TimerJobBlocked, reason, now.Unix()); releaseErr != nil {
						return result, releaseErr
					}
					result.Blocked++
					continue
				}
				_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, TimerJobScheduled, err.Error(), now.Unix())
				return result, err
			}
			timer := input.Source.Timer
			if timer != nil && timer.BreachedAt(now.Unix()) {
				result.Breaches = append(result.Breaches, timer.Source.TimerID)
			}
			if customerTimer := input.Source.CustomerTimer; customerTimer != nil &&
				(customerTimer.BreachedAt(now.Unix()) || customerTimer.ApproachingAt(now.Unix())) {
				result.Breaches = append(result.Breaches, customerTimer.Source.TimerID)
			}
			candidates = evaluation.Candidates
			result.Candidates += len(candidates)
			if len(candidates) == 0 {
				if err := w.Timers.Release(ctx, job.Source.TimerID, request.WorkerIdentity, TimerJobSettledNoDelivery, "", now.Unix()); err != nil {
					return result, err
				}
				result.Settled++
				continue
			}
			if err := w.Timers.FreezeEvaluation(ctx, job.Source.TimerID, request.WorkerIdentity, candidates, now.Unix()); err != nil {
				return result, err
			}
			job.State = TimerJobReady
		}

		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, TimerJobReady, err.Error(), now.Unix())
				return result, err
			}
			submission, err := w.Submitter.SubmitNotificationDelivery(ctx, candidate)
			if err != nil {
				_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, TimerJobReady, err.Error(), now.Unix())
				return result, err
			}
			if submission.Unchanged {
				result.Duplicates++
			} else {
				result.Submitted++
			}
			if candidate.Channel != protocol.NotificationChannelInbox {
				adapterJob := indexstore.NotificationAdapterJob{
					Repository: request.Repository, ProjectionGeneration: generation,
					Recipient: candidate.Recipient, IdempotencyKey: candidate.IdempotencyKey,
					Channel: candidate.Channel, TargetRef: candidate.TargetRef, Rule: candidate.Rule,
					SourceEventID: candidate.SourceEventID, OccurredAt: candidate.SourceCreatedAt,
					State: indexstore.NotificationAdapterPending, NextAttemptAt: now.Unix(),
					CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
				}
				if err := w.Feed.StageAdapterJob(ctx, adapterJob); err != nil {
					_ = w.Timers.Release(context.Background(), job.Source.TimerID, request.WorkerIdentity, TimerJobReady, err.Error(), now.Unix())
					return result, err
				}
				result.AdapterJobs++
			}
		}
		if err := w.Timers.Release(ctx, job.Source.TimerID, request.WorkerIdentity, TimerJobDelivered, "", now.Unix()); err != nil {
			return result, err
		}
		result.Settled++
	}
	sort.Strings(result.Breaches)
	return result, nil
}
