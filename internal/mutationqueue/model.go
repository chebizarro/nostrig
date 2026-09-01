// Package mutationqueue is the client-owned durable record of mutations a
// workspace has accepted locally but not yet had answered authoritatively.
//
// It is deliberately not server state. The command journal and outbox are the
// authority's recovery record for commands it has already received; nothing in
// them can represent an intent that no relay has ever seen. This package fills
// exactly that gap and nothing more: it stores the already-built signed request
// bytes, tracks a closed local state machine over them, and owns no relay
// transport, no index queries, and no mutation semantics of its own.
//
// Two invariants drive the design:
//
//   - A queued entry is the exact ContextVM request that will later be
//     published. Flush republishes stored bytes and stored event IDs; it never
//     rebuilds or re-signs a request, because a rebuilt request would have a new
//     event ID and could double-apply a mutation a relay already accepted.
//   - An acknowledgement is not materialization. Only qualified local index
//     evidence moves an entry to its terminal state, so an entry can never claim
//     locally that a change is visible when it is not.
package mutationqueue

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// SchemaV1 is the durable document schema identifier. An unknown schema is an
// integrity failure rather than something to migrate silently: the stored bytes
// are signed requests, so guessing at their meaning is never acceptable.
const SchemaV1 = "manifest.mutation-queue.v1"

// maxSafeErrorMessage bounds persisted diagnostics so a hostile or verbose
// remote error cannot inflate the queue document.
const maxSafeErrorMessage = 400

// State is the closed local lifecycle of one queued mutation.
type State string

const (
	// StatePending is durably accepted locally with no authoritative response.
	StatePending State = "pending"
	// StatePublished means publication was attempted or acknowledged but local
	// materialization is not yet proven. It is intentionally reachable from
	// itself: a partial publish, a timeout, and an acknowledgement are all
	// still "submitted, unproven".
	StatePublished State = "published"
	// StateMaterialized means a qualified local index proved the acknowledged
	// revision or evidence. It is terminal.
	StateMaterialized State = "materialized"
	// StateConflicted is an authoritative stale-base or revision conflict. It
	// is frozen and may only be superseded by an explicit rebase.
	StateConflicted State = "conflicted"
	// StateRejected is an authoritative policy or validation refusal. It is
	// frozen and may only be superseded by an explicit rebase.
	StateRejected State = "rejected"
)

var knownStates = map[State]struct{}{
	StatePending: {}, StatePublished: {}, StateMaterialized: {},
	StateConflicted: {}, StateRejected: {},
}

// allowedTransitions is the whole state machine. Absence is a refusal.
var allowedTransitions = map[State]map[State]struct{}{
	StatePending: {
		StatePending: {}, StatePublished: {}, StateConflicted: {}, StateRejected: {},
	},
	StatePublished: {
		StatePublished: {}, StateMaterialized: {}, StateConflicted: {}, StateRejected: {},
	},
	StateMaterialized: {},
	StateConflicted:   {},
	StateRejected:     {},
}

// Terminal reports whether a state accepts no further transition. Conflicted
// and rejected entries are terminal for the entry itself; the work continues
// through an explicit rebase that creates a new, separately signed entry.
func (s State) Terminal() bool {
	next, known := allowedTransitions[s]
	return known && len(next) == 0
}

// CanTransitionTo reports whether the closed state machine permits the move.
func (s State) CanTransitionTo(next State) bool {
	allowed, known := allowedTransitions[s]
	if !known {
		return false
	}
	_, ok := allowed[next]
	return ok
}

// AttemptOutcome records how one flush attempt ended.
type AttemptOutcome string

const (
	AttemptInFlight     AttemptOutcome = "in_flight"
	AttemptPublished    AttemptOutcome = "published"
	AttemptAcknowledged AttemptOutcome = "acknowledged"
	AttemptConflicted   AttemptOutcome = "conflicted"
	AttemptRejected     AttemptOutcome = "rejected"
	AttemptFailed       AttemptOutcome = "failed"
	AttemptAbandoned    AttemptOutcome = "abandoned"
)

