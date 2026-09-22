package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Inbox state is what one principal has done about their own notifications:
// read it, snoozed it, dismissed it, or seen everything up to a point.
//
// It is sharded rather than kept in one document, and that is the load-bearing
// decision here. A single mutable blob would make "I read this on my phone" and
// "I snoozed that on my laptop" contend for one replaceable revision, so one of
// the two would lose -- not merged, lost. One entity per item plus one cursor
// entity per repository means two devices acting on two different notifications
// never collide at all, and two devices acting on the same one collide exactly
// where a person would expect them to.
const SchemaInboxStateV1 = "manifest.inbox-state.v1"

// MaxInboxSnoozeSeconds bounds how far ahead a snooze may reach. A snooze is a
// deferral, not a deletion; an unbounded one would be a silent dismissal that
// no reader could distinguish from a mistake.
const MaxInboxSnoozeSeconds int64 = 366 * 24 * 60 * 60

// InboxCursorBucket is the fixed bucket of the per-repository last-seen cursor.
const InboxCursorBucket = "cursor-inbox"

// inboxItemBucketPrefix precedes the idempotency key of one notification. The
// bucket is derived from the key rather than from the delivery event, because a
// client-derived notification and a worker-delivered one are the same
// notification and must land in the same bucket.
const inboxItemBucketPrefix = "item-"

// InboxActionV1 is the closed vocabulary of what an inbox revision does. The
// action is signed rather than inferred because it selects the registry method
// a grant must scope to, and because it says which fields the revision is
// allowed to move.
type InboxActionV1 string

const (
	InboxActionRead    InboxActionV1 = "read"
	InboxActionSnooze  InboxActionV1 = "snooze"
	InboxActionDismiss InboxActionV1 = "dismiss"
	InboxActionAdvance InboxActionV1 = "advance"
)

var inboxActions = map[InboxActionV1]struct{}{
	InboxActionRead: {}, InboxActionSnooze: {}, InboxActionDismiss: {}, InboxActionAdvance: {},
}

func (a InboxActionV1) Valid() bool {
	_, ok := inboxActions[a]
	return ok
}

