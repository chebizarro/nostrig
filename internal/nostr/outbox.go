package nostr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/durable"
)

const outboxVersion = 2

type OutboxState string

const (
	OutboxPending    OutboxState = "pending"
	OutboxDeadLetter OutboxState = "dead_letter"
)

// PublicationStage is the fixed durable publication sequence for a mutation
// bundle. Auxiliary events share one stage and are ordered by ordinal.
type PublicationStage string

const (
	PublicationStageOperation     PublicationStage = "operation"
	PublicationStageCheckpoint    PublicationStage = "checkpoint"
	PublicationStageEntity        PublicationStage = "entity"
	PublicationStageCompatibility PublicationStage = "compatibility"
	PublicationStageAuxiliary     PublicationStage = "auxiliary"
)

// SignedPublication is one immutable slot in a signed publication bundle.
type SignedPublication struct {
	Stage          PublicationStage `json:"stage"`
	Ordinal        int              `json:"ordinal"`
	DependsOnStage PublicationStage `json:"depends_on_stage,omitempty"`
	Event          gonostr.Event    `json:"event"`
}

// SignedBundleEvent is retained as the descriptive alias used by callers that
// assemble slots before constructing a SignedPublicationBundle.
type SignedBundleEvent = SignedPublication

// SignedPublicationBundle is atomically enqueued as one immutable unit.
type SignedPublicationBundle struct {
	BundleID string              `json:"bundle_id"`
	Events   []SignedPublication `json:"events"`
}

// BundleSlotReceipt survives removal of a fully delivered queue entry, allowing
// journal recovery to observe quorum without republishing the event.
type BundleSlotReceipt struct {
	Stage          PublicationStage `json:"stage"`
	Ordinal        int              `json:"ordinal"`
	DependsOnStage PublicationStage `json:"depends_on_stage,omitempty"`
	EventID        string           `json:"event_id"`
	EventDigest    string           `json:"event_digest"`
	QuorumReached  bool             `json:"quorum_reached"`
	FullyDelivered bool             `json:"fully_delivered,omitempty"`
}

// OutboxBundle is the durable receipt and immutable slot manifest for a bundle.
type OutboxBundle struct {
	BundleID     string              `json:"bundle_id"`
	EnabledStage PublicationStage    `json:"enabled_stage"`
	Slots        []BundleSlotReceipt `json:"slots"`
	CreatedAt    time.Time           `json:"created_at"`
	UpdatedAt    time.Time           `json:"updated_at"`
}

// BundleReport summarizes the retained quorum state for one bundle.
type BundleReport struct {
	BundleID             string              `json:"bundle_id"`
	EnabledStage         PublicationStage    `json:"enabled_stage"`
	Slots                []BundleSlotReceipt `json:"slots"`
	OperationsQuorum     bool                `json:"operations_quorum"`
	CheckpointQuorum     bool                `json:"checkpoint_quorum"`
	EntityQuorum         bool                `json:"entity_quorum"`
	CompatibilityQuorum  bool                `json:"compatibility_quorum"`
	AuxiliaryQuorum      bool                `json:"auxiliary_quorum"`
	RequiredStagesQuorum bool                `json:"required_stages_quorum"`
}

// RelayDelivery is the durable state for one event/relay pair.
type RelayDelivery struct {
	URL          string    `json:"url"`
	Required     bool      `json:"required"`
	Acknowledged bool      `json:"acknowledged"`
	Attempts     int       `json:"attempts"`
	LastAttempt  time.Time `json:"last_attempt,omitempty"`
	NextAttempt  time.Time `json:"next_attempt,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	DeadLetter   bool      `json:"dead_letter,omitempty"`
}

// OutboxEntry contains one signed Nostr event. Retrying the same signed event
// preserves its event ID, so relay recovery cannot create another logical mutation.
type OutboxEntry struct {
	ID             string           `json:"id"`
	BundleID       string           `json:"bundle_id,omitempty"`
	Stage          PublicationStage `json:"stage,omitempty"`
	Ordinal        int              `json:"ordinal,omitempty"`
	DependsOnStage PublicationStage `json:"depends_on_stage,omitempty"`
	EventDigest    string           `json:"event_digest,omitempty"`
	Event          gonostr.Event    `json:"event"`
	Quorum         int              `json:"quorum"`
	QuorumReached  bool             `json:"quorum_reached"`
	State          OutboxState      `json:"state"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	Deliveries     []RelayDelivery  `json:"deliveries"`
}

type outboxDisk struct {
	Version int             `json:"version"`
	Entries []*OutboxEntry  `json:"entries"`
	Bundles []*OutboxBundle `json:"bundles,omitempty"`
}

// OutboxStore is a versioned durable spool. The containing state directory is
// intentionally not outbox-specific so a later command journal can live beside it.
type OutboxStore struct {
	mu   sync.Mutex
	file durable.JSONFile[outboxDisk]
}

func OpenOutbox(path string) (*OutboxStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("outbox path is required")
	}
	s := &OutboxStore{file: durable.JSONFile[outboxDisk]{Path: path, New: func() outboxDisk {
		return outboxDisk{Version: outboxVersion, Entries: []*OutboxEntry{}, Bundles: []*OutboxBundle{}}
	}}}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if err := s.file.Store(disk); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *OutboxStore) loadLocked() (outboxDisk, error) {
	disk, err := s.file.Load()
	if err != nil {
		return outboxDisk{}, err
	}
	if disk.Version == 0 {
		disk.Version = outboxVersion
	}
	if disk.Version == 1 {
		// V1 entries had no ordering metadata. Preserve their relay attempts and
		// acknowledgements as independent singleton publications.
		for _, entry := range disk.Entries {
			if entry.EventDigest == "" {
				entry.EventDigest = signedEventDigest(entry.Event)
			}
		}
		disk.Version = outboxVersion
	}
	if disk.Version != outboxVersion {
		return outboxDisk{}, fmt.Errorf("unsupported outbox version %d", disk.Version)
	}
	if disk.Entries == nil {
		disk.Entries = []*OutboxEntry{}
	}
	if disk.Bundles == nil {
		disk.Bundles = []*OutboxBundle{}
	}
	for _, bundle := range disk.Bundles {
		if bundle.EnabledStage == "" {
			for _, slot := range bundle.Slots {
				if !slot.QuorumReached {
					bundle.EnabledStage = slot.Stage
					break
				}
			}
			if bundle.EnabledStage == "" && len(bundle.Slots) > 0 {
				bundle.EnabledStage = bundle.Slots[len(bundle.Slots)-1].Stage
			}
		}
	}
	return disk, nil
}

