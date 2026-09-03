package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubNotificationState struct {
	preferences      indexstore.NotificationPreferencesRecord
	preferencesFound bool
	revision         indexstore.NotificationPreferencesRecord
	revisionFound    bool
	inbox            indexstore.InboxStateRecord
	inboxFound       bool
	item             indexstore.NotificationItemRecord
	itemFound        bool
	err              error
}

func (s *stubNotificationState) LoadNotificationPreferences(context.Context, indexstore.NotificationPreferencesKey) (indexstore.NotificationPreferencesRecord, bool, error) {
	return s.preferences, s.preferencesFound, s.err
}

func (s *stubNotificationState) LoadNotificationPreferencesRevision(context.Context, string, string) (indexstore.NotificationPreferencesRecord, bool, error) {
	return s.revision, s.revisionFound, s.err
}

func (s *stubNotificationState) LoadInboxState(context.Context, indexstore.InboxStateKey) (indexstore.InboxStateRecord, bool, error) {
	return s.inbox, s.inboxFound, s.err
}

func (s *stubNotificationState) LoadNotificationItem(context.Context, indexstore.NotificationDeliveryKey) (indexstore.NotificationItemRecord, bool, error) {
	return s.item, s.itemFound, s.err
}

type notificationFixture struct {
	ownerKey    gonostr.SecretKey
	deviceKey   gonostr.SecretKey
	owner       string
	device      string
	repository  string
	policy      string
	policyEvent string
	bucket      string
	at          time.Time
}

func newNotificationFixture(t *testing.T) *notificationFixture {
	t.Helper()
	var ownerKey, deviceKey gonostr.SecretKey
	ownerKey[31], deviceKey[31] = 71, 72
	f := &notificationFixture{
		ownerKey: ownerKey, deviceKey: deviceKey,
		owner: ownerKey.Public().Hex(), device: deviceKey.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.bucket, err = protocol.InboxItemBucket(strings.Repeat("7", 64)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *notificationFixture) preferences(previous string, mutate func(*protocol.NotificationPreferencesV1)) protocol.NotificationPreferencesV1 {
	payload := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.owner,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent,
		PreviousEventID: previous, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
	}
	if mutate != nil {
		mutate(&payload)
	}
	return payload
}

func (f *notificationFixture) inboxState(action protocol.InboxActionV1, previous string, at time.Time, mutate func(*protocol.InboxStateV1)) protocol.InboxStateV1 {
	payload := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: f.repository, Owner: f.owner, Bucket: f.bucket,
		Action: action, Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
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
	if mutate != nil {
		mutate(&payload)
	}
	return payload
}

func (f *notificationFixture) signPreferences(t *testing.T, payload protocol.NotificationPreferencesV1, key gonostr.SecretKey, at time.Time) gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildNotificationPreferencesEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return *event
}

func (f *notificationFixture) signInbox(t *testing.T, payload protocol.InboxStateV1, key gonostr.SecretKey, at time.Time) gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildInboxStateEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return *event
}