// InboxActions returns the complete sorted action vocabulary.
func InboxActions() []InboxActionV1 {
	out := make([]InboxActionV1, 0, len(inboxActions))
	for action := range inboxActions {
		out = append(out, action)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// InboxBucketKind distinguishes the two bucket shapes.
type InboxBucketKind string

const (
	InboxBucketItem   InboxBucketKind = "item"
	InboxBucketCursor InboxBucketKind = "cursor"
)

// InboxItemBucket builds item-<idempotency-key>.
func InboxItemBucket(idempotencyKey string) (string, error) {
	if !lowerHexID(idempotencyKey) {
		return "", fmt.Errorf("inbox item bucket requires a lowercase idempotency key")
	}
	return inboxItemBucketPrefix + idempotencyKey, nil
}

// ParseInboxBucket decomposes a bucket into its kind and, for item buckets, the
// idempotency key it addresses.
func ParseInboxBucket(bucket string) (InboxBucketKind, string, error) {
	if bucket == InboxCursorBucket {
		return InboxBucketCursor, "", nil
	}
	key, ok := strings.CutPrefix(bucket, inboxItemBucketPrefix)
	if !ok || !lowerHexID(key) {
		return "", "", fmt.Errorf("inbox bucket must be %s or item-<idempotency-key>", InboxCursorBucket)
	}
	return InboxBucketItem, key, nil
}

// NotificationCursorV1 is a position in one principal's notification stream.
//
// It is a tuple rather than a timestamp because two notifications can share an
// instant, and a cursor that could not order them would either re-show or skip
// one of them at every restart. The order is total: occurred_at, then source
// event, then rule revision, then channel, then idempotency key.
type NotificationCursorV1 struct {
	OccurredAt     int64                 `json:"occurred_at"`
	SourceEventID  string                `json:"source_event_id"`
	RuleRevision   string                `json:"rule_revision"`
	Channel        NotificationChannelV1 `json:"channel"`
	IdempotencyKey string                `json:"idempotency_key"`
}

// NotificationCursorFromDelivery is the frozen mapping from one delivery to its
// cursor position. The occurred-at instant is the source event's signed time,
// not the delivery's: a worker that catches up a day late must not reorder a
// recipient's inbox around whenever it happened to run.
func NotificationCursorFromDelivery(delivery NotificationDeliveryV1) NotificationCursorV1 {
	return NotificationCursorV1{
		OccurredAt:     delivery.SourceCreatedAt,
		SourceEventID:  delivery.SourceEventID,
		RuleRevision:   delivery.RuleRevision,
		Channel:        delivery.Channel,
		IdempotencyKey: delivery.IdempotencyKey,
	}
}

// ValidateNotificationCursor enforces the cursor grammar.
func ValidateNotificationCursor(cursor NotificationCursorV1) error {
	if cursor.OccurredAt <= 0 {
		return fmt.Errorf("cursor occurred_at must be positive")
	}
	if !lowerHexID(cursor.SourceEventID) {
		return fmt.Errorf("cursor source_event_id must be a lowercase event ID")
	}
	if !lowerHexID(cursor.RuleRevision) {
		return fmt.Errorf("cursor rule_revision must be a lowercase SHA-256 digest")
	}
	if !cursor.Channel.Valid() {
		return fmt.Errorf("cursor channel %q is unknown", cursor.Channel)
	}
	if !lowerHexID(cursor.IdempotencyKey) {
		return fmt.Errorf("cursor idempotency_key must be a lowercase SHA-256 digest")
	}
	return nil
}

// CompareNotificationCursors orders two cursors, returning -1, 0, or 1.
func CompareNotificationCursors(left, right NotificationCursorV1) int {
	if left.OccurredAt != right.OccurredAt {
		if left.OccurredAt < right.OccurredAt {
			return -1
		}
		return 1
	}
	for _, pair := range [][2]string{
		{left.SourceEventID, right.SourceEventID},
		{left.RuleRevision, right.RuleRevision},
		{string(left.Channel), string(right.Channel)},
		{left.IdempotencyKey, right.IdempotencyKey},
	} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// InboxStateV1 is the closed typed payload of a kind-30910 inbox-state entity.
// Every revision carries the complete state of its bucket: an action that
// dropped a field it did not touch would silently undo the action that set it.
type InboxStateV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Owner is the root principal. It equals the entity coordinate's author.
	Owner  string        `json:"owner"`
	Bucket string        `json:"bucket"`
	Action InboxActionV1 `json:"action"`

	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	// Item fields. Absence means active and unread: a notification nobody has
	// touched needs no entity at all, which is what keeps an inbox from costing
	// one signed event per thing that did not happen to you.
	ReadAt       *int64 `json:"read_at,omitempty"`
	SnoozedUntil *int64 `json:"snoozed_until,omitempty"`
	DismissedAt  *int64 `json:"dismissed_at,omitempty"`

	// Cursor field.
	LastSeen *NotificationCursorV1 `json:"last_seen,omitempty"`
}

// InboxStateDValue builds inbox:<encoded-repository>:<bucket>.
//
// The principal is carried once, by the coordinate's author. Repeating it in
// the entity id -- as a literal reading of `inbox:<principal>:<bucket>` would --
// would produce two identities for one document and let a client address
// somebody else's bucket under its own key.
func InboxStateDValue(repository, bucket string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("inbox state repository: %w", err)
	}
	if _, _, err := ParseInboxBucket(bucket); err != nil {
		return "", err
	}
	return EntityDValue(EntityInboxState, repository, bucket)
}

// InboxStateCoordinate builds the addressable kind-30910 coordinate of one
// owner's bucket in one repository.
func InboxStateCoordinate(owner, repository, bucket string) (string, error) {
	if _, err := InboxStateDValue(repository, bucket); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityInboxState, owner, repository, bucket)
}

