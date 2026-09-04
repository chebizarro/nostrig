package team

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Criterion (e): notification retries do not create duplicate inbox entries.
//
// The workstream (nostrig-8pq) proved coalescing end to end for one worker
// re-run and for constructed deliveries from two named workers. This is the
// acceptance elevation, and it closes the one gap that mattered: here there are
// genuinely *two independent workers*, each with its own cursor, each of which
// really scans the feed and really publishes. Neither knows the other exists.
// A shared cursor would have made the second run a no-op, which is why the
// earlier proof of "two workers" had to construct its deliveries by hand.
//
// The scenario is at-least-once delivery taken seriously: two workers publish,
// every wrap is delivered twice, both workers run again, and the recipient
// independently derives the same notification for itself with no worker
// involved. The inbox holds exactly one entry throughout, and it carries both
// workers as provenance.
func TestNotificationRetriesNeverDuplicateAnInboxEntry(t *testing.T) {
	ctx := context.Background()
	f := newTeamFixture(t)

	// A task exists and is then assigned to member A. Every task operation is a
	// view-transition source, but this duplicate proof follows the assignment.
	seed := f.taskFieldOperation("task-1", "title", "Ship the relay", f.at)
	// Status is lifecycle state rather than a scalar field, and a task without
	// one cannot checkpoint — so a task created by a title alone is a task the
	// rebuild at the end of this test would correctly refuse to re-derive.
	started := f.taskLifecycleOperation("task-1", f.at.Add(30*time.Second), seed.ID.Hex())
	assign := f.taskFieldOperation("task-1", "assignee", f.memberA, f.at.Add(time.Minute), started.ID.Hex())

	feed := notificationworker.IndexSourceFeed{Store: f.store}
	generation, ok, err := feed.ActiveGeneration(ctx, f.repository)
	if err != nil || !ok {
		t.Fatalf("generation ok=%v err=%v", ok, err)
	}
	sources, err := feed.ScanSemantic(ctx, f.repository, generation, indexstore.NotificationSourceCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var assignmentSource indexstore.NotificationSourceRecord
	for _, source := range sources {
		if source.EventID == assign.ID.Hex() {
			assignmentSource = source
			break
		}
	}
	if assignmentSource.EventID == "" {
		t.Fatalf("assignment source absent from feed: %+v", sources)
	}

	policy := notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}
	facts := notificationworker.IndexFactRepository{
		Store: f.store, Roots: notificationworker.SelfRootResolver{},
		Authority: teamReadsEverything{revision: repeatHex(0x11)},
	}

	// Two workers, two keys, two identities, two cursors.
	runAt := f.at.Add(5 * time.Minute)
	first := f.notificationWorker("fleet-notify-1", f.memberBKey, feed, facts, runAt)
	second := f.notificationWorker("fleet-notify-2", f.strangerKey, feed, facts, runAt.Add(time.Second))

	firstRun, err := first.worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1", Policy: policy, Now: runAt,
	})
	if err != nil {
		t.Fatalf("first worker: %v", err)
	}
	secondRun, err := second.worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-2", Policy: policy, Now: runAt.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("second worker: %v", err)
	}
	// Both workers really saw the source and really published. Without this the
	// single-entry assertion below could pass because nothing happened twice.
	if firstRun.Submitted != 1 || secondRun.Submitted != 1 {
		t.Fatalf("submissions = %d and %d, want one each", firstRun.Submitted, secondRun.Submitted)
	}
	if len(first.publisher.wraps) != 1 || len(second.publisher.wraps) != 1 {
		t.Fatalf("wraps = %d and %d", len(first.publisher.wraps), len(second.publisher.wraps))
	}
	if first.publisher.wraps[0].ID == second.publisher.wraps[0].ID {
		t.Fatal("the two workers published the same event; they are not independent")
	}

	// The recipient opens both, twice each, in an unhelpful order.
	receiver := f.notificationReceiver(f.memberAKey)
	wraps := []*gonostr.Event{
		first.publisher.wraps[0], second.publisher.wraps[0],
		second.publisher.wraps[0], first.publisher.wraps[0],
	}
	accepted := 0
	for _, wrap := range wraps {
		result, receiveErr := receiver.Receive(ctx, []*gonostr.Event{wrap})
		if receiveErr != nil {
			t.Fatalf("receive: %v", receiveErr)
		}
		accepted += result.Accepted
	}
	if accepted == 0 {
		t.Fatal("no delivery was accepted at all")
	}

	page := f.inbox(f.memberA, runAt)
	if len(page.Entries) != 1 {
		t.Fatalf("two workers and four deliveries produced %d inbox entries", len(page.Entries))
	}
	entry := page.Entries[0]
	if !entry.Item.Received || entry.Item.LocallyDerived {
		t.Fatalf("provenance = received:%v derived:%v", entry.Item.Received, entry.Item.LocallyDerived)
	}
	if entry.Item.Delivery.Rule != protocol.NotificationRuleTaskAssigned || entry.Item.Delivery.Subject != "task-1" {
		t.Fatalf("item = %+v", entry.Item.Delivery)
	}
	deliveredKey := entry.Item.Key.IdempotencyKey

	// The recipient derives the same notification for itself, from the same
	// signed facts, with no worker involved — and it is the same notification,
	// because both paths computed the same idempotency key.
	clientFacts := notificationworker.IndexFactRepository{
		Store: f.store, Roots: notificationworker.SelfRootResolver{},
		Authority: notificationworker.OwnPrincipalReadAuthority{Principal: f.memberA},
	}
	input, err := clientFacts.BuildEvaluationInput(ctx, notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: assignmentSource,
		Policy: policy, EvaluatedAt: runAt.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("client facts: %v", err)
	}
	evaluation, err := notification.Evaluate(input)
	if err != nil {
		t.Fatalf("client derivation: %v", err)
	}
	if len(evaluation.Candidates) != 1 {
		t.Fatalf("client candidates = %d", len(evaluation.Candidates))
	}
	if evaluation.Candidates[0].IdempotencyKey != deliveredKey {
		t.Fatalf("client key %s != delivered key %s", evaluation.Candidates[0].IdempotencyKey, deliveredKey)
	}
	clientDelivery, err := evaluation.Candidates[0].Delivery("client-" + f.memberA[:8])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.indexer.RecordDerivedNotification(ctx, clientDelivery, runAt.Add(time.Hour).Unix()); err != nil {
		t.Fatalf("record derived: %v", err)
	}

	// Retry everything one more time: both workers run again, every wrap is
	// re-delivered, and the client re-derives.
	if _, err := first.worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1", Policy: policy, Now: runAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := second.worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-2", Policy: policy, Now: runAt.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.Receive(ctx, append(append([]*gonostr.Event(nil), first.publisher.wraps...), second.publisher.wraps...)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.indexer.RecordDerivedNotification(ctx, clientDelivery, runAt.Add(2*time.Hour).Unix()); err != nil {
		t.Fatalf("re-record derived: %v", err)
	}

	page = f.inbox(f.memberA, runAt)
	if len(page.Entries) != 1 {
		t.Fatalf("retries produced %d inbox entries", len(page.Entries))
	}
	merged := page.Entries[0]
	if !merged.Item.Received || !merged.Item.LocallyDerived {
		t.Fatalf("merged provenance = received:%v derived:%v", merged.Item.Received, merged.Item.LocallyDerived)
	}
	if merged.Item.Key.IdempotencyKey != deliveredKey {
		t.Fatal("the merged item changed identity")
	}

	// Both workers are attached to the one entry as provenance: coalescing is
	// not the second worker's delivery being dropped.
	if len(merged.Item.InnerEventIDs) < 2 {
		t.Fatalf("one entry retained %d delivery revisions, want both workers", len(merged.Item.InnerEventIDs))
	}

	// And it survives re-derivation of the whole repository.
	f.rebuild()
	after := f.inbox(f.memberA, runAt)
	if len(after.Entries) != 1 {
		t.Fatalf("a rebuild produced %d inbox entries", len(after.Entries))
	}
	if after.Entries[0].Item.Key.IdempotencyKey != deliveredKey {
		t.Fatal("a rebuild changed the coalesced item's identity")
	}
}

