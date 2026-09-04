package indexer

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// EffectiveNotificationPreferences is the preference document that actually
// governs one principal, together with the evidence of which one it is.
//
// The distinction between a signed document and the virtual default is not
// cosmetic: the default's digest is pinned into every rule revision derived
// under it, so "this person has published nothing" has to be a stated fact a
// derivation can commit to rather than an absence a reader infers.
type EffectiveNotificationPreferences struct {
	Preferences protocol.NotificationPreferencesV1 `json:"preferences"`
	// EventID is the signed revision in force, or empty when the default
	// applies.
	EventID string `json:"event_id,omitempty"`
	Digest  string `json:"digest"`
	Default bool   `json:"default"`
	// Completeness and Reason are the projection's own qualification. A
	// preference document waiting for a predecessor could still be superseded,
	// and a derivation made against it is qualified for the same reason.
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// ResolveEffectiveNotificationPreferences chooses between a projected
// preference document and the virtual default.
//
// It is a pure function of the projection so the same decision can be made
// against a record read from anywhere -- including, eventually, one a
// relay-direct client folded for itself.
func ResolveEffectiveNotificationPreferences(record indexstore.NotificationPreferencesRecord, found bool, repository, owner, policy, policyEventID string) (EffectiveNotificationPreferences, error) {
	if found {
		digest, err := protocol.NotificationPreferencesDigest(record.Preferences)
		if err != nil {
			return EffectiveNotificationPreferences{}, err
		}
		return EffectiveNotificationPreferences{
			Preferences:  record.Preferences,
			EventID:      record.EventID,
			Digest:       digest,
			Completeness: record.Completeness,
			Reason:       record.Reason,
		}, nil
	}
	// Absent preferences are not disabled preferences. A principal who has
	// published nothing is enabled with one immediate inbox route, subscribed
	// to nothing and muting nothing.
	defaults, err := protocol.DefaultNotificationPreferencesV1(repository, owner, policy, policyEventID)
	if err != nil {
		return EffectiveNotificationPreferences{}, err
	}
	digest, err := protocol.NotificationPreferencesDigest(defaults)
	if err != nil {
		return EffectiveNotificationPreferences{}, err
	}
	return EffectiveNotificationPreferences{
		Preferences:  defaults,
		Digest:       digest,
		Default:      true,
		Completeness: indexstore.CompletenessComplete,
	}, nil
}

// EffectiveNotificationPreferences reads one principal's governing preferences
// from the active generation.
func (i *Indexer) EffectiveNotificationPreferences(ctx context.Context, repository, owner, policy, policyEventID string) (EffectiveNotificationPreferences, error) {
	key := indexstore.NotificationPreferencesKey{Repository: repository, Owner: owner}
	var record indexstore.NotificationPreferencesRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.NotificationPreferences(ctx, key, generation)
		return e
	}); err != nil {
		return EffectiveNotificationPreferences{}, err
	}
	return ResolveEffectiveNotificationPreferences(record, found, repository, owner, policy, policyEventID)
}