var knownOutcomes = map[AttemptOutcome]struct{}{
	AttemptInFlight: {}, AttemptPublished: {}, AttemptAcknowledged: {},
	AttemptConflicted: {}, AttemptRejected: {}, AttemptFailed: {}, AttemptAbandoned: {},
}

// Document is the whole durable queue file.
type Document struct {
	Schema  string  `json:"schema"`
	Entries []Entry `json:"entries"`
}

// NewDocument returns an empty, schema-stamped document.
func NewDocument() Document {
	return Document{Schema: SchemaV1, Entries: []Entry{}}
}

// MutationResource identifies what a queued mutation acts on, so reconciliation
// can look for local index evidence without re-parsing signed request content.
type MutationResource struct {
	// Kind mirrors the registry mutation kind (task, comment, memory).
	Kind string `json:"kind"`
	// ResourceID is the canonical task or memory identifier.
	ResourceID string `json:"resource_id,omitempty"`
	// IndexKeys are the reconciliation keys a flush consults to prove
	// materialization. They are opaque to this package.
	IndexKeys []string `json:"index_keys,omitempty"`
}

// Attempt is one recorded flush attempt. It carries the publication metadata an
// operator needs to reconcile an ambiguous outcome: which relays accepted the
// stored gift wrap, and whether the attempt ended without an authoritative
// answer.
type Attempt struct {
	AttemptID      string         `json:"attempt_id"`
	StartedAt      time.Time      `json:"started_at"`
	PublishedAt    *time.Time     `json:"published_at,omitempty"`
	CompletedAt    *time.Time     `json:"completed_at,omitempty"`
	AcceptedRelays int            `json:"accepted_relays,omitempty"`
	Ambiguous      bool           `json:"ambiguous,omitempty"`
	Outcome        AttemptOutcome `json:"outcome"`
	Error          *SafeError     `json:"error,omitempty"`
}

