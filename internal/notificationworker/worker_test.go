package notificationworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// stubFeed is an in-memory source feed. The worker's algorithm is about order
// and watermarks, so the store underneath it is not what is being tested.
type stubFeed struct {
	generation string
	sources    []indexstore.NotificationSourceRecord
	cursor     indexstore.NotificationWorkerCursor
	cursorSet  bool
	pending    map[string]indexstore.NotificationPendingDerivation
	jobs       []indexstore.NotificationAdapterJob
	saved      []indexstore.NotificationWorkerCursor
}

func newStubFeed(generation string) *stubFeed {
	return &stubFeed{generation: generation, pending: map[string]indexstore.NotificationPendingDerivation{}}
}

func (f *stubFeed) ActiveGeneration(context.Context, string) (string, bool, error) {
	return f.generation, f.generation != "", nil
}

func (f *stubFeed) ScanArrivals(_ context.Context, _, _ string, after uint64, limit int) ([]indexstore.NotificationSourceRecord, error) {
	out := []indexstore.NotificationSourceRecord{}
	for _, source := range f.sources {
		if source.InputSequence > after {
			out = append(out, source)
		}
	}
	return out, nil
}

func (f *stubFeed) ScanSemantic(_ context.Context, _, _ string, from indexstore.NotificationSourceCursor, limit int) ([]indexstore.NotificationSourceRecord, error) {
	out := []indexstore.NotificationSourceRecord{}
	for _, source := range f.sources {
		position := source.Cursor()
		if from.Zero() || position == from || from.Before(position) {
			out = append(out, source)
		}
	}
	return out, nil
}

func (f *stubFeed) Cursor(context.Context, string, string, string) (indexstore.NotificationWorkerCursor, bool, error) {
	return f.cursor, f.cursorSet, nil
}

func (f *stubFeed) SaveCursor(_ context.Context, cursor indexstore.NotificationWorkerCursor, _ uint64) (uint64, error) {
	cursor.RowRevision = f.cursor.RowRevision + 1
	f.cursor, f.cursorSet = cursor, true
	f.saved = append(f.saved, cursor)
	return cursor.RowRevision, nil
}

func (f *stubFeed) SavePending(_ context.Context, pending indexstore.NotificationPendingDerivation) error {
	f.pending[pending.SourceEventID] = pending
	return nil
}

func (f *stubFeed) ClearPending(_ context.Context, _, _, _, sourceEventID string) error {
	delete(f.pending, sourceEventID)
	return nil
}

func (f *stubFeed) StageAdapterJob(_ context.Context, job indexstore.NotificationAdapterJob) error {
	for index := range f.jobs {
		existing := f.jobs[index]
		if existing.Recipient == job.Recipient && existing.IdempotencyKey == job.IdempotencyKey &&
			existing.Channel == job.Channel && existing.TargetRef == job.TargetRef {
			f.jobs[index] = job
			return nil
		}
	}
	f.jobs = append(f.jobs, job)
	return nil
}

// stubFacts returns a prepared evaluation input per source, or an error.
type stubFacts struct {
	inputs map[string]notification.EvaluationInput
	err    error
}

func (f stubFacts) BuildEvaluationInput(_ context.Context, request FactRequest) (notification.EvaluationInput, error) {
	if f.err != nil {
		return notification.EvaluationInput{}, f.err
	}
	input, ok := f.inputs[request.Source.EventID]
	if !ok {
		return notification.EvaluationInput{}, fmt.Errorf("no facts for %s", request.Source.EventID)
	}
	return input, nil
}

type recordingSubmitter struct {
	submitted []notification.Candidate
	err       error
}

func (s *recordingSubmitter) SubmitNotificationDelivery(_ context.Context, candidate notification.Candidate) (SubmitResult, error) {
	if s.err != nil {
		return SubmitResult{}, s.err
	}
	s.submitted = append(s.submitted, candidate)
	return SubmitResult{InnerEventID: strings.Repeat("a", 64)}, nil
}

func hex64(b byte) string { return strings.Repeat(fmt.Sprintf("%02x", b), 32) }

