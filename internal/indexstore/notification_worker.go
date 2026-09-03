package indexstore

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// NotificationSourceRecord is one authoritative event a notification rule may
// be derived from.
//
// It records both orders on purpose. InputSequence is arrival: a run scans
// forward through it to find work it has not seen. (CreatedAt, EventID) is
// semantic: derivation evaluates in that order so the answer does not depend on
// which relay answered first. An event that arrives late has a high arrival
// number and a low semantic tuple, and that difference is exactly what tells
// the worker to rewind.
type NotificationSourceRecord struct {
	Repository           string                            `json:"repository"`
	ProjectionGeneration string                            `json:"projection_generation"`
	EventID              string                            `json:"event_id"`
	SourceType           protocol.NotificationSourceTypeV1 `json:"source_type"`
	CreatedAt            int64                             `json:"created_at"`
	InputSequence        uint64                            `json:"input_sequence"`
	// Actor is the raw signing key. Resolving it to a root principal is an
	// authorization question the worker asks separately, because the answer can
	// change after the event was signed.
	Actor  string `json:"actor"`
	TaskID string `json:"task_id,omitempty"`
	// Subject is the project coordinate or grant identity a non-task source is
	// about. A task source leaves it empty; TaskID carries that.
	Subject string `json:"subject,omitempty"`
	Team    string `json:"team,omitempty"`
}

// NotificationSourceQuery selects source rows in one order or the other.
type NotificationSourceQuery struct {
	Repository string `json:"repository"`
	// AfterSequence scans arrival order strictly after a watermark.
	AfterSequence uint64 `json:"after_sequence,omitempty"`
	// From selects semantic order at or after a tuple. It is inclusive because
	// a dirty watermark names the earliest tuple that must be re-derived, not
	// the last one that was.
	From  *NotificationSourceCursor `json:"from,omitempty"`
	Limit int                       `json:"limit,omitempty"`
}

// NotificationSourceCursor is a position in semantic source order.
type NotificationSourceCursor struct {
	CreatedAt int64  `json:"created_at"`
	EventID   string `json:"event_id"`
}

// Before reports whether this cursor precedes another in the total order.
func (c NotificationSourceCursor) Before(other NotificationSourceCursor) bool {
	if c.CreatedAt != other.CreatedAt {
		return c.CreatedAt < other.CreatedAt
	}
	return c.EventID < other.EventID
}

// Zero reports the unset cursor.
func (c NotificationSourceCursor) Zero() bool { return c.CreatedAt == 0 && c.EventID == "" }

// Cursor returns the source's own semantic position.
func (r NotificationSourceRecord) Cursor() NotificationSourceCursor {
	return NotificationSourceCursor{CreatedAt: r.CreatedAt, EventID: r.EventID}
}

// CanonicalNotificationSourceRecord validates one source row.
func CanonicalNotificationSourceRecord(input NotificationSourceRecord) (NotificationSourceRecord, error) {
	out := input
	if err := ValidateRepositoryCoordinateValue(out.Repository); err != nil {
		return NotificationSourceRecord{}, err
	}
	if out.ProjectionGeneration == "" {
		return NotificationSourceRecord{}, fmt.Errorf("notification source must name its generation")
	}
	if !lowerHexEventID(out.EventID) {
		return NotificationSourceRecord{}, fmt.Errorf("notification source event id must be a lowercase event ID")
	}
	if !out.SourceType.Valid() {
		return NotificationSourceRecord{}, fmt.Errorf("notification source type %q is unknown", out.SourceType)
	}
	if out.CreatedAt <= 0 || out.InputSequence == 0 {
		return NotificationSourceRecord{}, fmt.Errorf("notification source requires a signed instant and an arrival sequence")
	}
	if !lowerHexEventID(out.Actor) {
		return NotificationSourceRecord{}, fmt.Errorf("notification source actor must be a lowercase public key")
	}
	return out, nil
}

// NotificationWorkerCursor is how far one worker identity has derived.
type NotificationWorkerCursor struct {
	Repository           string `json:"repository"`
	ProjectionGeneration string `json:"projection_generation"`
	WorkerIdentity       string `json:"worker_identity"`
	// InspectedSequence is the highest arrival sequence this worker has looked
	// at. It only ever moves forward.
	InspectedSequence uint64 `json:"inspected_sequence"`
	// Evaluated is the semantic tuple derivation has completed through.
	Evaluated NotificationSourceCursor `json:"evaluated"`
	// Dirty is the earliest semantic tuple a late arrival has invalidated. When
	// it is set, the next run restarts there rather than after Evaluated: a
	// source that arrived out of order changes what its neighbours mean.
	Dirty       NotificationSourceCursor `json:"dirty"`
	RowRevision uint64                   `json:"row_revision"`
	UpdatedAt   int64                    `json:"updated_at"`
}

// Resume reports the semantic tuple the next run begins at, and whether it is a
// rewind.
func (c NotificationWorkerCursor) Resume() (NotificationSourceCursor, bool) {
	if !c.Dirty.Zero() {
		return c.Dirty, true
	}
	return c.Evaluated, false
}