// ParseInboxStateCoordinate decomposes an inbox coordinate into its owner,
// anchor repository, and bucket.
func ParseInboxStateCoordinate(coordinate string) (owner, repository, bucket string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	_, repository, bucket, err = parseEntityCoordinate(coordinate, EntityInboxState)
	if err != nil {
		return "", "", "", err
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", "", "", fmt.Errorf("inbox state coordinate scope: %w", err)
	}
	if _, _, err := ParseInboxBucket(bucket); err != nil {
		return "", "", "", fmt.Errorf("inbox state coordinate bucket: %w", err)
	}
	owner = parts[1]
	if !lowerHexID(owner) {
		return "", "", "", fmt.Errorf("inbox state coordinate owner must be a lowercase public key")
	}
	return owner, repository, bucket, nil
}

// CanonicalInboxStateV1 validates an inbox payload and returns its canonical
// form. Timestamp agreement with the outer signed instant is checked separately
// by ValidateInboxStateInstant, which is the only place that instant is known.
func CanonicalInboxStateV1(input InboxStateV1) (InboxStateV1, error) {
	payload := input
	if payload.Schema != SchemaInboxStateV1 {
		return InboxStateV1{}, fmt.Errorf("inbox state schema must be %s", SchemaInboxStateV1)
	}
	if !payload.Action.Valid() {
		return InboxStateV1{}, fmt.Errorf("action must be one of read, snooze, dismiss, or advance")
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return InboxStateV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return InboxStateV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return InboxStateV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Owner) {
		return InboxStateV1{}, fmt.Errorf("owner must be a lowercase public key")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return InboxStateV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	kind, _, err := ParseInboxBucket(payload.Bucket)
	if err != nil {
		return InboxStateV1{}, fmt.Errorf("bucket: %w", err)
	}

	switch payload.Action {
	case InboxActionRead, InboxActionSnooze, InboxActionDismiss:
		if kind != InboxBucketItem {
			return InboxStateV1{}, fmt.Errorf("a %s revision requires an item bucket", payload.Action)
		}
		if payload.LastSeen != nil {
			return InboxStateV1{}, fmt.Errorf("a %s revision forbids last_seen", payload.Action)
		}
	case InboxActionAdvance:
		if kind != InboxBucketCursor {
			return InboxStateV1{}, fmt.Errorf("an advance revision requires the %s bucket", InboxCursorBucket)
		}
		if payload.ReadAt != nil || payload.SnoozedUntil != nil || payload.DismissedAt != nil {
			return InboxStateV1{}, fmt.Errorf("an advance revision forbids item fields")
		}
		if payload.LastSeen == nil {
			return InboxStateV1{}, fmt.Errorf("an advance revision must carry last_seen")
		}
		if err := ValidateNotificationCursor(*payload.LastSeen); err != nil {
			return InboxStateV1{}, fmt.Errorf("last_seen: %w", err)
		}
	}

	// Each action must actually leave its own field behind. An action that
	// changed nothing would be a signed event whose only effect is to look like
	// one.
	switch payload.Action {
	case InboxActionRead:
		if payload.ReadAt == nil {
			return InboxStateV1{}, fmt.Errorf("a read revision must set read_at")
		}
	case InboxActionSnooze:
		if payload.SnoozedUntil == nil {
			return InboxStateV1{}, fmt.Errorf("a snooze revision must set snoozed_until")
		}
	case InboxActionDismiss:
		if payload.DismissedAt == nil {
			return InboxStateV1{}, fmt.Errorf("a dismiss revision must set dismissed_at")
		}
	}
	for name, value := range map[string]*int64{
		"read_at": payload.ReadAt, "snoozed_until": payload.SnoozedUntil, "dismissed_at": payload.DismissedAt,
	} {
		if value != nil && *value <= 0 {
			return InboxStateV1{}, fmt.Errorf("%s must be positive", name)
		}
	}
	return payload, nil
}

// ValidateInboxState reports whether an inbox payload is valid and already
// canonical.
func ValidateInboxState(payload InboxStateV1) error {
	canonical, err := CanonicalInboxStateV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("inbox state is not canonically ordered")
	}
	return nil
}

