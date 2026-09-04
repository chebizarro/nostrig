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

func (allowEverythingAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideSavedView(context.Context, indexer.AuthorizedEvent, protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}

func (allowEverythingAuthorizer) DecideViewUserIntent(context.Context, indexer.AuthorizedEvent, protocol.ViewUserIntentV1) (indexer.AuthorizationResult, error) {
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

func (f acceptanceFixture) lifecycleOperation(t *testing.T, at time.Time, taskID, status string,
	category protocol.StatusCategory, parents ...string,
) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"status": status, "status_category": category})
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpLifecycleTransition,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Value: raw, Parents: append([]string(nil), parents...),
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

	// Both task changes are notification sources because either could move a
	// subscribed view. Only the assignment fires the task-assigned rule.
	feed := notificationworker.IndexSourceFeed{Store: store}
	generation, ok, err := feed.ActiveGeneration(ctx, f.repository)
	if err != nil || !ok {
		t.Fatalf("generation ok=%v err=%v", ok, err)
	}
	sources, err := feed.ScanSemantic(ctx, f.repository, generation, indexstore.NotificationSourceCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatalf("source feed = %+v", sources)
	}
	var assignmentSource indexstore.NotificationSourceRecord
	for _, candidate := range sources {
		if candidate.EventID == assign.ID.Hex() {
			assignmentSource = candidate
		}
	}
	if assignmentSource.EventID == "" {
		t.Fatalf("assignment source missing from %+v", sources)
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
		Repository: f.repository, Generation: generation, Source: assignmentSource,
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

func notificationSourceForEvent(t *testing.T, store indexstore.Store, repository, eventID string) (string, indexstore.NotificationSourceRecord) {
	t.Helper()
	feed := notificationworker.IndexSourceFeed{Store: store}
	generation, ok, err := feed.ActiveGeneration(context.Background(), repository)
	if err != nil || !ok {
		t.Fatalf("active generation ok=%v err=%v", ok, err)
	}
	sources, err := feed.ScanSemantic(context.Background(), repository, generation, indexstore.NotificationSourceCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.EventID == eventID {
			return generation, source
		}
	}
	t.Fatalf("notification source %s missing from %+v", eventID, sources)
	return "", indexstore.NotificationSourceRecord{}
}

func evaluateSource(t *testing.T, f acceptanceFixture, store indexstore.Store, generation string,
	source indexstore.NotificationSourceRecord,
) notification.EvaluationResult {
	t.Helper()
	facts := notificationworker.IndexFactRepository{
		Store: store, Roots: notificationworker.SelfRootResolver{},
		Authority: everyoneReadsAuthority{revision: strings.Repeat("1", 64)},
	}
	input, err := facts.BuildEvaluationInput(context.Background(), notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: source,
		Policy:      notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: source.CreatedAt + 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := notification.Evaluate(input)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Project-health sources resolve the exact project revision named by the
// append and reach only principals whose signed preferences follow it.
func TestProjectHealthFactBuilderUsesThePinnedRevision(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "health.db"))
	project, err := protocol.ProjectCoordinate(protocol.EntityProject, f.actorKey.Public().Hex(), f.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	projectPayload := protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: project, Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "Roadmap", Owner: f.actorKey.Public().Hex(), Status: protocol.ProjectStatusInProgress,
		Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
	}
	projectEvent, err := nostrig.BuildProjectEntityEvent(projectPayload, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := projectEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, projectEvent)

	preferences := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.recipientID,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
		ProjectFollows: []string{project},
	}
	preferenceEvent, err := nostrig.BuildNotificationPreferencesEntityEvent(preferences, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := preferenceEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, preferenceEvent)

	when := f.at.Add(2 * time.Second)
	value, _ := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: project, ProjectEventID: projectEvent.ID.Hex(),
		Health: protocol.ProjectHealthAtRisk, Narrative: "slipped", RecordedAt: when.Unix(),
		PreviousFrontierDigest: protocol.FrontierDigest(nil),
	})
	healthEvent, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth, Op: protocol.OpProjectHealthAppend,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Targets: []string{project}, Value: value,
	}, when)
	if err != nil {
		t.Fatal(err)
	}
	if err := healthEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, healthEvent)
	generation, source := notificationSourceForEvent(t, store, f.repository, healthEvent.ID.Hex())
	result := evaluateSource(t, f, store, generation, source)
	if len(result.Candidates) != 1 || result.Candidates[0].Rule != protocol.NotificationRuleProjectHealthUpdate ||
		result.Candidates[0].Subject != project {
		t.Fatalf("project-health candidates = %+v", result.Candidates)
	}
}