// RecordDerivedNotification stores a notification this workspace derived for
// itself.
//
// This is the Nostr-first path made durable. A relay-direct client evaluates
// the same pure rules over the same signed facts and records what it found,
// with no worker involved at all. When a worker's delivery for the same source,
// rule, and channel arrives later, it carries the same idempotency key and
// merges into this row rather than becoming a second entry -- which is what
// makes "derive your own inbox" safe to do while also receiving deliveries.
//
// It publishes nothing. A locally derived item names no delivery event because
// there is none: nobody signed anything, and this workspace is not claiming
// anybody did.
func (i *Indexer) RecordDerivedNotification(ctx context.Context, delivery protocol.NotificationDeliveryV1, derivedAt int64) (indexstore.NotificationItemRecord, error) {
	if i == nil {
		return indexstore.NotificationItemRecord{}, fmt.Errorf("indexer is nil")
	}
	if derivedAt <= 0 {
		return indexstore.NotificationItemRecord{}, fmt.Errorf("a derived notification requires the instant it was derived at")
	}
	canonical, err := protocol.CanonicalNotificationDeliveryV1(delivery)
	if err != nil {
		return indexstore.NotificationItemRecord{}, err
	}
	generation, release, err := i.beginRepositoryRound(ctx, canonical.Repository)
	if err != nil {
		return indexstore.NotificationItemRecord{}, err
	}
	defer release()
	key := indexstore.NotificationDeliveryKey{
		Repository: canonical.Repository, Recipient: canonical.Recipient, IdempotencyKey: canonical.IdempotencyKey,
	}
	owner := i.notificationDeliveryOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	var existing indexstore.NotificationItemRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		existing, found, e = tx.NotificationItem(ctx, key, generation)
		return e
	}); err != nil {
		return indexstore.NotificationItemRecord{}, err
	}

	item := indexstore.NotificationItemRecord{
		Key: key, ProjectionGeneration: generation, Delivery: canonical,
		LocallyDerived: true, FirstSeenAt: derivedAt,
	}
	expected := uint64(0)
	if found {
		if !indexstore.SameNotification(existing.Delivery, canonical) {
			// The same key for a different notification. A local derivation
			// never overwrites what a worker already told this recipient.
			return existing, fmt.Errorf("%w: idempotency key %s already names another notification",
				indexstore.ErrIntegrityViolation, canonical.IdempotencyKey)
		}
		// A received delivery already defines the semantic content; local
		// derivation only adds that this workspace reached the same conclusion.
		item.Delivery = existing.Delivery
		item.Received = existing.Received
		item.InnerEventIDs = existing.InnerEventIDs
		item.FirstSeenAt = existing.FirstSeenAt
		if derivedAt < item.FirstSeenAt {
			item.FirstSeenAt = derivedAt
		}
		expected = existing.RowRevision
	}
	canonicalItem, err := indexstore.CanonicalNotificationItemRecord(item)
	if err != nil {
		return indexstore.NotificationItemRecord{}, err
	}
	if found && existing.ProjectionDigest == canonicalItem.ProjectionDigest {
		return existing, nil
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceNotificationItemProjection(ctx, canonicalItem, expected)
		return err
	}); err != nil {
		return indexstore.NotificationItemRecord{}, err
	}
	return canonicalItem, nil
}

// InboxRequest asks for one principal's own inbox.
type InboxRequest struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
	// EvaluatedAt is the explicit instant snooze expiry is decided against. It
	// is supplied rather than read from a clock so an offline client and a
	// worker agree about which snoozes have run out without either publishing
	// anything.
	EvaluatedAt int64 `json:"evaluated_at"`
	// Since pages the stream: strictly after this position, in the frozen
	// cursor order.
	Since *protocol.NotificationCursorV1 `json:"since,omitempty"`
	// Presentations restricts the page. An empty set returns everything,
	// including dismissed items: hiding them is a caller's presentation choice,
	// not a fact about the inbox.
	Presentations []protocol.InboxPresentationV1 `json:"presentations,omitempty"`
	Limit         int                            `json:"limit,omitempty"`
}

// InboxEntry is one notification with the state its owner has put it in.
type InboxEntry struct {
	Item         indexstore.NotificationItemRecord `json:"item"`
	Cursor       protocol.NotificationCursorV1     `json:"cursor"`
	Presentation protocol.InboxPresentationV1      `json:"presentation"`
	// State is the owner's signed action on this notification, when they have
	// taken one. Absence means active and unread, which is why an untouched
	// notification costs no signed event at all.
	State *indexstore.InboxStateRecord `json:"state,omitempty"`
}

// InboxPage is one ordered page of an inbox plus the evidence behind it.
type InboxPage struct {
	Entries []InboxEntry `json:"entries"`
	// LastSeen is the owner's signed cursor, when they have published one.
	LastSeen *protocol.NotificationCursorV1 `json:"last_seen,omitempty"`
	// Next is the position a following page starts strictly after. It is the
	// last item *scanned*, not the last returned: the presentation filter is
	// applied after the ordered scan, so a page can legitimately be shorter
	// than the limit and still have more behind it.
	Next     *protocol.NotificationCursorV1 `json:"next,omitempty"`
	Complete bool                           `json:"complete"`
	// Reasons is the sorted unique set of qualifications the underlying
	// projections carry.
	Reasons []indexstore.ReasonCode `json:"reasons,omitempty"`
}