// NotificationPendingDerivation is one source whose derivation could not be
// settled.
//
// It exists because incomplete evidence produces no candidates at all: without
// a row, the work would simply be dropped and nobody would ever be told. The
// reasons are the evaluator's own stable codes, so an operator sees which kind
// of evidence is missing rather than that something was.
type NotificationPendingDerivation struct {
	Repository           string   `json:"repository"`
	ProjectionGeneration string   `json:"projection_generation"`
	WorkerIdentity       string   `json:"worker_identity"`
	SourceEventID        string   `json:"source_event_id"`
	SourceCreatedAt      int64    `json:"source_created_at"`
	Reasons              []string `json:"reasons"`
	Attempts             uint64   `json:"attempts"`
	FirstSeenAt          int64    `json:"first_seen_at"`
	UpdatedAt            int64    `json:"updated_at"`
}

// NotificationPendingQuery selects pending derivations.
type NotificationPendingQuery struct {
	Repository     string `json:"repository"`
	WorkerIdentity string `json:"worker_identity,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

// NotificationAdapterState is the lifecycle of one adapter delivery stream.
type NotificationAdapterState string

const (
	// NotificationAdapterPending is staged and due.
	NotificationAdapterPending NotificationAdapterState = "pending"
	// NotificationAdapterDelivered is a terminal success.
	NotificationAdapterDelivered NotificationAdapterState = "delivered"
	// NotificationAdapterDead is a terminal failure. It is deliberately
	// distinct from delivered rather than being retried forever: an adapter is
	// somebody else's system, and pretending it will eventually accept is how a
	// queue becomes permanently backed up behind one broken endpoint.
	NotificationAdapterDead NotificationAdapterState = "dead"
)

func (s NotificationAdapterState) Valid() bool {
	switch s {
	case NotificationAdapterPending, NotificationAdapterDelivered, NotificationAdapterDead:
		return true
	default:
		return false
	}
}

// NotificationAdapterJob is one notification's delivery to one external route.
//
// It carries identifiers only. The whole point of an adapter payload is that it
// tells an external system that something happened without telling it what:
// a push service does not need the task title, and it should not be able to
// learn it from us.
type NotificationAdapterJob struct {
	Repository           string                         `json:"repository"`
	ProjectionGeneration string                         `json:"projection_generation"`
	Recipient            string                         `json:"recipient"`
	IdempotencyKey       string                         `json:"idempotency_key"`
	Channel              protocol.NotificationChannelV1 `json:"channel"`
	TargetRef            string                         `json:"target_ref,omitempty"`
	Rule                 protocol.NotificationRuleV1    `json:"rule"`
	SourceEventID        string                         `json:"source_event_id"`
	OccurredAt           int64                          `json:"occurred_at"`
	State                NotificationAdapterState       `json:"state"`
	Attempts             uint64                         `json:"attempts"`
	NextAttemptAt        int64                          `json:"next_attempt_at"`
	LastError            string                         `json:"last_error,omitempty"`
	CreatedAt            int64                          `json:"created_at"`
	UpdatedAt            int64                          `json:"updated_at"`
}

// NotificationAdapterQuery selects adapter jobs.
type NotificationAdapterQuery struct {
	Repository string                   `json:"repository"`
	State      NotificationAdapterState `json:"state,omitempty"`
	// DueAt selects jobs whose next attempt is at or before an instant.
	DueAt int64 `json:"due_at,omitempty"`
	Limit int   `json:"limit,omitempty"`
}

// CanonicalNotificationAdapterJob validates one adapter job.
func CanonicalNotificationAdapterJob(input NotificationAdapterJob) (NotificationAdapterJob, error) {
	out := input
	if err := ValidateRepositoryCoordinateValue(out.Repository); err != nil {
		return NotificationAdapterJob{}, err
	}
	if out.ProjectionGeneration == "" {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job must name its generation")
	}
	if !lowerHexEventID(out.Recipient) || !lowerHexEventID(out.IdempotencyKey) {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job identity must be lowercase digests")
	}
	if !out.Channel.Valid() {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job channel %q is unknown", out.Channel)
	}
	if out.Channel == protocol.NotificationChannelInbox {
		// The canonical inbox route has no external adapter: the gift wrap is
		// the delivery. Staging a job for it would be an adapter that duplicates
		// the thing it is meant to notify about.
		return NotificationAdapterJob{}, fmt.Errorf("the inbox channel has no external adapter")
	}
	if !out.Rule.Valid() {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job rule %q is unknown", out.Rule)
	}
	if !out.State.Valid() {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job state %q is unknown", out.State)
	}
	if out.CreatedAt <= 0 {
		return NotificationAdapterJob{}, fmt.Errorf("adapter job requires a creation instant")
	}
	if out.LastError != "" {
		out.LastError = redactAdapterError(out.LastError)
	}
	return out, nil
}

// MaxAdapterErrorBytes bounds a stored adapter error. It is short on purpose:
// an error is a hint for an operator, not a place to accumulate an external
// system's response body.
const MaxAdapterErrorBytes = 256

// redactAdapterError keeps an adapter's failure legible without letting it
// become a channel for whatever the far side chose to say.
func redactAdapterError(message string) string {
	message = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, message)
	message = strings.TrimSpace(message)
	if len(message) > MaxAdapterErrorBytes {
		return message[:MaxAdapterErrorBytes]
	}
	return message
}

// SortedReasons normalizes a pending derivation's reason codes.
func SortedReasons(values []string) []string {
	out := SortedUniqueStrings(values)
	sort.Strings(out)
	return out
}

// ValidateRepositoryCoordinateValue is the store-side repository check.
func ValidateRepositoryCoordinateValue(value string) error {
	return protocol.ValidateRepositoryCoordinate(value)
}

func encodeJSONRecord(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode notification worker record: %w", err)
	}
	return encoded, nil
}