func (s *OutboxStore) lockFile() (func(), error) {
	dir := filepath.Dir(s.file.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create outbox lock directory: %w", err)
	}
	file, err := os.OpenFile(s.file.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open outbox lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock outbox: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

// List returns a snapshot ordered by creation time and event ID.
func (s *OutboxStore) List() ([]*OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := cloneEntries(disk.Entries)
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// ListBundles returns retained bundle receipts ordered by creation time and ID.
func (s *OutboxStore) ListBundles() ([]*OutboxBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := cloneBundles(disk.Bundles)
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].BundleID < out[j].BundleID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// BundleStatus returns the retained receipt without attempting delivery.
func (s *OutboxStore) BundleStatus(bundleID string) (*BundleReport, error) {
	bundle, err := s.bundle(strings.TrimSpace(bundleID))
	if err != nil {
		return nil, err
	}
	report := bundleReport(bundle)
	return &report, nil
}

// ReleaseBundle removes a completed receipt while preserving mirror retries.
func (s *OutboxStore) ReleaseBundle(bundleID string) error {
	return s.releaseBundle(strings.TrimSpace(bundleID))
}

// SpoolSignedBundle durably enqueues an immutable bundle without attempting
// relay delivery. Every relay is authoritative for this standalone spool path;
// background recovery is responsible for publication and retry.
func (s *OutboxStore) SpoolSignedBundle(ctx context.Context, input SignedPublicationBundle, relays []string) (*BundleReport, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("outbox store is nil")
	}
	relays = cleanRelayURLs(relays)
	if len(relays) == 0 {
		return nil, fmt.Errorf("at least one relay is required")
	}
	bundle, entries, err := prepareSignedBundle(input, time.Now().UTC(), relays, nil, len(relays))
	if err != nil {
		return nil, err
	}
	stored, err := s.enqueueBundle(bundle, entries)
	if err != nil {
		return nil, err
	}
	if !sameBundleManifest(stored, bundle) {
		return nil, fmt.Errorf("outbox bundle %s changed during enqueue", bundle.BundleID)
	}
	report := bundleReport(stored)
	return &report, nil
}

func (s *OutboxStore) DeadLetters() ([]*OutboxEntry, error) {
	entries, err := s.List()
	if err != nil {
		return nil, err
	}
	out := entries[:0]
	for _, entry := range entries {
		if entry.State == OutboxDeadLetter {
			out = append(out, entry)
		}
	}
	return out, nil
}

// Retry returns dead-lettered deliveries to pending state. With no IDs, all
// dead letters are retried. The running serve process will drain them.
func (s *OutboxStore) Retry(ids ...string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return 0, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			wanted[id] = struct{}{}
		}
	}
	count := 0
	now := time.Now().UTC()
	for _, entry := range disk.Entries {
		if len(wanted) > 0 {
			if _, ok := wanted[entry.ID]; !ok {
				continue
			}
		}
		changed := false
		for i := range entry.Deliveries {
			delivery := &entry.Deliveries[i]
			if delivery.Acknowledged || !delivery.DeadLetter {
				continue
			}
			delivery.Attempts = 0
			delivery.DeadLetter = false
			delivery.NextAttempt = now
			delivery.LastError = ""
			changed = true
		}
		if changed {
			entry.State = OutboxPending
			entry.UpdatedAt = now
			count++
		}
	}
	if count > 0 {
		if err := s.file.Store(disk); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func (s *OutboxStore) enqueue(entry *OutboxEntry) (*OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, existing := range disk.Entries {
		if existing.ID == entry.ID {
			if existing.EventDigest == "" {
				existing.EventDigest = signedEventDigest(existing.Event)
			}
			if entry.EventDigest == "" {
				entry.EventDigest = signedEventDigest(entry.Event)
			}
			if existing.EventDigest != entry.EventDigest {
				return nil, fmt.Errorf("outbox event ID %s reused with different signed event digest", entry.ID)
			}
			return cloneEntry(existing), nil
		}
	}
	disk.Entries = append(disk.Entries, cloneEntry(entry))
	if err := s.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneEntry(entry), nil
}

func (s *OutboxStore) put(entry *OutboxEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return err
	}
	for i, existing := range disk.Entries {
		if existing.ID == entry.ID {
			disk.Entries[i] = cloneEntry(entry)
			return s.file.Store(disk)
		}
	}
	return fmt.Errorf("outbox event %s not found", entry.ID)
}

func (s *OutboxStore) remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return err
	}
	for i, entry := range disk.Entries {
		if entry.ID == id {
			disk.Entries = append(disk.Entries[:i], disk.Entries[i+1:]...)
			return s.file.Store(disk)
		}
	}
	return nil
}

func (s *OutboxStore) enqueueBundle(bundle *OutboxBundle, entries []*OutboxEntry) (*OutboxBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, existingBundle := range disk.Bundles {
		if existingBundle.BundleID != bundle.BundleID {
			continue
		}
		if !sameBundleManifest(existingBundle, bundle) {
			return nil, fmt.Errorf("outbox bundle %s conflicts with its durable slot manifest", bundle.BundleID)
		}
		return cloneBundles([]*OutboxBundle{existingBundle})[0], nil
	}
	for _, incoming := range entries {
		for _, existing := range disk.Entries {
			if existing.ID != incoming.ID {
				continue
			}
			if durableEntryDigest(existing) != incoming.EventDigest {
				return nil, fmt.Errorf("outbox event ID %s reused with different signed event digest", incoming.ID)
			}
			return nil, fmt.Errorf("outbox event ID %s already belongs to another durable publication", incoming.ID)
		}
		for _, existingBundle := range disk.Bundles {
			for _, slot := range existingBundle.Slots {
				if slot.EventID != incoming.ID {
					continue
				}
				if slot.EventDigest != incoming.EventDigest {
					return nil, fmt.Errorf("outbox event ID %s reused with different signed event digest", incoming.ID)
				}
				return nil, fmt.Errorf("outbox event ID %s already belongs to bundle %s", incoming.ID, existingBundle.BundleID)
			}
		}
	}
	disk.Bundles = append(disk.Bundles, cloneBundles([]*OutboxBundle{bundle})[0])
	for _, entry := range entries {
		disk.Entries = append(disk.Entries, cloneEntry(entry))
	}
	if err := s.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneBundles([]*OutboxBundle{bundle})[0], nil
}

func (s *OutboxStore) enableNextStage(bundleID string) (*OutboxBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, bundle := range disk.Bundles {
		if bundle.BundleID != bundleID {
			continue
		}
		for _, slot := range bundle.Slots {
			if slot.Stage == bundle.EnabledStage && !slot.QuorumReached {
				return cloneBundles([]*OutboxBundle{bundle})[0], nil
			}
		}
		for _, slot := range bundle.Slots {
			if !slot.QuorumReached {
				bundle.EnabledStage = slot.Stage
				bundle.UpdatedAt = time.Now().UTC()
				if err := s.file.Store(disk); err != nil {
					return nil, err
				}
				return cloneBundles([]*OutboxBundle{bundle})[0], nil
			}
		}
		return cloneBundles([]*OutboxBundle{bundle})[0], nil
	}
	return nil, fmt.Errorf("outbox bundle %s not found", bundleID)
}