// incompleteInput is a well formed question whose facts are not settled. It
// canonicalizes, so the worker gets as far as evaluating it, and the evaluator
// refuses it -- which is the state a pending row exists to remember.
func incompleteInput(t *testing.T, record indexstore.NotificationSourceRecord) notification.EvaluationInput {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, record.Repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return notification.EvaluationInput{
		Repository: record.Repository,
		Policy: notification.PolicyPin{
			Coordinate: "30910:" + hex64(0xaa) + ":" + policyD, EventID: hex64(0xcc),
		},
		EvaluatedAt: record.CreatedAt + 10,
		Source: notification.SourceEvent{
			Type: protocol.NotificationSourceTask, EventID: record.EventID, CreatedAt: record.CreatedAt,
			Signer: record.Actor, ActorRoot: record.Actor, Authorized: true,
			Task: &notification.TaskTransition{TaskID: record.TaskID, Complete: true},
		},
		Facts: notification.Facts{Complete: false, Reasons: []string{"open-coverage-gaps"}},
	}
}

func source(eventID string, createdAt int64, sequence uint64) indexstore.NotificationSourceRecord {
	return indexstore.NotificationSourceRecord{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		EventID: eventID, SourceType: protocol.NotificationSourceTask, CreatedAt: createdAt,
		InputSequence: sequence, Actor: hex64(0xbb), TaskID: "task-1",
	}
}

// The source feed records exactly the families the worker derives from, and
// nothing else.
//
// A source recorded for a rule nothing derives would look like coverage while
// producing no notifications; a family the worker derives but never records
// would be a rule that silently never fires. This holds the two ends together.
func TestNotificationSourceFamiliesAreDeclaredOnce(t *testing.T) {
	if worker, feed := notificationSourceFamilies(), indexer.NotificationSourceTypes(); !reflect.DeepEqual(worker, feed) {
		t.Fatalf("worker source families %v disagree with indexer feed %v", worker, feed)
	}
	declared := map[protocol.NotificationSourceTypeV1]bool{}
	for _, sourceType := range notificationSourceFamilies() {
		if !sourceType.Valid() {
			t.Fatalf("declared source family %q is not a protocol source type", sourceType)
		}
		declared[sourceType] = true
	}
	if len(declared) == 0 {
		t.Fatal("the worker declares no source families, so it derives nothing")
	}
	for _, required := range []protocol.NotificationSourceTypeV1{
		protocol.NotificationSourceTask, protocol.NotificationSourceComment,
		protocol.NotificationSourceProjectHealth, protocol.NotificationSourceSecurity,
	} {
		if !declared[required] {
			t.Fatalf("source family %q has no declared fact builder", required)
		}
	}
}

