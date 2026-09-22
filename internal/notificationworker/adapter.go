package notificationworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// An adapter tells an external system that something happened. It is never told
// what happened.
//
// That is the whole security model of this layer. The payload below carries
// identifiers and a rule name; it carries no title, no comment body, no project
// narrative, and no target reference. A push service that received the task
// title would be a copy of the repository's private content living in somebody
// else's logs, and the recipient never agreed to that. The Slack adapter keeps
// this same deliberately narrow fact set.
//
// Adapters also cannot affect canonical delivery. A job is staged only after
// the gift wrap is durable, retried on its own bounded budget, and dead-lettered
// independently: a broken webhook is a webhook problem, not a notification that
// failed to happen.

// AdapterMessage is everything an adapter is allowed to know.
type AdapterMessage struct {
	// IdempotencyKey is the notification's identity. An adapter that delivers
	// twice under one key has repeated itself, which is expected.
	IdempotencyKey string `json:"idempotency_key"`
	// RecipientPrefix is the first eight characters of the recipient key. It is
	// enough for an operator to correlate a delivery with a report and not
	// enough to address the person.
	RecipientPrefix string                         `json:"recipient_prefix"`
	Rule            protocol.NotificationRuleV1    `json:"rule"`
	Channel         protocol.NotificationChannelV1 `json:"channel"`
	// SourcePrefix is the first eight characters of the source event ID.
	SourcePrefix string `json:"source_prefix"`
	OccurredAt   int64  `json:"occurred_at"`
	Attempt      uint64 `json:"attempt"`
}

// NewAdapterMessage renders one job as the only thing an adapter may see.
func NewAdapterMessage(job indexstore.NotificationAdapterJob) AdapterMessage {
	return AdapterMessage{
		IdempotencyKey:  job.IdempotencyKey,
		RecipientPrefix: shortPrefix(job.Recipient), Rule: job.Rule, Channel: job.Channel,
		SourcePrefix: shortPrefix(job.SourceEventID), OccurredAt: job.OccurredAt, Attempt: job.Attempts,
	}
}

func shortPrefix(value string) string {
	if len(value) <= 8 {
		return value
	}
	return value[:8]
}

// DeliveryAdapter delivers one notification to one external channel.
type DeliveryAdapter interface {
	Channel() protocol.NotificationChannelV1
	// targetRef is local operator-routing metadata. It is deliberately separate
	// from AdapterMessage so an implementation cannot disclose it merely by
	// serializing the external payload.
	Deliver(context.Context, string, AdapterMessage) error
}

// PermanentAdapterError marks a failure retrying cannot fix.
type PermanentAdapterError struct{ Err error }

func (e *PermanentAdapterError) Error() string { return e.Err.Error() }
func (e *PermanentAdapterError) Unwrap() error { return e.Err }

// Permanent wraps an error as terminal.
func Permanent(err error) error { return &PermanentAdapterError{Err: err} }

// StdoutAdapter is the reference adapter.
//
// It exists to prove the interface is usable and the redaction is real, not to
// deliver anything to anybody: it writes the same redacted record an operator
// would want in a log. Production push and email adapters remain deferred.
// Slack delivery is implemented separately over the hardened webhook transport;
// it is still registered only when an operator explicitly configures it.
type StdoutAdapter struct {
	Writer  io.Writer
	channel protocol.NotificationChannelV1
	mu      sync.Mutex
}

// NewStdoutAdapter constructs the reference adapter for one channel.
func NewStdoutAdapter(writer io.Writer, channel protocol.NotificationChannelV1) (*StdoutAdapter, error) {
	if writer == nil {
		return nil, fmt.Errorf("the stdout adapter requires a writer")
	}
	if !channel.Valid() || channel == protocol.NotificationChannelInbox {
		return nil, fmt.Errorf("channel %q has no external adapter", channel)
	}
	return &StdoutAdapter{Writer: writer, channel: channel}, nil
}

func (a *StdoutAdapter) Channel() protocol.NotificationChannelV1 { return a.channel }

// validateAtBoot refuses a stdout adapter that has no writer: it would fail
// Deliver's first Write regardless of anything external. NewStdoutAdapter
// already enforces this, so the check bites only an adapter assembled without
// its constructor.
func (a *StdoutAdapter) validateAtBoot() error {
	if a == nil {
		return fmt.Errorf("stdout adapter is nil")
	}
	if a.Writer == nil {
		return fmt.Errorf("stdout adapter has no writer")
	}
	return nil
}

// Deliver writes one redacted record.
//
// Writes are serialized because two concurrent routes interleaving mid-line
// would produce a log nobody can parse, and a writer failure propagates because
// an adapter that swallowed it would report a delivery that never happened.
func (a *StdoutAdapter) Deliver(_ context.Context, _ string, message AdapterMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	encoded, err := json.Marshal(message)
	if err != nil {
		return Permanent(err)
	}
	if _, err := a.Writer.Write(append(encoded, '\n')); err != nil {
		return err
	}
	return nil
}