func (s *OutboxStore) bundle(bundleID string) (*OutboxBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, bundle := range disk.Bundles {
		if bundle.BundleID == bundleID {
			return cloneBundles([]*OutboxBundle{bundle})[0], nil
		}
	}
	return nil, fmt.Errorf("outbox bundle %s not found", bundleID)
}

// saveDelivered atomically records the queue entry and its retained bundle
// receipt. This is the durable boundary used to reconcile an outbox that is
// ahead of the command journal after a crash.
func (s *OutboxStore) saveDelivered(entry *OutboxEntry, fullyDelivered bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return err
	}
	found := false
	for i, existing := range disk.Entries {
		if existing.ID != entry.ID {
			continue
		}
		found = true
		if fullyDelivered {
			disk.Entries = append(disk.Entries[:i], disk.Entries[i+1:]...)
		} else {
			disk.Entries[i] = cloneEntry(entry)
		}
		break
	}
	if !found && !fullyDelivered {
		return fmt.Errorf("outbox event %s not found", entry.ID)
	}
	if entry.BundleID != "" {
		bundleFound, slotFound := false, false
		for _, bundle := range disk.Bundles {
			if bundle.BundleID != entry.BundleID {
				continue
			}
			bundleFound = true
			for i := range bundle.Slots {
				slot := &bundle.Slots[i]
				if slot.Stage == entry.Stage && slot.Ordinal == entry.Ordinal {
					if slot.EventID != entry.ID || slot.EventDigest != entry.EventDigest {
						return fmt.Errorf("outbox bundle %s slot changed during delivery", entry.BundleID)
					}
					slot.QuorumReached = entry.QuorumReached
					slot.FullyDelivered = fullyDelivered
					bundle.UpdatedAt = entry.UpdatedAt
					slotFound = true
					break
				}
			}
			break
		}
		if !bundleFound || !slotFound {
			return fmt.Errorf("outbox bundle %s receipt slot not found", entry.BundleID)
		}
	}
	return s.file.Store(disk)
}

func (s *OutboxStore) releaseBundle(bundleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := s.loadLocked()
	if err != nil {
		return err
	}
	index := -1
	for i, bundle := range disk.Bundles {
		if bundle.BundleID != bundleID {
			continue
		}
		if !bundleReport(bundle).RequiredStagesQuorum {
			return fmt.Errorf("outbox bundle %s has not reached required quorum", bundleID)
		}
		index = i
		break
	}
	if index < 0 {
		return nil
	}
	disk.Bundles = append(disk.Bundles[:index], disk.Bundles[index+1:]...)
	// Any entries retained solely for mirror recovery become independent after
	// the journal has completed and releases the durable quorum receipt.
	for _, entry := range disk.Entries {
		if entry.BundleID == bundleID {
			entry.BundleID, entry.Stage, entry.DependsOnStage, entry.Ordinal = "", "", "", 0
		}
	}
	return s.file.Store(disk)
}

func durableEntryDigest(entry *OutboxEntry) string {
	if entry.EventDigest != "" {
		return entry.EventDigest
	}
	return signedEventDigest(entry.Event)
}

func sameBundleManifest(left, right *OutboxBundle) bool {
	if left == nil || right == nil || left.BundleID != right.BundleID || len(left.Slots) != len(right.Slots) {
		return false
	}
	for i := range left.Slots {
		a, b := left.Slots[i], right.Slots[i]
		if a.Stage != b.Stage || a.Ordinal != b.Ordinal || a.DependsOnStage != b.DependsOnStage || a.EventID != b.EventID || a.EventDigest != b.EventDigest {
			return false
		}
	}
	return true
}

func cloneBundles(bundles []*OutboxBundle) []*OutboxBundle {
	out := make([]*OutboxBundle, 0, len(bundles))
	for _, bundle := range bundles {
		if bundle == nil {
			continue
		}
		copy := *bundle
		copy.Slots = append([]BundleSlotReceipt(nil), bundle.Slots...)
		out = append(out, &copy)
	}
	return out
}

func cloneEntries(entries []*OutboxEntry) []*OutboxEntry {
	out := make([]*OutboxEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, cloneEntry(entry))
	}
	return out
}

func cloneEntry(entry *OutboxEntry) *OutboxEntry {
	if entry == nil {
		return nil
	}
	copy := *entry
	copy.Event.Tags = append(gonostr.Tags(nil), entry.Event.Tags...)
	for i := range copy.Event.Tags {
		copy.Event.Tags[i] = append(gonostr.Tag(nil), copy.Event.Tags[i]...)
	}
	copy.Deliveries = append([]RelayDelivery(nil), entry.Deliveries...)
	return &copy
}