// AttemptLease bounds one flusher's exclusive claim on an entry. It exists so
// two concurrent flushers can never construct different requests for the same
// queued intent, and so a crashed flusher's claim expires rather than wedging
// the entry forever.
type AttemptLease struct {
	AttemptID  string    `json:"attempt_id"`
	Owner      string    `json:"owner"`
	AcquiredAt time.Time `json:"acquired_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Expired reports whether the lease may be taken over at the given instant.
func (l *AttemptLease) Expired(now time.Time) bool {
	if l == nil {
		return true
	}
	return !now.Before(l.ExpiresAt)
}

// Acknowledgement is authoritative response metadata only. Raw ACK payloads are
// never persisted: inspection must never be able to render request content or
// response data back to an operator.
type Acknowledgement struct {
	ResponseEventID string    `json:"response_event_id,omitempty"`
	ReceivedAt      time.Time `json:"received_at"`
	Revision        string    `json:"revision,omitempty"`
	EvidenceIDs     []string  `json:"evidence_ids,omitempty"`
}

// MaterializationEvidence is the local index proof that an acknowledged
// mutation is actually visible in this workspace.
type MaterializationEvidence struct {
	At          time.Time `json:"at"`
	Revision    string    `json:"revision,omitempty"`
	EvidenceIDs []string  `json:"evidence_ids,omitempty"`
	IndexKeys   []string  `json:"index_keys,omitempty"`
}

// SafeError is bounded, redacted failure metadata safe to persist and render.
type SafeError struct {
	Code       string    `json:"code"`
	Category   string    `json:"category,omitempty"`
	Message    string    `json:"message"`
	OccurredAt time.Time `json:"occurred_at"`
}

// NewSafeError builds redacted, bounded error metadata.
func NewSafeError(code, category, message string, at time.Time) SafeError {
	return SafeError{
		Code:       strings.TrimSpace(code),
		Category:   strings.TrimSpace(category),
		Message:    SanitizeMessage(message),
		OccurredAt: at.UTC(),
	}
}

// SanitizeMessage removes control characters, redacts anything shaped like
// signer material, and bounds the result.
func SanitizeMessage(message string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, message)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = redactSecrets(cleaned)
	if len(cleaned) > maxSafeErrorMessage {
		cleaned = strings.TrimSpace(cleaned[:maxSafeErrorMessage]) + "…"
	}
	return cleaned
}

var secretPrefixes = []string{"nsec1", "ncryptsec1"}

func redactSecrets(message string) string {
	fields := strings.Split(message, " ")
	for index, field := range fields {
		lower := strings.ToLower(field)
		for _, prefix := range secretPrefixes {
			if strings.Contains(lower, prefix) {
				fields[index] = "[redacted]"
				break
			}
		}
	}
	return strings.Join(fields, " ")
}

// Entry is one durably queued mutation.
//
// InnerEventJSON is the ContextVM request event whose identifier is the queue
// ID. It is the NIP-59 rumor: its signature is carried by the seal inside the
// gift wrap rather than on the rumor itself, so the rumor is verified by
// identifier and the gift wrap is verified by signature. GiftWrapEventJSON is
// the exact envelope a flush republishes.
type Entry struct {
	QueueID      string `json:"queue_id"`
	CLIOperation string `json:"cli_operation"`
	Method       string `json:"method"`
	Repository   string `json:"repository"`

	Resource MutationResource `json:"resource"`
	// OriginalBaseEventID is the revision the request was built against. A
	// conflicted entry is only rebasable because this is retained.
	OriginalBaseEventID string `json:"original_base_event_id,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	// SignerPubKey binds the entry to the identity that built it. No signer
	// secret is ever persisted; flush refuses to publish when the currently
	// resolved signer differs from this key.
	SignerPubKey string `json:"signer_pubkey"`

	InnerEventJSON    json.RawMessage `json:"inner_event"`
	GiftWrapEventJSON json.RawMessage `json:"gift_wrap_event"`

	RequestEventID   string `json:"request_event_id"`
	PublishedEventID string `json:"published_event_id"`
	CorrelationID    string `json:"correlation_id,omitempty"`

	State State `json:"state"`
	// Version is an optimistic local record version. Every accepted mutation
	// of this record increments it.
	Version uint64 `json:"version"`

	Attempts        []Attempt                `json:"attempts,omitempty"`
	ACK             *Acknowledgement         `json:"ack,omitempty"`
	Materialization *MaterializationEvidence `json:"materialization,omitempty"`
	LastError       *SafeError               `json:"last_error,omitempty"`

	// Rebases lists ancestor queue IDs this entry replaces, newest last.
	Rebases []string `json:"rebases,omitempty"`
	// SupersededBy names the replacement entry created by an explicit rebase.
	SupersededBy string `json:"superseded_by,omitempty"`

	Lease *AttemptLease `json:"lease,omitempty"`
}

// Validate enforces every internal consistency rule an entry must satisfy
// before it may be persisted or trusted after a reload.
func (e Entry) Validate() error {
	if err := validateEventID("queue_id", e.QueueID); err != nil {
		return err
	}
	if strings.TrimSpace(e.CLIOperation) == "" {
		return fmt.Errorf("%w: cli_operation is required", ErrIntegrity)
	}
	if strings.TrimSpace(e.Repository) == "" {
		return fmt.Errorf("%w: repository is required", ErrIntegrity)
	}
	method, ok := taskfabric.MethodNameForCLIOperation(e.CLIOperation)
	if !ok {
		return fmt.Errorf("%w: unknown CLI operation %q", ErrIntegrity, e.CLIOperation)
	}
	if e.Method != method {
		return fmt.Errorf("%w: operation %q maps to method %q, not %q",
			ErrIntegrity, e.CLIOperation, method, e.Method)
	}
	if _, known := knownStates[e.State]; !known {
		return fmt.Errorf("%w: unknown state %q", ErrIntegrity, e.State)
	}
	if e.Version == 0 {
		return fmt.Errorf("%w: version must be positive", ErrIntegrity)
	}
	if e.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at is required", ErrIntegrity)
	}
	if err := validateEventID("signer_pubkey", e.SignerPubKey); err != nil {
		return err
	}
	if err := e.Resource.validate(); err != nil {
		return err
	}
	if err := e.validateSignedEvents(); err != nil {
		return err
	}
	if err := e.validateStateMetadata(); err != nil {
		return err
	}
	if err := e.validateAttempts(); err != nil {
		return err
	}
	return e.validateLineage()
}

