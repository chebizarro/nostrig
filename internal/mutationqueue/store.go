package mutationqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chebizarro/nostrig/internal/durable"
	"github.com/chebizarro/nostrig/internal/statepath"
)

const (
	// QueueFileName and LockFileName live beside the workspace's other durable
	// client state.
	QueueFileName = "mutation-queue.json"
	LockFileName  = "mutation-queue.lock"

	defaultLockTimeout = 5 * time.Second
	lockPollInterval   = 5 * time.Millisecond
)

// Sentinel errors let callers classify an outcome without matching messages.
// The CLI exit table depends on this classification being exact.
var (
	// ErrNotFound is an unknown queue identifier.
	ErrNotFound = errors.New("queue entry not found")
	// ErrLocked means another live process holds the queue lock.
	ErrLocked = errors.New("mutation queue is locked by another process")
	// ErrVersionConflict is an optimistic record-version mismatch.
	ErrVersionConflict = errors.New("queue entry version conflict")
	// ErrIntegrity covers corrupt, unsafe, or internally inconsistent state.
	// It is never recoverable by retrying.
	ErrIntegrity = errors.New("mutation queue integrity failure")
	// ErrInvalidTransition is a move the closed state machine forbids.
	ErrInvalidTransition = errors.New("invalid queue state transition")
	// ErrTerminal is any attempt to mutate a frozen entry.
	ErrTerminal = errors.New("queue entry is terminal")
	// ErrLeased means another flusher holds an unexpired attempt lease.
	ErrLeased = errors.New("queue entry is leased by another attempt")
	// ErrIncompleteEvidence means an acknowledgement was not proven locally.
	ErrIncompleteEvidence = errors.New("queue entry evidence is incomplete")
)

// Store is the workspace-scoped durable queue.
//
// It is owned entirely by the client workspace: no daemon and no coordinator
// ever reads it. Every read-modify-write holds the advisory lock only for local
// validation and atomic persistence, never across network I/O, so a slow relay
// can never block another process's local queue operation.
type Store struct {
	root      string
	queuePath string
	lockPath  string
	file      durable.JSONFile[Document]

	// LockTimeout bounds how long a mutating call waits for the advisory lock
	// before reporting ErrLocked.
	LockTimeout time.Duration
	// Now supplies timestamps the caller did not provide.
	Now func() time.Time

	// mu serialises operations inside this process; the file lock serialises
	// them across processes.
	mu sync.Mutex
}

// Open resolves the queue paths for a workspace root and refuses unsafe state.
// It never creates the queue file: inspection of a workspace that has never
// queued anything must leave no trace.
func Open(workspaceRoot string) (*Store, error) {
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		return nil, fmt.Errorf("%w: workspace root is required", ErrIntegrity)
	}
	queuePath := statepath.PreferredFile(root, QueueFileName)
	lockPath := filepath.Join(filepath.Dir(queuePath), LockFileName)
	if err := checkRegularFile(queuePath); err != nil {
		return nil, err
	}
	if err := checkRegularFile(lockPath); err != nil {
		return nil, err
	}
	return &Store{
		root:      root,
		queuePath: queuePath,
		lockPath:  lockPath,
		file: durable.JSONFile[Document]{
			Path: queuePath,
			New:  NewDocument,
		},
		LockTimeout: defaultLockTimeout,
		Now:         time.Now,
	}, nil
}

// QueuePath is the durable document path.
func (s *Store) QueuePath() string { return s.queuePath }

// LockPath is the advisory lock path.
func (s *Store) LockPath() string { return s.lockPath }

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// checkRegularFile refuses symlinks and non-regular files. A symlinked queue or
// lock could redirect writes outside the workspace, so it is an integrity
// failure rather than something to follow.
func checkRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%w: inspect %s: %v", ErrIntegrity, path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink", ErrIntegrity, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrIntegrity, path)
	}
	return nil
}

