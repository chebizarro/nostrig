package protocol

import (
	"reflect"
	"strings"
	"testing"
)

const inboxCreatedAt int64 = 1772957400

func (f savedViewFixture) inboxItem(action InboxActionV1) InboxStateV1 {
	bucket, err := InboxItemBucket(strings.Repeat("7", 64))
	if err != nil {
		panic(err)
	}
	payload := InboxStateV1{
		Schema:        SchemaInboxStateV1,
		Repository:    f.repository,
		Owner:         f.owner,
		Bucket:        bucket,
		Action:        action,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
	}
	at := inboxCreatedAt
	switch action {
	case InboxActionRead:
		payload.ReadAt = &at
	case InboxActionDismiss:
		payload.DismissedAt = &at
	case InboxActionSnooze:
		later := at + 3600
		payload.SnoozedUntil = &later
	}
	return payload
}

func (f savedViewFixture) inboxCursor(occurredAt int64, key string) InboxStateV1 {
	return InboxStateV1{
		Schema:        SchemaInboxStateV1,
		Repository:    f.repository,
		Owner:         f.owner,
		Bucket:        InboxCursorBucket,
		Action:        InboxActionAdvance,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		LastSeen: &NotificationCursorV1{
			OccurredAt:     occurredAt,
			SourceEventID:  strings.Repeat("7", 64),
			RuleRevision:   strings.Repeat("8", 64),
			Channel:        NotificationChannelInbox,
			IdempotencyKey: key,
		},
	}
}