func signedEventDigest(event gonostr.Event) string {
	raw, _ := json.Marshal(event)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RelayResult reports the latest durable state for one relay target.
type RelayResult struct {
	URL          string        `json:"url"`
	Required     bool          `json:"required"`
	Attempted    bool          `json:"attempted"`
	Acknowledged bool          `json:"acknowledged"`
	Attempts     int           `json:"attempts"`
	Duration     time.Duration `json:"duration,omitempty"`
	Error        string        `json:"error,omitempty"`
	CircuitOpen  bool          `json:"circuit_open,omitempty"`
	DeadLetter   bool          `json:"dead_letter,omitempty"`
}

// PublicationReport is one event's durable publication evidence.
//
// Published and QuorumReached are two different questions and both are
// answered, because collapsing them is how a pool lies in either direction.
//
// Published means at least one relay acknowledged the event: the write exists
// in the network, some other peer can now read it, and republishing it would be
// a duplicate rather than a new mutation. That is the criterion for "the write
// happened".
//
// QuorumReached means the configured durability target was met. It is a
// stricter, operator-chosen property about how many independent relays hold the
// event. A report with Published true and QuorumReached false is the honest
// description of a partially available pool: the write is real, and the
// workspace has seen it acknowledged by fewer relays than it wants.
//
// Neither one is an authority claim. A relay acknowledgement says a relay
// stored bytes; it says nothing about what those bytes mean, and no count of
// acknowledgements can make an unauthorized event authorized.
type PublicationReport struct {
	EventID       string `json:"event_id"`
	Quorum        int    `json:"quorum"`
	RequiredAcks  int    `json:"required_acks"`
	QuorumReached bool   `json:"quorum_reached"`
	// Published is at-least-one-relay-acknowledged.
	Published bool `json:"published"`
	// AcknowledgedRelays and PendingRelays are the coverage evidence: which
	// relays are known to hold this event and which are not. A workspace that has
	// only seen one acknowledgement says so here rather than implying pool-wide
	// reach.
	AcknowledgedRelays []string      `json:"acknowledged_relays"`
	PendingRelays      []string      `json:"pending_relays"`
	Queued             bool          `json:"queued"`
	DeadLetter         bool          `json:"dead_letter"`
	Results            []RelayResult `json:"results"`
}

// Reach summarizes how far one publication got, for an operator line.
func (r PublicationReport) Reach() string {
	return fmt.Sprintf("%d/%d relays acknowledged (quorum %d)",
		len(r.AcknowledgedRelays), len(r.AcknowledgedRelays)+len(r.PendingRelays), r.Quorum)
}

type QuorumError struct {
	Reports []PublicationReport
}

func (e *QuorumError) Error() string {
	if e == nil || len(e.Reports) == 0 {
		return "relay acknowledgement quorum not met"
	}
	r := e.Reports[0]
	// The message states reach as well as quorum: "quorum not met" alone cannot
	// tell an operator whether the write landed nowhere or landed on two of three
	// relays, and those call for different actions.
	landed := "no relay has acknowledged it"
	if r.Published {
		landed = fmt.Sprintf("acknowledged by %s", strings.Join(r.AcknowledgedRelays, ", "))
	}
	return fmt.Sprintf("relay acknowledgement quorum not met for event %s: %d/%d required relays acknowledged; %s",
		r.EventID, r.RequiredAcks, r.Quorum, landed)
}

// Published reports whether every event in the failed quorum still reached at
// least one relay. It is what distinguishes a durability shortfall from a lost
// write.
func (e *QuorumError) Published() bool {
	if e == nil || len(e.Reports) == 0 {
		return false
	}
	for _, report := range e.Reports {
		if !report.Published {
			return false
		}
	}
	return true
}

type RelayTransport interface {
	Publish(ctx context.Context, relayURL string, event gonostr.Event) error
}

type poolRelayTransport struct{ pool *gonostr.Pool }

func (t poolRelayTransport) Publish(ctx context.Context, relayURL string, event gonostr.Event) error {
	relay, err := t.pool.EnsureRelay(relayURL)
	if err != nil {
		return err
	}
	return relay.Publish(ctx, event)
}

type ReliablePublisherOptions struct {
	RequiredRelays      []string
	MirrorRelays        []string
	AckQuorum           int
	OutboxPath          string
	PublishTimeout      time.Duration
	BaseBackoff         time.Duration
	MaxBackoff          time.Duration
	MaxAttempts         int
	CircuitFailureLimit int
	CircuitCooldown     time.Duration
	DrainInterval       time.Duration
	// Health is the shared per-relay state machine. When nil one is constructed
	// from the circuit options above, persisted through HealthStore when set.
	Health      *PoolHealth
	HealthStore *RelayHealthStore

	Signer Signer

	transport RelayTransport
	now       func() time.Time
	jitter    func() float64
}

type ReliablePublisher struct {
	opts       ReliablePublisherOptions
	store      *OutboxStore
	transport  RelayTransport
	pool       *gonostr.Pool
	deliveryMu sync.Mutex
	health     *PoolHealth

	retryTotal      atomic.Uint64
	deadLetterTotal atomic.Uint64
	publishedTotal  atomic.Uint64
	publishedMu     sync.RWMutex
	lastPublished   EventMarker
}

// EventMarker identifies the most recent event that reached authoritative
// publication quorum without exposing event content or signer material.
type EventMarker struct {
	ID string    `json:"id,omitempty"`
	At time.Time `json:"at,omitempty"`
}

// PublisherSnapshot is a redaction-safe view of durable publication health.
type PublisherSnapshot struct {
	QueueDepth      int                    `json:"queue_depth"`
	DeadLetters     int                    `json:"dead_letters"`
	RetryTotal      uint64                 `json:"retry_total"`
	DeadLetterTotal uint64                 `json:"dead_letter_total"`
	PublishedTotal  uint64                 `json:"published_total"`
	LastPublished   EventMarker            `json:"last_published,omitempty"`
	Circuits        []RelayCircuitSnapshot `json:"circuits"`
}

// RelayCircuitSnapshot omits relay errors and reports only breaker state.
//
// State and Reason are the answer; Open is retained because it is a shipped
// field that observability consumers filter on, and it is now derived from the
// state rather than being the state. A consumer reading only Open still learns
// whether attempts are being withheld; a consumer reading State learns the
// difference between a relay nobody has tried, one that is answering
// incompletely, and one whose breaker is open.
type RelayCircuitSnapshot struct {
	URL       string      `json:"url"`
	Required  bool        `json:"required"`
	State     RelayState  `json:"state"`
	Reason    RelayReason `json:"reason"`
	Open      bool        `json:"open"`
	OpenUntil time.Time   `json:"open_until,omitempty"`
	// FailureWeight is the decayed failure evidence behind the state.
	FailureWeight float64 `json:"failure_weight,omitempty"`
}

func NewReliablePublisher(opts ReliablePublisherOptions) (*ReliablePublisher, error) {
	opts.RequiredRelays = cleanRelayURLs(opts.RequiredRelays)
	opts.MirrorRelays = removeRelayURLs(cleanRelayURLs(opts.MirrorRelays), opts.RequiredRelays)
	if len(opts.RequiredRelays) == 0 {
		return nil, fmt.Errorf("at least one required relay is required")
	}
	if opts.AckQuorum <= 0 {
		opts.AckQuorum = len(opts.RequiredRelays)
	}
	if opts.AckQuorum > len(opts.RequiredRelays) {
		return nil, fmt.Errorf("relay acknowledgement quorum %d exceeds %d required relays", opts.AckQuorum, len(opts.RequiredRelays))
	}
	if opts.PublishTimeout <= 0 {
		opts.PublishTimeout = 10 * time.Second
	}
	if opts.BaseBackoff <= 0 {
		opts.BaseBackoff = time.Second
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = time.Minute
	}
	if opts.MaxBackoff < opts.BaseBackoff {
		return nil, fmt.Errorf("max backoff must be at least base backoff")
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 10
	}
	if opts.CircuitFailureLimit <= 0 {
		opts.CircuitFailureLimit = 3
	}
	if opts.CircuitCooldown <= 0 {
		opts.CircuitCooldown = 30 * time.Second
	}
	if opts.DrainInterval <= 0 {
		opts.DrainInterval = time.Second
	}
	if opts.now == nil {
		opts.now = func() time.Time { return time.Now().UTC() }
	}
	if opts.jitter == nil {
		opts.jitter = func() float64 { return 0.5 + rand.Float64() }
	}
	store, err := OpenOutbox(opts.OutboxPath)
	if err != nil {
		return nil, err
	}
	// The publisher and the read path share one opinion about each relay. Two
	// independently maintained ones would let a publish keep hammering a host a
	// scan had already given up on, and would report two different answers to the
	// same question about the same relay.
	health := opts.Health
	if health == nil {
		healthStore := opts.HealthStore
		if healthStore == nil {
			// The breaker document lives beside the outbox, in the state directory
			// the publisher already owns. Defaulting it here rather than at every
			// call site is what makes "breakers survive restart" true of the
			// shipped path instead of only of a configured one.
			healthStore, err = OpenRelayHealthStore(RelayHealthPathFor(opts.OutboxPath))
			if err != nil {
				return nil, err
			}
		}
		health, err = NewPoolHealth(HealthOptions{
			FailureLimit: float64(opts.CircuitFailureLimit), BaseCooldown: opts.CircuitCooldown,
			Store: healthStore, Now: opts.now,
		})
		if err != nil {
			return nil, err
		}
	}
	health.Track(opts.RequiredRelays...)
	health.Track(opts.MirrorRelays...)
	p := &ReliablePublisher{opts: opts, store: store, health: health}
	if opts.transport != nil {
		p.transport = opts.transport
	} else {
		p.pool = gonostr.NewPool()
		if opts.Signer != nil {
			p.pool.AuthRequiredHandler = AuthHandlerFromSigner(opts.Signer)
		}
		p.transport = poolRelayTransport{pool: p.pool}
	}
	return p, nil
}

func (p *ReliablePublisher) Close() {
	if p != nil && p.pool != nil {
		p.pool.Close("reliable publisher closed")
	}
}

// Snapshot reports durable queue, retry, dead-letter, publication, and circuit
// state for readiness and metrics. It is safe to call while the worker drains.
func (p *ReliablePublisher) Snapshot() (PublisherSnapshot, error) {
	if p == nil || p.store == nil {
		return PublisherSnapshot{}, fmt.Errorf("reliable publisher is not initialized")
	}
	entries, err := p.store.List()
	if err != nil {
		return PublisherSnapshot{}, err
	}
	snapshot := PublisherSnapshot{
		QueueDepth: len(entries), RetryTotal: p.retryTotal.Load(),
		DeadLetterTotal: p.deadLetterTotal.Load(), PublishedTotal: p.publishedTotal.Load(),
	}
	for _, entry := range entries {
		if entry.State == OutboxDeadLetter {
			snapshot.DeadLetters++
		}
	}
	p.publishedMu.RLock()
	snapshot.LastPublished = p.lastPublished
	p.publishedMu.RUnlock()
	required := make(map[string]struct{}, len(p.opts.RequiredRelays))
	for _, url := range p.opts.RequiredRelays {
		required[url] = struct{}{}
	}
	// Every relay in the pool is reported, including the ones nothing has
	// attempted. A snapshot that listed only relays with recorded trouble would
	// read as "no problems" when it means "no evidence".
	for _, status := range p.health.Snapshot() {
		_, isRequired := required[status.Relay]
		snapshot.Circuits = append(snapshot.Circuits, RelayCircuitSnapshot{
			URL: status.Relay, Required: isRequired, State: status.State, Reason: status.Reason,
			Open: status.State == RelayFailed, OpenUntil: status.RetryAfter, FailureWeight: status.FailureWeight,
		})
	}
	sort.Slice(snapshot.Circuits, func(i, j int) bool { return snapshot.Circuits[i].URL < snapshot.Circuits[j].URL })
	return snapshot, nil
}

// Publish satisfies EventPublisher. Quorum failures are returned while signed
// events remain durably queued for background recovery.
func (p *ReliablePublisher) Publish(ctx context.Context, _ []string, signer Signer, events []*gonostr.Event) ([]RelayPublishResult, error) {
	reports, err := p.PublishWithReport(ctx, signer, events)
	if err != nil {
		return nil, err
	}
	results := make([]RelayPublishResult, 0, len(reports))
	quorumReached := false
	for _, report := range reports {
		for _, ack := range report.AcknowledgedRelays {
			results = append(results, RelayPublishResult{Relay: ack, OK: true})
		}
		for _, pending := range report.PendingRelays {
			results = append(results, RelayPublishResult{Relay: pending})
		}
		if report.QuorumReached || report.Published {
			quorumReached = true
		}
	}
	if !quorumReached && len(reports) > 0 {
		return results, &QuorumError{Reports: reports}
	}
	return results, nil
}

func (p *ReliablePublisher) PublishWithReport(ctx context.Context, signer Signer, events []*gonostr.Event) ([]PublicationReport, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if signer == nil {
		return nil, fmt.Errorf("signer is nil")
	}
	for _, event := range events {
		if event == nil {
			continue
		}
		if err := signer.SignEvent(ctx, event); err != nil {
			return nil, fmt.Errorf("sign event kind %d: %w", event.Kind, err)
		}
	}
	return p.publishSigned(ctx, events)
}

func (p *ReliablePublisher) PublishSigned(ctx context.Context, events ...*gonostr.Event) ([]PublicationReport, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	return p.publishSigned(ctx, events)
}

// EnqueueSignedBundle durably writes every immutable slot in one file
// replacement, then advances only the next eligible publication(s).
func (p *ReliablePublisher) EnqueueSignedBundle(ctx context.Context, input SignedPublicationBundle) (*BundleReport, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	p.deliveryMu.Lock()
	defer p.deliveryMu.Unlock()
	now := p.opts.now()
	bundle, entries, err := p.prepareBundle(input, now)
	if err != nil {
		return nil, err
	}
	stored, err := p.store.enqueueBundle(bundle, entries)
	if err != nil {
		return nil, err
	}
	if !sameBundleManifest(stored, bundle) {
		return nil, fmt.Errorf("outbox bundle %s changed during enqueue", bundle.BundleID)
	}
	return p.advanceBundleLocked(ctx, bundle.BundleID)
}

// AdvanceBundle resumes the fixed publication sequence from its durable quorum
// receipt. Already acknowledged relays and completed slots are not retried.
func (p *ReliablePublisher) AdvanceBundle(ctx context.Context, bundleID string) (*BundleReport, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	p.deliveryMu.Lock()
	defer p.deliveryMu.Unlock()
	bundleID = strings.TrimSpace(bundleID)
	if _, err := p.store.enableNextStage(bundleID); err != nil {
		return nil, err
	}
	return p.advanceBundleLocked(ctx, bundleID)
}

func (p *ReliablePublisher) BundleStatus(bundleID string) (*BundleReport, error) {
	bundle, err := p.store.bundle(strings.TrimSpace(bundleID))
	if err != nil {
		return nil, err
	}
	report := bundleReport(bundle)
	return &report, nil
}

// ReleaseBundle discards the retained quorum receipt after the command journal
// is complete. Mirror-only queue work is preserved as independent delivery.
func (p *ReliablePublisher) ReleaseBundle(bundleID string) error {
	p.deliveryMu.Lock()
	defer p.deliveryMu.Unlock()
	return p.store.releaseBundle(strings.TrimSpace(bundleID))
}

func (p *ReliablePublisher) prepareBundle(input SignedPublicationBundle, now time.Time) (*OutboxBundle, []*OutboxEntry, error) {
	return prepareSignedBundle(input, now, p.opts.RequiredRelays, p.opts.MirrorRelays, p.opts.AckQuorum)
}

func prepareSignedBundle(input SignedPublicationBundle, now time.Time, requiredRelays, mirrorRelays []string, quorum int) (*OutboxBundle, []*OutboxEntry, error) {
	input.BundleID = strings.TrimSpace(input.BundleID)
	if input.BundleID == "" {
		return nil, nil, fmt.Errorf("publication bundle ID is required")
	}
	events := append([]SignedPublication(nil), input.Events...)
	if err := validateAndSortPublications(events); err != nil {
		return nil, nil, err
	}
	bundle := &OutboxBundle{BundleID: input.BundleID, CreatedAt: now, UpdatedAt: now}
	if len(events) > 0 {
		bundle.EnabledStage = events[0].Stage
	}
	entries := make([]*OutboxEntry, 0, len(events))
	for _, publication := range events {
		event := publication.Event
		if event.ID == gonostr.ZeroID {
			event.ID = event.GetID()
		}
		id := event.ID.Hex()
		digest := signedEventDigest(event)
		entry := &OutboxEntry{
			ID: id, BundleID: input.BundleID, Stage: publication.Stage, Ordinal: publication.Ordinal,
			DependsOnStage: publication.DependsOnStage, EventDigest: digest, Event: event,
			Quorum: quorum, State: OutboxPending, CreatedAt: now, UpdatedAt: now,
		}
		for _, url := range requiredRelays {
			entry.Deliveries = append(entry.Deliveries, RelayDelivery{URL: url, Required: true, NextAttempt: now})
		}
		for _, url := range mirrorRelays {
			entry.Deliveries = append(entry.Deliveries, RelayDelivery{URL: url, NextAttempt: now})
		}
		bundle.Slots = append(bundle.Slots, BundleSlotReceipt{
			Stage: publication.Stage, Ordinal: publication.Ordinal, DependsOnStage: publication.DependsOnStage,
			EventID: id, EventDigest: digest,
		})
		entries = append(entries, entry)
	}
	return bundle, entries, nil
}

func validateAndSortPublications(events []SignedPublication) error {
	stageRank := func(stage PublicationStage) int {
		switch stage {
		case PublicationStageOperation:
			return 0
		case PublicationStageCheckpoint, PublicationStageEntity:
			return 1
		case PublicationStageCompatibility:
			return 2
		case PublicationStageAuxiliary:
			return 3
		default:
			return -1
		}
	}
	sort.Slice(events, func(i, j int) bool {
		ri, rj := stageRank(events[i].Stage), stageRank(events[j].Stage)
		if ri != rj {
			return ri < rj
		}
		return events[i].Ordinal < events[j].Ordinal
	})
	counts := map[PublicationStage]int{}
	seenIDs := map[string]struct{}{}
	for _, publication := range events {
		if stageRank(publication.Stage) < 0 || publication.Ordinal < 0 {
			return fmt.Errorf("invalid publication bundle stage %q ordinal %d", publication.Stage, publication.Ordinal)
		}
		if publication.Ordinal != counts[publication.Stage] {
			return fmt.Errorf("publication stage %s ordinals must be contiguous from zero", publication.Stage)
		}
		counts[publication.Stage]++
		wantDependency := PublicationStage("")
		switch publication.Stage {
		case PublicationStageCheckpoint:
			wantDependency = PublicationStageOperation
		case PublicationStageEntity:
			if counts[PublicationStageOperation] > 0 {
				wantDependency = PublicationStageOperation
			}
		case PublicationStageCompatibility:
			wantDependency = PublicationStageCheckpoint
		case PublicationStageAuxiliary:
			switch {
			case counts[PublicationStageCompatibility] > 0:
				wantDependency = PublicationStageCompatibility
			case counts[PublicationStageEntity] > 0:
				wantDependency = PublicationStageEntity
			}
		}
		if publication.DependsOnStage != wantDependency {
			return fmt.Errorf("publication stage %s must depend on %s", publication.Stage, wantDependency)
		}
		id := publication.Event.ID
		if id == gonostr.ZeroID {
			id = publication.Event.GetID()
		}
		if _, exists := seenIDs[id.Hex()]; exists {
			return fmt.Errorf("publication bundle reuses event ID %s", id.Hex())
		}
		seenIDs[id.Hex()] = struct{}{}
	}
	if counts[PublicationStageOperation] > 0 {
		hasTaskProjection := counts[PublicationStageCheckpoint] == 1 && counts[PublicationStageCompatibility] == 1 && counts[PublicationStageEntity] == 0
		hasEntityProjection := counts[PublicationStageEntity] == 1 && counts[PublicationStageCheckpoint] == 0 && counts[PublicationStageCompatibility] == 0
		hasNoProjection := counts[PublicationStageCheckpoint] == 0 && counts[PublicationStageEntity] == 0 && counts[PublicationStageCompatibility] == 0 && counts[PublicationStageAuxiliary] == 0
		if !hasTaskProjection && !hasEntityProjection && !hasNoProjection {
			return fmt.Errorf("publication bundle requires operations alone, one checkpoint/compatibility pair, or one entity")
		}
	} else {
		hasStandaloneEntity := counts[PublicationStageEntity] == 1 && counts[PublicationStageCheckpoint] == 0 && counts[PublicationStageCompatibility] == 0
		hasAuxiliaryOnly := counts[PublicationStageEntity] == 0 && counts[PublicationStageCheckpoint] == 0 && counts[PublicationStageCompatibility] == 0 && counts[PublicationStageAuxiliary] > 0
		if !hasStandaloneEntity && !hasAuxiliaryOnly {
			return fmt.Errorf("publication bundle must be a standalone entity or auxiliary-only sequence when it has no operations")
		}
	}
	return nil
}

func (p *ReliablePublisher) advanceBundleLocked(ctx context.Context, bundleID string) (*BundleReport, error) {
	if bundleID == "" {
		return nil, fmt.Errorf("publication bundle ID is required")
	}
	for {
		bundle, err := p.store.bundle(bundleID)
		if err != nil {
			return nil, err
		}
		var next *BundleSlotReceipt
		for i := range bundle.Slots {
			if bundle.Slots[i].Stage == bundle.EnabledStage && !bundle.Slots[i].QuorumReached {
				next = &bundle.Slots[i]
				break
			}
		}
		if next == nil {
			report := bundleReport(bundle)
			return &report, nil
		}
		entries, err := p.store.List()
		if err != nil {
			return nil, err
		}
		var entry *OutboxEntry
		for _, candidate := range entries {
			if candidate.BundleID == bundleID && candidate.Stage == next.Stage && candidate.Ordinal == next.Ordinal {
				entry = candidate
				break
			}
		}
		if entry == nil {
			return nil, fmt.Errorf("outbox bundle %s is missing pending slot %s/%d", bundleID, next.Stage, next.Ordinal)
		}
		if _, err := p.deliverEntry(ctx, entry); err != nil {
			return nil, err
		}
		status, err := p.store.bundle(bundleID)
		if err != nil {
			return nil, err
		}
		index := slotIndex(status, next.Stage, next.Ordinal)
		if index < 0 {
			return nil, fmt.Errorf("outbox bundle %s lost receipt slot %s/%d", bundleID, next.Stage, next.Ordinal)
		}
		if !status.Slots[index].QuorumReached {
			report := bundleReport(status)
			return &report, nil
		}
	}
}

func slotIndex(bundle *OutboxBundle, stage PublicationStage, ordinal int) int {
	for i := range bundle.Slots {
		if bundle.Slots[i].Stage == stage && bundle.Slots[i].Ordinal == ordinal {
			return i
		}
	}
	return -1
}

func bundleReport(bundle *OutboxBundle) BundleReport {
	report := BundleReport{BundleID: bundle.BundleID, EnabledStage: bundle.EnabledStage, Slots: append([]BundleSlotReceipt(nil), bundle.Slots...), AuxiliaryQuorum: true}
	report.OperationsQuorum, report.CheckpointQuorum, report.EntityQuorum, report.CompatibilityQuorum = true, true, true, true
	for _, slot := range bundle.Slots {
		switch slot.Stage {
		case PublicationStageOperation:
			report.OperationsQuorum = report.OperationsQuorum && slot.QuorumReached
		case PublicationStageCheckpoint:
			report.CheckpointQuorum = report.CheckpointQuorum && slot.QuorumReached
		case PublicationStageEntity:
			report.EntityQuorum = report.EntityQuorum && slot.QuorumReached
		case PublicationStageCompatibility:
			report.CompatibilityQuorum = report.CompatibilityQuorum && slot.QuorumReached
		case PublicationStageAuxiliary:
			report.AuxiliaryQuorum = report.AuxiliaryQuorum && slot.QuorumReached
		}
	}
	report.RequiredStagesQuorum = true
	for _, slot := range bundle.Slots {
		report.RequiredStagesQuorum = report.RequiredStagesQuorum && slot.QuorumReached
	}
	return report
}

func (p *ReliablePublisher) publishSigned(ctx context.Context, events []*gonostr.Event) ([]PublicationReport, error) {
	p.deliveryMu.Lock()
	defer p.deliveryMu.Unlock()
	reports := make([]PublicationReport, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		if event.ID == gonostr.ZeroID {
			event.ID = event.GetID()
		}
		now := p.opts.now()
		entry := &OutboxEntry{ID: event.ID.Hex(), EventDigest: signedEventDigest(*event), Event: *event, Quorum: p.opts.AckQuorum, State: OutboxPending, CreatedAt: now, UpdatedAt: now}
		for _, url := range p.opts.RequiredRelays {
			entry.Deliveries = append(entry.Deliveries, RelayDelivery{URL: url, Required: true, NextAttempt: now})
		}
		for _, url := range p.opts.MirrorRelays {
			entry.Deliveries = append(entry.Deliveries, RelayDelivery{URL: url, NextAttempt: now})
		}
		stored, err := p.store.enqueue(entry)
		if err != nil {
			return reports, err
		}
		report, err := p.deliverEntry(ctx, stored)
		if err != nil {
			return reports, err
		}
		reports = append(reports, report)
	}
	for _, report := range reports {
		if !report.QuorumReached {
			return reports, &QuorumError{Reports: reports}
		}
	}
	return reports, nil
}

// DrainOnce attempts due deliveries without crossing a bundle stage boundary.
func (p *ReliablePublisher) DrainOnce(ctx context.Context) ([]PublicationReport, error) {
	p.deliveryMu.Lock()
	defer p.deliveryMu.Unlock()
	entries, err := p.store.List()
	if err != nil {
		return nil, err
	}
	reports := make([]PublicationReport, 0, len(entries))
	// Legacy and released mirror entries have no ordering dependency.
	for _, entry := range entries {
		if entry.BundleID != "" {
			continue
		}
		report, err := p.deliverEntry(ctx, entry)
		if err != nil {
			return reports, err
		}
		reports = append(reports, report)
	}
	bundles, err := p.store.ListBundles()
	if err != nil {
		return reports, err
	}
	for _, bundle := range bundles {
		// Background recovery retries only the journal-enabled stage. Advancing
		// to a later stage is an explicit workflow action via AdvanceBundle.
		if _, err := p.advanceBundleLocked(ctx, bundle.BundleID); err != nil {
			return reports, err
		}
	}
	// Required quorum never waits on mirrors. Once a slot is at quorum, retry
	// any remaining mirror delivery independently of later-stage progression.
	entries, err = p.store.List()
	if err != nil {
		return reports, err
	}
	for _, entry := range entries {
		if entry.BundleID == "" || !entry.QuorumReached {
			continue
		}
		report, err := p.deliverEntry(ctx, entry)
		if err != nil {
			return reports, err
		}
		reports = append(reports, report)
	}
	return reports, nil
}

// Run drains immediately on startup and periodically until ctx is canceled.
func (p *ReliablePublisher) Run(ctx context.Context) error {
	if _, err := p.DrainOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	ticker := time.NewTicker(p.opts.DrainInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if _, err := p.DrainOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				return err
			}
		}
	}
}

