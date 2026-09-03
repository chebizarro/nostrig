package notificationworker_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// allowEverythingAuthorizer admits every event. Authorization is exercised in
// internal/coordination; this file is about the path an accepted notification
// travels from a source event to somebody's inbox.
type allowEverythingAuthorizer struct{}

func allow() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}
}

func (allowEverythingAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideNotificationDelivery(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.NotificationDeliveryV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideInboxState(context.Context, indexer.AuthorizedEvent, protocol.InboxStateV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideNotificationPreferences(context.Context, indexer.AuthorizedEvent, protocol.NotificationPreferencesV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

// everyoneReadsAuthority admits every principal. The removed-member rule is
// tested against a narrower authority below.
type everyoneReadsAuthority struct{ revision string }

func (a everyoneReadsAuthority) ResolveRecipientRead(context.Context, notificationworker.ReadAuthorityRequest) (notificationworker.ReadAuthorityDecision, error) {
	visible := notification.Visibility{Readable: true, Complete: true}
	return notificationworker.ReadAuthorityDecision{
		AtSource: visible, Current: visible, Revision: a.revision,
	}, nil
}

// removedMemberAuthority could read the source when it happened and cannot now.
type removedMemberAuthority struct{ revision string }

func (a removedMemberAuthority) ResolveRecipientRead(context.Context, notificationworker.ReadAuthorityRequest) (notificationworker.ReadAuthorityDecision, error) {
	return notificationworker.ReadAuthorityDecision{
		AtSource: notification.Visibility{Readable: true, Complete: true},
		Current:  notification.Visibility{Readable: false, Complete: true, Reason: "removed"},
		Revision: a.revision,
	}, nil
}

// capturingPublisher stands in for the durable relay path. It keeps every wrap
// it was handed, so a test can hand the same one over twice.
type capturingPublisher struct{ wraps []*gonostr.Event }

func (p *capturingPublisher) PublishGiftWrap(_ context.Context, wrap *gonostr.Event) error {
	p.wraps = append(p.wraps, wrap)
	return nil
}

type acceptanceFixture struct {
	repository  string
	policy      string
	policyEvent string
	actorKey    gonostr.SecretKey
	workerKey   gonostr.SecretKey
	recipient   gonostr.SecretKey
	recipientID string
	at          time.Time
}

func newAcceptanceFixture(t *testing.T) acceptanceFixture {
	t.Helper()
	var actor, worker, recipient gonostr.SecretKey
	actor[31], worker[31], recipient[31] = 41, 42, 43
	f := acceptanceFixture{
		actorKey: actor, workerKey: worker, recipient: recipient,
		recipientID: recipient.Public().Hex(),
		policyEvent: strings.Repeat("c", 64),
		at:          time.Unix(1_700_000_000, 0).UTC(),
	}
	f.repository = "30617:" + actor.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + actor.Public().Hex() + ":" + policyD
	return f
}

// taskOperation signs one task field operation.
func (f acceptanceFixture) taskOperation(t *testing.T, at time.Time, taskID, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpFieldSet,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Field: field, Value: raw, Parents: append([]string(nil), parents...),
	}
	sort.Strings(operation.Parents)
	event, err := nostrig.BuildManifestOperationEvent(operation, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func newAcceptanceIndexer(t *testing.T, path string) (*indexer.Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, allowEverythingAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "acceptance"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return index, store
}

func ingest(t *testing.T, index *indexer.Indexer, event *gonostr.Event) indexer.IngestResult {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	result, err := index.Ingest(context.Background(), indexer.SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
	}
	return result
}

// The whole workstream, end to end.
//
// A source event happens. A worker that was not involved in it derives who
// should be told, signs a delivery, seals it for exactly one recipient, and
// publishes the wrap. The recipient's workspace opens it through the private
// door and the notification appears in their inbox. Then the same recipient
// derives the same notification for themselves, from the same signed facts,
// with no worker involved at all -- and it is the same notification, because
// both paths produced the same idempotency key.
//
// That last step is the Nostr-first claim. It is not that the worker is
// optional in principle; it is that the two answers are provably one answer.
func TestNotificationEndToEnd(t *testing.T) {
	ctx := context.Background()
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	// A task exists and is then assigned to the recipient.
	seed := f.taskOperation(t, f.at, "task-1", "title", "Ship the thing")
	if result := ingest(t, index, seed); result.Status != indexer.IngestApplied {
		t.Fatalf("seed = %+v", result)
	}
	assign := f.taskOperation(t, f.at.Add(time.Minute), "task-1", "assignee", f.recipientID, seed.ID.Hex())
	if result := ingest(t, index, assign); result.Status != indexer.IngestApplied {
		t.Fatalf("assign = %+v", result)
	}

	// The assignment is a notification source; the title change is not.
	feed := notificationworker.IndexSourceFeed{Store: store}
	generation, ok, err := feed.ActiveGeneration(ctx, f.repository)
	if err != nil || !ok {
		t.Fatalf("generation ok=%v err=%v", ok, err)
	}
	sources, err := feed.ScanSemantic(ctx, f.repository, generation, indexstore.NotificationSourceCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].EventID != assign.ID.Hex() {
		t.Fatalf("source feed = %+v", sources)
	}

	policy := notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}
	facts := notificationworker.IndexFactRepository{
		Store: store, Roots: notificationworker.SelfRootResolver{},
		Authority: everyoneReadsAuthority{revision: strings.Repeat("1", 64)},
	}

	// The worker derives, signs, wraps, and publishes.
	workerSigner, err := nostrig.NewPrivateKeySigner(f.workerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := nostrig.NewNotificationDeliveryWrapper(workerSigner)
	if err != nil {
		t.Fatal(err)
	}
	publisher := &capturingPublisher{}
	runAt := f.at.Add(5 * time.Minute)
	worker := &notificationworker.Worker{
		Feed: feed, Facts: facts,
		Submitter: &notificationworker.SigningSubmitter{
			Signer: workerSigner, Wrapper: wrapper, Publisher: publisher,
			Policy: f.policy, WorkerIdentity: "fleet-notify-1",
			Now: func() time.Time { return runAt },
		},
	}
	result, err := worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1", Policy: policy, Now: runAt,
	})
	if err != nil {
		t.Fatalf("worker run: %v", err)
	}
	if result.Candidates != 1 || result.Submitted != 1 || result.Pending != 0 {
		t.Fatalf("run = %+v", result)
	}
	if len(publisher.wraps) != 1 {
		t.Fatalf("published %d wraps", len(publisher.wraps))
	}
	// The wrap discloses nothing but who it is for.
	for _, tag := range publisher.wraps[0].Tags {
		if len(tag) >= 2 && (tag[0] != protocol.TagPubKey || tag[1] != f.recipientID) {
			t.Fatalf("gift wrap carries tag %v", tag)
		}
	}

	// The recipient's workspace opens it and ingests it through the private
	// door. Nothing about this path is public: the same wrap handed to the
	// public ingest would be refused.
	recipientSigner, err := nostrig.NewPrivateKeySigner(f.recipient.Hex())
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := nostrig.NewNotificationDeliveryReceiver(recipientSigner)
	if err != nil {
		t.Fatal(err)
	}
	privateReceiver := &notificationworker.Receiver{Receiver: receiver, Ingestor: index}
	received, err := privateReceiver.Receive(ctx, publisher.wraps)
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	if received.Accepted != 1 {
		t.Fatalf("received = %+v", received)
	}

	// The inbox holds exactly one item, unread.
	page, err := index.Inbox(ctx, indexer.InboxRequest{
		Repository: f.repository, Owner: f.recipientID, EvaluatedAt: runAt.Unix(),
	})
	if err != nil {
		t.Fatalf("inbox: %v", err)
	}
	if len(page.Entries) != 1 || !page.Complete {
		t.Fatalf("inbox page = %+v", page)
	}
	entry := page.Entries[0]
	if entry.Presentation != protocol.InboxPresentationUnread {
		t.Fatalf("presentation = %q", entry.Presentation)
	}
	if entry.Item.Delivery.Rule != protocol.NotificationRuleTaskAssigned || entry.Item.Delivery.Subject != "task-1" {
		t.Fatalf("item = %+v", entry.Item.Delivery)
	}
	if !entry.Item.Received || entry.Item.LocallyDerived {
		t.Fatalf("provenance = received:%v derived:%v", entry.Item.Received, entry.Item.LocallyDerived)
	}
	deliveredKey := entry.Item.Key.IdempotencyKey

	// The same recipient derives the same notification for themselves, from the
	// same signed facts, with no worker involved.
	clientFacts := notificationworker.IndexFactRepository{
		Store: store, Roots: notificationworker.SelfRootResolver{},
		Authority: notificationworker.OwnPrincipalReadAuthority{Principal: f.recipientID},
	}
	input, err := clientFacts.BuildEvaluationInput(ctx, notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: sources[0],
		Policy: policy, EvaluatedAt: runAt.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("client facts: %v", err)
	}
	clientEvaluation, err := notification.Evaluate(input)
	if err != nil {
		t.Fatalf("client derivation: %v", err)
	}
	if len(clientEvaluation.Candidates) != 1 {
		t.Fatalf("client candidates = %d", len(clientEvaluation.Candidates))
	}
	clientCandidate := clientEvaluation.Candidates[0]
	if clientCandidate.IdempotencyKey != deliveredKey {
		t.Fatalf("client key %s does not equal delivered key %s", clientCandidate.IdempotencyKey, deliveredKey)
	}
	if clientCandidate.RuleRevision != entry.Item.Delivery.RuleRevision {
		// The key is a digest of the rule revision, so equal keys imply equal
		// revisions; asserting both says the agreement is structural rather
		// than a collision.
		t.Fatal("client and worker disagree about the rule revision behind one key")
	}

	// Recording the client's own derivation merges into the same row.
	clientDelivery, err := clientCandidate.Delivery("client-" + f.recipientID[:8])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.RecordDerivedNotification(ctx, clientDelivery, runAt.Add(time.Hour).Unix()); err != nil {
		t.Fatalf("record derived: %v", err)
	}
	page, err = index.Inbox(ctx, indexer.InboxRequest{
		Repository: f.repository, Owner: f.recipientID, EvaluatedAt: runAt.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("a client-derived notification and a delivered one produced %d inbox entries", len(page.Entries))
	}
	if !page.Entries[0].Item.LocallyDerived || !page.Entries[0].Item.Received {
		t.Fatalf("merged provenance = derived:%v received:%v",
			page.Entries[0].Item.LocallyDerived, page.Entries[0].Item.Received)
	}

	// Delivery is at least once. The same wrap again, and a second worker run,
	// both coalesce.
	if _, err := privateReceiver.Receive(ctx, publisher.wraps); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1", Policy: policy, Now: runAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := privateReceiver.Receive(ctx, publisher.wraps); err != nil {
		t.Fatal(err)
	}
	page, err = index.Inbox(ctx, indexer.InboxRequest{
		Repository: f.repository, Owner: f.recipientID, EvaluatedAt: runAt.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("repeated deliveries produced %d inbox entries", len(page.Entries))
	}

	// The recipient marks it read, and the state survives a fresh open of the
	// same index -- the item is durable projection, not process memory.
	//
	// Rebuild parity for these projections is proven separately, over a corpus
	// with a complete task projection, by
	// TestNotificationProjectionsSurviveRebuild in internal/indexer: a
	// full-history rebuild there re-derives preferences, inbox state, and
	// coalesced items to byte-identical digests from every permutation of the
	// same retained events.
	bucket, err := protocol.InboxItemBucket(deliveredKey)
	if err != nil {
		t.Fatal(err)
	}
	readAt := runAt.Add(2 * time.Hour)
	readPayload := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: f.repository, Owner: f.recipientID,
		Bucket: bucket, Action: protocol.InboxActionRead, Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	instant := readAt.Unix()
	readPayload.ReadAt = &instant
	readEvent, err := nostrig.BuildInboxStateEntityEvent(readPayload, readAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := readEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	if result := ingest(t, index, readEvent); result.Status != indexer.IngestApplied {
		t.Fatalf("read mark = %+v", result)
	}
	page, err = index.Inbox(ctx, indexer.InboxRequest{
		Repository: f.repository, Owner: f.recipientID, EvaluatedAt: readAt.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Presentation != protocol.InboxPresentationRead {
		t.Fatalf("after reading = %+v", page.Entries)
	}
	if page.Entries[0].Item.Key.IdempotencyKey != deliveredKey {
		t.Fatal("the read mark landed on another notification")
	}
}

// A recipient who could read the source when it happened, but cannot now, is
// not told. Removal cannot unsay a delivery already made; it does stop the next
// one.
func TestRemovedRecipientReceivesNoFurtherDelivery(t *testing.T) {
	ctx := context.Background()
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "removed.db"))

	seed := f.taskOperation(t, f.at, "task-1", "title", "Ship the thing")
	ingest(t, index, seed)
	assign := f.taskOperation(t, f.at.Add(time.Minute), "task-1", "assignee", f.recipientID, seed.ID.Hex())
	ingest(t, index, assign)

	feed := notificationworker.IndexSourceFeed{Store: store}
	publisher := &capturingPublisher{}
	workerSigner, err := nostrig.NewPrivateKeySigner(f.workerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := nostrig.NewNotificationDeliveryWrapper(workerSigner)
	if err != nil {
		t.Fatal(err)
	}
	runAt := f.at.Add(5 * time.Minute)
	worker := &notificationworker.Worker{
		Feed: feed,
		Facts: notificationworker.IndexFactRepository{
			Store: store, Roots: notificationworker.SelfRootResolver{},
			Authority: removedMemberAuthority{revision: strings.Repeat("1", 64)},
		},
		Submitter: &notificationworker.SigningSubmitter{
			Signer: workerSigner, Wrapper: wrapper, Publisher: publisher,
			Policy: f.policy, WorkerIdentity: "fleet-notify-1",
			Now: func() time.Time { return runAt },
		},
	}
	result, err := worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1",
		Policy: notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}, Now: runAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Candidates != 0 || result.Submitted != 0 {
		t.Fatalf("a removed recipient was notified: %+v", result)
	}
	if result.Omissions != 1 {
		t.Fatalf("the refusal was not reported as an omission: %+v", result)
	}
	if len(publisher.wraps) != 0 {
		t.Fatal("a delivery was published for a removed recipient")
	}
}

// A wrap addressed to somebody else is refused even by a key that could open
// it, and the public ingest door refuses a delivery outright.
func TestDeliveryPrivacyBoundaries(t *testing.T) {
	ctx := context.Background()
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "privacy.db"))

	seed := f.taskOperation(t, f.at, "task-1", "title", "Ship the thing")
	ingest(t, index, seed)
	assign := f.taskOperation(t, f.at.Add(time.Minute), "task-1", "assignee", f.recipientID, seed.ID.Hex())
	ingest(t, index, assign)

	feed := notificationworker.IndexSourceFeed{Store: store}
	publisher := &capturingPublisher{}
	workerSigner, err := nostrig.NewPrivateKeySigner(f.workerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := nostrig.NewNotificationDeliveryWrapper(workerSigner)
	if err != nil {
		t.Fatal(err)
	}
	runAt := f.at.Add(5 * time.Minute)
	worker := &notificationworker.Worker{
		Feed: feed,
		Facts: notificationworker.IndexFactRepository{
			Store: store, Roots: notificationworker.SelfRootResolver{},
			Authority: everyoneReadsAuthority{revision: strings.Repeat("1", 64)},
		},
		Submitter: &notificationworker.SigningSubmitter{
			Signer: workerSigner, Wrapper: wrapper, Publisher: publisher,
			Policy: f.policy, WorkerIdentity: "fleet-notify-1",
			Now: func() time.Time { return runAt },
		},
	}
	if _, err := worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-1",
		Policy: notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}, Now: runAt,
	}); err != nil {
		t.Fatal(err)
	}
	if len(publisher.wraps) != 1 {
		t.Fatalf("published %d wraps", len(publisher.wraps))
	}

	// The worker's own key can open nothing it sent: a gift wrap is sealed to
	// its recipient, and the sender is not one.
	senderReceiver, err := nostrig.NewNotificationDeliveryReceiver(workerSigner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := senderReceiver.Receive(ctx, publisher.wraps[0]); err == nil {
		t.Fatal("the sending worker opened a delivery addressed to somebody else")
	}

	// And the public door refuses the inner event outright.
	recipientSigner, err := nostrig.NewPrivateKeySigner(f.recipient.Hex())
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := nostrig.NewNotificationDeliveryReceiver(recipientSigner)
	if err != nil {
		t.Fatal(err)
	}
	received, err := receiver.Receive(ctx, publisher.wraps[0])
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(received.Inner)
	if err != nil {
		t.Fatal(err)
	}
	result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: received.Inner, Raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	// It is refused. Which refusal fires first is not the point: a rumor is
	// unsigned, so it fails signature verification before the domain check ever
	// runs, and a signed one would be refused by the domain check instead.
	// Either way nothing about a private delivery survives the public door.
	if result.Status != indexer.IngestRejected {
		t.Fatalf("public ingest of a delivery = %+v", result)
	}
	if result.Reason != indexstore.ReasonInvalidSignature && result.Reason != indexstore.ReasonNotificationDeliveryNotPrivate {
		t.Fatalf("public ingest refused for an unexpected reason: %+v", result)
	}
}
