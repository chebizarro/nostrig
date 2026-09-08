package indexstore

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// NotificationPreferencesKey is the logical identity of one principal's
// preference document in one repository.
//
// The owner is part of the key, as it is for a view intent and for the same
// reason: every principal's preferences carry the same `d` value, so the
// replaceable identity is genuinely (author, d). Two owners are two events a
// relay serves side by side, not two claims on one row.
type NotificationPreferencesKey struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
}

// NotificationPreferencesKeyForCoordinate derives the projection key a
// preferences coordinate resolves under.
func NotificationPreferencesKeyForCoordinate(coordinate string) (NotificationPreferencesKey, error) {
	owner, repository, err := protocol.ParseNotificationPreferencesCoordinate(coordinate)
	if err != nil {
		return NotificationPreferencesKey{}, err
	}
	return NotificationPreferencesKey{Repository: repository, Owner: owner}, nil
}

// NotificationPreferencesRecord is the generation-scoped projection of one
// signed preference revision.
type NotificationPreferencesRecord struct {
	Key                             NotificationPreferencesKey         `json:"key"`
	ProjectionGeneration            string                             `json:"projection_generation"`
	Preferences                     protocol.NotificationPreferencesV1 `json:"preferences"`
	PreferencesJSON                 json.RawMessage                    `json:"preferences_json"`
	EventID                         string                             `json:"event_id"`
	PreviousEventID                 string                             `json:"previous_event_id,omitempty"`
	Author                          string                             `json:"author"`
	CreatedAt                       int64                              `json:"created_at"`
	Policy                          string                             `json:"policy"`
	PolicyEventID                   string                             `json:"policy_event_id"`
	CanonicalDataDigest             string                             `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                             `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                       `json:"completeness"`
	Reason                          ReasonCode                         `json:"reason,omitempty"`
	ProjectionDigest                string                             `json:"projection_digest"`
	RowRevision                     uint64                             `json:"row_revision"`
}