// ValidateInboxStateInstant enforces the agreement between an inbox revision
// and the outer signed instant that carried it.
//
// The rule binds the field the revision's own action sets, and only that one. A
// read mark that could name any time at all would let a client backdate having
// seen something without touching the signature; a snooze that could name the
// past would be a no-op that still looked like a deferral.
//
// Every other timestamp the revision carries was set by an earlier revision and
// is being preserved, which the succession rules require. Those are held to the
// weaker but still meaningful rule that they cannot be in the future: a snooze
// preserving a read mark it never made must carry the one that was actually
// signed, not a fresher one.
func ValidateInboxStateInstant(payload InboxStateV1, createdAt int64) error {
	if createdAt <= 0 {
		return fmt.Errorf("inbox state requires a positive created_at")
	}
	for name, field := range map[string]struct {
		value  *int64
		action InboxActionV1
	}{
		"read_at":      {payload.ReadAt, InboxActionRead},
		"dismissed_at": {payload.DismissedAt, InboxActionDismiss},
	} {
		if field.value == nil {
			continue
		}
		if payload.Action == field.action {
			if *field.value != createdAt {
				return fmt.Errorf("%s must equal the outer event created_at", name)
			}
			continue
		}
		if *field.value > createdAt {
			return fmt.Errorf("%s was preserved from a revision that has not happened yet", name)
		}
	}
	if payload.SnoozedUntil != nil {
		if payload.Action != InboxActionSnooze {
			// A preserved snooze may already have expired; what it may not do
			// is reach further than the revision that set it could have.
			if *payload.SnoozedUntil-createdAt > MaxInboxSnoozeSeconds {
				return fmt.Errorf("snoozed_until reaches further than %d seconds past the outer event created_at", MaxInboxSnoozeSeconds)
			}
			return nil
		}
		if *payload.SnoozedUntil <= createdAt {
			return fmt.Errorf("snoozed_until must be strictly after the outer event created_at")
		}
		if *payload.SnoozedUntil-createdAt > MaxInboxSnoozeSeconds {
			return fmt.Errorf("snoozed_until must be at most %d seconds after the outer event created_at", MaxInboxSnoozeSeconds)
		}
	}
	return nil
}

// ValidateInboxStateSuccession enforces the cross-revision invariants an inbox
// successor must satisfy.
//
// The rule with teeth is that a revision may only move the field its action
// names. Everything else it carries must equal what it replaced, so a snooze
// published by a phone that had not yet seen a laptop's read mark is refused
// rather than quietly rolling it back.
func ValidateInboxStateSuccession(previous, next InboxStateV1) error {
	if previous.Owner != next.Owner {
		return fmt.Errorf("inbox state revision changes its owner")
	}
	if previous.Repository != next.Repository {
		return fmt.Errorf("inbox state revision changes its repository")
	}
	if previous.Bucket != next.Bucket {
		return fmt.Errorf("inbox state revision changes its bucket")
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("inbox state revision must name the revision it replaces")
	}
	if previous.DismissedAt != nil {
		// Dismissal is terminal. Reviving a dismissed item would make the same
		// notification appear twice in one inbox with no way to tell which of
		// the two states a reader is looking at.
		return fmt.Errorf("a dismissed notification has no successor revision")
	}

	switch next.Action {
	case InboxActionRead:
		if previous.ReadAt != nil && *next.ReadAt < *previous.ReadAt {
			return fmt.Errorf("read_at must not move backward")
		}
		if !equalInt64(previous.SnoozedUntil, next.SnoozedUntil) {
			return fmt.Errorf("a read revision must preserve snoozed_until")
		}
		if next.DismissedAt != nil {
			return fmt.Errorf("a read revision must not dismiss")
		}
	case InboxActionSnooze:
		if !equalInt64(previous.ReadAt, next.ReadAt) {
			return fmt.Errorf("a snooze revision must preserve read_at")
		}
		if next.DismissedAt != nil {
			return fmt.Errorf("a snooze revision must not dismiss")
		}
	case InboxActionDismiss:
		if !equalInt64(previous.ReadAt, next.ReadAt) {
			return fmt.Errorf("a dismiss revision must preserve read_at")
		}
		if !equalInt64(previous.SnoozedUntil, next.SnoozedUntil) {
			return fmt.Errorf("a dismiss revision must preserve snoozed_until")
		}
	case InboxActionAdvance:
		if previous.LastSeen == nil {
			return fmt.Errorf("an advance successor must replace a cursor revision")
		}
		if CompareNotificationCursors(*previous.LastSeen, *next.LastSeen) >= 0 {
			// A cursor that could stand still or retreat would re-deliver a
			// prefix of the stream on every restart.
			return fmt.Errorf("last_seen must advance strictly")
		}
	}
	return nil
}