// Filter narrows an inspection listing. The zero value returns everything.
type Filter struct {
	States        []State
	Repository    string
	CLIOperations []string
	QueueIDs      []string
	// ExcludeSuperseded drops entries an explicit rebase has replaced.
	ExcludeSuperseded bool
}

func (f Filter) matches(entry Entry) bool {
	if len(f.States) > 0 && !containsState(f.States, entry.State) {
		return false
	}
	if strings.TrimSpace(f.Repository) != "" && entry.Repository != strings.TrimSpace(f.Repository) {
		return false
	}
	if len(f.CLIOperations) > 0 && !containsString(f.CLIOperations, entry.CLIOperation) {
		return false
	}
	if len(f.QueueIDs) > 0 && !containsString(f.QueueIDs, entry.QueueID) {
		return false
	}
	if f.ExcludeSuperseded && entry.SupersededBy != "" {
		return false
	}
	return true
}

func containsState(states []State, state State) bool {
	for _, candidate := range states {
		if candidate == state {
			return true
		}
	}
	return false
}

// Transition is a caller-supplied local state change applied under the lock.
// It receives a private copy and must return the entry it wants persisted.
type Transition func(Entry) (Entry, error)

// Enqueue durably accepts one signed request.
//
// The queue identifier is the request event identifier, so storing identical
// signed bytes twice is idempotent and returns the existing record. Two
// different request bodies under one identifier is impossible for honest
// callers and is reported as an integrity failure rather than silently
// overwritten.
func (s *Store) Enqueue(ctx context.Context, entry Entry) (Entry, bool, error) {
	prepared, err := s.prepareNewEntry(entry)
	if err != nil {
		return Entry{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock(ctx)
	if err != nil {
		return Entry{}, false, err
	}
	defer unlock()

	document, err := s.loadLocked()
	if err != nil {
		return Entry{}, false, err
	}
	for _, existing := range document.Entries {
		if existing.QueueID != prepared.QueueID {
			continue
		}
		if !bytesEqual(existing.InnerEventJSON, prepared.InnerEventJSON) ||
			!bytesEqual(existing.GiftWrapEventJSON, prepared.GiftWrapEventJSON) {
			return Entry{}, false, fmt.Errorf(
				"%w: queue id %s already stores different signed bytes", ErrIntegrity, prepared.QueueID)
		}
		return cloneEntry(existing), true, nil
	}
	document.Entries = append(document.Entries, prepared)
	if err := s.persist(document); err != nil {
		return Entry{}, false, err
	}
	return cloneEntry(prepared), false, nil
}

// prepareNewEntry normalises and validates an entry before any file is touched,
// so an ineligible or malformed request never reaches durable storage.
func (s *Store) prepareNewEntry(entry Entry) (Entry, error) {
	prepared := cloneEntry(entry)
	prepared.CLIOperation = strings.TrimSpace(prepared.CLIOperation)
	prepared.Method = strings.TrimSpace(prepared.Method)
	prepared.Repository = strings.TrimSpace(prepared.Repository)
	prepared.QueueID = strings.ToLower(strings.TrimSpace(prepared.QueueID))
	prepared.RequestEventID = strings.ToLower(strings.TrimSpace(prepared.RequestEventID))
	prepared.PublishedEventID = strings.ToLower(strings.TrimSpace(prepared.PublishedEventID))
	prepared.SignerPubKey = strings.ToLower(strings.TrimSpace(prepared.SignerPubKey))

	if prepared.State == "" {
		prepared.State = StatePending
	}
	if prepared.State != StatePending {
		return Entry{}, fmt.Errorf("%w: a new entry must be pending, got %q", ErrIntegrity, prepared.State)
	}
	if prepared.ACK != nil || prepared.Materialization != nil || prepared.Lease != nil || len(prepared.Attempts) > 0 {
		return Entry{}, fmt.Errorf("%w: a new entry cannot carry attempt or response state", ErrIntegrity)
	}
	if prepared.SupersededBy != "" {
		return Entry{}, fmt.Errorf("%w: a new entry cannot already be superseded", ErrIntegrity)
	}
	if prepared.CreatedAt.IsZero() {
		prepared.CreatedAt = s.now()
	}
	prepared.CreatedAt = prepared.CreatedAt.UTC()
	prepared.Version = 1

	inner, innerEvent, err := canonicalEventJSON(prepared.InnerEventJSON)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: decode inner event: %v", ErrIntegrity, err)
	}
	wrap, _, err := canonicalEventJSON(prepared.GiftWrapEventJSON)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: decode gift wrap event: %v", ErrIntegrity, err)
	}
	prepared.InnerEventJSON, prepared.GiftWrapEventJSON = inner, wrap
	if prepared.QueueID == "" {
		prepared.QueueID = innerEvent.ID.Hex()
	}
	if prepared.RequestEventID == "" {
		prepared.RequestEventID = prepared.QueueID
	}
	if prepared.SignerPubKey == "" {
		prepared.SignerPubKey = innerEvent.PubKey.Hex()
	}
	if err := prepared.Validate(); err != nil {
		return Entry{}, err
	}
	// Eligibility is re-checked here, against the parameters actually carried by
	// the signed request, so no caller can durably accept an online-only
	// mutation by skipping the CLI gate. It is deliberately not part of
	// Entry.Validate: a later policy change must never make an already queued
	// file unreadable, because the operator would lose signed intents they can
	// still legitimately flush or inspect.
	if err := checkStoredEligibility(prepared); err != nil {
		return Entry{}, err
	}
	return prepared, nil
}