func (p *ReliablePublisher) deliverEntry(ctx context.Context, entry *OutboxEntry) (PublicationReport, error) {
	now := p.opts.now()
	wasQuorumReached := entry.QuorumReached
	results := make([]RelayResult, 0, len(entry.Deliveries))
	for i := range entry.Deliveries {
		delivery := &entry.Deliveries[i]
		result := RelayResult{URL: delivery.URL, Required: delivery.Required, Acknowledged: delivery.Acknowledged, Attempts: delivery.Attempts, Error: delivery.LastError, DeadLetter: delivery.DeadLetter}
		if delivery.Acknowledged || delivery.DeadLetter || delivery.NextAttempt.After(now) {
			results = append(results, result)
			continue
		}
		if until, open := p.circuitOpen(delivery.URL, now); open {
			result.CircuitOpen = true
			result.Error = fmt.Sprintf("relay circuit open until %s", until.UTC().Format(time.RFC3339Nano))
			results = append(results, result)
			continue
		}
		result.Attempted = true
		if delivery.Attempts > 0 {
			p.retryTotal.Add(1)
		}
		started := time.Now()
		err := p.publishWithTimeout(ctx, delivery.URL, entry.Event)
		result.Duration = time.Since(started)
		delivery.Attempts++
		delivery.LastAttempt = now
		result.Attempts = delivery.Attempts
		if err == nil {
			delivery.Acknowledged = true
			delivery.LastError = ""
			delivery.NextAttempt = time.Time{}
			p.recordCircuitSuccess(delivery.URL)
			result.Acknowledged = true
			result.Error = ""
		} else {
			delivery.LastError = err.Error()
			result.Error = delivery.LastError
			if delivery.Attempts >= p.opts.MaxAttempts {
				if !delivery.DeadLetter {
					p.deadLetterTotal.Add(1)
				}
				delivery.DeadLetter = true
				result.DeadLetter = true
			} else {
				delivery.NextAttempt = now.Add(p.backoff(delivery.Attempts))
			}
			p.recordCircuitFailure(delivery.URL, now, err)
		}
		entry.UpdatedAt = now
		if err := p.store.put(entry); err != nil {
			return PublicationReport{}, err
		}
		results = append(results, result)
		// Ordered bundles cross their next stage boundary as soon as required
		// quorum is durable. Remaining authoritative and mirror deliveries are
		// retried independently and never gate later stages.
		if entry.BundleID != "" && requiredAcks(entry) >= entry.Quorum {
			break
		}
	}
	entry.QuorumReached = requiredAcks(entry) >= entry.Quorum
	if entry.QuorumReached && !wasQuorumReached {
		p.publishedTotal.Add(1)
		p.publishedMu.Lock()
		p.lastPublished = EventMarker{ID: entry.ID, At: now}
		p.publishedMu.Unlock()
	}
	entry.State = stateFor(entry)
	entry.UpdatedAt = now
	allAcked := true
	for _, delivery := range entry.Deliveries {
		allAcked = allAcked && delivery.Acknowledged
	}
	report := reportFor(entry, results)
	if allAcked {
		if err := p.store.saveDelivered(entry, true); err != nil {
			return PublicationReport{}, err
		}
		report.Queued = false
		return report, nil
	}
	if err := p.store.saveDelivered(entry, false); err != nil {
		return PublicationReport{}, err
	}
	return report, nil
}