// A source that arrives after the worker has already derived past it rewinds
// the cursor to that source's own position.
//
// Without this a late relay answer would be silently skipped: its arrival
// sequence is high, so a forward-only scan would never look at it again, and
// the notifications it implies would never be derived by anybody.
func TestLateArrivalRewindsTheCursor(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	early, late := source(hex64(0x01), 100, 1), source(hex64(0x02), 200, 2)
	behind := source(hex64(0x03), 150, 9) // semantically between, arrived last
	feed.sources = []indexstore.NotificationSourceRecord{early, behind, late}
	feed.cursor = indexstore.NotificationWorkerCursor{
		Repository: early.Repository, ProjectionGeneration: "gen-1", WorkerIdentity: "w",
		InspectedSequence: 2, Evaluated: late.Cursor(),
	}
	feed.cursorSet = true

	worker := &Worker{
		Feed: feed, Submitter: &recordingSubmitter{},
		Facts: stubFacts{inputs: map[string]notification.EvaluationInput{
			behind.EventID: incompleteInput(t, behind),
		}},
	}
	result, err := worker.Run(ctx, RunRequest{
		Repository: early.Repository, WorkerIdentity: "w", Now: time.Unix(1000, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Rewound || result.From != behind.Cursor() {
		t.Fatalf("run resumed at %+v (rewound=%v), want the late arrival's own position", result.From, result.Rewound)
	}
	if feed.cursor.Dirty != behind.Cursor() {
		t.Fatalf("dirty watermark = %+v, want the late arrival's own position", feed.cursor.Dirty)
	}
	// The work it could not settle is remembered with the evaluator's own
	// reasons, so it is retried rather than dropped.
	if pending, ok := feed.pending[behind.EventID]; !ok || len(pending.Reasons) == 0 {
		t.Fatalf("pending = %+v", feed.pending)
	}
}

// A run that settles nothing does not advance past the work it could not do.
func TestPendingWorkStopsTheCursor(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	first, second := source(hex64(0x01), 100, 1), source(hex64(0x02), 200, 2)
	feed.sources = []indexstore.NotificationSourceRecord{first, second}

	worker := &Worker{
		Feed: feed, Submitter: &recordingSubmitter{},
		Facts: stubFacts{inputs: map[string]notification.EvaluationInput{
			first.EventID: incompleteInput(t, first), second.EventID: incompleteInput(t, second),
		}},
	}
	result, err := worker.Run(ctx, RunRequest{
		Repository: first.Repository, WorkerIdentity: "w", Now: time.Unix(1000, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Pending != 1 || result.Submitted != 0 {
		t.Fatalf("run = %+v", result)
	}
	if !feed.cursor.Evaluated.Zero() {
		t.Fatalf("the cursor advanced past work it did not settle: %+v", feed.cursor.Evaluated)
	}
	// It stopped at the first unsettled source rather than skipping to the
	// second: deriving out of order would answer a later question against an
	// earlier world.
	if _, ok := feed.pending[second.EventID]; ok {
		t.Fatal("the run derived past work it had not settled")
	}
}

// The reference adapter emits identifiers and nothing else.
//
// This is the security property of the whole adapter layer: an external system
// is told that something happened, never what. A title in a push payload would
// be a copy of private repository content living in somebody else's logs.
func TestStdoutAdapterRedactsEverythingButIdentifiers(t *testing.T) {
	buffer := &bytes.Buffer{}
	adapter, err := NewStdoutAdapter(buffer, protocol.NotificationChannelPush)
	if err != nil {
		t.Fatal(err)
	}
	job := indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xdd), IdempotencyKey: hex64(0xee), Channel: protocol.NotificationChannelPush,
		TargetRef: "ops/secret-endpoint", Rule: protocol.NotificationRuleTaskAssigned,
		SourceEventID: hex64(0x11), OccurredAt: 100, State: indexstore.NotificationAdapterPending,
		CreatedAt: 100, UpdatedAt: 100,
	}
	if err := adapter.Deliver(context.Background(), "ops/private", NewAdapterMessage(job)); err != nil {
		t.Fatal(err)
	}
	output := buffer.String()
	for _, forbidden := range []string{"ops/secret-endpoint", "ops/private", job.Repository, "task-1"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("the adapter payload disclosed %q: %s", forbidden, output)
		}
	}
	if strings.Contains(output, job.Recipient) {
		t.Fatalf("the adapter payload disclosed the whole recipient key: %s", output)
	}
	var message AdapterMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &message); err != nil {
		t.Fatal(err)
	}
	if message.IdempotencyKey != job.IdempotencyKey || len(message.RecipientPrefix) != 8 {
		t.Fatalf("message = %+v", message)
	}
}

// A failing adapter exhausts a bounded budget and dead-letters. It never
// retries forever, because the canonical delivery is already durable and a
// queue backed up behind one broken endpoint helps nobody.
func TestAdapterFailureIsBoundedAndIsolated(t *testing.T) {
	ctx := context.Background()
	feed := newStubFeed("gen-1")
	registry, err := NewAdapterRegistry(&failingAdapter{channel: protocol.NotificationChannelPush})
	if err != nil {
		t.Fatal(err)
	}
	job := indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xdd), IdempotencyKey: hex64(0xee), Channel: protocol.NotificationChannelPush,
		Rule: protocol.NotificationRuleTaskAssigned, SourceEventID: hex64(0x11), OccurredAt: 100,
		State: indexstore.NotificationAdapterPending, CreatedAt: 100, UpdatedAt: 100,
	}
	current := job
	for attempt := 0; attempt < MaxAdapterAttempts; attempt++ {
		_, dead, err := DrainAdapterJobs(ctx, feed, registry, []indexstore.NotificationAdapterJob{current}, time.Unix(200, 0))
		if err != nil {
			t.Fatal(err)
		}
		current = feed.jobs[0]
		if attempt < MaxAdapterAttempts-1 {
			if current.State != indexstore.NotificationAdapterPending || dead != 0 {
				t.Fatalf("attempt %d = %s", attempt, current.State)
			}
			if current.NextAttemptAt <= 200 {
				t.Fatal("a retry was scheduled without backing off")
			}
			continue
		}
		if current.State != indexstore.NotificationAdapterDead || dead != 1 {
			t.Fatalf("final attempt = %s", current.State)
		}
	}

	// A channel nobody configured is a dead letter rather than a silent
	// success: a route somebody set up that delivers nothing should be visible.
	empty, err := NewAdapterRegistry()
	if err != nil {
		t.Fatal(err)
	}
	feed.jobs = nil
	if _, dead, err := DrainAdapterJobs(ctx, feed, empty, []indexstore.NotificationAdapterJob{job}, time.Unix(200, 0)); err != nil || dead != 1 {
		t.Fatalf("unconfigured channel dead=%d err=%v", dead, err)
	}
}

