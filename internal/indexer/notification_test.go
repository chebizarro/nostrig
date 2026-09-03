package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// notificationTestAuthorizer allows every preference, inbox revision, and
// delivery. Signer authority is exercised in the coordination package; this
// file exercises projection, not policy.
type notificationTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *notificationTestAuthorizer) DecideNotificationPreferences(context.Context, AuthorizedEvent, protocol.NotificationPreferencesV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *notificationTestAuthorizer) DecideInboxState(context.Context, AuthorizedEvent, protocol.InboxStateV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *notificationTestAuthorizer) DecideNotificationDelivery(context.Context, AuthorizedEvent, protocol.Operation, protocol.NotificationDeliveryV1) (AuthorizationResult, error) {
	return a.decide()
}

type notificationScenario struct {
	owner       gonostr.SecretKey
	ownerPub    string
	worker      gonostr.SecretKey
	workerPub   string
	recipient   gonostr.SecretKey
	recipentPub string
	repository  string
	policy      string
	policyEvent string
	at          time.Time
	events      []*gonostr.Event
}

func newNotificationScenario(t *testing.T) *notificationScenario {
	t.Helper()
	var owner, worker, recipient gonostr.SecretKey
	owner[31], worker[31], recipient[31] = 91, 92, 93
	s := &notificationScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		worker: worker, workerPub: worker.Public().Hex(),
		recipient: recipient, recipentPub: recipient.Public().Hex(),
		policyEvent: hexKey(0xc3), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	return s
}

func (s *notificationScenario) preferences(t *testing.T, owner, previous string, mutate func(*protocol.NotificationPreferencesV1)) protocol.NotificationPreferencesV1 {
	t.Helper()
	payload := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: s.repository, Owner: owner,
		Action: protocol.NotificationPreferenceActionSet, Policy: s.policy, PolicyEventID: s.policyEvent,
		PreviousEventID: previous, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func (s *notificationScenario) inbox(t *testing.T, owner, bucket, previous string, action protocol.InboxActionV1, at time.Time) protocol.InboxStateV1 {
	t.Helper()
	payload := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: s.repository, Owner: owner, Bucket: bucket,
		Action: action, Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
	}
	instant := at.Unix()
	switch action {
	case protocol.InboxActionRead:
		payload.ReadAt = &instant
	case protocol.InboxActionDismiss:
		payload.DismissedAt = &instant
	case protocol.InboxActionSnooze:
		later := instant + 3600
		payload.SnoozedUntil = &later
	}
	return payload
}

