package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f teamPolicyFixture) preferences(t *testing.T, owner, previous string, subscriptions []string) protocol.NotificationPreferencesV1 {
	t.Helper()
	payload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: owner,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent,
		PreviousEventID: previous, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
		TaskSubscriptions: subscriptions,
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func (f teamPolicyFixture) preferencesRecord(t *testing.T, generation, owner, eventID, previous string, subscriptions []string, createdAt int64) indexstore.NotificationPreferencesRecord {
	t.Helper()
	record, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
		Key:                  indexstore.NotificationPreferencesKey{Repository: f.repository, Owner: owner},
		ProjectionGeneration: generation, Preferences: f.preferences(t, owner, previous, subscriptions),
		EventID: eventID, Author: owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f teamPolicyFixture) inboxRecord(t *testing.T, generation, owner, bucket, eventID, previous string, action protocol.InboxActionV1, createdAt int64, cursor *protocol.NotificationCursorV1) indexstore.InboxStateRecord {
	t.Helper()
	payload := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: f.repository, Owner: owner, Bucket: bucket,
		Action: action, Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
	}
	switch action {
	case protocol.InboxActionRead:
		at := createdAt
		payload.ReadAt = &at
	case protocol.InboxActionDismiss:
		at := createdAt
		payload.DismissedAt = &at
	case protocol.InboxActionSnooze:
		later := createdAt + 3600
		payload.SnoozedUntil = &later
	case protocol.InboxActionAdvance:
		payload.LastSeen = cursor
	}
	record, err := indexstore.CanonicalInboxStateRecord(indexstore.InboxStateRecord{
		Key:                  indexstore.InboxStateKey{Repository: f.repository, Owner: owner, Bucket: bucket},
		ProjectionGeneration: generation, State: payload, EventID: eventID, Author: owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f teamPolicyFixture) delivery(t *testing.T, recipient, subject, sourceEventID string, sourceCreatedAt int64) protocol.NotificationDeliveryV1 {
	t.Helper()
	pins := protocol.NotificationRulePinsV1{
		EvaluatorRevision: protocol.NotificationEvaluatorRevisionV1,
		Rule:              protocol.NotificationRuleTaskAssigned,
		SubjectType:       protocol.NotificationSubjectTask, Subject: subject,
		ActorRoot: f.owner, PolicyEventID: f.policyEvent,
		PreferenceDigest: strings.Repeat("2", 64),
	}
	revision, err := protocol.NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatal(err)
	}
	key, err := protocol.NotificationIdempotencyKeyV1(recipient, sourceEventID, revision, protocol.NotificationChannelInbox)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalNotificationDeliveryV1(protocol.NotificationDeliveryV1{
		Schema: protocol.SchemaNotificationDeliveryV1, Repository: f.repository, Recipient: recipient,
		WorkerIdentity: "fleet-notify-1", SourceType: protocol.NotificationSourceTask,
		SourceEventID: sourceEventID, SourceCreatedAt: sourceCreatedAt,
		Rule: protocol.NotificationRuleTaskAssigned, RuleRevision: revision,
		Channel: protocol.NotificationChannelInbox, SubjectType: protocol.NotificationSubjectTask,
		Subject: subject, IdempotencyKey: key,
		DerivationEvidence: protocol.NotificationDerivationEvidenceV1{
			Schema: protocol.SchemaNotificationDerivationV1, Repository: f.repository,
			Source: protocol.NotificationSourcePinV1{
				Type: protocol.NotificationSourceTask, EventID: sourceEventID, CreatedAt: sourceCreatedAt,
			},
			Pins: pins, VisibilityRevision: strings.Repeat("1", 64),
			EvaluatedAt: sourceCreatedAt + 10, Complete: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func runNotificationContract(t *testing.T, factory Factory) {
	t.Helper()

	// Owner-keyed preferences and sharded inbox buckets are ordinary retained
	// revisions plus a CAS projection, exactly like a view intent. What is
	// worth proving here is that the bucket really is part of the identity: two
	// devices acting on two different notifications must not contend.
	t.Run("notification-owner-state", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "notification-generation"
		const other = "other-generation"

		root := f.preferencesRecord(t, generation, f.owner, strings.Repeat("1", 64), "", nil, 1_700_000_000)
		successor := f.preferencesRecord(t, generation, f.owner, strings.Repeat("2", 64), strings.Repeat("1", 64), []string{"task-1"}, 1_700_000_100)
		rival := f.preferencesRecord(t, generation, f.principal, strings.Repeat("3", 64), "", nil, 1_700_000_200)

		firstBucket, err := protocol.InboxItemBucket(strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		secondBucket, err := protocol.InboxItemBucket(strings.Repeat("b", 64))
		if err != nil {
			t.Fatal(err)
		}
		readFirst := f.inboxRecord(t, generation, f.owner, firstBucket, strings.Repeat("4", 64), "", protocol.InboxActionRead, 1_700_000_300, nil)
		snoozeSecond := f.inboxRecord(t, generation, f.owner, secondBucket, strings.Repeat("5", 64), "", protocol.InboxActionSnooze, 1_700_000_400, nil)
		cursor := &protocol.NotificationCursorV1{
			OccurredAt: 1_700_000_000, SourceEventID: strings.Repeat("7", 64),
			RuleRevision: strings.Repeat("8", 64), Channel: protocol.NotificationChannelInbox,
			IdempotencyKey: strings.Repeat("a", 64),
		}
		advance := f.inboxRecord(t, generation, f.owner, protocol.InboxCursorBucket, strings.Repeat("6", 64), "", protocol.InboxActionAdvance, 1_700_000_500, cursor)

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, id := range []string{generation, other} {
				if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
					Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
					Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
					StartedAt: time.Unix(100, 0).UTC(),
				}); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.NotificationPreferencesRecord{root, successor, rival} {
				if err := tx.PutNotificationPreferencesRevision(ctx, record); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.NotificationPreferencesRecord{successor, rival} {
				if _, err := tx.ReplaceNotificationPreferencesProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.InboxStateRecord{readFirst, snoozeSecond, advance} {
				if err := tx.PutInboxStateRevision(ctx, record); err != nil {
					return err
				}
				if _, err := tx.ReplaceInboxStateProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.NotificationPreferences(ctx, root.Key, generation)
			if err != nil || !found {
				t.Fatalf("preferences found=%v err=%v", found, err)
			}
			if current.EventID != successor.EventID || len(current.Preferences.TaskSubscriptions) != 1 {
				t.Fatalf("current preferences = %+v", current)
			}
			// The superseded revision stays answerable: a rule revision pinned
			// to it has to remain checkable after the owner has moved on.
			retained, found, err := tx.NotificationPreferencesRevision(ctx, f.repository, generation, root.EventID)
			if err != nil || !found || retained.EventID != root.EventID {
				t.Fatalf("retained revision found=%v err=%v", found, err)
			}
			revisions, err := tx.ListNotificationPreferencesRevisions(ctx, generation, indexstore.NotificationPreferencesQuery{
				Repository: f.repository, Owner: f.owner,
			})
			if err != nil || len(revisions) != 2 {
				t.Fatalf("revisions=%d err=%v", len(revisions), err)
			}
			if revisions[0].EventID != root.EventID || revisions[1].EventID != successor.EventID {
				t.Fatal("retained revisions are not in (created_at, event_id) order")
			}
			everyone, err := tx.ListNotificationPreferences(ctx, generation, indexstore.NotificationPreferencesQuery{Repository: f.repository})
			if err != nil || len(everyone) != 2 {
				t.Fatalf("projections=%d err=%v", len(everyone), err)
			}

			// Two devices, two buckets, no contention: both projections stand.
			read, found, err := tx.InboxState(ctx, readFirst.Key, generation)
			if err != nil || !found || read.State.ReadAt == nil {
				t.Fatalf("read bucket found=%v err=%v", found, err)
			}
			snoozed, found, err := tx.InboxState(ctx, snoozeSecond.Key, generation)
			if err != nil || !found || snoozed.State.SnoozedUntil == nil {
				t.Fatalf("snooze bucket found=%v err=%v", found, err)
			}
			items, err := tx.ListInboxStates(ctx, generation, indexstore.InboxStateQuery{
				Repository: f.repository, Owner: f.owner, BucketKind: protocol.InboxBucketItem,
			})
			if err != nil || len(items) != 2 {
				t.Fatalf("item buckets=%d err=%v", len(items), err)
			}
			cursors, err := tx.ListInboxStates(ctx, generation, indexstore.InboxStateQuery{
				Repository: f.repository, Owner: f.owner, BucketKind: protocol.InboxBucketCursor,
			})
			if err != nil || len(cursors) != 1 || cursors[0].State.LastSeen == nil {
				t.Fatalf("cursor buckets=%d err=%v", len(cursors), err)
			}

			// Generations are isolated: another generation holds none of this.
			if _, found, err := tx.NotificationPreferences(ctx, root.Key, other); err != nil || found {
				t.Fatalf("preferences leaked into another generation: found=%v err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision loses. Two devices racing on one bucket is
		// exactly the case this refusal exists for.
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.ReplaceInboxStateProjection(ctx, readFirst, 99)
			return err
		}); !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale inbox CAS error = %v, want projection conflict", err)
		}
	})

	// A notification is one row per idempotency key however many deliveries
	// carry it, and the items list in the frozen cursor order.
	t.Run("notification-items", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "notification-generation"

		early := f.delivery(t, f.principal, "task-1", strings.Repeat("c", 64), 1_700_000_000)
		late := f.delivery(t, f.principal, "task-2", strings.Repeat("d", 64), 1_700_000_500)

		revision := func(payload protocol.NotificationDeliveryV1, eventID, wrap string, createdAt int64) indexstore.NotificationDeliveryRecord {
			record, err := indexstore.CanonicalNotificationDeliveryRecord(indexstore.NotificationDeliveryRecord{
				Key: indexstore.NotificationDeliveryKey{
					Repository: f.repository, Recipient: payload.Recipient, IdempotencyKey: payload.IdempotencyKey,
				},
				ProjectionGeneration: generation, Delivery: payload, EventID: eventID, WrapEventID: wrap,
				Author: f.owner, CreatedAt: createdAt, Policy: f.policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			return record
		}
		item := func(payload protocol.NotificationDeliveryV1, innerIDs []string, firstSeenAt int64) indexstore.NotificationItemRecord {
			record, err := indexstore.CanonicalNotificationItemRecord(indexstore.NotificationItemRecord{
				Key: indexstore.NotificationDeliveryKey{
					Repository: f.repository, Recipient: payload.Recipient, IdempotencyKey: payload.IdempotencyKey,
				},
				ProjectionGeneration: generation, Delivery: payload, Received: true,
				InnerEventIDs: innerIDs, FirstSeenAt: firstSeenAt,
			})
			if err != nil {
				t.Fatal(err)
			}
			return record
		}

		firstDelivery := revision(early, strings.Repeat("1", 64), strings.Repeat("9", 64), 1_700_000_010)
		secondDelivery := revision(early, strings.Repeat("2", 64), strings.Repeat("8", 64), 1_700_000_020)
		lateDelivery := revision(late, strings.Repeat("3", 64), "", 1_700_000_510)

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
				Repository: f.repository, GenerationID: generation, Status: indexstore.GenerationStaging,
				Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
				StartedAt: time.Unix(100, 0).UTC(),
			}); err != nil {
				return err
			}
			for _, record := range []indexstore.NotificationDeliveryRecord{firstDelivery, secondDelivery, lateDelivery} {
				if err := tx.PutNotificationDeliveryRevision(ctx, record); err != nil {
					return err
				}
			}
			// Two workers delivered the same notification; it is one item with
			// two provenance IDs rather than two entries in one inbox.
			if _, err := tx.ReplaceNotificationItemProjection(ctx, item(early,
				[]string{secondDelivery.EventID, firstDelivery.EventID}, 1_700_000_010), 0); err != nil {
				return err
			}
			_, err := tx.ReplaceNotificationItemProjection(ctx, item(late, []string{lateDelivery.EventID}, 1_700_000_510), 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			items, err := tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{
				Repository: f.repository, Recipient: f.principal,
			})
			if err != nil || len(items) != 2 {
				t.Fatalf("items=%d err=%v", len(items), err)
			}
			// Ordered by the source's own instant, not by when a worker
			// happened to deliver it.
			if items[0].OccurredAt != 1_700_000_000 || items[1].OccurredAt != 1_700_000_500 {
				t.Fatalf("items are not in cursor order: %d then %d", items[0].OccurredAt, items[1].OccurredAt)
			}
			if len(items[0].InnerEventIDs) != 2 {
				t.Fatalf("coalesced item lost provenance: %v", items[0].InnerEventIDs)
			}
			if items[0].InnerEventIDs[0] > items[0].InnerEventIDs[1] {
				t.Fatal("provenance is not sorted, so the digest depends on arrival order")
			}

			// Paging is exact: strictly after the first item's own cursor.
			since := items[0].Cursor()
			rest, err := tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{
				Repository: f.repository, Recipient: f.principal, Since: &since,
			})
			if err != nil || len(rest) != 1 || rest[0].Key != items[1].Key {
				t.Fatalf("paged items=%d err=%v", len(rest), err)
			}
			last := items[1].Cursor()
			none, err := tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{
				Repository: f.repository, Recipient: f.principal, Since: &last,
			})
			if err != nil || len(none) != 0 {
				t.Fatalf("a cursor at the end returned %d items", len(none))
			}

			retained, found, err := tx.NotificationDeliveryRevision(ctx, f.repository, generation, firstDelivery.EventID)
			if err != nil || !found || retained.WrapEventID != firstDelivery.WrapEventID {
				t.Fatalf("retained delivery found=%v err=%v", found, err)
			}
			all, err := tx.ListNotificationDeliveryRevisions(ctx, generation, indexstore.NotificationDeliveryQuery{
				Repository: f.repository, Recipient: f.principal, IdempotencyKey: early.IdempotencyKey,
			})
			if err != nil || len(all) != 2 {
				t.Fatalf("delivery revisions=%d err=%v", len(all), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// A generation reset clears every notification projection. A table left
	// behind would let a rebuilt generation inherit an inbox it never derived.
	t.Run("notification-generation-reset", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const staging = "staging-generation"

		preferences := f.preferencesRecord(t, staging, f.owner, strings.Repeat("1", 64), "", nil, 1_700_000_000)
		bucket, err := protocol.InboxItemBucket(strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		inbox := f.inboxRecord(t, staging, f.owner, bucket, strings.Repeat("2", 64), "", protocol.InboxActionRead, 1_700_000_100, nil)

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
				Repository: f.repository, GenerationID: staging, Status: indexstore.GenerationStaging,
				Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(staging)),
				StartedAt: time.Unix(100, 0).UTC(),
			}); err != nil {
				return err
			}
			if err := tx.PutNotificationPreferencesRevision(ctx, preferences); err != nil {
				return err
			}
			if _, err := tx.ReplaceNotificationPreferencesProjection(ctx, preferences, 0); err != nil {
				return err
			}
			if err := tx.PutInboxStateRevision(ctx, inbox); err != nil {
				return err
			}
			_, err := tx.ReplaceInboxStateProjection(ctx, inbox, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.ResetGeneration(ctx, f.repository, staging)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			if _, found, err := tx.NotificationPreferences(ctx, preferences.Key, staging); err != nil || found {
				t.Fatalf("preferences survived a reset: found=%v err=%v", found, err)
			}
			if _, found, err := tx.InboxState(ctx, inbox.Key, staging); err != nil || found {
				t.Fatalf("inbox state survived a reset: found=%v err=%v", found, err)
			}
			revisions, err := tx.ListNotificationPreferencesRevisions(ctx, staging, indexstore.NotificationPreferencesQuery{Repository: f.repository})
			if err != nil || len(revisions) != 0 {
				t.Fatalf("retained revisions survived a reset: %d err=%v", len(revisions), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