// A clearly-broken adapter is refused at boot, not at the first delivery
// (nostrig-74iy).
//
// "Clearly-broken" means the adapter as configured cannot possibly succeed
// regardless of network state: here, a webhook adapter assembled without its
// validating constructor, so it carries a valid channel but no compiled target
// to address. Rejecting it in NewAdapterRegistry surfaces the misconfiguration
// to an operator instead of dead-lettering every job. A live target that is
// merely unreachable is NOT clearly-broken and stays a delivery-time failure --
// see TestAdapterFailureIsBoundedAndIsolated.
func TestAdapterRegistryRejectsClearlyBrokenAdapterAtBoot(t *testing.T) {
	broken := &WebhookAdapter{channel: protocol.NotificationChannelWebhook}
	if broken.Channel() != protocol.NotificationChannelWebhook {
		t.Fatalf("fixture channel = %q; the boot check must be what rejects it, not an invalid channel", broken.Channel())
	}
	if _, err := NewAdapterRegistry(broken); err == nil {
		t.Fatal("registry accepted a webhook adapter with no compiled targets; it would dead-letter every job at delivery time")
	}

	// A properly constructed adapter on the same channel still boots.
	good, err := NewWebhookAdapter(webhookTestConfig(bytes.Repeat([]byte{0x2b}, MinWebhookSecretBytes)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAdapterRegistry(good); err != nil {
		t.Fatalf("registry refused a valid webhook adapter: %v", err)
	}
}

type failingAdapter struct {
	channel protocol.NotificationChannelV1
}

func (a *failingAdapter) Channel() protocol.NotificationChannelV1 { return a.channel }
func (a *failingAdapter) Deliver(context.Context, string, AdapterMessage) error {
	return errors.New("the far side is unavailable")
}

// The inbox channel has no adapter. The gift wrap is the delivery; an adapter
// job for it would duplicate the thing it is meant to notify about.
func TestInboxChannelHasNoAdapter(t *testing.T) {
	if _, err := NewStdoutAdapter(&bytes.Buffer{}, protocol.NotificationChannelInbox); err == nil {
		t.Fatal("an adapter was built for the canonical inbox route")
	}
	_, err := indexstore.CanonicalNotificationAdapterJob(indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xdd), IdempotencyKey: hex64(0xee), Channel: protocol.NotificationChannelInbox,
		Rule: protocol.NotificationRuleTaskAssigned, State: indexstore.NotificationAdapterPending, CreatedAt: 1,
	})
	if err == nil {
		t.Fatal("an adapter job was staged for the inbox channel")
	}
}