func stateFor(entry *OutboxEntry) OutboxState {
	for _, delivery := range entry.Deliveries {
		if !delivery.Acknowledged && delivery.DeadLetter {
			return OutboxDeadLetter
		}
	}
	return OutboxPending
}

func (p *ReliablePublisher) publishWithTimeout(ctx context.Context, relayURL string, event gonostr.Event) error {
	attemptCtx, cancel := context.WithTimeout(ctx, p.opts.PublishTimeout)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- p.transport.Publish(attemptCtx, relayURL, event) }()
	select {
	case err := <-result:
		return err
	case <-attemptCtx.Done():
		return attemptCtx.Err()
	}
}

func reportFor(entry *OutboxEntry, attempted []RelayResult) PublicationReport {
	byURL := make(map[string]RelayResult, len(attempted))
	for _, result := range attempted {
		byURL[result.URL] = result
	}
	results := make([]RelayResult, 0, len(entry.Deliveries))
	acknowledged := make([]string, 0, len(entry.Deliveries))
	pending := make([]string, 0, len(entry.Deliveries))
	for _, delivery := range entry.Deliveries {
		result, ok := byURL[delivery.URL]
		if !ok {
			result = RelayResult{URL: delivery.URL, Required: delivery.Required}
		}
		result.Acknowledged = delivery.Acknowledged
		result.Attempts = delivery.Attempts
		result.DeadLetter = delivery.DeadLetter
		if result.Error == "" {
			result.Error = delivery.LastError
		}
		if delivery.Acknowledged {
			acknowledged = append(acknowledged, delivery.URL)
		} else {
			pending = append(pending, delivery.URL)
		}
		results = append(results, result)
	}
	sort.Strings(acknowledged)
	sort.Strings(pending)
	return PublicationReport{
		EventID: entry.ID, Quorum: entry.Quorum, RequiredAcks: requiredAcks(entry),
		QuorumReached: entry.QuorumReached, Published: len(acknowledged) != 0,
		AcknowledgedRelays: acknowledged, PendingRelays: pending,
		Queued: true, DeadLetter: entry.State == OutboxDeadLetter, Results: results,
	}
}