func (r MutationResource) validate() error {
	switch r.Kind {
	case string(taskfabric.MutationTask), string(taskfabric.MutationComment):
		if strings.TrimSpace(r.ResourceID) == "" {
			return fmt.Errorf("%w: resource_id is required for %s mutations", ErrIntegrity, r.Kind)
		}
	case string(taskfabric.MutationMemory):
	default:
		return fmt.Errorf("%w: unsupported queue resource kind %q", ErrIntegrity, r.Kind)
	}
	for _, key := range r.IndexKeys {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("%w: index keys must be non-empty", ErrIntegrity)
		}
	}
	return nil
}

// validateSignedEvents proves the stored bytes are exactly the request the
// stored identifiers claim. A mismatch means the file was edited or corrupted,
// and republishing it could submit something the operator never authorized.
func (e Entry) validateSignedEvents() error {
	inner, err := decodeEvent(e.InnerEventJSON)
	if err != nil {
		return fmt.Errorf("%w: decode inner event: %v", ErrIntegrity, err)
	}
	if inner.Kind != gonostr.Kind(cascadia.CAS_INTENT) {
		return fmt.Errorf("%w: inner event kind %d is not a ContextVM intent", ErrIntegrity, inner.Kind)
	}
	if inner.ID == gonostr.ZeroID || !inner.CheckID() {
		return fmt.Errorf("%w: inner event identifier does not match its content", ErrIntegrity)
	}
	if inner.ID.Hex() != e.QueueID {
		return fmt.Errorf("%w: inner event %s does not match queue id %s", ErrIntegrity, inner.ID.Hex(), e.QueueID)
	}
	if e.RequestEventID != e.QueueID {
		return fmt.Errorf("%w: request_event_id must equal the queue id", ErrIntegrity)
	}
	if inner.PubKey.Hex() != e.SignerPubKey {
		return fmt.Errorf("%w: inner event author does not match the recorded signer", ErrIntegrity)
	}
	// The rumor is unsigned by construction; if a signature is present it must
	// be valid for the recorded author.
	if inner.Sig != [64]byte{} && !inner.VerifySignature() {
		return fmt.Errorf("%w: inner event signature is invalid", ErrIntegrity)
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(inner.Content), &request); err != nil {
		return fmt.Errorf("%w: decode ContextVM request: %v", ErrIntegrity, err)
	}
	if request.Method != e.Method {
		return fmt.Errorf("%w: stored request method %q does not match %q", ErrIntegrity, request.Method, e.Method)
	}
	if correlation := correlationID(request); correlation != e.CorrelationID {
		return fmt.Errorf("%w: stored correlation id does not match the request", ErrIntegrity)
	}

	wrap, err := decodeEvent(e.GiftWrapEventJSON)
	if err != nil {
		return fmt.Errorf("%w: decode gift wrap event: %v", ErrIntegrity, err)
	}
	if wrap.Kind != gonostr.Kind(cascontextvm.StoredGiftWrap) &&
		wrap.Kind != gonostr.Kind(cascontextvm.EphemeralGiftWrap) {
		return fmt.Errorf("%w: gift wrap kind %d is not a NIP-59 wrap", ErrIntegrity, wrap.Kind)
	}
	if wrap.ID == gonostr.ZeroID || !wrap.CheckID() {
		return fmt.Errorf("%w: gift wrap identifier does not match its content", ErrIntegrity)
	}
	if !wrap.VerifySignature() {
		return fmt.Errorf("%w: gift wrap signature is invalid", ErrIntegrity)
	}
	if wrap.ID.Hex() != e.PublishedEventID {
		return fmt.Errorf("%w: gift wrap %s does not match published_event_id %s",
			ErrIntegrity, wrap.ID.Hex(), e.PublishedEventID)
	}
	return nil
}