func checkStoredEligibility(entry Entry) error {
	inner, err := decodeEvent(entry.InnerEventJSON)
	if err != nil {
		return fmt.Errorf("%w: decode inner event: %v", ErrIntegrity, err)
	}
	var request struct {
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(inner.Content), &request); err != nil {
		return fmt.Errorf("%w: decode request parameters: %v", ErrIntegrity, err)
	}
	return CheckEligibility(entry.CLIOperation, request.Params)
}

// Get returns one entry. Reads take no lock and create no state: the document
// is replaced atomically, so a concurrent write is never observed half-applied.
func (s *Store) Get(ctx context.Context, queueID string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	document, err := s.loadLocked()
	if err != nil {
		return Entry{}, err
	}
	id := strings.ToLower(strings.TrimSpace(queueID))
	for _, entry := range document.Entries {
		if entry.QueueID == id {
			return cloneEntry(entry), nil
		}
	}
	return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// List returns matching entries in stable inspection order.
func (s *Store) List(ctx context.Context, filter Filter) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	document, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(document.Entries))
	for _, entry := range document.Entries {
		if filter.matches(entry) {
			out = append(out, cloneEntry(entry))
		}
	}
	sortEntries(out)
	return out, nil
}

// Update applies one local transition under the lock.
//
// expectedVersion of zero skips the optimistic check; any other value must
// match the stored record version exactly. Immutable identity and the stored
// signed bytes are re-checked after the transition, so a caller cannot rewrite
// the request it queued while pretending to record progress.
func (s *Store) Update(ctx context.Context, queueID string, expectedVersion uint64, apply Transition) (Entry, error) {
	if apply == nil {
		return Entry{}, fmt.Errorf("%w: a transition is required", ErrIntegrity)
	}
	id := strings.ToLower(strings.TrimSpace(queueID))
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer unlock()

	document, err := s.loadLocked()
	if err != nil {
		return Entry{}, err
	}
	index := indexOf(document.Entries, id)
	if index < 0 {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	current := document.Entries[index]
	if expectedVersion != 0 && current.Version != expectedVersion {
		return Entry{}, fmt.Errorf("%w: entry %s is at version %d, not %d",
			ErrVersionConflict, id, current.Version, expectedVersion)
	}
	if current.State.Terminal() {
		return Entry{}, fmt.Errorf("%w: entry %s is %s", ErrTerminal, id, current.State)
	}
	next, err := apply(cloneEntry(current))
	if err != nil {
		return Entry{}, err
	}
	if err := assertImmutable(current, next); err != nil {
		return Entry{}, err
	}
	if !current.State.CanTransitionTo(next.State) {
		return Entry{}, fmt.Errorf("%w: %s cannot become %s", ErrInvalidTransition, current.State, next.State)
	}
	next.Version = current.Version + 1
	if err := next.Validate(); err != nil {
		return Entry{}, err
	}
	document.Entries[index] = next
	if err := s.persist(document); err != nil {
		return Entry{}, err
	}
	return cloneEntry(next), nil
}

// Rebase atomically links a conflicted or rejected entry to a freshly signed
// replacement.
//
// The original signed request is never edited: it keeps its bytes, its state,
// and its error metadata, and only gains the forward link. That is what makes
// the queue auditable after a conflict — the intent that lost is still exactly
// reproducible.
func (s *Store) Rebase(ctx context.Context, oldID string, replacement Entry) (Entry, error) {
	prepared, err := s.prepareNewEntry(replacement)
	if err != nil {
		return Entry{}, err
	}
	previousID := strings.ToLower(strings.TrimSpace(oldID))
	if previousID == prepared.QueueID {
		return Entry{}, fmt.Errorf("%w: a replacement must be a different request", ErrIntegrity)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer unlock()

	document, err := s.loadLocked()
	if err != nil {
		return Entry{}, err
	}
	index := indexOf(document.Entries, previousID)
	if index < 0 {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, previousID)
	}
	previous := document.Entries[index]
	if previous.State != StateConflicted && previous.State != StateRejected {
		return Entry{}, fmt.Errorf("%w: only a conflicted or rejected entry can be rebased, %s is %s",
			ErrInvalidTransition, previousID, previous.State)
	}
	if previous.SupersededBy != "" {
		return Entry{}, fmt.Errorf("%w: entry %s is already superseded by %s",
			ErrIntegrity, previousID, previous.SupersededBy)
	}
	if indexOf(document.Entries, prepared.QueueID) >= 0 {
		return Entry{}, fmt.Errorf("%w: replacement %s is already queued", ErrIntegrity, prepared.QueueID)
	}
	prepared.Rebases = mergeAncestors(previous.Rebases, previousID)

	updated := cloneEntry(previous)
	updated.SupersededBy = prepared.QueueID
	updated.Version = previous.Version + 1

	document.Entries[index] = updated
	document.Entries = append(document.Entries, prepared)
	if err := s.persist(document); err != nil {
		return Entry{}, err
	}
	return cloneEntry(prepared), nil
}

func mergeAncestors(existing []string, add string) []string {
	out := append([]string(nil), existing...)
	if !containsString(out, add) {
		out = append(out, add)
	}
	return out
}

func indexOf(entries []Entry, queueID string) int {
	for index, entry := range entries {
		if entry.QueueID == queueID {
			return index
		}
	}
	return -1
}

// assertImmutable refuses any transition that changed identity, provenance, or
// stored request bytes. Lineage is owned by Rebase alone.
func assertImmutable(current, next Entry) error {
	switch {
	case current.QueueID != next.QueueID:
		return fmt.Errorf("%w: queue id is immutable", ErrIntegrity)
	case current.CLIOperation != next.CLIOperation, current.Method != next.Method:
		return fmt.Errorf("%w: operation and method are immutable", ErrIntegrity)
	case current.Repository != next.Repository:
		return fmt.Errorf("%w: repository is immutable", ErrIntegrity)
	case !current.CreatedAt.Equal(next.CreatedAt):
		return fmt.Errorf("%w: created_at is immutable", ErrIntegrity)
	case current.SignerPubKey != next.SignerPubKey:
		return fmt.Errorf("%w: signer identity is immutable", ErrIntegrity)
	case current.RequestEventID != next.RequestEventID,
		current.PublishedEventID != next.PublishedEventID,
		current.CorrelationID != next.CorrelationID:
		return fmt.Errorf("%w: request identifiers are immutable", ErrIntegrity)
	case current.OriginalBaseEventID != next.OriginalBaseEventID:
		return fmt.Errorf("%w: original base revision is immutable", ErrIntegrity)
	case !bytesEqual(current.InnerEventJSON, next.InnerEventJSON),
		!bytesEqual(current.GiftWrapEventJSON, next.GiftWrapEventJSON):
		return fmt.Errorf("%w: stored signed bytes are immutable", ErrIntegrity)
	case current.SupersededBy != next.SupersededBy,
		!stringsEqual(current.Rebases, next.Rebases):
		return fmt.Errorf("%w: rebase lineage is owned by Rebase", ErrIntegrity)
	}
	return nil
}

func bytesEqual(left, right json.RawMessage) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func stringsEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// loadLocked reads and fully validates the durable document.
//
// A corrupt or internally inconsistent file is surfaced as an integrity
// failure: silently discarding it would drop signed intents an operator
// believes are queued.
//
// Callers that modify state MUST hold the advisory lock before calling this.
// Read-only callers (Get, List) deliberately do not lock: the underlying
// durable.JSONFile atomically replaces the document, so a concurrent write is
// never observed half-applied.
func (s *Store) loadLocked() (Document, error) {
	if err := checkRegularFile(s.queuePath); err != nil {
		return Document{}, err
	}
	document, err := s.file.Load()
	if err != nil {
		return Document{}, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if document.Schema == "" && len(document.Entries) == 0 {
		document = NewDocument()
	}
	// Stored event bytes are re-canonicalised on load. The durable writer indents
	// the document, so the raw bytes on disk are not byte-identical to the
	// canonical encoding even though they describe the same event; comparing
	// canonical forms is what makes duplicate detection and immutability checks
	// exact rather than formatting-dependent.
	for index := range document.Entries {
		inner, _, err := canonicalEventJSON(document.Entries[index].InnerEventJSON)
		if err != nil {
			return Document{}, fmt.Errorf("%w: decode inner event: %v", ErrIntegrity, err)
		}
		wrap, _, err := canonicalEventJSON(document.Entries[index].GiftWrapEventJSON)
		if err != nil {
			return Document{}, fmt.Errorf("%w: decode gift wrap event: %v", ErrIntegrity, err)
		}
		document.Entries[index].InnerEventJSON = inner
		document.Entries[index].GiftWrapEventJSON = wrap
	}
	if err := document.Validate(); err != nil {
		return Document{}, err
	}
	return document, nil
}

// persist validates and atomically replaces the durable document. Ordering is
// normalised before the write so the file on disk is the same for any caller
// that produced the same set of entries.
func (s *Store) persist(document Document) error {
	document.Schema = SchemaV1
	document.Entries = cloneEntries(document.Entries)
	sortEntries(document.Entries)
	if err := document.Validate(); err != nil {
		return err
	}
	if err := checkRegularFile(s.queuePath); err != nil {
		return err
	}
	if err := s.file.Store(document); err != nil {
		return fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	return nil
}

// lock takes the persistent advisory lock for the duration of one local
// read-modify-write. It is polled rather than blocking so a stuck holder
// surfaces as a conflict instead of an unbounded hang.
func (s *Store) lock(ctx context.Context) (func(), error) {
	dir := filepath.Dir(s.lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: create queue directory: %v", ErrIntegrity, err)
	}
	if err := checkRegularFile(s.lockPath); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: open queue lock: %v", ErrIntegrity, err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("%w: secure queue lock: %v", ErrIntegrity, err)
	}
	timeout := s.LockTimeout
	if timeout <= 0 {
		timeout = defaultLockTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("%w: lock queue: %v", ErrIntegrity, err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = file.Close()
			return nil, ctxErr
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("%w: %s", ErrLocked, s.lockPath)
		}
		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