func requiredAcks(entry *OutboxEntry) int {
	count := 0
	for _, delivery := range entry.Deliveries {
		if delivery.Required && delivery.Acknowledged {
			count++
		}
	}
	return count
}

func (p *ReliablePublisher) backoff(attempt int) time.Duration {
	delay := p.opts.BaseBackoff
	for i := 1; i < attempt && delay < p.opts.MaxBackoff; i++ {
		if delay > p.opts.MaxBackoff/2 {
			delay = p.opts.MaxBackoff
			break
		}
		delay *= 2
	}
	if delay > p.opts.MaxBackoff {
		delay = p.opts.MaxBackoff
	}
	jitter := p.opts.jitter()
	if jitter < 0 {
		jitter = 0
	}
	return time.Duration(float64(delay) * jitter)
}

// Health exposes the per-relay state machine this publisher shares with the
// read path.
func (p *ReliablePublisher) Health() *PoolHealth {
	if p == nil {
		return nil
	}
	return p.health
}

func (p *ReliablePublisher) circuitOpen(url string, _ time.Time) (time.Time, bool) {
	admitted, status := p.health.Admit(url)
	return status.RetryAfter, !admitted
}

func (p *ReliablePublisher) recordCircuitSuccess(url string) {
	p.health.Observe(url, OutcomeProven, RelayReasonProven, "")
}