// AdapterRegistry routes jobs to the adapter configured for their channel.
//
// A channel with no adapter is a refusal rather than a silent success: a route
// somebody configured, that nothing delivers, should be visible as a dead
// letter rather than look like it worked.
type AdapterRegistry struct {
	adapters map[protocol.NotificationChannelV1]DeliveryAdapter
}

// bootValidator is implemented by adapters that can tell at construction time,
// independent of network state, that they can never deliver -- a webhook with no
// compiled targets, a stdout adapter with no writer. It is deliberately narrow:
// it reports only that the adapter as configured cannot possibly succeed, never
// that a reachable target happens to be down today. That distinction is the
// whole point of the boot check (nostrig-74iy): a clearly-broken adapter is an
// operator's misconfiguration and belongs where the operator sees it, at boot,
// not dead-lettering every job at delivery time; a live target that is
// unreachable now is a delivery failure the drain lane already handles.
type bootValidator interface {
	validateAtBoot() error
}

// NewAdapterRegistry constructs a registry over explicitly enabled adapters. It
// refuses an adapter that is clearly-broken -- nil, on a channel with no
// external adapter, a duplicate channel, or one whose own boot validation shows
// it can never deliver -- so the failure surfaces here rather than as a dead
// letter on the first job.
func NewAdapterRegistry(adapters ...DeliveryAdapter) (*AdapterRegistry, error) {
	registry := &AdapterRegistry{adapters: map[protocol.NotificationChannelV1]DeliveryAdapter{}}
	for index, adapter := range adapters {
		if adapter == nil {
			return nil, fmt.Errorf("adapter at index %d is nil", index)
		}
		channel := adapter.Channel()
		if !channel.Valid() || channel == protocol.NotificationChannelInbox {
			return nil, fmt.Errorf("channel %q has no external adapter", channel)
		}
		if validator, ok := adapter.(bootValidator); ok {
			if err := validator.validateAtBoot(); err != nil {
				return nil, fmt.Errorf("adapter at index %d for channel %q cannot deliver as configured: %w", index, channel, err)
			}
		}
		if _, exists := registry.adapters[channel]; exists {
			return nil, fmt.Errorf("channel %q already has an adapter", channel)
		}
		registry.adapters[channel] = adapter
	}
	return registry, nil
}

// MaxAdapterAttempts bounds one job's retry budget. It is bounded precisely
// because Nostr publication's is not: the canonical delivery is the promise,
// and an adapter is a courtesy that must not be able to block one.
const MaxAdapterAttempts = 8

// AdapterBackoff is the delay before attempt n, from one second to fifteen
// minutes.
func AdapterBackoff(attempts uint64) time.Duration {
	delay := time.Second
	for index := uint64(1); index < attempts && delay < 15*time.Minute; index++ {
		delay *= 3
	}
	if delay > 15*time.Minute {
		delay = 15 * time.Minute
	}
	return delay
}

// DrainAdapterJobs attempts every due job once.
//
// One adapter's failure never touches another's job, and no failure here ever
// reaches the canonical delivery: by the time a job exists, the gift wrap is
// already durable.
func DrainAdapterJobs(ctx context.Context, feed SourceFeed, registry *AdapterRegistry, jobs []indexstore.NotificationAdapterJob, now time.Time) (delivered, dead int, err error) {
	if ctx == nil {
		return 0, 0, fmt.Errorf("notification adapter context is required")
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if registry == nil {
		registry = &AdapterRegistry{}
	}
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return delivered, dead, err
		}
		if job.State != indexstore.NotificationAdapterPending {
			continue
		}
		updated := job
		updated.Attempts++
		updated.UpdatedAt = now.Unix()

		adapter, configured := registry.adapters[job.Channel]
		var deliveryErr error
		if !configured {
			deliveryErr = Permanent(fmt.Errorf("channel %q has no configured adapter", job.Channel))
		} else {
			deliveryErr = adapter.Deliver(ctx, job.TargetRef, NewAdapterMessage(updated))
		}

		switch {
		case deliveryErr == nil:
			updated.State = indexstore.NotificationAdapterDelivered
			updated.LastError = ""
			delivered++
		case isPermanentAdapterError(deliveryErr) || updated.Attempts >= MaxAdapterAttempts:
			updated.State = indexstore.NotificationAdapterDead
			updated.LastError = deliveryErr.Error()
			dead++
		default:
			updated.State = indexstore.NotificationAdapterPending
			updated.LastError = deliveryErr.Error()
			updated.NextAttemptAt = now.Add(AdapterBackoff(updated.Attempts)).Unix()
		}
		if saveErr := feed.StageAdapterJob(ctx, updated); saveErr != nil {
			return delivered, dead, saveErr
		}
	}
	return delivered, dead, nil
}

func isPermanentAdapterError(err error) bool {
	var permanent *PermanentAdapterError
	return errors.As(err, &permanent)
}