// Inbox state is sharded by bucket so two devices acting on two different
// notifications never contend. The principal is carried once, by the
// coordinate's author; the bucket names the notification, not the person.
func TestInboxStateIsShardedAndOwnerKeyed(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.inboxItem(InboxActionRead)
	if err := ValidateInboxState(payload); err != nil {
		t.Fatalf("valid inbox state was rejected: %v", err)
	}
	if err := ValidateInboxStateInstant(payload, inboxCreatedAt); err != nil {
		t.Fatalf("valid inbox instant was rejected: %v", err)
	}

	d, err := InboxStateDValue(f.repository, payload.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseDValue(d)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Namespace != "inbox" || parsed.Scope != f.repository || parsed.ID != payload.Bucket {
		t.Fatalf("d value decomposes to %+v", parsed)
	}

	coordinate, err := InboxStateCoordinate(f.owner, f.repository, payload.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	owner, repository, bucket, err := ParseInboxStateCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if owner != f.owner || repository != f.repository || bucket != payload.Bucket {
		t.Fatalf("round trip = %s / %s / %s", owner, repository, bucket)
	}

	entity, err := BuildInboxStateEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeInboxState(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, payload) {
		t.Fatal("decoding inbox state did not return what was built")
	}
}

// There are exactly two bucket shapes, and the item bucket is derived from the
// idempotency key so a client-derived notification and a delivered one land in
// the same place.
func TestInboxBucketGrammar(t *testing.T) {
	key := strings.Repeat("7", 64)
	bucket, err := InboxItemBucket(key)
	if err != nil {
		t.Fatal(err)
	}
	kind, parsedKey, err := ParseInboxBucket(bucket)
	if err != nil {
		t.Fatal(err)
	}
	if kind != InboxBucketItem || parsedKey != key {
		t.Fatalf("bucket parsed to %s / %s", kind, parsedKey)
	}
	kind, parsedKey, err = ParseInboxBucket(InboxCursorBucket)
	if err != nil || kind != InboxBucketCursor || parsedKey != "" {
		t.Fatalf("cursor bucket parsed to %s / %s / %v", kind, parsedKey, err)
	}

	for _, invalid := range []string{"", "item-", "item-nothex", "cursor", "cursor-inbox-2", strings.Repeat("7", 64)} {
		if _, _, err := ParseInboxBucket(invalid); err == nil {
			t.Fatalf("bucket %q was accepted", invalid)
		}
	}
	if _, err := InboxItemBucket("ABC"); err == nil {
		t.Fatal("an item bucket was built from something that is not an idempotency key")
	}
}

// An action may only carry the field it names, and the fields it does carry are
// measured against the signature that carried them.
func TestInboxActionAndInstantRules(t *testing.T) {
	f := newSavedViewFixture(t)
	cases := map[string]struct {
		mutate    func(*InboxStateV1)
		createdAt int64
	}{
		"read on the cursor bucket": {
			mutate: func(p *InboxStateV1) { p.Bucket = InboxCursorBucket },
		},
		"advance on an item bucket": {
			mutate: func(p *InboxStateV1) {
				p.Action = InboxActionAdvance
				p.ReadAt = nil
				cursor := f.inboxCursor(inboxCreatedAt, strings.Repeat("9", 64))
				p.LastSeen = cursor.LastSeen
			},
		},
		"read that sets nothing": {
			mutate: func(p *InboxStateV1) { p.ReadAt = nil },
		},
		"read that also dismisses": {
			mutate: func(p *InboxStateV1) { at := inboxCreatedAt; p.DismissedAt = &at },
			// Carrying dismissal on a read is refused by succession, not by the
			// canonicalizer: a root read may not claim a dismissal happened.
		},
		"item revision carrying a cursor": {
			mutate: func(p *InboxStateV1) {
				cursor := f.inboxCursor(inboxCreatedAt, strings.Repeat("9", 64))
				p.LastSeen = cursor.LastSeen
			},
		},
		"unknown action": {
			mutate: func(p *InboxStateV1) { p.Action = "archive" },
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.inboxItem(InboxActionRead)
			testCase.mutate(&payload)
			canonical, err := CanonicalInboxStateV1(payload)
			if err != nil {
				return
			}
			if name == "read that also dismisses" {
				if err := ValidateInboxStateRoot(canonical); err == nil {
					t.Fatal("a root read claiming a dismissal was accepted")
				}
				return
			}
			t.Fatalf("%s was accepted", name)
		})
	}

	// Read and dismissal instants equal the signed instant; a backdated read
	// would let a client claim it had seen something without touching the
	// signature.
	read := f.inboxItem(InboxActionRead)
	if err := ValidateInboxStateInstant(read, inboxCreatedAt+1); err == nil {
		t.Fatal("a read_at disagreeing with the signed instant was accepted")
	}

	// The rule binds the field the action sets, and only that one. Succession
	// requires a snooze to preserve the read mark it did not make, and that
	// mark was signed earlier -- so demanding it equal this revision's instant
	// would make every legal successor impossible to write.
	preserved := f.inboxItem(InboxActionSnooze)
	earlier := inboxCreatedAt - 600
	preserved.ReadAt = &earlier
	if err := ValidateInboxStateInstant(preserved, inboxCreatedAt); err != nil {
		t.Fatalf("a snooze preserving an earlier read mark was rejected: %v", err)
	}
	future := inboxCreatedAt + 600
	preserved.ReadAt = &future
	if err := ValidateInboxStateInstant(preserved, inboxCreatedAt); err == nil {
		t.Fatal("a preserved read mark from a revision that has not happened yet was accepted")
	}

	snooze := f.inboxItem(InboxActionSnooze)
	if err := ValidateInboxStateInstant(snooze, inboxCreatedAt); err != nil {
		t.Fatalf("a valid snooze was rejected: %v", err)
	}
	past := inboxCreatedAt - 1
	snooze.SnoozedUntil = &past
	if err := ValidateInboxStateInstant(snooze, inboxCreatedAt); err == nil {
		t.Fatal("a snooze into the past was accepted")
	}
	now := inboxCreatedAt
	snooze.SnoozedUntil = &now
	if err := ValidateInboxStateInstant(snooze, inboxCreatedAt); err == nil {
		t.Fatal("a snooze that expires the moment it is signed was accepted")
	}
	far := inboxCreatedAt + MaxInboxSnoozeSeconds + 1
	snooze.SnoozedUntil = &far
	if err := ValidateInboxStateInstant(snooze, inboxCreatedAt); err == nil {
		t.Fatal("an unbounded snooze was accepted")
	}
}

// A successor may only move the field its action names. That is what stops a
// phone that had not seen a laptop's read mark from quietly rolling it back.
func TestInboxSuccessionPreservesUnrelatedState(t *testing.T) {
	f := newSavedViewFixture(t)
	readAt := inboxCreatedAt
	snoozedUntil := inboxCreatedAt + 3600

	previous := f.inboxItem(InboxActionRead)
	previous.ReadAt = &readAt

	t.Run("a snooze keeps the read mark", func(t *testing.T) {
		next := f.inboxItem(InboxActionSnooze)
		next.PreviousEventID = strings.Repeat("d", 64)
		next.ReadAt = &readAt
		if err := ValidateInboxStateSuccession(previous, next); err != nil {
			t.Fatalf("a valid snooze successor was rejected: %v", err)
		}
	})

	t.Run("a snooze that drops the read mark is refused", func(t *testing.T) {
		next := f.inboxItem(InboxActionSnooze)
		next.PreviousEventID = strings.Repeat("d", 64)
		if err := ValidateInboxStateSuccession(previous, next); err == nil {
			t.Fatal("a successor silently unread the notification")
		}
	})

	t.Run("a read mark never moves backward", func(t *testing.T) {
		next := f.inboxItem(InboxActionRead)
		next.PreviousEventID = strings.Repeat("d", 64)
		earlier := readAt - 60
		next.ReadAt = &earlier
		if err := ValidateInboxStateSuccession(previous, next); err == nil {
			t.Fatal("a read mark moved backward")
		}
	})

	t.Run("dismissal is terminal", func(t *testing.T) {
		dismissed := f.inboxItem(InboxActionDismiss)
		next := f.inboxItem(InboxActionRead)
		next.PreviousEventID = strings.Repeat("d", 64)
		if err := ValidateInboxStateSuccession(dismissed, next); err == nil {
			t.Fatal("a dismissed notification was revived")
		}
	})

	t.Run("a dismissal keeps the snooze it replaced", func(t *testing.T) {
		snoozed := f.inboxItem(InboxActionSnooze)
		snoozed.SnoozedUntil = &snoozedUntil
		next := f.inboxItem(InboxActionDismiss)
		next.PreviousEventID = strings.Repeat("d", 64)
		if err := ValidateInboxStateSuccession(snoozed, next); err == nil {
			t.Fatal("a dismissal dropped the snooze it replaced")
		}
		next.SnoozedUntil = &snoozedUntil
		if err := ValidateInboxStateSuccession(snoozed, next); err != nil {
			t.Fatalf("a valid dismissal was rejected: %v", err)
		}
	})

	t.Run("a successor names its predecessor", func(t *testing.T) {
		next := f.inboxItem(InboxActionSnooze)
		next.ReadAt = &readAt
		if err := ValidateInboxStateSuccession(previous, next); err == nil {
			t.Fatal("a successor with no predecessor was accepted")
		}
	})

	t.Run("a successor cannot change whose bucket it is", func(t *testing.T) {
		next := f.inboxItem(InboxActionSnooze)
		next.PreviousEventID = strings.Repeat("d", 64)
		next.ReadAt = &readAt
		next.Owner = f.other
		if err := ValidateInboxStateSuccession(previous, next); err == nil {
			t.Fatal("a successor changed its owner")
		}
	})
}

// The cursor is a total order over five components, and it only ever advances.
// A cursor that could stand still would re-deliver a prefix of the stream at
// every restart.
func TestNotificationCursorOrderAndMonotonicity(t *testing.T) {
	f := newSavedViewFixture(t)
	first := f.inboxCursor(1000, strings.Repeat("1", 64))
	second := f.inboxCursor(1000, strings.Repeat("2", 64))
	third := f.inboxCursor(2000, strings.Repeat("0", 64))

	if CompareNotificationCursors(*first.LastSeen, *first.LastSeen) != 0 {
		t.Fatal("a cursor does not equal itself")
	}
	if CompareNotificationCursors(*first.LastSeen, *second.LastSeen) != -1 {
		t.Fatal("two cursors at one instant are not ordered by their keys")
	}
	if CompareNotificationCursors(*third.LastSeen, *second.LastSeen) != 1 {
		t.Fatal("a later instant does not sort after an earlier one")
	}

	second.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateInboxStateSuccession(first, second); err != nil {
		t.Fatalf("a valid cursor advance was rejected: %v", err)
	}
	stalled := f.inboxCursor(1000, strings.Repeat("1", 64))
	stalled.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateInboxStateSuccession(first, stalled); err == nil {
		t.Fatal("a cursor that stood still was accepted")
	}
	retreating := f.inboxCursor(500, strings.Repeat("1", 64))
	retreating.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateInboxStateSuccession(first, retreating); err == nil {
		t.Fatal("a cursor that retreated was accepted")
	}

	// The cursor position of a delivery is its source's signed instant, so a
	// worker catching up a day late does not reorder somebody's inbox around
	// whenever it happened to run.
	delivery := f.delivery(t, f.pins())
	cursor := NotificationCursorFromDelivery(delivery)
	if cursor.OccurredAt != delivery.SourceCreatedAt || cursor.IdempotencyKey != delivery.IdempotencyKey {
		t.Fatalf("delivery cursor = %+v", cursor)
	}
	if err := ValidateNotificationCursor(cursor); err != nil {
		t.Fatalf("a delivery's own cursor is invalid: %v", err)
	}
}

// The presentation precedence is frozen: dismissed, then snoozed, then read,
// then unread. Snooze expiry is a function of the evaluation instant, so an
// offline client and a worker agree about it without either publishing
// anything.
func TestInboxPresentationPrecedence(t *testing.T) {
	f := newSavedViewFixture(t)
	item := *f.inboxCursor(1000, strings.Repeat("1", 64)).LastSeen
	later := *f.inboxCursor(2000, strings.Repeat("1", 64)).LastSeen

	read := inboxCreatedAt
	snoozedUntil := inboxCreatedAt + 3600
	dismissed := inboxCreatedAt

	state := func(mutate func(*InboxStateV1)) *InboxStateV1 {
		payload := f.inboxItem(InboxActionRead)
		payload.ReadAt = nil
		mutate(&payload)
		return &payload
	}

	cases := []struct {
		name        string
		state       *InboxStateV1
		lastSeen    *NotificationCursorV1
		evaluatedAt int64
		want        InboxPresentationV1
	}{
		{"nothing at all", nil, nil, inboxCreatedAt, InboxPresentationUnread},
		{"dismissed beats everything", state(func(p *InboxStateV1) {
			p.ReadAt = &read
			p.SnoozedUntil = &snoozedUntil
			p.DismissedAt = &dismissed
		}), &later, inboxCreatedAt, InboxPresentationDismissed},
		{"snoozed beats read", state(func(p *InboxStateV1) {
			p.ReadAt = &read
			p.SnoozedUntil = &snoozedUntil
		}), nil, inboxCreatedAt, InboxPresentationSnoozed},
		{"snooze expires at its own boundary", state(func(p *InboxStateV1) {
			p.SnoozedUntil = &snoozedUntil
		}), nil, snoozedUntil, InboxPresentationUnread},
		{"snooze holds one second earlier", state(func(p *InboxStateV1) {
			p.SnoozedUntil = &snoozedUntil
		}), nil, snoozedUntil - 1, InboxPresentationSnoozed},
		{"explicitly read", state(func(p *InboxStateV1) { p.ReadAt = &read }), nil, inboxCreatedAt, InboxPresentationRead},
		{"covered by the cursor", nil, &later, inboxCreatedAt, InboxPresentationRead},
		{"exactly at the cursor", nil, &item, inboxCreatedAt, InboxPresentationRead},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ResolveInboxPresentation(testCase.state, item, testCase.lastSeen, testCase.evaluatedAt)
			if got != testCase.want {
				t.Fatalf("presentation = %q, want %q", got, testCase.want)
			}
		})
	}

	// A notification the cursor has not reached is still unread.
	earlier := *f.inboxCursor(500, strings.Repeat("1", 64)).LastSeen
	if got := ResolveInboxPresentation(nil, item, &earlier, inboxCreatedAt); got != InboxPresentationUnread {
		t.Fatalf("a notification beyond the cursor read as %q", got)
	}
}