// Grant and revoke sources are reduced on both sides of their exact cut. The
// beneficiary comes from the reduced grant lineage, including for a revoke
// whose payload carries only the grant id.
func TestGrantFactBuilderCoversGrantAndRevoke(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "grant.db"))
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.actorKey.Public().Hex(), f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, f.actorKey.Public().Hex(), organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	grantEvent, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: team, Principal: f.recipientID,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := grantEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, grantEvent)
	generation, source := notificationSourceForEvent(t, store, f.repository, grantEvent.ID.Hex())
	result := evaluateSource(t, f, store, generation, source)
	if len(result.Candidates) != 1 || result.Candidates[0].Rule != protocol.NotificationRuleGrantChanged ||
		result.Candidates[0].Recipient != f.recipientID || result.Candidates[0].Subject != grantEvent.ID.Hex() {
		t.Fatalf("grant candidates = %+v", result.Candidates)
	}

	revokeEvent, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: team, Parents: []string{grantEvent.ID.Hex()},
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: team, GrantID: grantEvent.ID.Hex(), Reason: "removed",
		},
	}, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := revokeEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, revokeEvent)
	generation, source = notificationSourceForEvent(t, store, f.repository, revokeEvent.ID.Hex())
	result = evaluateSource(t, f, store, generation, source)
	if len(result.Candidates) != 1 || result.Candidates[0].Recipient != f.recipientID ||
		result.Candidates[0].Subject != grantEvent.ID.Hex() {
		t.Fatalf("revoke candidates = %+v", result.Candidates)
	}

	secondRevoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: team,
		Parents: []string{grantEvent.ID.Hex(), revokeEvent.ID.Hex()},
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: team, GrantID: grantEvent.ID.Hex(), Reason: "still removed",
		},
	}, f.at.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := secondRevoke.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, secondRevoke)
	generation, source = notificationSourceForEvent(t, store, f.repository, secondRevoke.ID.Hex())
	result = evaluateSource(t, f, store, generation, source)
	if len(result.Candidates) != 0 {
		t.Fatalf("idempotent revoke produced candidates = %+v", result.Candidates)
	}
}