func (s *notificationScenario) signPreferences(t *testing.T, payload protocol.NotificationPreferencesV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildNotificationPreferencesEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

func (s *notificationScenario) signInbox(t *testing.T, payload protocol.InboxStateV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildInboxStateEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

// delivery builds one signed inner delivery rumor.
func (s *notificationScenario) delivery(t *testing.T, subject, sourceEventID, workerIdentity string, sourceCreatedAt int64, at time.Time, key gonostr.SecretKey) (*gonostr.Event, protocol.NotificationDeliveryV1) {
	t.Helper()
	pins := protocol.NotificationRulePinsV1{
		EvaluatorRevision: protocol.NotificationEvaluatorRevisionV1,
		Rule:              protocol.NotificationRuleTaskAssigned,
		SubjectType:       protocol.NotificationSubjectTask, Subject: subject,
		ActorRoot: s.ownerPub, PolicyEventID: s.policyEvent,
		PreferenceDigest: hexKey(0x22),
	}
	revision, err := protocol.NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatal(err)
	}
	key256, err := protocol.NotificationIdempotencyKeyV1(s.recipentPub, sourceEventID, revision, protocol.NotificationChannelInbox)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalNotificationDeliveryV1(protocol.NotificationDeliveryV1{
		Schema: protocol.SchemaNotificationDeliveryV1, Repository: s.repository, Recipient: s.recipentPub,
		WorkerIdentity: workerIdentity, SourceType: protocol.NotificationSourceTask,
		SourceEventID: sourceEventID, SourceCreatedAt: sourceCreatedAt,
		Rule: protocol.NotificationRuleTaskAssigned, RuleRevision: revision,
		Channel: protocol.NotificationChannelInbox, SubjectType: protocol.NotificationSubjectTask,
		Subject: subject, IdempotencyKey: key256,
		DerivationEvidence: protocol.NotificationDerivationEvidenceV1{
			Schema: protocol.SchemaNotificationDerivationV1, Repository: s.repository,
			Source: protocol.NotificationSourcePinV1{
				Type: protocol.NotificationSourceTask, EventID: sourceEventID, CreatedAt: sourceCreatedAt,
			},
			Pins: pins, VisibilityRevision: hexKey(0x11),
			EvaluatedAt: sourceCreatedAt + 5, Complete: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildNotificationDeliveryEvent(payload, s.policy, "", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event, payload
}

func newNotificationIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &notificationTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

// build assembles a preference lineage, two inbox buckets, a cursor, and two
// deliveries of one notification: the smallest scenario exercising every rule
// the notification folds have.
func (s *notificationScenario) build(t *testing.T) {
	t.Helper()
	root := s.signPreferences(t, s.preferences(t, s.recipentPub, "", nil), s.recipient, s.at)
	s.signPreferences(t, s.preferences(t, s.recipentPub, root.ID.Hex(), func(p *protocol.NotificationPreferencesV1) {
		p.TaskSubscriptions = []string{"task-1"}
	}), s.recipient, s.at.Add(time.Minute))

	// One worker's delivery, then a second worker's delivery of the same
	// notification: one inbox entry with two provenance IDs.
	first, payload := s.delivery(t, "task-1", hexKey(0x31), "fleet-notify-1", s.at.Unix(), s.at.Add(2*time.Minute), s.worker)
	second, _ := s.delivery(t, "task-1", hexKey(0x31), "fleet-notify-2", s.at.Unix(), s.at.Add(3*time.Minute), s.worker)
	s.events = append(s.events, first, second)

	bucket, err := protocol.InboxItemBucket(payload.IdempotencyKey)
	if err != nil {
		t.Fatal(err)
	}
	read := s.signInbox(t, s.inbox(t, s.recipentPub, bucket, "", protocol.InboxActionRead, s.at.Add(4*time.Minute)), s.recipient, s.at.Add(4*time.Minute))
	snooze := s.inbox(t, s.recipentPub, bucket, read.ID.Hex(), protocol.InboxActionSnooze, s.at.Add(5*time.Minute))
	readAt := s.at.Add(4 * time.Minute).Unix()
	snooze.ReadAt = &readAt
	s.signInbox(t, snooze, s.recipient, s.at.Add(5*time.Minute))

	cursor := s.inbox(t, s.recipentPub, protocol.InboxCursorBucket, "", protocol.InboxActionAdvance, s.at.Add(6*time.Minute))
	cursor.LastSeen = &protocol.NotificationCursorV1{
		OccurredAt: payload.SourceCreatedAt, SourceEventID: payload.SourceEventID,
		RuleRevision: payload.RuleRevision, Channel: payload.Channel, IdempotencyKey: payload.IdempotencyKey,
	}
	s.signInbox(t, cursor, s.recipient, s.at.Add(6*time.Minute))
}

// ingest routes an event through whichever door it is allowed to use. A
// delivery has exactly one, and it is not the public one.
func (s *notificationScenario) ingest(t *testing.T, idx *Indexer, event *gonostr.Event, wrapEventID string) IngestResult {
	t.Helper()
	ctx := context.Background()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if int(event.Kind) == protocol.KindOperation {
		result, err := idx.IngestPrivateNotificationDelivery(ctx, PrivateNotificationDelivery{
			Inner: event, Raw: raw, WrapEventID: wrapEventID, Recipient: s.recipentPub,
		})
		if err != nil {
			t.Fatalf("ingest delivery %s: %v", event.ID.Hex(), err)
		}
		return result
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
	}
	return result
}

// notificationFingerprint is the deterministic evidence two ingest orders must
// agree on.
func notificationFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		preferences, err := tx.ListNotificationPreferences(ctx, generation, indexstore.NotificationPreferencesQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range preferences {
			lines = append(lines, strings.Join([]string{
				"prefs", record.Key.Owner, record.EventID, record.ProjectionDigest,
				string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		states, err := tx.ListInboxStates(ctx, generation, indexstore.InboxStateQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range states {
			lines = append(lines, strings.Join([]string{
				"inbox", record.Key.Owner, record.Key.Bucket, record.EventID, record.ProjectionDigest,
				string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		items, err := tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range items {
			lines = append(lines, strings.Join([]string{
				"item", record.Key.Recipient, record.Key.IdempotencyKey, record.ProjectionDigest,
				strings.Join(record.InnerEventIDs, ","), string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Arrival order is not evidence. Every permutation of one signed corpus must
// produce byte-identical preference, inbox, and item projections, because a
// relay hands two workspaces the same events in whatever order it likes.
func TestNotificationProjectionsAreArrivalOrderIndependent(t *testing.T) {
	scenario := newNotificationScenario(t)
	scenario.build(t)

	forward, forwardStore := newNotificationIndexer(t, filepath.Join(t.TempDir(), "forward.db"))
	for _, event := range scenario.events {
		scenario.ingest(t, forward, event, "")
	}
	want := notificationFingerprint(t, forwardStore, scenario.repository)

	reverse, reverseStore := newNotificationIndexer(t, filepath.Join(t.TempDir(), "reverse.db"))
	for index := len(scenario.events) - 1; index >= 0; index-- {
		scenario.ingest(t, reverse, scenario.events[index], "")
	}
	if got := notificationFingerprint(t, reverseStore, scenario.repository); got != want {
		t.Fatalf("reverse ingest disagrees with forward ingest:\nwant:\n%s\ngot:\n%s", want, got)
	}

	// A duplicate of everything changes nothing: at-least-once delivery means a
	// repeat is expected, and a repeat that produced a second entry would put
	// one notification in an inbox twice.
	for _, event := range scenario.events {
		scenario.ingest(t, forward, event, "")
	}
	if got := notificationFingerprint(t, forwardStore, scenario.repository); got != want {
		t.Fatalf("re-ingesting the corpus changed the projection:\nwant:\n%s\ngot:\n%s", want, got)
	}
}

// A successor whose predecessor has not arrived is retained and left pending,
// and the predecessor's later arrival releases it with no special replay path.
func TestNotificationPreferenceSuccessorWaitsForItsPredecessor(t *testing.T) {
	scenario := newNotificationScenario(t)
	root := scenario.signPreferences(t, scenario.preferences(t, scenario.recipentPub, "", nil), scenario.recipient, scenario.at)
	successor := scenario.signPreferences(t, scenario.preferences(t, scenario.recipentPub, root.ID.Hex(), func(p *protocol.NotificationPreferencesV1) {
		p.TaskSubscriptions = []string{"task-1"}
	}), scenario.recipient, scenario.at.Add(time.Minute))

	idx, store := newNotificationIndexer(t, filepath.Join(t.TempDir(), "pending.db"))
	if result := scenario.ingest(t, idx, successor, ""); result.Status != IngestQuarantined || result.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("orphan successor = %+v", result)
	}
	if result := scenario.ingest(t, idx, root, ""); result.Status != IngestApplied {
		t.Fatalf("root = %+v", result)
	}

	key := indexstore.NotificationPreferencesKey{Repository: scenario.repository, Owner: scenario.recipentPub}
	ctx := context.Background()
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		record, found, err := tx.NotificationPreferences(ctx, key, generation)
		if err != nil || !found {
			t.Fatalf("preferences found=%v err=%v", found, err)
		}
		if record.EventID != successor.ID.Hex() {
			t.Fatal("the released successor is not the current revision")
		}
		if record.Completeness != indexstore.CompletenessComplete {
			t.Fatalf("released projection is still qualified: %s/%s", record.Completeness, record.Reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Two devices acting on one notification without seeing each other produce two
// revisions. Exactly one is what a relay would keep; the fields are never
// silently combined, because a merged state is one neither device signed.
func TestConcurrentInboxRevisionsAreResolvedNotMerged(t *testing.T) {
	scenario := newNotificationScenario(t)
	bucket, err := protocol.InboxItemBucket(hexKey(0x44))
	if err != nil {
		t.Fatal(err)
	}
	root := scenario.signInbox(t, scenario.inbox(t, scenario.recipentPub, bucket, "", protocol.InboxActionRead, scenario.at), scenario.recipient, scenario.at)

	// Both devices saw the read mark and neither saw the other.
	readAt := scenario.at.Unix()
	phone := scenario.inbox(t, scenario.recipentPub, bucket, root.ID.Hex(), protocol.InboxActionSnooze, scenario.at.Add(time.Minute))
	phone.ReadAt = &readAt
	laptop := scenario.inbox(t, scenario.recipentPub, bucket, root.ID.Hex(), protocol.InboxActionDismiss, scenario.at.Add(2*time.Minute))
	laptop.ReadAt = &readAt
	phoneEvent := scenario.signInbox(t, phone, scenario.recipient, scenario.at.Add(time.Minute))
	laptopEvent := scenario.signInbox(t, laptop, scenario.recipient, scenario.at.Add(2*time.Minute))

	idx, store := newNotificationIndexer(t, filepath.Join(t.TempDir(), "concurrent.db"))
	for _, event := range []*gonostr.Event{root, phoneEvent, laptopEvent} {
		scenario.ingest(t, idx, event, "")
	}

	ctx := context.Background()
	key := indexstore.InboxStateKey{Repository: scenario.repository, Owner: scenario.recipentPub, Bucket: bucket}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		record, found, err := tx.InboxState(ctx, key, generation)
		if err != nil || !found {
			t.Fatalf("inbox found=%v err=%v", found, err)
		}
		// The later revision wins replaceable resolution, and it kept the read
		// mark it was required to preserve.
		if record.EventID != laptopEvent.ID.Hex() || record.State.DismissedAt == nil || record.State.ReadAt == nil {
			t.Fatalf("winner = %+v", record.State)
		}
		if record.State.SnoozedUntil != nil {
			t.Fatal("the loser's snooze leaked into the winner, so two revisions were merged")
		}
		// The loser is retained rather than dropped: a device holding it has to
		// be able to learn it lost.
		loser, found, err := tx.InboxStateRevision(ctx, scenario.repository, generation, phoneEvent.ID.Hex())
		if err != nil || !found || loser.State.SnoozedUntil == nil {
			t.Fatalf("losing revision found=%v err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Two deliveries of one notification coalesce; a third that reuses the key for
// a different notification is quarantined rather than allowed to overwrite what
// the recipient was already told.
func TestDeliveriesCoalesceAndKeyReuseIsQuarantined(t *testing.T) {
	scenario := newNotificationScenario(t)
	first, payload := scenario.delivery(t, "task-1", hexKey(0x31), "fleet-notify-1", scenario.at.Unix(), scenario.at.Add(time.Minute), scenario.worker)
	second, _ := scenario.delivery(t, "task-1", hexKey(0x31), "fleet-notify-2", scenario.at.Unix(), scenario.at.Add(2*time.Minute), scenario.worker)

	idx, store := newNotificationIndexer(t, filepath.Join(t.TempDir(), "coalesce.db"))
	scenario.ingest(t, idx, first, hexKey(0x51))
	scenario.ingest(t, idx, second, hexKey(0x52))
	// The very same wrap again: a duplicate is expected under at-least-once
	// delivery and must not become a second anything.
	if result := scenario.ingest(t, idx, first, hexKey(0x51)); result.Status != IngestDuplicate {
		t.Fatalf("duplicate wrap = %+v", result)
	}

	ctx := context.Background()
	key := indexstore.NotificationDeliveryKey{
		Repository: scenario.repository, Recipient: scenario.recipentPub, IdempotencyKey: payload.IdempotencyKey,
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		item, found, err := tx.NotificationItem(ctx, key, generation)
		if err != nil || !found {
			t.Fatalf("item found=%v err=%v", found, err)
		}
		if len(item.InnerEventIDs) != 2 {
			t.Fatalf("two deliveries produced %v", item.InnerEventIDs)
		}
		if item.Delivery.WorkerIdentity != "fleet-notify-1" {
			t.Fatalf("the earliest delivery did not define the item: %s", item.Delivery.WorkerIdentity)
		}
		items, err := tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{
			Repository: scenario.repository, Recipient: scenario.recipentPub,
		})
		if err != nil || len(items) != 1 {
			t.Fatalf("one notification produced %d inbox entries", len(items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A key reused for a different subject is a different notification under
	// one identity. It is refused; the recipient keeps what they were told.
	conflicting := payload
	conflicting.Subject = "task-9"
	conflicting.DerivationEvidence.Pins.Subject = "task-9"
	value, err := json.Marshal(conflicting)
	if err != nil {
		t.Fatal(err)
	}
	forged := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindOperation), CreatedAt: gonostr.Timestamp(scenario.at.Add(3 * time.Minute).Unix()),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainNotification.Topic()},
			{protocol.TagOp, string(protocol.OpNotificationDeliver)},
			{protocol.TagAddress, scenario.repository},
			{protocol.TagAddress, scenario.policy},
			{protocol.TagPubKey, scenario.recipentPub},
		},
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainNotification, Op: protocol.OpNotificationDeliver,
		Repository: scenario.repository, Policy: scenario.policy, PolicyEventID: scenario.policyEvent, Value: value,
	}
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	forged.Content = string(content)
	if err := forged.Sign(scenario.worker); err != nil {
		t.Fatal(err)
	}
	// The forged delivery is internally consistent -- its own key still
	// recomputes -- so it is a genuine collision rather than a malformed event.
	if forged.ID.Hex() == "" {
		t.Fatal("forged delivery was not signed")
	}
	raw, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	result, err := idx.IngestPrivateNotificationDelivery(ctx, PrivateNotificationDelivery{
		Inner: forged, Raw: raw, Recipient: scenario.recipentPub,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Either the payload refuses to recompute -- the idempotency key no longer
	// matches its own pins -- or the fold quarantines it. Both are refusals;
	// what must never happen is the existing item changing.
	if result.Status == IngestApplied {
		t.Fatalf("a delivery reusing one key for another notification was applied: %+v", result)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		item, found, err := tx.NotificationItem(ctx, key, generation)
		if err != nil || !found || item.Delivery.Subject != "task-1" {
			t.Fatalf("the existing notification was overwritten: found=%v item=%+v", found, item.Delivery.Subject)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A delivery published as repository plaintext is refused outright. It is not
// an early notification; it is a recipient, a rule, and a repository published
// to every relay that stores it.
func TestPlaintextNotificationDeliveryIsRefusedByPublicIngest(t *testing.T) {
	scenario := newNotificationScenario(t)
	event, _ := scenario.delivery(t, "task-1", hexKey(0x31), "fleet-notify-1", scenario.at.Unix(), scenario.at.Add(time.Minute), scenario.worker)

	idx, store := newNotificationIndexer(t, filepath.Join(t.TempDir(), "plaintext.db"))
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonNotificationDeliveryNotPrivate {
		t.Fatalf("plaintext delivery = %+v", result)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		if _, found, err := tx.ValidEvent(ctx, event.ID.Hex()); err != nil || found {
			t.Fatalf("a plaintext delivery was retained: found=%v err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Rebuilding from the retained signed inputs reproduces the same projections.
// The index is disposable; the events are not.
func TestNotificationProjectionsSurviveRebuild(t *testing.T) {
	scenario := newNotificationScenario(t)
	scenario.build(t)

	idx, store := newNotificationIndexer(t, filepath.Join(t.TempDir(), "rebuild.db"))
	for _, event := range scenario.events {
		scenario.ingest(t, idx, event, "")
	}
	before := notificationFingerprint(t, store, scenario.repository)

	result, err := idx.RebuildRepository(context.Background(), scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("rebuild activated=%v err=%v", result.Activated, err)
	}
	if after := notificationFingerprint(t, store, scenario.repository); after != before {
		t.Fatalf("rebuild changed the projection:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// And a workspace that received the same corpus in the opposite order
	// rebuilds to the same thing. This is the property the whole generation
	// mechanism rests on: the index is disposable because it can always be
	// re-derived, and "re-derived" has to mean one answer, not one per
	// workspace.
	reverse, reverseStore := newNotificationIndexer(t, filepath.Join(t.TempDir(), "rebuild-reverse.db"))
	for index := len(scenario.events) - 1; index >= 0; index-- {
		scenario.ingest(t, reverse, scenario.events[index], "")
	}
	reverseResult, err := reverse.RebuildRepository(context.Background(), scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !reverseResult.Activated {
		t.Fatalf("reverse rebuild activated=%v err=%v", reverseResult.Activated, err)
	}
	if after := notificationFingerprint(t, reverseStore, scenario.repository); after != before {
		t.Fatalf("a rebuild from permuted inputs disagrees:\nwant:\n%s\ngot:\n%s", before, after)
	}
}

// The read side answers what a caller actually asks: which preferences govern
// this principal, and what is in their inbox right now.
func TestNotificationResolutionLayer(t *testing.T) {
	scenario := newNotificationScenario(t)
	scenario.build(t)
	idx, _ := newNotificationIndexer(t, filepath.Join(t.TempDir(), "resolve.db"))
	for _, event := range scenario.events {
		scenario.ingest(t, idx, event, "")
	}
	ctx := context.Background()

	signed, err := idx.EffectiveNotificationPreferences(ctx, scenario.repository, scenario.recipentPub, scenario.policy, scenario.policyEvent)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Default || signed.EventID == "" || len(signed.Preferences.TaskSubscriptions) != 1 {
		t.Fatalf("signed preferences = %+v", signed)
	}
	// A principal who has published nothing is governed by the virtual default,
	// and its digest is a real one a rule revision can commit to.
	fallback, err := idx.EffectiveNotificationPreferences(ctx, scenario.repository, scenario.ownerPub, scenario.policy, scenario.policyEvent)
	if err != nil {
		t.Fatal(err)
	}
	if !fallback.Default || fallback.EventID != "" || len(fallback.Digest) != 64 {
		t.Fatalf("default preferences = %+v", fallback)
	}
	if !fallback.Preferences.Enabled || len(fallback.Preferences.Routes) != 1 {
		t.Fatalf("the default is not enabled-with-one-inbox-route: %+v", fallback.Preferences)
	}
	if fallback.Digest == signed.Digest {
		t.Fatal("the default and a signed document share a digest")
	}

	// The snooze in the corpus runs for an hour from its own signed instant.
	snoozedAt := scenario.at.Add(5 * time.Minute).Unix()
	page, err := idx.Inbox(ctx, InboxRequest{
		Repository: scenario.repository, Owner: scenario.recipentPub, EvaluatedAt: snoozedAt + 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || !page.Complete {
		t.Fatalf("inbox page = %+v", page)
	}
	if page.Entries[0].Presentation != protocol.InboxPresentationSnoozed {
		t.Fatalf("presentation = %q, want snoozed", page.Entries[0].Presentation)
	}
	if page.LastSeen == nil {
		t.Fatal("the owner's signed cursor was not reported")
	}

	// Past the boundary the snooze has expired, and the explicit read mark
	// underneath it takes over.
	expired, err := idx.Inbox(ctx, InboxRequest{
		Repository: scenario.repository, Owner: scenario.recipentPub, EvaluatedAt: snoozedAt + 3601,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(expired.Entries) != 1 || expired.Entries[0].Presentation != protocol.InboxPresentationRead {
		t.Fatalf("expired snooze presentation = %+v", expired.Entries)
	}

	// A presentation filter narrows the page without changing the stream.
	none, err := idx.Inbox(ctx, InboxRequest{
		Repository: scenario.repository, Owner: scenario.recipentPub, EvaluatedAt: snoozedAt + 3601,
		Presentations: []protocol.InboxPresentationV1{protocol.InboxPresentationUnread},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(none.Entries) != 0 || none.Next == nil {
		t.Fatalf("filtered page = %+v", none)
	}

	// An inbox with no explicit instant is a refusal: snooze expiry is a
	// function of that instant, so defaulting it would answer two ways in one
	// second and leave no evidence of which.
	if _, err := idx.Inbox(ctx, InboxRequest{Repository: scenario.repository, Owner: scenario.recipentPub}); err == nil {
		t.Fatal("an inbox without an evaluation instant was answered")
	}
}