func (f *notificationFixture) projectInbox(t *testing.T, state *stubNotificationState, payload protocol.InboxStateV1, event gonostr.Event) {
	t.Helper()
	record, err := indexstore.CanonicalInboxStateRecord(indexstore.InboxStateRecord{
		Key:                  indexstore.InboxStateKey{Repository: f.repository, Owner: payload.Owner, Bucket: payload.Bucket},
		ProjectionGeneration: "gen-1", State: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	state.inbox, state.inboxFound = record, true
}

func (f *notificationFixture) projectPreferences(t *testing.T, state *stubNotificationState, payload protocol.NotificationPreferencesV1, event gonostr.Event) {
	t.Helper()
	record, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
		Key:                  indexstore.NotificationPreferencesKey{Repository: f.repository, Owner: payload.Owner},
		ProjectionGeneration: "gen-1", Preferences: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	state.preferences, state.preferencesFound = record, true
}

func inboxRequest(f *notificationFixture, event gonostr.Event, expected string) InboxStatePublishRequest {
	return InboxStatePublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: event,
		CommandID: strings.Repeat("1", 64), CommandSigner: event.PubKey.Hex(),
	}
}

// Two delegated devices of one owner take turns on one notification, each
// naming exactly the revision it saw.
//
// This is the property the whole CAS design exists for. A phone opens the
// lineage, a laptop extends it, and the laptop is a different signing key: a
// rule that required the successor's signer to equal the current revision's
// author would make multi-device use impossible, which is why the check is on
// the predecessor pointer instead.
func TestInboxCASAdmitsASecondDelegatedDevice(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	phone := f.inboxState(protocol.InboxActionRead, "", f.at, nil)
	phoneEvent := f.signInbox(t, phone, f.ownerKey, f.at)
	bundle, err := preparer.PrepareInboxState(ctx, inboxRequest(f, phoneEvent, ""))
	if err != nil || bundle == nil || bundle.Unchanged {
		t.Fatalf("root bundle=%v err=%v", bundle, err)
	}
	f.projectInbox(t, state, phone, phoneEvent)

	// The laptop restates the read mark it did not make and snoozes.
	later := f.at.Add(time.Minute)
	laptop := f.inboxState(protocol.InboxActionSnooze, phoneEvent.ID.Hex(), later, func(p *protocol.InboxStateV1) {
		readAt := f.at.Unix()
		p.ReadAt = &readAt
	})
	laptopEvent := f.signInbox(t, laptop, f.deviceKey, later)
	if laptopEvent.PubKey.Hex() == phoneEvent.PubKey.Hex() {
		t.Fatal("the two devices must sign with different keys for this to prove anything")
	}
	bundle, err = preparer.PrepareInboxState(ctx, inboxRequest(f, laptopEvent, phoneEvent.ID.Hex()))
	if err != nil || bundle == nil {
		t.Fatalf("second device bundle=%v err=%v", bundle, err)
	}
	if bundle.ResourceKind != ResourceKindInboxState || bundle.ResourceID != f.bucket {
		t.Fatalf("bundle identity = %s/%s", bundle.ResourceKind, bundle.ResourceID)
	}
}

// A stale submission is refused deterministically and changes nothing.
func TestInboxCASRefusesStaleSubmissions(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	current := f.inboxState(protocol.InboxActionRead, "", f.at, nil)
	currentEvent := f.signInbox(t, current, f.ownerKey, f.at)
	f.projectInbox(t, state, current, currentEvent)

	later := f.at.Add(time.Minute)
	readAt := f.at.Unix()
	restate := func(p *protocol.InboxStateV1) { p.ReadAt = &readAt }

	cases := map[string]struct {
		expected string
		previous string
		at       time.Time
		reason   string
	}{
		"no expected event": {
			expected: "", previous: currentEvent.ID.Hex(), at: later, reason: NotificationStateConflictStaleProjection,
		},
		"expected event names another revision": {
			expected: strings.Repeat("9", 64), previous: currentEvent.ID.Hex(), at: later,
			reason: NotificationStateConflictStaleProjection,
		},
		"payload names another predecessor": {
			expected: currentEvent.ID.Hex(), previous: strings.Repeat("9", 64), at: later,
			reason: NotificationStateConflictStaleRevision,
		},
		// A successor at the same instant as the revision it replaces loses
		// replaceable resolution as often as it wins it, so accepting it would
		// report a success no reader is guaranteed to see.
		"successor does not win replaceable resolution": {
			expected: currentEvent.ID.Hex(), previous: currentEvent.ID.Hex(), at: f.at,
			reason: NotificationStateConflictStaleTimestamp,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.inboxState(protocol.InboxActionSnooze, testCase.previous, testCase.at, restate)
			event := f.signInbox(t, payload, f.ownerKey, testCase.at)
			bundle, err := preparer.PrepareInboxState(ctx, inboxRequest(f, event, testCase.expected))
			var conflict *ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != testCase.reason {
				t.Fatalf("err=%v want reason %q", err, testCase.reason)
			}
			// A refusal publishes nothing. There is no bundle to stage, so the
			// projected bucket and every other one are untouched by
			// construction rather than by a rollback somebody has to remember.
			if bundle != nil {
				t.Fatalf("a refused submission produced a publication bundle: %#v", bundle)
			}
			if state.inbox.EventID != currentEvent.ID.Hex() {
				t.Fatal("a refused submission changed the projected state")
			}
		})
	}
}

