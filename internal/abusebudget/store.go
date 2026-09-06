package abusebudget

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chebizarro/nostrig/internal/durable"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const bucketVersion = 1

// BucketRecord is one persisted token bucket.
type BucketRecord struct {
	Repository string                        `json:"repository"`
	Operation  protocol.AbuseBudgetOperation `json:"operation"`
	Tokens     float64                       `json:"tokens"`
	UpdatedAt  time.Time                     `json:"updated_at"`
	PerHour    int64                         `json:"per_hour"`
	Burst      int64                         `json:"burst"`
}

type bucketDisk struct {
	Version int            `json:"version"`
	Buckets []BucketRecord `json:"buckets"`
}

// BucketStore persists token buckets across restarts.
//
// It is the same durability shape as the relay health record and for the same
// reason: a budget that resets on restart is not a budget. A process that
// crash-loops would refill its allowance on every start, which turns the most
// expensive operations in the system into the ones an unstable deployment can
// run without limit.
//
// It is deliberately NOT in the index. Bucket levels are local operational
// state, not a projection of anything signed, and a generation-scoped table
// would let an ordinary rebuild silently refund every token this machine had
// spent.
type BucketStore struct {
	mu   sync.Mutex
	file durable.JSONFile[bucketDisk]
}

// BucketPathFor returns the bucket document that belongs beside one outbox, so
// every command in a workspace spends from the same buckets.
func BucketPathFor(outboxPath string) string {
	outboxPath = strings.TrimSpace(outboxPath)
	if outboxPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(outboxPath), "abuse-budget.json")
}

// OpenBucketStore opens or creates the durable bucket document.
func OpenBucketStore(path string) (*BucketStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("abuse budget bucket path is required")
	}
	store := &BucketStore{file: durable.JSONFile[bucketDisk]{
		Path: path,
		New:  func() bucketDisk { return bucketDisk{Version: bucketVersion, Buckets: []BucketRecord{}} },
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

// Load returns the persisted buckets.
func (s *BucketStore) Load() ([]BucketRecord, error) {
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
	return disk.Buckets, nil
}

// Update applies a read-modify-write to the persisted buckets while holding the
// file lock for the whole operation.
//
// It exists because spending a token is a read-modify-write, and doing the read
// and the write under separate locks lets two processes each observe the same
// remaining token and each spend it. Holding the lock across the arithmetic is
// what makes a budget a budget rather than a suggestion.
func (s *BucketStore) Update(apply func([]BucketRecord) ([]BucketRecord, error)) error {
	if s == nil {
		return fmt.Errorf("abuse budget bucket store is required")
	}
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
	updated, err := apply(disk.Buckets)
	if err != nil {
		return err
	}
	if updated == nil {
		updated = []BucketRecord{}
	}
	return s.file.Store(bucketDisk{Version: bucketVersion, Buckets: updated})
}

// Save replaces the persisted buckets.
func (s *BucketStore) Save(records []BucketRecord) error {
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
		records = []BucketRecord{}
	}
	return s.file.Store(bucketDisk{Version: bucketVersion, Buckets: records})
}

func (s *BucketStore) loadLocked() (bucketDisk, error) {
	disk, err := s.file.Load()
	if err != nil {
		return bucketDisk{}, err
	}
	if disk.Version == 0 {
		disk.Version = bucketVersion
	}
	if disk.Version != bucketVersion {
		// Refused rather than reinterpreted, exactly as the relay health document
		// is: guessing at a spend record is guessing at how much allowance a
		// caller has already used.
		return bucketDisk{}, fmt.Errorf("unsupported abuse budget bucket version %d", disk.Version)
	}
	if disk.Buckets == nil {
		disk.Buckets = []BucketRecord{}
	}
	return disk, nil
}

func (s *BucketStore) lockFile() (func(), error) {
	dir := filepath.Dir(s.file.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create abuse budget lock directory: %w", err)
	}
	file, err := os.OpenFile(s.file.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open abuse budget lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock abuse budget: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
