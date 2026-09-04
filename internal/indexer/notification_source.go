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
// TestNotificationSourceFeedRecordsExactlyWhatTheWorkerDerives holds the two
// ends of that boundary together.
func NotificationSourceTypes() []protocol.NotificationSourceTypeV1 {
	return []protocol.NotificationSourceTypeV1{
		protocol.NotificationSourceTask, protocol.NotificationSourceComment,
		protocol.NotificationSourceProjectHealth, protocol.NotificationSourceSecurity,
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
		// Every applied task operation can move a frozen saved-view predicate,
		// ordering key, or graph edge. The fact builder computes the delta; this
		// feed must not guess which filters subscribers happen to use.
		record.SourceType, record.TaskID = protocol.NotificationSourceTask, operation.TaskID
	case protocol.DomainComment:
		if operation.Op != protocol.OpCommentAppend {
			return indexstore.NotificationSourceRecord{}, false
		}
		record.SourceType, record.TaskID = protocol.NotificationSourceComment, operation.TaskID
	case protocol.DomainProjectHealth:
		payload, _, err := protocol.CanonicalProjectHealthAppend(&operation, event.CreatedAt)
		if err != nil {
			return indexstore.NotificationSourceRecord{}, false
		}
		record.SourceType, record.Subject = protocol.NotificationSourceProjectHealth, payload.Project
	case protocol.DomainSecurity:
		payload, err := protocol.DecodeSecurityOperation(operation, event.CreatedAt)
		if err != nil {
			return indexstore.NotificationSourceRecord{}, false
		}
		switch typed := payload.(type) {
		case protocol.SecurityGrantOperationV1:
			record.SourceType, record.Subject, record.Team = protocol.NotificationSourceSecurity, event.EventID, typed.Team
		case protocol.SecurityRevokeOperationV1:
			record.SourceType, record.Subject, record.Team = protocol.NotificationSourceSecurity, typed.GrantID, typed.Team
		default:
			return indexstore.NotificationSourceRecord{}, false
		}
	default:
		return indexstore.NotificationSourceRecord{}, false
	}
	if record.TaskID == "" && record.Subject == "" {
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