// NotificationPreferencesQuery selects projected preferences or retained
// revisions.
type NotificationPreferencesQuery struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// CanonicalNotificationPreferencesRecord validates and normalizes one row. The
// typed payload, its canonical JSON, and the projection key must all describe
// one document; a row that disagrees with itself is refused rather than stored.
func CanonicalNotificationPreferencesRecord(input NotificationPreferencesRecord) (NotificationPreferencesRecord, error) {
	out := input
	canonical, err := protocol.CanonicalNotificationPreferencesV1(input.Preferences)
	if err != nil {
		return NotificationPreferencesRecord{}, err
	}
	key := NotificationPreferencesKey{Repository: canonical.Repository, Owner: canonical.Owner}
	if key != input.Key {
		return NotificationPreferencesRecord{}, fmt.Errorf("notification preferences identity does not match projection key")
	}
	if !lowerHexEventID(input.EventID) {
		return NotificationPreferencesRecord{}, fmt.Errorf("notification preferences event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return NotificationPreferencesRecord{}, fmt.Errorf("notification preferences previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return NotificationPreferencesRecord{}, fmt.Errorf("notification preferences policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return NotificationPreferencesRecord{}, fmt.Errorf("notification preferences policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Preferences = canonical
	if out.PreferencesJSON, err = canonicalPayloadJSON(canonical, input.PreferencesJSON, "notification preferences"); err != nil {
		return NotificationPreferencesRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.PreferencesJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	enabled := "0"
	if canonical.Enabled {
		enabled = "1"
	}
	out.ProjectionDigest = teamPolicyDigest("notification-preferences", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"enabled=" + enabled,
			"routes=" + strconv.Itoa(len(canonical.Routes)),
			"mutes=" + strconv.Itoa(len(canonical.Mutes)),
			"subscriptions=" + strconv.Itoa(len(canonical.TaskSubscriptions)),
			"follows=" + strconv.Itoa(len(canonical.ProjectFollows)),
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy.
func (r NotificationPreferencesRecord) Clone() NotificationPreferencesRecord {
	out := r
	out.PreferencesJSON = append(json.RawMessage(nil), r.PreferencesJSON...)
	out.Preferences.Routes = append([]protocol.NotificationRouteV1(nil), r.Preferences.Routes...)
	for index := range out.Preferences.Routes {
		out.Preferences.Routes[index].Rules = append([]protocol.NotificationRuleV1(nil), r.Preferences.Routes[index].Rules...)
		if minute := r.Preferences.Routes[index].Schedule.Minute; minute != nil {
			value := *minute
			out.Preferences.Routes[index].Schedule.Minute = &value
		}
	}
	out.Preferences.Mutes = append([]protocol.NotificationMuteV1(nil), r.Preferences.Mutes...)
	for index := range out.Preferences.Mutes {
		out.Preferences.Mutes[index].Rules = append([]protocol.NotificationRuleV1(nil), r.Preferences.Mutes[index].Rules...)
	}
	out.Preferences.TaskSubscriptions = append([]string(nil), r.Preferences.TaskSubscriptions...)
	out.Preferences.ProjectFollows = append([]string(nil), r.Preferences.ProjectFollows...)
	if r.Preferences.Sealed != nil {
		sealed := *r.Preferences.Sealed
		out.Preferences.Sealed = &sealed
	}
	return out
}

// InboxStateKey is the logical identity of one bucket of one principal's inbox.
//
// The bucket is part of the key because inbox state is sharded: one entity per
// notification plus one cursor per repository. That is the whole point of the
// shape -- two devices acting on two different notifications never contend, and
// two acting on the same one collide exactly where a person would expect.
type InboxStateKey struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
	Bucket     string `json:"bucket"`
}

// InboxStateKeyForCoordinate derives the projection key an inbox coordinate
// resolves under.
func InboxStateKeyForCoordinate(coordinate string) (InboxStateKey, error) {
	owner, repository, bucket, err := protocol.ParseInboxStateCoordinate(coordinate)
	if err != nil {
		return InboxStateKey{}, err
	}
	return InboxStateKey{Repository: repository, Owner: owner, Bucket: bucket}, nil
}

// InboxStateRecord is the generation-scoped projection of one signed inbox
// revision.
type InboxStateRecord struct {
	Key                  InboxStateKey            `json:"key"`
	ProjectionGeneration string                   `json:"projection_generation"`
	State                protocol.InboxStateV1    `json:"state"`
	StateJSON            json.RawMessage          `json:"state_json"`
	BucketKind           protocol.InboxBucketKind `json:"bucket_kind"`
	// IdempotencyKey is the notification an item bucket is about. It is empty
	// for the cursor bucket.
	IdempotencyKey                  string       `json:"idempotency_key,omitempty"`
	EventID                         string       `json:"event_id"`
	PreviousEventID                 string       `json:"previous_event_id,omitempty"`
	Author                          string       `json:"author"`
	CreatedAt                       int64        `json:"created_at"`
	Policy                          string       `json:"policy"`
	PolicyEventID                   string       `json:"policy_event_id"`
	CanonicalDataDigest             string       `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness `json:"completeness"`
	Reason                          ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest                string       `json:"projection_digest"`
	RowRevision                     uint64       `json:"row_revision"`
}

// InboxStateQuery selects projected inbox buckets or retained revisions.
type InboxStateQuery struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner,omitempty"`
	Bucket     string `json:"bucket,omitempty"`
	// BucketKind restricts to item buckets or to the cursor bucket. Assembling
	// an inbox reads both, but the cursor is one row and the items are many.
	BucketKind protocol.InboxBucketKind `json:"bucket_kind,omitempty"`
	EventID    string                   `json:"event_id,omitempty"`
	Limit      int                      `json:"limit,omitempty"`
}

// CanonicalInboxStateRecord validates and normalizes one inbox row.
func CanonicalInboxStateRecord(input InboxStateRecord) (InboxStateRecord, error) {
	out := input
	canonical, err := protocol.CanonicalInboxStateV1(input.State)
	if err != nil {
		return InboxStateRecord{}, err
	}
	key := InboxStateKey{Repository: canonical.Repository, Owner: canonical.Owner, Bucket: canonical.Bucket}
	if key != input.Key {
		return InboxStateRecord{}, fmt.Errorf("inbox state identity does not match projection key")
	}
	if !lowerHexEventID(input.EventID) {
		return InboxStateRecord{}, fmt.Errorf("inbox state event id must be a lowercase event ID")
	}
	if input.CreatedAt <= 0 {
		return InboxStateRecord{}, fmt.Errorf("inbox state requires the signed instant it was carried by")
	}
	// The read, dismissal, and snooze instants are only meaningful against the
	// signature that carried them, so the row re-proves that agreement rather
	// than trusting whatever wrote it.
	if err := protocol.ValidateInboxStateInstant(canonical, input.CreatedAt); err != nil {
		return InboxStateRecord{}, err
	}
	kind, idempotencyKey, err := protocol.ParseInboxBucket(canonical.Bucket)
	if err != nil {
		return InboxStateRecord{}, err
	}
	if input.BucketKind != "" && input.BucketKind != kind {
		return InboxStateRecord{}, fmt.Errorf("inbox state bucket kind disagrees with its bucket")
	}
	out.BucketKind, out.IdempotencyKey = kind, idempotencyKey
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return InboxStateRecord{}, fmt.Errorf("inbox state previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return InboxStateRecord{}, fmt.Errorf("inbox state policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return InboxStateRecord{}, fmt.Errorf("inbox state policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.State = canonical
	if out.StateJSON, err = canonicalPayloadJSON(canonical, input.StateJSON, "inbox state"); err != nil {
		return InboxStateRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.StateJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("inbox-state", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"kind=" + string(out.BucketKind),
			"action=" + string(canonical.Action),
			"read=" + optionalInstant(canonical.ReadAt),
			"snoozed=" + optionalInstant(canonical.SnoozedUntil),
			"dismissed=" + optionalInstant(canonical.DismissedAt),
			"cursor=" + inboxCursorToken(canonical.LastSeen),
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy. The item fields are pointers so "absent" and
// "zero" stay distinguishable, which means a shallow copy would hand a reader a
// shared read mark.
func (r InboxStateRecord) Clone() InboxStateRecord {
	out := r
	out.StateJSON = append(json.RawMessage(nil), r.StateJSON...)
	out.State.ReadAt = cloneInstant(r.State.ReadAt)
	out.State.SnoozedUntil = cloneInstant(r.State.SnoozedUntil)
	out.State.DismissedAt = cloneInstant(r.State.DismissedAt)
	if r.State.LastSeen != nil {
		cursor := *r.State.LastSeen
		out.State.LastSeen = &cursor
	}
	return out
}

// NotificationDeliveryKey is the logical identity of one notification.
//
// It is the idempotency key and nothing else, because that is exactly what
// makes dual derivation safe: a client that derived a notification for itself
// and a worker that delivered the same one produce this key independently, so
// the two coalesce into one row instead of appearing twice in one inbox.
type NotificationDeliveryKey struct {
	Repository     string `json:"repository"`
	Recipient      string `json:"recipient"`
	IdempotencyKey string `json:"idempotency_key"`
}

// NotificationDeliveryRecord is one retained inner delivery revision: exactly
// one signed kind-1900 notification/deliver rumor, with the gift wrap that
// carried it.
//
// Revisions are immutable and never coalesce. Two workers delivering one
// notification are two signed statements and both are kept; the coalescing
// happens in the item projection above them.
type NotificationDeliveryRecord struct {
	Key                  NotificationDeliveryKey         `json:"key"`
	ProjectionGeneration string                          `json:"projection_generation"`
	Delivery             protocol.NotificationDeliveryV1 `json:"delivery"`
	DeliveryJSON         json.RawMessage                 `json:"delivery_json"`
	EventID              string                          `json:"event_id"`
	// WrapEventID is the kind-1059 gift wrap this rumor was unsealed from.
	//
	// It is a local observation note, not part of the record's identity: a wrap
	// is not durable evidence this index can replay from, so a rebuilt revision
	// legitimately carries none. It is therefore deliberately absent from the
	// projection digest, or a rebuild would report a difference that says
	// nothing about what the recipient was told.
	WrapEventID                     string       `json:"wrap_event_id,omitempty"`
	Author                          string       `json:"author"`
	CreatedAt                       int64        `json:"created_at"`
	Policy                          string       `json:"policy"`
	PolicyEventID                   string       `json:"policy_event_id"`
	CanonicalDataDigest             string       `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness `json:"completeness"`
	Reason                          ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest                string       `json:"projection_digest"`
}

// NotificationDeliveryQuery selects retained delivery revisions.
type NotificationDeliveryQuery struct {
	Repository     string `json:"repository"`
	Recipient      string `json:"recipient,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	EventID        string `json:"event_id,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

// CanonicalNotificationDeliveryRecord validates and normalizes one retained
// delivery revision.
func CanonicalNotificationDeliveryRecord(input NotificationDeliveryRecord) (NotificationDeliveryRecord, error) {
	out := input
	canonical, err := protocol.CanonicalNotificationDeliveryV1(input.Delivery)
	if err != nil {
		return NotificationDeliveryRecord{}, err
	}
	key := NotificationDeliveryKey{
		Repository: canonical.Repository, Recipient: canonical.Recipient, IdempotencyKey: canonical.IdempotencyKey,
	}
	if key != input.Key {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery identity does not match projection key")
	}
	if !lowerHexEventID(input.EventID) {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery event id must be a lowercase event ID")
	}
	if input.WrapEventID != "" && !lowerHexEventID(input.WrapEventID) {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery wrap event id must be a lowercase event ID")
	}
	if input.CreatedAt <= 0 {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery requires the signed instant it was carried by")
	}
	if canonical.SourceCreatedAt > input.CreatedAt {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery precedes the source event it derives from")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.DerivationEvidence.Pins.PolicyEventID {
		return NotificationDeliveryRecord{}, fmt.Errorf("notification delivery policy revision disagrees with its evidence")
	}
	out.PolicyEventID = canonical.DerivationEvidence.Pins.PolicyEventID
	out.Delivery = canonical
	if out.DeliveryJSON, err = canonicalPayloadJSON(canonical, input.DeliveryJSON, "notification delivery"); err != nil {
		return NotificationDeliveryRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.DeliveryJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("notification-delivery", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"worker=" + canonical.WorkerIdentity,
			"rule=" + string(canonical.Rule) + "@" + canonical.RuleRevision,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy.
func (r NotificationDeliveryRecord) Clone() NotificationDeliveryRecord {
	out := r
	out.DeliveryJSON = append(json.RawMessage(nil), r.DeliveryJSON...)
	out.Delivery.DerivationEvidence.Reasons = append([]string(nil), r.Delivery.DerivationEvidence.Reasons...)
	return out
}

// NotificationItemRecord is one notification as it appears in one recipient's
// inbox: the coalesced projection of every delivery that carried it.
//
// The key is the idempotency key and nothing else, so two workers delivering
// one notification, or one gift wrap arriving twice, produce one entry with two
// provenance IDs rather than two entries. The semantic fields are identical by
// construction -- if they are not, the newcomer is quarantined instead of
// overwriting what the recipient was already told.
//
// LocallyDerived and Received are provenance, not semantics. A relay-direct
// client evaluates the rules itself and records what it derived; a worker later
// delivers the same notification to the same person; both carry the same
// idempotency key, so this row records that it arrived twice rather than
// becoming two entries. That coalescence is the Nostr-first claim made
// checkable: the two paths are independent and they agree.
type NotificationItemRecord struct {
	Key                  NotificationDeliveryKey         `json:"key"`
	ProjectionGeneration string                          `json:"projection_generation"`
	Delivery             protocol.NotificationDeliveryV1 `json:"delivery"`
	DeliveryJSON         json.RawMessage                 `json:"delivery_json"`
	// OccurredAt is the source event's signed instant, which is what orders an
	// inbox. A worker catching up a day late must not reorder somebody's inbox
	// around whenever it happened to run.
	OccurredAt     int64    `json:"occurred_at"`
	LocallyDerived bool     `json:"locally_derived,omitempty"`
	Received       bool     `json:"received,omitempty"`
	InnerEventIDs  []string `json:"inner_event_ids,omitempty"`
	// FirstSeenAt is the earliest signed instant of any contributing delivery.
	FirstSeenAt         int64        `json:"first_seen_at"`
	CanonicalDataDigest string       `json:"canonical_data_digest"`
	Completeness        Completeness `json:"completeness"`
	Reason              ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest    string       `json:"projection_digest"`
	RowRevision         uint64       `json:"row_revision"`
}

// NotificationItemQuery selects projected inbox items.
type NotificationItemQuery struct {
	Repository     string                         `json:"repository"`
	Recipient      string                         `json:"recipient,omitempty"`
	IdempotencyKey string                         `json:"idempotency_key,omitempty"`
	Rule           protocol.NotificationRuleV1    `json:"rule,omitempty"`
	Channel        protocol.NotificationChannelV1 `json:"channel,omitempty"`
	SourceEventID  string                         `json:"source_event_id,omitempty"`
	// Since restricts to items strictly after a cursor position, in the frozen
	// cursor order. It is how a caller pages an inbox without re-reading it.
	Since *protocol.NotificationCursorV1 `json:"since,omitempty"`
	Limit int                            `json:"limit,omitempty"`
}

// Cursor returns this item's position in the recipient's notification stream.
func (r NotificationItemRecord) Cursor() protocol.NotificationCursorV1 {
	return protocol.NotificationCursorFromDelivery(r.Delivery)
}

// CanonicalNotificationItemRecord validates and normalizes one coalesced item.
//
// The contributing event lists are sorted, which is what makes the projection
// digest independent of the order the deliveries arrived in.
func CanonicalNotificationItemRecord(input NotificationItemRecord) (NotificationItemRecord, error) {
	out := input
	canonical, err := protocol.CanonicalNotificationDeliveryV1(input.Delivery)
	if err != nil {
		return NotificationItemRecord{}, err
	}
	key := NotificationDeliveryKey{
		Repository: canonical.Repository, Recipient: canonical.Recipient, IdempotencyKey: canonical.IdempotencyKey,
	}
	if key != input.Key {
		return NotificationItemRecord{}, fmt.Errorf("notification item identity does not match projection key")
	}
	if input.OccurredAt != 0 && input.OccurredAt != canonical.SourceCreatedAt {
		return NotificationItemRecord{}, fmt.Errorf("notification item occurred_at disagrees with its source")
	}
	out.OccurredAt = canonical.SourceCreatedAt
	out.Delivery = canonical
	if out.DeliveryJSON, err = canonicalPayloadJSON(canonical, input.DeliveryJSON, "notification item"); err != nil {
		return NotificationItemRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.DeliveryJSON)

	out.InnerEventIDs = SortedUniqueStrings(input.InnerEventIDs)
	for _, id := range out.InnerEventIDs {
		if !lowerHexEventID(id) {
			return NotificationItemRecord{}, fmt.Errorf("notification item provenance must be lowercase event IDs")
		}
	}
	if !out.LocallyDerived && !out.Received {
		return NotificationItemRecord{}, fmt.Errorf("a notification item must record how it arrived")
	}
	if out.Received && len(out.InnerEventIDs) == 0 {
		return NotificationItemRecord{}, fmt.Errorf("a received notification item must name the delivery it came from")
	}
	if !out.Received && len(out.InnerEventIDs) != 0 {
		return NotificationItemRecord{}, fmt.Errorf("only a received notification item names delivery events")
	}
	if out.FirstSeenAt <= 0 {
		return NotificationItemRecord{}, fmt.Errorf("notification item requires a positive first_seen_at")
	}
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	derived, received := "0", "0"
	if out.LocallyDerived {
		derived = "1"
	}
	if out.Received {
		received = "1"
	}
	// The item digest deliberately names no single event: an item is the
	// coalescence of however many deliveries carried it, and a digest keyed to
	// one of them would change when a duplicate arrived.
	out.ProjectionDigest = teamPolicyDigest("notification-item", out.Key, "", "", out.OccurredAt,
		out.CanonicalDataDigest, "", out.Completeness, out.Reason, append([]string{
			"rule=" + string(canonical.Rule) + "@" + canonical.RuleRevision,
			"channel=" + string(canonical.Channel),
			"subject=" + string(canonical.SubjectType) + ":" + canonical.Subject,
			"source=" + string(canonical.SourceType) + ":" + canonical.SourceEventID,
			"derived=" + derived,
			"received=" + received,
			"first_seen=" + strconv.FormatInt(out.FirstSeenAt, 10),
			"inner=" + strconv.Itoa(len(out.InnerEventIDs)),
		}, out.InnerEventIDs...))
	return out, nil
}

// Clone returns a defensive copy.
func (r NotificationItemRecord) Clone() NotificationItemRecord {
	out := r
	out.DeliveryJSON = append(json.RawMessage(nil), r.DeliveryJSON...)
	out.InnerEventIDs = append([]string(nil), r.InnerEventIDs...)
	out.Delivery.DerivationEvidence.Reasons = append([]string(nil), r.Delivery.DerivationEvidence.Reasons...)
	return out
}

// SameNotification reports whether two deliveries under one idempotency key are
// the same statement.
//
// Everything that decides what a recipient is being told must agree. If it does
// not, the key has been reused for a different notification, and the honest
// response is to quarantine the newcomer rather than let it silently replace
// what the recipient was already told.
func SameNotification(left, right protocol.NotificationDeliveryV1) bool {
	return left.Repository == right.Repository &&
		left.Recipient == right.Recipient &&
		left.Rule == right.Rule &&
		left.RuleRevision == right.RuleRevision &&
		left.Channel == right.Channel &&
		left.TargetRef == right.TargetRef &&
		left.SubjectType == right.SubjectType &&
		left.Subject == right.Subject &&
		left.Team == right.Team &&
		left.SourceType == right.SourceType &&
		left.SourceEventID == right.SourceEventID &&
		left.SourceCreatedAt == right.SourceCreatedAt
}

func optionalInstant(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}

func inboxCursorToken(cursor *protocol.NotificationCursorV1) string {
	if cursor == nil {
		return ""
	}
	return strconv.FormatInt(cursor.OccurredAt, 10) + ":" + cursor.SourceEventID + ":" +
		cursor.RuleRevision + ":" + string(cursor.Channel) + ":" + cursor.IdempotencyKey
}

func cloneInstant(value *int64) *int64 {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}