// A conflict on one notification is a conflict about that notification. The
// bucket is part of the identity precisely so acting on one never contends with
// another, and a stale read mark on one must not disturb a second.
func TestInboxConflictsAreScopedToTheirOwnBucket(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	current := f.inboxState(protocol.InboxActionRead, "", f.at, nil)
	currentEvent := f.signInbox(t, current, f.ownerKey, f.at)
	f.projectInbox(t, state, current, currentEvent)

	// A different notification, which this workspace has no state for at all.
	otherBucket, err := protocol.InboxItemBucket(strings.Repeat("8", 64))
	if err != nil {
		t.Fatal(err)
	}
	other := f.inboxState(protocol.InboxActionRead, "", f.at, func(p *protocol.InboxStateV1) { p.Bucket = otherBucket })
	otherEvent := f.signInbox(t, other, f.deviceKey, f.at)

	// The stub answers one bucket, so this proves the shape rather than the
	// lookup: what matters is that a root for a bucket with no state is refused
	// when the caller claims to replace something, and admitted when it does
	// not -- independently of whatever the first bucket holds.
	if _, err := preparer.PrepareInboxState(ctx, inboxRequest(f, otherEvent, strings.Repeat("9", 64))); err == nil {
		t.Fatal("a root claiming to replace an unseen revision was accepted")
	}
	if state.inbox.EventID != currentEvent.ID.Hex() {
		t.Fatal("acting on one notification changed another")
	}
}

// Dismissal is terminal. Reviving a dismissed notification would put the same
// thing in one inbox twice with no way to tell which state is current.
func TestInboxDismissalIsTerminalAtPublication(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	dismissed := f.inboxState(protocol.InboxActionDismiss, "", f.at, nil)
	dismissedEvent := f.signInbox(t, dismissed, f.ownerKey, f.at)
	f.projectInbox(t, state, dismissed, dismissedEvent)

	later := f.at.Add(time.Minute)
	revive := f.inboxState(protocol.InboxActionRead, dismissedEvent.ID.Hex(), later, nil)
	reviveEvent := f.signInbox(t, revive, f.ownerKey, later)
	_, err := preparer.PrepareInboxState(ctx, inboxRequest(f, reviveEvent, dismissedEvent.ID.Hex()))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != InboxConflictDismissed {
		t.Fatalf("err=%v want %q", err, InboxConflictDismissed)
	}
}

// A successor that drops a field its action does not name is refused rather
// than quietly repaired: preserving it would mean publishing bytes the caller
// never signed.
func TestInboxSuccessorMustRestateWhatItIsNotChanging(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	current := f.inboxState(protocol.InboxActionRead, "", f.at, nil)
	currentEvent := f.signInbox(t, current, f.ownerKey, f.at)
	f.projectInbox(t, state, current, currentEvent)

	later := f.at.Add(time.Minute)
	forgetful := f.inboxState(protocol.InboxActionSnooze, currentEvent.ID.Hex(), later, nil)
	forgetfulEvent := f.signInbox(t, forgetful, f.ownerKey, later)
	_, err := preparer.PrepareInboxState(ctx, inboxRequest(f, forgetfulEvent, currentEvent.ID.Hex()))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != InboxConflictActionFieldChanged {
		t.Fatalf("err=%v want %q", err, InboxConflictActionFieldChanged)
	}
}