func (p *ReliablePublisher) recordCircuitFailure(url string, _ time.Time, cause error) {
	detail := ""
	if cause != nil {
		detail = cause.Error()
	}
	p.health.Observe(url, OutcomeFailed, publishFailureReason(cause), detail)
}

// nip01RejectionPrefixes are the machine-readable prefixes NIP-01 defines for
// the reason string in an OK: false frame. Matching them is what separates "the
// relay answered and said no" from "there was no relay".
var nip01RejectionPrefixes = []string{
	"blocked:", "invalid:", "pow:", "rate-limited:", "restricted:", "error:", "duplicate:", "auth-required:",
}

// publishFailureReason classifies a delivery failure into the shared reason
// vocabulary.
//
// It is a labelling decision and never an admission decision: every failure
// weighs the same against the breaker, so a misclassified transport error
// mislabels a report line and cannot make a relay more or less likely to be
// attempted. Prefixes are matched rather than substrings because a connection
// error can easily contain the word "invalid" while saying nothing about what a
// relay thought of an event.
func publishFailureReason(cause error) RelayReason {
	if cause == nil {
		return RelayReasonProven
	}
	if errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, context.Canceled) {
		return RelayReasonTimeout
	}
	message := strings.ToLower(cause.Error())
	for _, prefix := range nip01RejectionPrefixes {
		// The prefix may be embedded in a wrapping error, so it is looked for at
		// the start of any token rather than only at the start of the message.
		if strings.HasPrefix(message, prefix) || strings.Contains(message, " "+prefix) {
			return RelayReasonPublishRejected
		}
	}
	return RelayReasonConnectRefused
}

func cleanRelayURLs(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func removeRelayURLs(in, remove []string) []string {
	removed := make(map[string]struct{}, len(remove))
	for _, value := range remove {
		removed[value] = struct{}{}
	}
	out := in[:0]
	for _, value := range in {
		if _, ok := removed[value]; !ok {
			out = append(out, value)
		}
	}
	return out
}