// taskFieldOperation signs and indexes one task field operation as the owner.
func (f *teamFixture) taskFieldOperation(taskID, field string, value any, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	return f.taskFieldOperationTargeting(taskID, field, value, nil, at, parents...)
}

// taskFieldOperationTargeting is the same, for the membership fields whose
// protocol contract requires the entity coordinate as the operation's target.
func (f *teamFixture) taskFieldOperationTargeting(taskID, field string, value any, targets []string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpFieldSet,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Field: field, Value: raw, Targets: append([]string(nil), targets...),
		Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// taskSetAdd signs and indexes one OR-set element addition.
func (f *teamFixture) taskSetAdd(taskID, field, element string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	value, err := json.Marshal(element)
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetAdd,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Field: field, ElementID: element, Value: value,
		Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// taskLifecycleOperation signs and indexes one lifecycle transition.
func (f *teamFixture) taskLifecycleOperation(taskID string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	value, err := json.Marshal(materializer.LifecycleTransitionPayload{
		Status: "in_progress", StatusCategory: protocol.StatusStarted, Reason: "acceptance",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpLifecycleTransition,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Value: value, Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// taskCompletion signs and indexes one completing lifecycle transition.
func (f *teamFixture) taskCompletion(taskID string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	value, err := json.Marshal(materializer.LifecycleTransitionPayload{
		Status: "done", StatusCategory: protocol.StatusCompleted, Reason: "acceptance",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpLifecycleTransition,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Value: value, Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// notificationWorkerRig is one worker with the publisher that captured its
// output, so a test can hand the same wrap back more than once.
type notificationWorkerRig struct {
	worker    *notificationworker.Worker
	publisher *capturingPublisher
}

func (f *teamFixture) notificationWorker(identity string, key gonostr.SecretKey, feed notificationworker.IndexSourceFeed, facts notificationworker.IndexFactRepository, now time.Time) notificationWorkerRig {
	f.t.Helper()
	signer, err := nip34.NewPrivateKeySigner(key.Hex())
	if err != nil {
		f.t.Fatal(err)
	}
	wrapper, err := nip34.NewNotificationDeliveryWrapper(signer)
	if err != nil {
		f.t.Fatal(err)
	}
	publisher := &capturingPublisher{}
	return notificationWorkerRig{
		worker: &notificationworker.Worker{
			Feed: feed, Facts: facts,
			Submitter: &notificationworker.SigningSubmitter{
				Signer: signer, Wrapper: wrapper, Publisher: publisher,
				Policy: f.policy, WorkerIdentity: identity,
				Now: func() time.Time { return now },
			},
		},
		publisher: publisher,
	}
}

func (f *teamFixture) notificationReceiver(key gonostr.SecretKey) *notificationworker.Receiver {
	f.t.Helper()
	signer, err := nip34.NewPrivateKeySigner(key.Hex())
	if err != nil {
		f.t.Fatal(err)
	}
	receiver, err := nip34.NewNotificationDeliveryReceiver(signer)
	if err != nil {
		f.t.Fatal(err)
	}
	return &notificationworker.Receiver{Receiver: receiver, Ingestor: f.indexer}
}

func (f *teamFixture) inbox(owner string, at time.Time) indexer.InboxPage {
	f.t.Helper()
	page, err := f.indexer.Inbox(f.ctx, indexer.InboxRequest{
		Repository: f.repository, Owner: owner, EvaluatedAt: at.Unix(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

// capturingPublisher keeps every wrap it was handed.
type capturingPublisher struct{ wraps []*gonostr.Event }

func (p *capturingPublisher) PublishGiftWrap(_ context.Context, wrap *gonostr.Event) error {
	p.wraps = append(p.wraps, wrap)
	return nil
}

// teamReadsEverything admits every recipient. Who may read what is decided in
// internal/coordination and internal/teampolicy; this file is about identity of
// a notification, not visibility of one.
type teamReadsEverything struct{ revision string }

func (a teamReadsEverything) ResolveRecipientRead(context.Context, notificationworker.ReadAuthorityRequest) (notificationworker.ReadAuthorityDecision, error) {
	visible := notification.Visibility{Readable: true, Complete: true}
	return notificationworker.ReadAuthorityDecision{AtSource: visible, Current: visible, Revision: a.revision}, nil
}
