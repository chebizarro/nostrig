package indexer

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// NotificationSourceTypes is the closed set of source families the worker
// derives from today.
//
// It is narrower than the rule vocabulary, and that is a stated boundary rather
// than an oversight. A rule can only be derived if the exact before/after facts
// it needs can be reconstructed at a source cut, and two of the six -- project
// health follows and grant changes -- plus both view-membership rules need
// re-materialization machinery this workstream does not land. Recording sources
// nothing derives from would be worse than not recording them: it would look
// like coverage.
//
// TestNotificationSourceFeedRecordsExactlyWhatTheWorkerDerives holds the two
// ends of that boundary together.
func NotificationSourceTypes() []protocol.NotificationSourceTypeV1 {
	return []protocol.NotificationSourceTypeV1{
		protocol.NotificationSourceTask, protocol.NotificationSourceComment,
	}
}

// notificationSourceFor decides whether one applied operation is a source a
// notification rule may be derived from, and describes it if so.
//
// It reads the operation and nothing else. Whether anybody should be told is
// the evaluator's question, asked later against facts that may not exist yet;
// this only records that something happened which could matter.
func notificationSourceFor(event indexstore.ValidEventRecord, operation protocol.Operation) (indexstore.NotificationSourceRecord, bool) {
	record := indexstore.NotificationSourceRecord{
		Repository: event.Repository, EventID: event.EventID, CreatedAt: event.CreatedAt,
		InputSequence: event.InputSequence, Actor: event.PubKey, Team: event.TeamCoordinate,
	}
	switch operation.Domain {
	case protocol.DomainTask:
		// Only the operations that can move an assignee are sources. A comment
		// count or an execution attempt changes nothing anybody asked to hear
		// about, and recording it would make every run scan work it must then
		// discard.
		if operation.Field != "assignee" {
			return indexstore.NotificationSourceRecord{}, false
		}
		if operation.Op != protocol.OpFieldSet && operation.Op != protocol.OpFieldClear {
			return indexstore.NotificationSourceRecord{}, false
		}
		record.SourceType, record.TaskID = protocol.NotificationSourceTask, operation.TaskID
	case protocol.DomainComment:
		if operation.Op != protocol.OpCommentAppend {
			return indexstore.NotificationSourceRecord{}, false
		}
		record.SourceType, record.TaskID = protocol.NotificationSourceComment, operation.TaskID
	default:
		return indexstore.NotificationSourceRecord{}, false
	}
	if record.TaskID == "" {
		return indexstore.NotificationSourceRecord{}, false
	}
	// The generation is supplied by the caller, so the record is canonicalized
	// there rather than here: a source is only well formed once it knows which
	// state of the index it belongs to.
	return record, true
}

// recordNotificationSource persists one source row inside the caller's write
// transaction.
//
// It runs on the applied path only. An operation that was rejected or is
// waiting for a parent is not a thing that happened, and deriving a
// notification from one would tell somebody about a change no reader can see.
func recordNotificationSource(ctx context.Context, tx indexstore.WriteTx, generation string, event indexstore.ValidEventRecord, operation protocol.Operation) error {
	record, ok := notificationSourceFor(event, operation)
	if !ok {
		return nil
	}
	record.ProjectionGeneration = generation
	return tx.PutNotificationSource(ctx, record)
}

// NotificationSourceFeed reads the worker's source feed from the active
// generation.
type NotificationSourceFeed struct {
	Generation string
	Sources    []indexstore.NotificationSourceRecord
}

// ReadNotificationSources returns sources in semantic order from a cursor, in
// one snapshot with the generation they belong to.
//
// The generation travels with the rows because a worker that read sources from
// one generation and facts from another would be deriving against a state of
// the world that never existed.
func (i *Indexer) ReadNotificationSources(ctx context.Context, repository string, from indexstore.NotificationSourceCursor, limit int) (NotificationSourceFeed, error) {
	if i == nil {
		return NotificationSourceFeed{}, fmt.Errorf("indexer is nil")
	}
	feed := NotificationSourceFeed{}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			return err
		}
		feed.Generation = generation
		query := indexstore.NotificationSourceQuery{Repository: repository, Limit: limit}
		if !from.Zero() {
			query.From = &from
		}
		feed.Sources, err = tx.ListNotificationSources(ctx, generation, query)
		return err
	})
	return feed, err
}

// ScanNotificationArrivals returns sources that arrived after a watermark, in
// arrival order.
//
// This is the half of the cursor that finds late evidence: a source with a high
// arrival sequence and a low semantic tuple is an event this workspace learned
// about after it had already derived past it.
func (i *Indexer) ScanNotificationArrivals(ctx context.Context, repository string, afterSequence uint64, limit int) (NotificationSourceFeed, error) {
	if i == nil {
		return NotificationSourceFeed{}, fmt.Errorf("indexer is nil")
	}
	feed := NotificationSourceFeed{}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			return err
		}
		feed.Generation = generation
		feed.Sources, err = tx.ListNotificationSources(ctx, generation, indexstore.NotificationSourceQuery{
			Repository: repository, AfterSequence: afterSequence, Limit: limit,
		})
		return err
	})
	return feed, err
}