// ValidateInboxStateRoot enforces what an opening revision may carry: only the
// field its own action sets. A root revision that already claimed a read mark
// and a snooze would be asserting a history that never happened.
func ValidateInboxStateRoot(payload InboxStateV1) error {
	if payload.PreviousEventID != "" {
		return fmt.Errorf("a root inbox revision must not name a previous revision")
	}
	set := map[InboxActionV1]bool{
		InboxActionRead:    payload.ReadAt != nil,
		InboxActionSnooze:  payload.SnoozedUntil != nil,
		InboxActionDismiss: payload.DismissedAt != nil,
	}
	for action, present := range set {
		if present && action != payload.Action {
			return fmt.Errorf("a root %s revision must not carry %s state", payload.Action, action)
		}
	}
	return nil
}

// BuildInboxStateEntity constructs the kind-30910 inbox entity. Its generic
// scope is the anchor repository and its generic id is the bucket, so `d` is
// inbox:<encoded-repository>:<bucket>.
func BuildInboxStateEntity(payload InboxStateV1) (CollaborationEntity, error) {
	canonical, err := CanonicalInboxStateV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityInboxState, canonical.Repository, canonical.Bucket, canonical)
}

// DecodeInboxState strictly decodes an inbox entity and proves its generic
// identity agrees with its typed payload.
func DecodeInboxState(entity CollaborationEntity) (InboxStateV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return InboxStateV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityInboxState {
		return InboxStateV1{}, fmt.Errorf("entity is not an inbox state")
	}
	var payload InboxStateV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return InboxStateV1{}, fmt.Errorf("decode inbox state: %w", err)
	}
	if err := ValidateInboxState(payload); err != nil {
		return InboxStateV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != payload.Bucket {
		return InboxStateV1{}, fmt.Errorf("inbox state entity identity does not match data")
	}
	return payload, nil
}

// InboxStateDigest is the stable identity of one canonical inbox payload.
func InboxStateDigest(payload InboxStateV1) (string, error) {
	canonical, err := CanonicalInboxStateV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode inbox state: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// InboxPresentationV1 is how one notification is shown once its own state and
// the reader's cursor are both taken into account.
type InboxPresentationV1 string

const (
	InboxPresentationDismissed InboxPresentationV1 = "dismissed"
	InboxPresentationSnoozed   InboxPresentationV1 = "snoozed"
	InboxPresentationRead      InboxPresentationV1 = "read"
	InboxPresentationUnread    InboxPresentationV1 = "unread"
)

// ResolveInboxPresentation is the frozen presentation precedence:
//
//	dismissed → snoozed → read → unread
//
// A snooze that has run out needs no successor event to expire: expiry is a
// function of the evaluation instant, so an offline client and a worker agree
// about it without either of them publishing anything. The boundary is
// half-open -- at evaluatedAt == snoozed_until the snooze has expired -- for the
// same reason the saved-view date bounds are: an inclusive boundary on both
// sides makes one instant belong to two states.
func ResolveInboxPresentation(state *InboxStateV1, item NotificationCursorV1, lastSeen *NotificationCursorV1, evaluatedAt int64) InboxPresentationV1 {
	if state != nil {
		if state.DismissedAt != nil {
			return InboxPresentationDismissed
		}
		if state.SnoozedUntil != nil && evaluatedAt < *state.SnoozedUntil {
			return InboxPresentationSnoozed
		}
		if state.ReadAt != nil {
			return InboxPresentationRead
		}
	}
	if lastSeen != nil && CompareNotificationCursors(item, *lastSeen) <= 0 {
		return InboxPresentationRead
	}
	return InboxPresentationUnread
}

func equalInt64(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
