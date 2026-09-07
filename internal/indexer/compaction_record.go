package indexer

import (
	"context"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// AcceptedCompactionRecord is one authorized compaction record as a reader sees
// it, paired with the identity of the signed event that carried it.
type AcceptedCompactionRecord struct {
	EventID   string                      `json:"event_id"`
	Author    string                      `json:"author"`
	CreatedAt int64                       `json:"created_at"`
	Record    protocol.CompactionRecordV1 `json:"record"`
}

// processCompactionRecord folds one owner-signed compaction record.
//
// Folding a record deletes nothing, on exactly the terms folding a retention
// policy deletes nothing. It records that the owner authorized removing a named
// set of events and what projection the compacting node reached without them.
// Whether those events may be removed HERE is a question about this reader's own
// corpus, and it is asked -- by folding without them and comparing -- only when
// an operator explicitly applies the record.
//
// What the fold does change immediately is what a rebuild sees: an accepted
// record's pruned set is excluded from every subsequent fold, so a reader that
// still holds the bytes reaches the same projections as one that does not. That
// is the property that makes a restore deterministic, and it is why the record
// is authorized as strictly as the policy that authorizes deletion at all.
func (i *Indexer) processCompactionRecord(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.CompactionRecordV1, attempt uint64) (IngestResult, error) {
	decision := i.decideCompactionRecord(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	if payload.Repository != event.Repository {
		return IngestResult{}, errIntegrity("compaction record repository mismatch")
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied))
	}); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: indexstore.DispositionApplied, ProjectionRevision: payload.ProjectionDigest,
	}, nil
}

// AcceptedCompactionRecords reads every authorized compaction record retained
// for a repository, in causal (created_at, event_id) order.
//
// The records are read from the retained corpus rather than from a projection
// table, and that is deliberate. A projection would be a second place the
// deletion set lives, and the two could disagree after a partial rebuild -- at
// which point a reader would have to decide which one to believe about events it
// can no longer inspect. The signed records ARE the state; there is nothing to
// derive from them that is not already in them.
//
// The scan is narrowed by operation selector, so it reads the handful of
// compaction events through the existing (repository, kind, operation_selector)
// index rather than walking the corpus.
func (i *Indexer) AcceptedCompactionRecords(ctx context.Context, repository string) ([]AcceptedCompactionRecord, error) {
	if i == nil || i.store == nil {
		return nil, fmt.Errorf("indexer is not initialized")
	}
	if repository == "" {
		return nil, fmt.Errorf("repository is required")
	}
	var inputs []indexstore.ReplayInput
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		inputs, err = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
			Repository:         repository,
			OperationSelectors: []string{string(protocol.OpRetentionCompact)},
		})
		return err
	}); err != nil {
		return nil, err
	}
	records := make([]AcceptedCompactionRecord, 0, len(inputs))
	for _, input := range inputs {
		// A record this workspace did not authorize is not a record it honours.
		// Excluding events on the strength of an unauthorized statement would let
		// anyone who can reach a relay erase a repository's projections without
		// holding a key that can delete anything.
		if !effectiveAllow(input.Authorization) {
			continue
		}
		operation, err := replayDomainOperation(input, protocol.DomainRetention)
		if err != nil {
			return nil, err
		}
		if operation == nil {
			continue
		}
		payload, err := protocol.DecodeCompactionRecord(*operation)
		if err != nil {
			return nil, fmt.Errorf("decode compaction record %s: %w", input.Event.EventID, err)
		}
		records = append(records, AcceptedCompactionRecord{
			EventID: input.Event.EventID, Author: input.Event.PubKey,
			CreatedAt: input.Event.CreatedAt, Record: payload,
		})
	}
	sort.Slice(records, func(a, b int) bool {
		if records[a].CreatedAt != records[b].CreatedAt {
			return records[a].CreatedAt < records[b].CreatedAt
		}
		return records[a].EventID < records[b].EventID
	})
	return records, nil
}

// unionExcluded merges two exclusion sets without mutating either.
//
// Neither input is written to because both have other owners: the caller's set
// belongs to the compaction plan that built it, and the accepted-record set is
// rebuilt per call but read by the same fold that is about to stream.
func unionExcluded(left, right map[string]struct{}) map[string]struct{} {
	if len(right) == 0 {
		return left
	}
	if len(left) == 0 {
		return right
	}
	out := make(map[string]struct{}, len(left)+len(right))
	for id := range left {
		out[id] = struct{}{}
	}
	for id := range right {
		out[id] = struct{}{}
	}
	return out
}

// compactionPrunedEvents is the union of every accepted record's deletion set.
//
// It is the set a fold pretends is already gone. Taking the union rather than
// the latest record's set is the whole reason a compaction record is an
// append-only operation: a repository compacted three times has three records,
// and honouring only the newest would silently re-admit everything the first two
// removed.
func (i *Indexer) compactionPrunedEvents(ctx context.Context, repository string) (map[string]struct{}, error) {
	records, err := i.AcceptedCompactionRecords(ctx, repository)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	pruned := map[string]struct{}{}
	for _, record := range records {
		for _, eventID := range record.Record.PrunedEvents {
			pruned[eventID] = struct{}{}
		}
	}
	return pruned, nil
}
