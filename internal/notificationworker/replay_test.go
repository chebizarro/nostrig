package notificationworker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// recordingAdapter counts deliveries and returns a scripted outcome. It is the
// seam that proves replay does not double-deliver: the test asserts on how many
// times Deliver was actually called.
type recordingAdapter struct {
	channel protocol.NotificationChannelV1
	err     error
	calls   int
	keys    []string
}

func (a *recordingAdapter) Channel() protocol.NotificationChannelV1 { return a.channel }

func (a *recordingAdapter) Deliver(_ context.Context, _ string, message AdapterMessage) error {
	a.calls++
	a.keys = append(a.keys, message.IdempotencyKey)
	return a.err
}

func deadLetterJob() indexstore.NotificationAdapterJob {
	return indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xbb), IdempotencyKey: hex64(0xcc), Channel: protocol.NotificationChannelWebhook,
		TargetRef: "ops/primary", Rule: protocol.NotificationRuleTaskAssigned, SourceEventID: hex64(0xdd),
		OccurredAt: 100, State: indexstore.NotificationAdapterDead, Attempts: MaxAdapterAttempts,
		LastError: "webhook returned retryable HTTP 503", CreatedAt: 100, UpdatedAt: 150,
	}
}

func TestAdapterJobIDIsStableDistinctAndKeyOnly(t *testing.T) {
	base := deadLetterJob()
	id := AdapterJobID(base)
	if len(id) != 32 {
		t.Fatalf("id length = %d, want 32", len(id))
	}
	if AdapterJobID(base) != id {
		t.Fatal("id is not deterministic for the same job")
	}

	// The id is derived from the six-column primary key only, so lifecycle
	// fields that change between attempts must not move it.
	churned := base
	churned.State = indexstore.NotificationAdapterDelivered
	churned.Attempts = MaxAdapterAttempts + 3
	churned.LastError = ""
	churned.UpdatedAt = 9999
	churned.NextAttemptAt = 4242
	if AdapterJobID(churned) != id {
		t.Fatal("id changed when a non-key field changed")
	}

	// Each key field participates.
	for name, mutate := range map[string]func(*indexstore.NotificationAdapterJob){
		"repository":     func(j *indexstore.NotificationAdapterJob) { j.Repository = "30617:" + hex64(0x01) + ":manifest" },
		"generation":     func(j *indexstore.NotificationAdapterJob) { j.ProjectionGeneration = "gen-2" },
		"recipient":      func(j *indexstore.NotificationAdapterJob) { j.Recipient = hex64(0x02) },
		"idempotencyKey": func(j *indexstore.NotificationAdapterJob) { j.IdempotencyKey = hex64(0x03) },
		"channel":        func(j *indexstore.NotificationAdapterJob) { j.Channel = protocol.NotificationChannelSlack },
		"targetRef":      func(j *indexstore.NotificationAdapterJob) { j.TargetRef = "ops/secondary" },
	} {
		mutated := base
		mutate(&mutated)
		if AdapterJobID(mutated) == id {
			t.Fatalf("id did not change when %s changed", name)
		}
	}

	// Length-prefixing must stop adjacent fields from being confused: moving a
	// boundary character between two neighbouring key fields must change the id.
	shiftLeft := base
	shiftLeft.Recipient = hex64(0xbb)[:63]
	shiftLeft.IdempotencyKey = "b" + hex64(0xcc)
	shiftRight := base
	shiftRight.Recipient = hex64(0xbb) + "c"
	shiftRight.IdempotencyKey = hex64(0xcc)[1:]
	if AdapterJobID(shiftLeft) == AdapterJobID(shiftRight) {
		t.Fatal("length-prefixing failed: a boundary shift collided")
	}
}

func TestReplayDeadLetterDeliversOnceAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	job := deadLetterJob()
	feed.jobs = []indexstore.NotificationAdapterJob{job}
	adapter := &recordingAdapter{channel: protocol.NotificationChannelWebhook}
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}

	outcome, err := ReplayDeadLetters(ctx, feed, registry, []indexstore.NotificationAdapterJob{job}, time.Unix(300, 0))
	if err != nil {
		t.Fatal(err)
	}
	if outcome != (ReplayOutcome{Selected: 1, Delivered: 1}) {
		t.Fatalf("first replay outcome = %+v", outcome)
	}
	if adapter.calls != 1 {
		t.Fatalf("adapter delivered %d times on first replay, want 1", adapter.calls)
	}
	saved := feed.jobs[0]
	if saved.State != indexstore.NotificationAdapterDelivered {
		t.Fatalf("job state = %s, want delivered", saved.State)
	}
	// The attempt counter must never decrease: the real outbox upsert only
	// persists a write whose attempts do not go backwards, so a reset would
	// silently drop this very transition.
	if saved.Attempts <= job.Attempts {
		t.Fatalf("attempts = %d, must exceed the dead job's %d", saved.Attempts, job.Attempts)
	}
	if adapter.keys[0] != job.IdempotencyKey {
		t.Fatal("replay re-posted a different idempotency key than the original")
	}

	// Replaying the now-delivered entry is a no-op: it is no longer dead, so it
	// is skipped and never re-posted. This is the double-delivery guarantee.
	outcome, err = ReplayDeadLetters(ctx, feed, registry, feed.jobs, time.Unix(301, 0))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Selected != 0 || outcome.Delivered != 0 {
		t.Fatalf("second replay outcome = %+v, want no selection", outcome)
	}
	if adapter.calls != 1 {
		t.Fatalf("a delivered entry was re-delivered: adapter called %d times", adapter.calls)
	}
}

func TestReplayDeadLetterPermanentFailureStaysDead(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	job := deadLetterJob()
	adapter := &recordingAdapter{channel: protocol.NotificationChannelWebhook, err: Permanent(errors.New("webhook returned HTTP 404"))}
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := ReplayDeadLetters(ctx, feed, registry, []indexstore.NotificationAdapterJob{job}, time.Unix(300, 0))
	if err != nil {
		t.Fatal(err)
	}
	if outcome != (ReplayOutcome{Selected: 1, Dead: 1}) {
		t.Fatalf("outcome = %+v", outcome)
	}
	if feed.jobs[0].State != indexstore.NotificationAdapterDead {
		t.Fatalf("state = %s, want dead", feed.jobs[0].State)
	}
}

func TestReplayDeadLetterRetryableWithBudgetRequeues(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	// A letter that died on an early permanent failure still has budget; a
	// retryable failure on replay puts it back on the ordinary drain lane.
	job := deadLetterJob()
	job.Attempts = 1
	adapter := &failingAdapter{channel: protocol.NotificationChannelWebhook}
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := ReplayDeadLetters(ctx, feed, registry, []indexstore.NotificationAdapterJob{job}, time.Unix(300, 0))
	if err != nil {
		t.Fatal(err)
	}
	if outcome != (ReplayOutcome{Selected: 1, Requeued: 1}) {
		t.Fatalf("outcome = %+v", outcome)
	}
	saved := feed.jobs[0]
	if saved.State != indexstore.NotificationAdapterPending || saved.Attempts != 2 || saved.NextAttemptAt <= 300 {
		t.Fatalf("requeued job = %+v", saved)
	}
}

func TestReplayDeadLetterSkipsNonDeadJobs(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	adapter := &recordingAdapter{channel: protocol.NotificationChannelWebhook}
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	pending := deadLetterJob()
	pending.State = indexstore.NotificationAdapterPending
	delivered := deadLetterJob()
	delivered.TargetRef = "ops/secondary"
	delivered.State = indexstore.NotificationAdapterDelivered
	outcome, err := ReplayDeadLetters(ctx, feed, registry, []indexstore.NotificationAdapterJob{pending, delivered}, time.Unix(300, 0))
	if err != nil {
		t.Fatal(err)
	}
	if outcome != (ReplayOutcome{}) {
		t.Fatalf("outcome = %+v, want zero", outcome)
	}
	if adapter.calls != 0 {
		t.Fatalf("a non-dead job was delivered: %d calls", adapter.calls)
	}
}

func TestReplayDeadLettersGuardsCollaborators(t *testing.T) {
	feed := newStubFeed("gen-1")
	//nolint:staticcheck // deliberately exercising the nil-context guard
	if _, err := ReplayDeadLetters(nil, feed, nil, nil, time.Unix(300, 0)); err == nil {
		t.Fatal("nil context was accepted")
	}
	if _, err := ReplayDeadLetters(context.Background(), nil, nil, nil, time.Unix(300, 0)); err == nil {
		t.Fatal("nil feed was accepted")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReplayDeadLetters(cancelled, feed, nil, nil, time.Unix(300, 0)); err == nil {
		t.Fatal("a cancelled context was accepted")
	}
}
