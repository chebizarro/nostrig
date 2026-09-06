package nostr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/chebizarro/nostrig/internal/durable"
)

const relayHealthVersion = 1

type relayHealthDisk struct {
	Version int           `json:"version"`
	Relays  []relayRecord `json:"relays"`
}

// RelayHealthStore persists per-relay breaker state.
//
// It exists because a circuit breaker that forgets on restart is not a circuit
// breaker: a crash-looping process would hand every tripped relay a clean slate
// on every start and hammer an outage exactly as hard as if nothing had ever
// been learned. It shares the outbox's durability discipline -- an advisory
// file lock around an atomically replaced JSON document -- so a publisher and a
// scanner in separate processes cannot interleave a half-written record.
type RelayHealthStore struct {
	mu   sync.Mutex
	file durable.JSONFile[relayHealthDisk]
}

// RelayHealthPathFor returns the health document that belongs beside one
// outbox. Read and publish paths in the same workspace resolve to the same file
// so they share one opinion about each relay rather than maintaining two.
func RelayHealthPathFor(outboxPath string) string {
	outboxPath = strings.TrimSpace(outboxPath)
	if outboxPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(outboxPath), "relay-health.json")
}

// OpenRelayHealthStore opens or creates the durable health document.
func OpenRelayHealthStore(path string) (*RelayHealthStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("relay health store path is required")
	}
	store := &RelayHealthStore{file: durable.JSONFile[relayHealthDisk]{
		Path: path,
		New:  func() relayHealthDisk { return relayHealthDisk{Version: relayHealthVersion, Relays: []relayRecord{}} },
	}}
	store.mu.Lock()
	defer store.mu.Unlock()
	unlock, err := store.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := store.loadLocked()
	if err != nil {
		return nil, err
	}
	if err := store.file.Store(disk); err != nil {
		return nil, err
	}
	return store, nil
}

// Load returns the persisted per-relay records.
func (s *RelayHealthStore) Load() ([]relayRecord, error) {
	if s == nil {
		return nil, nil
	}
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
	return disk.Relays, nil
}

// Save replaces the persisted records.
func (s *RelayHealthStore) Save(records []relayRecord) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	if records == nil {
		records = []relayRecord{}
	}
	return s.file.Store(relayHealthDisk{Version: relayHealthVersion, Relays: records})
}

func (s *RelayHealthStore) loadLocked() (relayHealthDisk, error) {
	disk, err := s.file.Load()
	if err != nil {
		return relayHealthDisk{}, err
	}
	if disk.Version == 0 {
		disk.Version = relayHealthVersion
	}
	if disk.Version != relayHealthVersion {
		// An unknown version is refused rather than reinterpreted. Guessing at a
		// breaker document would be guessing at which relays are safe to hammer.
		return relayHealthDisk{}, fmt.Errorf("unsupported relay health version %d", disk.Version)
	}
	if disk.Relays == nil {
		disk.Relays = []relayRecord{}
	}
	return disk, nil
}

func (s *RelayHealthStore) lockFile() (func(), error) {
	dir := filepath.Dir(s.file.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create relay health lock directory: %w", err)
	}
	file, err := os.OpenFile(s.file.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open relay health lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock relay health: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