// Republishing one signed event is not a second revision.
func TestNotificationStateRepublicationIsUnchanged(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}

	payload := f.preferences("", nil)
	event := f.signPreferences(t, payload, f.ownerKey, f.at)
	f.projectPreferences(t, state, payload, event)

	bundle, err := preparer.PrepareNotificationPreferences(ctx, NotificationPreferencesPublishRequest{
		Repository: f.repository, SignedEntity: event,
		CommandID: strings.Repeat("1", 64), CommandSigner: event.PubKey.Hex(),
	})
	if err != nil || bundle == nil || !bundle.Unchanged {
		t.Fatalf("republication bundle=%v err=%v", bundle, err)
	}
}

// Preferences are one whole document, so a root carries no predecessor and a
// successor must name exactly the one it replaces.
func TestNotificationPreferencesCAS(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	state := &stubNotificationState{}
	preparer := &NotificationStateMutationPreparer{State: state}
	request := func(event gonostr.Event, expected string) NotificationPreferencesPublishRequest {
		return NotificationPreferencesPublishRequest{
			Repository: f.repository, ExpectedEventID: expected, SignedEntity: event,
			CommandID: strings.Repeat("1", 64), CommandSigner: event.PubKey.Hex(),
		}
	}

	// A root submitted with an expected event is claiming to replace something
	// this workspace has never seen.
	root := f.preferences("", nil)
	rootEvent := f.signPreferences(t, root, f.ownerKey, f.at)
	_, err := preparer.PrepareNotificationPreferences(ctx, request(rootEvent, strings.Repeat("9", 64)))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != NotificationStateConflictStaleProjection {
		t.Fatalf("root with expected event err=%v", err)
	}
	if _, err := preparer.PrepareNotificationPreferences(ctx, request(rootEvent, "")); err != nil {
		t.Fatalf("root err=%v", err)
	}
	f.projectPreferences(t, state, root, rootEvent)

	later := f.at.Add(time.Minute)
	successor := f.preferences(rootEvent.ID.Hex(), func(p *protocol.NotificationPreferencesV1) {
		p.TaskSubscriptions = []string{"task-1"}
	})
	successorEvent := f.signPreferences(t, successor, f.ownerKey, later)
	bundle, err := preparer.PrepareNotificationPreferences(ctx, request(successorEvent, rootEvent.ID.Hex()))
	if err != nil || bundle == nil || bundle.ResourceKind != ResourceKindNotificationPreferences {
		t.Fatalf("successor bundle=%v err=%v", bundle, err)
	}
	if bundle.ResourceID != f.owner {
		t.Fatalf("bundle names %q, not its owner", bundle.ResourceID)
	}
}

// The command signer is the entity signer. A command that carried somebody
// else's signed document would let one principal publish another's state.
func TestNotificationStateRefusesAMismatchedCommandSigner(t *testing.T) {
	f := newNotificationFixture(t)
	ctx := context.Background()
	preparer := &NotificationStateMutationPreparer{State: &stubNotificationState{}}

	payload := f.preferences("", nil)
	event := f.signPreferences(t, payload, f.ownerKey, f.at)
	_, err := preparer.PrepareNotificationPreferences(ctx, NotificationPreferencesPublishRequest{
		Repository: f.repository, SignedEntity: event,
		CommandID: strings.Repeat("1", 64), CommandSigner: f.device,
	})
	if err == nil || !strings.Contains(err.Error(), "command signer") {
		t.Fatalf("err=%v", err)
	}

	// And the repository under authorization is the one the document names.
	_, err = preparer.PrepareNotificationPreferences(ctx, NotificationPreferencesPublishRequest{
		Repository: "30617:" + f.owner + ":other", SignedEntity: event,
		CommandID: strings.Repeat("1", 64), CommandSigner: f.owner,
	})
	if err == nil || !strings.Contains(err.Error(), "repository mismatch") {
		t.Fatalf("err=%v", err)
	}
}
