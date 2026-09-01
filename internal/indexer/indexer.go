package indexer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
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
	memories   sync.Map // map[indexstore.MemoryKey]*memoryOwner
	formulas   sync.Map // map[indexstore.FormulaKey]*formulaOwner
	molecules  sync.Map // map[indexstore.MoleculeRunKey]*moleculeOwner
	gates      sync.Map // map[indexstore.GateKey]*gateOwner
	repos      sync.Map // map[string]*sync.RWMutex
}

type taskOwner struct{ mu sync.Mutex }
type memoryOwner struct{ mu sync.Mutex }
type formulaOwner struct{ mu sync.Mutex }
type moleculeOwner struct{ mu sync.Mutex }
type gateOwner struct{ mu sync.Mutex }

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

func (i *Indexer) memoryOwner(key indexstore.MemoryKey) *memoryOwner {
	value, _ := i.memories.LoadOrStore(key, &memoryOwner{})
	return value.(*memoryOwner)
}

func (i *Indexer) formulaOwner(key indexstore.FormulaKey) *formulaOwner {
	value, _ := i.formulas.LoadOrStore(key, &formulaOwner{})
	return value.(*formulaOwner)
}

func (i *Indexer) moleculeOwner(key indexstore.MoleculeRunKey) *moleculeOwner {
	value, _ := i.molecules.LoadOrStore(key, &moleculeOwner{})
	return value.(*moleculeOwner)
}

func (i *Indexer) gateOwner(key indexstore.GateKey) *gateOwner {
	value, _ := i.gates.LoadOrStore(key, &gateOwner{})
	return value.(*gateOwner)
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

// Memory reads one memory from the repository's active generation.
func (i *Indexer) Memory(ctx context.Context, key indexstore.MemoryKey) (indexstore.MemoryRecord, bool, error) {
	var record indexstore.MemoryRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		record, found, err = tx.Memory(ctx, key, generation)
		return err
	})
	return record, found, err
}

// Memories lists/searches memory projections in the active generation.
func (i *Indexer) Memories(ctx context.Context, query indexstore.MemoryQuery) ([]indexstore.MemoryRecord, error) {
	var output []indexstore.MemoryRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, query.Repository)
		if err != nil || !ok {
			return err
		}
		output, err = tx.ListMemories(ctx, generation, query)
		return err
	})
	return output, err
}

func (i *Indexer) Formula(ctx context.Context, key indexstore.FormulaKey) (indexstore.FormulaRecord, bool, error) {
	var record indexstore.FormulaRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Formula(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (i *Indexer) MoleculeRun(ctx context.Context, key indexstore.MoleculeRunKey) (indexstore.MoleculeRunRecord, bool, error) {
	var record indexstore.MoleculeRunRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.MoleculeRun(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (i *Indexer) GateState(ctx context.Context, key indexstore.GateKey) (indexstore.GateStateRecord, bool, error) {
	var record indexstore.GateStateRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.GateState(ctx, key, generation)
		return e
	})
	return record, found, err
}

// RecallMemory resolves a canonical key within scope and owner in the active generation.
func (i *Indexer) RecallMemory(ctx context.Context, repository, key string, scope protocol.MemoryScope, scopeRef, owner string) (indexstore.MemoryRecord, bool, error) {
	records, err := i.Memories(ctx, indexstore.MemoryQuery{Repository: repository, Key: key, Scopes: []protocol.MemoryScope{scope}, ScopeRef: scopeRef, Owner: owner})
	if err != nil || len(records) == 0 {
		return indexstore.MemoryRecord{}, false, err
	}
	if len(records) != 1 {
		return indexstore.MemoryRecord{}, false, fmt.Errorf("%w: memory key resolved to %d active records", indexstore.ErrIntegrityViolation, len(records))
	}
	return records[0], true, nil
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
