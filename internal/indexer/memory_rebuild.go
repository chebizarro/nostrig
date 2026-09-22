package indexer

import (
	"encoding/json"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// selectMemorySnapshotCandidate picks a rebuild SEED, not a NIP-01 replaceable
// winner: SeedQuality dominates the ordering and the (created_at, event_id)
// tie-break is only a deterministic last resort that keeps the HIGHEST id -- the
// same shape as selectCheckpointCandidate, and deliberately NOT
// replaceableEntityWins. Memory snapshots coexist (they are not mutually
// replaceable), the identical selector runs in both the live and rebuild paths
// so it cannot diverge, and the chosen seed does not change the folded
// MemoryRecord anyway. Leave the tie-break as-is; do not "fix" it to lowest-id.
func selectMemorySnapshotCandidate(candidates []indexstore.MemorySnapshotCandidate) indexstore.MemorySnapshotCandidate {
	eligible := append([]indexstore.MemorySnapshotCandidate(nil), candidates...)
	if len(eligible) == 0 {
		return indexstore.MemorySnapshotCandidate{}
	}
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].SeedQuality != eligible[j].SeedQuality {
			return eligible[i].SeedQuality == indexstore.SeedQualityCheckpointOnly
		}
		if eligible[i].CreatedAt != eligible[j].CreatedAt {
			return eligible[i].CreatedAt < eligible[j].CreatedAt
		}
		return eligible[i].EventID < eligible[j].EventID
	})
	return eligible[len(eligible)-1]
}

func (i *Indexer) rebuildMemory(key indexstore.MemoryKey, generation string, mode indexstore.RebuildMode, inputs []indexstore.ReplayInput, candidates []indexstore.MemorySnapshotCandidate) (indexstore.MemoryRecord, bool, map[string]rebuildDisposition, error) {
	buildFull := func(reducer *memoryreducer.Reducer) (indexstore.MemoryRecord, bool, map[string]rebuildDisposition, error) {
		operations := make(map[string]protocol.Operation)
		dispositions := make(map[string]rebuildDisposition)
		for _, input := range inputs {
			var event gonostr.Event
			if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
				return indexstore.MemoryRecord{}, false, nil, fmt.Errorf("%w: decode memory replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
			}
			decoded, err := protocol.DecodeEvent(&event)
			if err != nil {
				return indexstore.MemoryRecord{}, false, nil, err
			}
			operation, ok := decoded.(*protocol.Operation)
			if !ok || operation.Domain != protocol.DomainMemory {
				continue
			}
			operations[input.Event.EventID] = *operation
			result := reducer.Apply(&event)
			_, disposition, reason := mapMemoryApplyResult(result)
			dispositions[input.Event.EventID] = rebuildDisposition{Disposition: disposition, Reason: reason}
		}
		record, available, err := buildMemoryRecord(key, generation, reducer, operations)
		return record, available, dispositions, err
	}
	winner := selectMemorySnapshotCandidate(candidates)
	switch mode {
	case indexstore.RebuildFullHistory:
		if len(inputs) == 0 {
			return indexstore.MemoryRecord{}, false, nil, nil
		}
		reducer, err := memoryreducer.New(key.Repository, key.MemoryID)
		if err != nil {
			return indexstore.MemoryRecord{}, false, nil, err
		}
		return buildFull(reducer)
	case indexstore.RebuildExactCheckpointBasis:
		if winner.EventID == "" || winner.SeedQuality != indexstore.SeedQualityExactBasis {
			return indexstore.MemoryRecord{}, false, nil, fmt.Errorf("memory %s has no exact snapshot basis", key.MemoryID)
		}
		return i.rebuildMemoryFromSeed(key, generation, winner, inputs, true, buildFull)
	case indexstore.RebuildCheckpointOnly:
		if winner.EventID == "" {
			return indexstore.MemoryRecord{}, false, nil, fmt.Errorf("memory %s has no snapshot", key.MemoryID)
		}
		return i.rebuildMemoryFromSeed(key, generation, winner, nil, false, buildFull)
	case indexstore.RebuildAuto:
		if len(inputs) != 0 {
			reducer, err := memoryreducer.New(key.Repository, key.MemoryID)
			if err != nil {
				return indexstore.MemoryRecord{}, false, nil, err
			}
			record, available, dispositions, err := buildFull(reducer)
			if err != nil || available {
				return record, available, dispositions, err
			}
		}
		if winner.EventID == "" {
			return indexstore.MemoryRecord{}, false, nil, nil
		}
		return i.rebuildMemoryFromSeed(key, generation, winner, nil, winner.SeedQuality == indexstore.SeedQualityExactBasis, buildFull)
	default:
		return indexstore.MemoryRecord{}, false, nil, fmt.Errorf("unsupported rebuild mode %q", mode)
	}
}

func (i *Indexer) rebuildMemoryFromSeed(key indexstore.MemoryKey, generation string, candidate indexstore.MemorySnapshotCandidate, inputs []indexstore.ReplayInput, exact bool, apply func(*memoryreducer.Reducer) (indexstore.MemoryRecord, bool, map[string]rebuildDisposition, error)) (indexstore.MemoryRecord, bool, map[string]rebuildDisposition, error) {
	var snapshot protocol.MemorySnapshotV1
	if err := json.Unmarshal(candidate.SnapshotJSON, &snapshot); err != nil {
		return indexstore.MemoryRecord{}, false, nil, err
	}
	var basis *memoryreducer.ReplayBasis
	if exact {
		basis = &memoryreducer.ReplayBasis{}
		if err := json.Unmarshal(candidate.ReplayBasisJSON, basis); err != nil {
			return indexstore.MemoryRecord{}, false, nil, err
		}
	}
	reducer, err := memoryreducer.Restore(snapshot, basis)
	if err != nil {
		return indexstore.MemoryRecord{}, false, nil, err
	}
	if len(inputs) != 0 {
		return apply(reducer)
	}
	bounded := snapshot
	var basisJSON []byte
	if exact {
		basisJSON = candidate.ReplayBasisJSON
	} else {
		bounded, err = reducer.Snapshot(snapshot.Policy, snapshot.PolicyEventID)
		if err != nil {
			return indexstore.MemoryRecord{}, false, nil, err
		}
	}
	record, err := memoryRecordFromSnapshot(key, generation, bounded, basisJSON, reducer.PendingOperations())
	return record, err == nil, map[string]rebuildDisposition{}, err
}