// Inbox assembles one principal's inbox from the sharded state and the
// coalesced items, in the frozen cursor order.
//
// Assembly is a read, not a fold: the items are already coalesced by
// idempotency key, and the owner's own state is already one row per bucket. All
// this does is join them and apply the frozen presentation precedence --
// dismissed, then snoozed, then read, then unread -- at an explicit instant.
func (i *Indexer) Inbox(ctx context.Context, request InboxRequest) (InboxPage, error) {
	if i == nil {
		return InboxPage{}, fmt.Errorf("indexer is nil")
	}
	return AssembleInbox(ctx, i.store, request)
}

// AssembleInbox is the same read without an indexer instance.
//
// It is exported so the service surface answers an inbox the same way the
// read side does, rather than growing a second join with its own idea of the
// precedence. One assembly, one order, one set of rules.
func AssembleInbox(ctx context.Context, store indexstore.Store, request InboxRequest) (InboxPage, error) {
	if store == nil {
		return InboxPage{}, fmt.Errorf("inbox projection is unavailable")
	}
	if request.Repository == "" || request.Owner == "" {
		return InboxPage{}, fmt.Errorf("an inbox is always one principal's own, so a repository and an owner are required")
	}
	if request.EvaluatedAt <= 0 {
		// Snooze expiry is a function of this instant. Defaulting it to "now"
		// would make the same inbox answer two different ways in one second and
		// leave no evidence of which was returned.
		return InboxPage{}, fmt.Errorf("an inbox requires the explicit instant it is evaluated at")
	}

	var items []indexstore.NotificationItemRecord
	var states []indexstore.InboxStateRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, request.Repository)
		if e != nil || !ok {
			return e
		}
		items, e = tx.ListNotificationItems(ctx, generation, indexstore.NotificationItemQuery{
			Repository: request.Repository, Recipient: request.Owner,
			Since: request.Since, Limit: request.Limit,
		})
		if e != nil {
			return e
		}
		states, e = tx.ListInboxStates(ctx, generation, indexstore.InboxStateQuery{
			Repository: request.Repository, Owner: request.Owner,
		})
		return e
	}); err != nil {
		return InboxPage{}, err
	}

	byKey := make(map[string]indexstore.InboxStateRecord, len(states))
	var lastSeen *protocol.NotificationCursorV1
	page := InboxPage{Complete: true}
	reasons := map[indexstore.ReasonCode]struct{}{}
	for _, state := range states {
		if state.Completeness != indexstore.CompletenessComplete {
			page.Complete = false
			if state.Reason != "" {
				reasons[state.Reason] = struct{}{}
			}
		}
		switch state.BucketKind {
		case protocol.InboxBucketCursor:
			if state.State.LastSeen != nil {
				cursor := *state.State.LastSeen
				lastSeen = &cursor
			}
		case protocol.InboxBucketItem:
			byKey[state.IdempotencyKey] = state
		}
	}
	page.LastSeen = lastSeen

	admitted := map[protocol.InboxPresentationV1]bool{}
	for _, presentation := range request.Presentations {
		admitted[presentation] = true
	}
	for index := range items {
		item := items[index]
		if item.Completeness != indexstore.CompletenessComplete {
			page.Complete = false
			if item.Reason != "" {
				reasons[item.Reason] = struct{}{}
			}
		}
		cursor := item.Cursor()
		var state *indexstore.InboxStateRecord
		var payload *protocol.InboxStateV1
		if stored, ok := byKey[item.Key.IdempotencyKey]; ok {
			clone := stored.Clone()
			state = &clone
			payload = &clone.State
		}
		presentation := protocol.ResolveInboxPresentation(payload, cursor, lastSeen, request.EvaluatedAt)
		next := cursor
		page.Next = &next
		if len(admitted) != 0 && !admitted[presentation] {
			continue
		}
		page.Entries = append(page.Entries, InboxEntry{
			Item: item.Clone(), Cursor: cursor, Presentation: presentation, State: state,
		})
	}
	page.Reasons = sortedReasonCodes(reasons)
	return page, nil
}

func sortedReasonCodes(values map[indexstore.ReasonCode]struct{}) []indexstore.ReasonCode {
	if len(values) == 0 {
		return nil
	}
	raw := make([]string, 0, len(values))
	for reason := range values {
		raw = append(raw, string(reason))
	}
	raw = indexstore.SortedUniqueStrings(raw)
	out := make([]indexstore.ReasonCode, 0, len(raw))
	for _, reason := range raw {
		out = append(out, indexstore.ReasonCode(reason))
	}
	return out
}