// Both view rules are built from the frozen saved-view membership delta over
// task projections immediately before and after each task source.
func TestViewFactBuilderProducesEnteredAndLeftAtTheSourceCut(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "view.db"))
	coordinate, err := protocol.SavedViewCoordinate(f.recipientID, protocol.ViewScopePersonal, f.repository, "todo")
	if err != nil {
		t.Fatal(err)
	}
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIn, Values: []string{f.recipientID},
	}}
	view := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository, Scope: protocol.ViewScopePersonal,
		ScopeToken: f.repository, ID: "todo", Visibility: protocol.ViewVisibilityPersonal,
		ViewCoordinate: coordinate, Action: protocol.SavedViewActionCreate, Owner: f.recipientID,
		Policy: f.policy, PolicyEventID: f.policyEvent, Name: "Todo", TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus}},
	}
	viewEvent, err := nostrig.BuildSavedViewEntityEvent(view, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, viewEvent)
	intentID, _ := protocol.ViewUserIntentID(coordinate)
	intent := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: f.repository, Owner: f.recipientID,
		ViewCoordinate: coordinate, IntentID: intentID, Action: protocol.ViewIntentSubscribe,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Subscription: &protocol.ViewSubscriptionV1{Enabled: true,
			Target:      protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetPrincipal, Principal: f.recipientID},
			ViewEventID: viewEvent.ID.Hex()},
	}
	intentEvent, err := nostrig.BuildViewUserIntentEntityEvent(intent, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := intentEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, intentEvent)

	seed := f.taskOperation(t, f.at.Add(2*time.Second), "task-view", "title", "Watch me")
	ingest(t, index, seed)
	lifecycle := f.lifecycleOperation(t, f.at.Add(3*time.Second), "task-view", "open", protocol.StatusUnstarted, seed.ID.Hex())
	if result := ingest(t, index, lifecycle); result.Status != indexer.IngestApplied {
		t.Fatalf("lifecycle = %+v", result)
	}
	entered := f.taskOperation(t, f.at.Add(4*time.Second), "task-view", "assignee", f.recipientID, lifecycle.ID.Hex())
	if result := ingest(t, index, entered); result.Status != indexer.IngestApplied {
		t.Fatalf("entered = %+v", result)
	}
	left := f.taskOperation(t, f.at.Add(5*time.Second), "task-view", "assignee", f.actorKey.Public().Hex(), entered.ID.Hex())
	ingest(t, index, left)

	generation, seedSource := notificationSourceForEvent(t, store, f.repository, seed.ID.Hex())
	seedResult := evaluateSource(t, f, store, generation, seedSource)
	if _, ok := candidateForRule(seedResult, protocol.NotificationRuleViewTaskEntered); ok {
		t.Fatalf("an unqueryable early task entered a view: %+v", seedResult.Candidates)
	}
	_, enteredSource := notificationSourceForEvent(t, store, f.repository, entered.ID.Hex())
	enteredResult := evaluateSource(t, f, store, generation, enteredSource)
	enteredCandidate, enteredOK := candidateForRule(enteredResult, protocol.NotificationRuleViewTaskEntered)
	if !enteredOK {
		t.Fatalf("entered candidates = %+v", enteredResult.Candidates)
	}
	_, leftSource := notificationSourceForEvent(t, store, f.repository, left.ID.Hex())
	leftResult := evaluateSource(t, f, store, generation, leftSource)
	leftCandidate, leftOK := candidateForRule(leftResult, protocol.NotificationRuleViewTaskLeft)
	if !leftOK {
		t.Fatalf("left candidates = %+v", leftResult.Candidates)
	}
	if enteredCandidate.IdempotencyKey == leftCandidate.IdempotencyKey {
		t.Fatal("entered and left coalesced despite distinct frozen rule pins")
	}
	again := evaluateSource(t, f, store, generation, enteredSource)
	againCandidate, ok := candidateForRule(again, protocol.NotificationRuleViewTaskEntered)
	if !ok || againCandidate.IdempotencyKey != enteredCandidate.IdempotencyKey {
		t.Fatal("re-derived view transition changed its idempotency key")
	}
	delivery, err := enteredCandidate.Delivery("view-cut-test")
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := index.RecordDerivedNotification(context.Background(), delivery, f.at.Add(time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	page, err := index.Inbox(context.Background(), indexer.InboxRequest{
		Repository: f.repository, Owner: f.recipientID, EvaluatedAt: f.at.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Item.Key.IdempotencyKey != enteredCandidate.IdempotencyKey {
		t.Fatalf("repeated view derivation produced distinct inbox items: %+v", page.Entries)
	}
}

func candidateForRule(result notification.EvaluationResult, rule protocol.NotificationRuleV1) (notification.Candidate, bool) {
	for _, candidate := range result.Candidates {
		if candidate.Rule == rule {
			return candidate, true
		}
	}
	return notification.Candidate{}, false
}