func (e Entry) validateStateMetadata() error {
	switch e.State {
	case StatePending:
		if e.ACK != nil {
			return fmt.Errorf("%w: a pending entry cannot carry an acknowledgement", ErrIntegrity)
		}
		if e.Materialization != nil {
			return fmt.Errorf("%w: a pending entry cannot carry materialization evidence", ErrIntegrity)
		}
	case StatePublished:
		if e.Materialization != nil {
			return fmt.Errorf("%w: a published entry cannot claim materialization", ErrIntegrity)
		}
	case StateMaterialized:
		if e.ACK == nil {
			return fmt.Errorf("%w: a materialized entry requires an acknowledgement", ErrIntegrity)
		}
		if e.Materialization == nil {
			return fmt.Errorf("%w: a materialized entry requires local evidence", ErrIntegrity)
		}
		if e.Lease != nil {
			return fmt.Errorf("%w: a terminal entry cannot hold a lease", ErrIntegrity)
		}
	case StateConflicted, StateRejected:
		if e.LastError == nil {
			return fmt.Errorf("%w: a %s entry requires error metadata", ErrIntegrity, e.State)
		}
		if e.Lease != nil {
			return fmt.Errorf("%w: a terminal entry cannot hold a lease", ErrIntegrity)
		}
	}
	if e.ACK != nil {
		if e.ACK.ReceivedAt.IsZero() {
			return fmt.Errorf("%w: acknowledgement requires a receive time", ErrIntegrity)
		}
		if e.ACK.ResponseEventID != "" {
			if err := validateEventID("ack.response_event_id", e.ACK.ResponseEventID); err != nil {
				return err
			}
		}
	}
	if e.Materialization != nil && e.Materialization.At.IsZero() {
		return fmt.Errorf("%w: materialization requires a time", ErrIntegrity)
	}
	if e.LastError != nil {
		if err := e.LastError.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (s SafeError) validate() error {
	if strings.TrimSpace(s.Code) == "" {
		return fmt.Errorf("%w: error metadata requires a code", ErrIntegrity)
	}
	if s.OccurredAt.IsZero() {
		return fmt.Errorf("%w: error metadata requires a time", ErrIntegrity)
	}
	if s.Message != SanitizeMessage(s.Message) {
		return fmt.Errorf("%w: error metadata message is not redacted", ErrIntegrity)
	}
	return nil
}

func (e Entry) validateAttempts() error {
	seen := make(map[string]struct{}, len(e.Attempts))
	for _, attempt := range e.Attempts {
		if strings.TrimSpace(attempt.AttemptID) == "" {
			return fmt.Errorf("%w: attempt id is required", ErrIntegrity)
		}
		if _, duplicate := seen[attempt.AttemptID]; duplicate {
			return fmt.Errorf("%w: duplicate attempt %q", ErrIntegrity, attempt.AttemptID)
		}
		seen[attempt.AttemptID] = struct{}{}
		if attempt.StartedAt.IsZero() {
			return fmt.Errorf("%w: attempt %q requires a start time", ErrIntegrity, attempt.AttemptID)
		}
		if _, known := knownOutcomes[attempt.Outcome]; !known {
			return fmt.Errorf("%w: attempt %q has unknown outcome %q", ErrIntegrity, attempt.AttemptID, attempt.Outcome)
		}
		if attempt.CompletedAt != nil && attempt.CompletedAt.Before(attempt.StartedAt) {
			return fmt.Errorf("%w: attempt %q completed before it started", ErrIntegrity, attempt.AttemptID)
		}
		if attempt.PublishedAt != nil && attempt.PublishedAt.Before(attempt.StartedAt) {
			return fmt.Errorf("%w: attempt %q published before it started", ErrIntegrity, attempt.AttemptID)
		}
		if attempt.AcceptedRelays < 0 {
			return fmt.Errorf("%w: attempt %q reports negative relay acceptance", ErrIntegrity, attempt.AttemptID)
		}
		if attempt.Error != nil {
			if err := attempt.Error.validate(); err != nil {
				return err
			}
		}
	}
	if e.Lease == nil {
		return nil
	}
	if strings.TrimSpace(e.Lease.AttemptID) == "" || strings.TrimSpace(e.Lease.Owner) == "" {
		return fmt.Errorf("%w: a lease requires an attempt id and owner", ErrIntegrity)
	}
	if _, ok := seen[e.Lease.AttemptID]; !ok {
		return fmt.Errorf("%w: lease references unknown attempt %q", ErrIntegrity, e.Lease.AttemptID)
	}
	if e.Lease.AcquiredAt.IsZero() || !e.Lease.ExpiresAt.After(e.Lease.AcquiredAt) {
		return fmt.Errorf("%w: lease must expire after it was acquired", ErrIntegrity)
	}
	return nil
}

func (e Entry) validateLineage() error {
	if e.SupersededBy != "" {
		if err := validateEventID("superseded_by", e.SupersededBy); err != nil {
			return err
		}
		if e.SupersededBy == e.QueueID {
			return fmt.Errorf("%w: an entry cannot supersede itself", ErrIntegrity)
		}
	}
	seen := make(map[string]struct{}, len(e.Rebases))
	for _, ancestor := range e.Rebases {
		if err := validateEventID("rebases", ancestor); err != nil {
			return err
		}
		if ancestor == e.QueueID {
			return fmt.Errorf("%w: an entry cannot rebase itself", ErrIntegrity)
		}
		if _, duplicate := seen[ancestor]; duplicate {
			return fmt.Errorf("%w: duplicate rebase ancestor %q", ErrIntegrity, ancestor)
		}
		seen[ancestor] = struct{}{}
	}
	return nil
}

// Validate enforces document-level invariants: schema, entry validity, unique
// identity, and consistent two-way rebase lineage.
func (d Document) Validate() error {
	if d.Schema != SchemaV1 {
		return fmt.Errorf("%w: unsupported queue schema %q", ErrIntegrity, d.Schema)
	}
	byID := make(map[string]Entry, len(d.Entries))
	for _, entry := range d.Entries {
		if err := entry.Validate(); err != nil {
			return err
		}
		if _, duplicate := byID[entry.QueueID]; duplicate {
			return fmt.Errorf("%w: duplicate queue id %q", ErrIntegrity, entry.QueueID)
		}
		byID[entry.QueueID] = entry
	}
	for _, entry := range d.Entries {
		for _, ancestor := range entry.Rebases {
			if _, ok := byID[ancestor]; !ok {
				return fmt.Errorf("%w: entry %q rebases unknown entry %q", ErrIntegrity, entry.QueueID, ancestor)
			}
		}
		if entry.SupersededBy == "" {
			continue
		}
		replacement, ok := byID[entry.SupersededBy]
		if !ok {
			return fmt.Errorf("%w: entry %q is superseded by unknown entry %q", ErrIntegrity, entry.QueueID, entry.SupersededBy)
		}
		if !containsString(replacement.Rebases, entry.QueueID) {
			return fmt.Errorf("%w: replacement %q does not record ancestor %q", ErrIntegrity, replacement.QueueID, entry.QueueID)
		}
	}
	return validateNoSupersedeCycle(byID)
}

func validateNoSupersedeCycle(byID map[string]Entry) error {
	for id := range byID {
		visited := map[string]struct{}{id: {}}
		current := byID[id]
		for current.SupersededBy != "" {
			next, ok := byID[current.SupersededBy]
			if !ok {
				break
			}
			if _, cycle := visited[next.QueueID]; cycle {
				return fmt.Errorf("%w: rebase lineage for %q is cyclic", ErrIntegrity, id)
			}
			visited[next.QueueID] = struct{}{}
			current = next
		}
	}
	return nil
}

func decodeEvent(raw json.RawMessage) (gonostr.Event, error) {
	if len(raw) == 0 {
		return gonostr.Event{}, errors.New("event bytes are required")
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return gonostr.Event{}, err
	}
	return event, nil
}

// canonicalEventJSON re-encodes a decoded event so stored bytes are stable and
// byte comparison of two enqueues of the same request is meaningful. Identity
// and signature are validated separately, so re-encoding cannot smuggle a
// different request past validation.
func canonicalEventJSON(raw json.RawMessage) (json.RawMessage, gonostr.Event, error) {
	event, err := decodeEvent(raw)
	if err != nil {
		return nil, gonostr.Event{}, err
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, gonostr.Event{}, err
	}
	return json.RawMessage(encoded), event, nil
}

func correlationID(request cascontextvm.Request) string {
	return strings.Trim(strings.TrimSpace(string(request.ID)), "\"")
}

func validateEventID(field, value string) error {
	if len(value) != 64 {
		return fmt.Errorf("%w: %s must be a 64 character hex identifier", ErrIntegrity, field)
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return fmt.Errorf("%w: %s must be lowercase hex", ErrIntegrity, field)
		}
	}
	return nil
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// cloneEntry deep copies an entry so callers can never mutate stored state
// through a returned value.
func cloneEntry(entry Entry) Entry {
	out := entry
	out.Resource.IndexKeys = append([]string(nil), entry.Resource.IndexKeys...)
	out.InnerEventJSON = append(json.RawMessage(nil), entry.InnerEventJSON...)
	out.GiftWrapEventJSON = append(json.RawMessage(nil), entry.GiftWrapEventJSON...)
	out.Rebases = append([]string(nil), entry.Rebases...)
	out.Attempts = make([]Attempt, len(entry.Attempts))
	for index, attempt := range entry.Attempts {
		out.Attempts[index] = attempt
		if attempt.CompletedAt != nil {
			completed := *attempt.CompletedAt
			out.Attempts[index].CompletedAt = &completed
		}
		if attempt.PublishedAt != nil {
			published := *attempt.PublishedAt
			out.Attempts[index].PublishedAt = &published
		}
		if attempt.Error != nil {
			failure := *attempt.Error
			out.Attempts[index].Error = &failure
		}
	}
	if len(entry.Attempts) == 0 {
		out.Attempts = nil
	}
	if entry.ACK != nil {
		ack := *entry.ACK
		ack.EvidenceIDs = append([]string(nil), entry.ACK.EvidenceIDs...)
		out.ACK = &ack
	}
	if entry.Materialization != nil {
		evidence := *entry.Materialization
		evidence.EvidenceIDs = append([]string(nil), entry.Materialization.EvidenceIDs...)
		evidence.IndexKeys = append([]string(nil), entry.Materialization.IndexKeys...)
		out.Materialization = &evidence
	}
	if entry.LastError != nil {
		failure := *entry.LastError
		out.LastError = &failure
	}
	if entry.Lease != nil {
		lease := *entry.Lease
		out.Lease = &lease
	}
	return out
}

func cloneEntries(entries []Entry) []Entry {
	out := make([]Entry, len(entries))
	for index, entry := range entries {
		out[index] = cloneEntry(entry)
	}
	return out
}

// sortEntries applies the stable inspection order: creation time, then queue id.
func sortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].CreatedAt.Before(entries[j].CreatedAt)
		}
		return entries[i].QueueID < entries[j].QueueID
	})
}
