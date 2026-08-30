package indexer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

const liveGenerationID = "live-v1"

// Indexer owns verified ingestion, task serialization, and relay coverage state.
type Indexer struct {
	store      indexstore.Store
	authorizer Authorizer
	relay      RelaySource
	options    Options
	sequence   atomic.Uint64
	tasks      sync.Map // map[indexstore.TaskKey]*taskOwner
	repos      sync.Map // map[string]*sync.RWMutex
}

type taskOwner struct{ mu sync.Mutex }

// New constructs an indexer. A nil authorizer is permitted but always resolves
// fail-closed to retryable quarantine. Relay methods require a non-nil source.
func New(store indexstore.Store, authorizer Authorizer, relay RelaySource, options Options) (*Indexer, error) {
	if store == nil {
		return nil, fmt.Errorf("index store is required")
	}
	if strings.TrimSpace(options.Materializer.ProtocolVersion) == "" || strings.TrimSpace(options.Materializer.MaterializerVersion) == "" {
		return nil, fmt.Errorf("materializer protocol and implementation versions are required")
	}
	if options.MaxRawBytes <= 0 {
		options.MaxRawBytes = 1 << 20
	}
	if options.MaxRejectedAuditBytes <= 0 {
		options.MaxRejectedAuditBytes = 64 << 10
	}
	if options.SubscriptionBufferSize <= 0 {
		options.SubscriptionBufferSize = 256
	}
	if options.MaxBackfillEvents <= 0 {
		options.MaxBackfillEvents = 100_000
	}
	indexer := &Indexer{store: store, authorizer: authorizer, relay: relay, options: options}
	indexer.sequence.Store(uint64(time.Now().UTC().UnixNano()))
	return indexer, nil
}

func (i *Indexer) nextInputSequence() uint64 {
	for {
		current := i.sequence.Load()
		now := uint64(time.Now().UTC().UnixNano())
		if now <= current {
			now = current + 1
		}
		if i.sequence.CompareAndSwap(current, now) {
			return now
		}
	}
}

func (i *Indexer) taskOwner(key indexstore.TaskKey) *taskOwner {
	value, _ := i.tasks.LoadOrStore(key, &taskOwner{})
	return value.(*taskOwner)
}

func (i *Indexer) repositoryGate(repository string) *sync.RWMutex {
	value, _ := i.repos.LoadOrStore(repository, &sync.RWMutex{})
	return value.(*sync.RWMutex)
}

func (i *Indexer) ensureActiveGeneration(ctx context.Context, repository string) (string, error) {
	gate := i.repositoryGate(repository)
	gate.Lock()
	defer gate.Unlock()
	var active string
	var activeFound, liveFound bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		active, activeFound, err = tx.ActiveGeneration(ctx, repository)
		if err != nil || activeFound {
			return err
		}
		_, liveFound, err = tx.Generation(ctx, repository, liveGenerationID)
		return err
	}); err != nil {
		return "", err
	}
	if activeFound {
		return active, nil
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if !liveFound {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
				Repository: repository, GenerationID: liveGenerationID,
				Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory,
				InputSetDigest: indexstore.DigestBytes([]byte(repository + "\nlive-v1")),
				StartedAt:      time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, repository, liveGenerationID, "")
	})
	if err != nil {
		return "", err
	}
	return liveGenerationID, nil
}

// Task reads a task from the repository's active generation.
func (i *Indexer) Task(ctx context.Context, key indexstore.TaskKey) (indexstore.TaskRecord, bool, error) {
	var record indexstore.TaskRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		record, found, err = tx.Task(ctx, key, generation)
		return err
	})
	return record, found, err
}

// Pending returns persisted pending operations from the active generation.
func (i *Indexer) Pending(ctx context.Context, key indexstore.TaskKey) ([]indexstore.PendingRecord, error) {
	var output []indexstore.PendingRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		output, err = tx.Pending(ctx, key, generation)
		return err
	})
	return output, err
}
