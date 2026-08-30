package indexer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// RepositoryStream identifies one evidence-bearing relay/query stream.
type RepositoryStream struct {
	Repository     string    `json:"repository"`
	Relay          string    `json:"relay"`
	Query          FilterSet `json:"query"`
	LowerBound     int64     `json:"lower_bound"`
	UpperBound     int64     `json:"upper_bound"`
	ScanGeneration string    `json:"scan_generation,omitempty"`
}

// ScanResult reports durable per-event outcomes and the resulting cursor fact.
type ScanResult struct {
	Session  RelaySessionResult     `json:"session"`
	Results  []IngestResult         `json:"results"`
	Cursor   indexstore.RelayCursor `json:"cursor"`
	Coverage indexstore.Coverage    `json:"coverage"`
}

// SubscriptionResult reports bounded recovery plus subsequently observed live events.
type SubscriptionResult struct {
	Backfill ScanResult             `json:"backfill"`
	Live     []IngestResult         `json:"live"`
	Session  RelaySessionResult     `json:"session"`
	Cursor   indexstore.RelayCursor `json:"cursor"`
}

// BackfillStream performs one inclusive bounded scan. Partial relay results are
// ingested before terminal evidence is recorded; the cursor is written only
// after every reported event has committed through Ingest.
func (i *Indexer) BackfillStream(ctx context.Context, stream RepositoryStream) (ScanResult, error) {
	prepared, key, cursor, err := i.prepareStream(ctx, stream)
	if err != nil {
		return ScanResult{}, err
	}
	if _, err := i.persistSessionCoverage(ctx, key, cursor, prepared, indexstore.CompletenessStale, indexstore.ReasonSubscriptionLost, false); err != nil {
		return ScanResult{}, err
	}

	backfill, fetchErr := i.relay.Backfill(ctx, BackfillRequest{
		Relay: key.Relay, Repository: key.Repository, Query: prepared.Query, Cursor: cursorPointer(cursor),
		LowerBound: prepared.LowerBound, UpperBound: prepared.UpperBound,
		ScanGeneration: prepared.ScanGeneration, MaxEvents: i.options.MaxBackfillEvents,
	})
	result := ScanResult{Session: backfill.Session, Results: make([]IngestResult, 0, len(backfill.Events)), Cursor: cursor}
	var ingestErr error
	for _, envelope := range backfill.Events {
		envelope = completeEnvelope(envelope, key, prepared.ScanGeneration)
		outcome, err := i.Ingest(ctx, envelope)
		if err != nil {
			ingestErr = err
			break
		}
		result.Results = append(result.Results, outcome)
		advanceCursor(&result.Cursor, envelope)
	}
	result.Cursor.Key = key
	result.Cursor.ScanGeneration = prepared.ScanGeneration
	result.Cursor.LowerBound = prepared.LowerBound
	result.Cursor.UpperBound = prepared.UpperBound

	networkState := indexstore.CompletenessComplete
	reason := indexstore.ReasonCode("")
	terminalErr := errors.Join(fetchErr, ingestErr)
	if ingestErr != nil {
		networkState, reason = indexstore.CompletenessStale, indexstore.ReasonSubscriptionLost
	} else if backfill.Session.Truncated {
		networkState, reason = indexstore.CompletenessBoundedIncomplete, backfill.Session.Reason
	} else if fetchErr != nil {
		mapped, truncated := relayErrorReason(fetchErr)
		reason = mapped
		if truncated {
			networkState = indexstore.CompletenessBoundedIncomplete
		} else {
			networkState = indexstore.CompletenessStale
		}
	}
	if terminalErr == nil {
		result.Cursor.LastSuccessAt = time.Now().UTC()
	}
	coverage, persistErr := i.persistSessionCoverage(ctx, key, result.Cursor, prepared, networkState, reason, true)
	result.Coverage = coverage
	result.Session.Cursor = &result.Cursor
	result.Session.Truncated = networkState == indexstore.CompletenessBoundedIncomplete
	result.Session.Reason = reason
	result.Session.Err = terminalErr
	if result.Session.CompletedAt.IsZero() {
		result.Session.CompletedAt = time.Now().UTC()
	}
	return result, errors.Join(terminalErr, persistErr)
}

// RecoverAndSubscribe subscribes before backfill, drains the bounded live
// buffer through Ingest, and records subscription termination before returning.
// It intentionally owns no reconnect loop.
func (i *Indexer) RecoverAndSubscribe(ctx context.Context, stream RepositoryStream) (SubscriptionResult, error) {
	prepared, key, cursor, err := i.prepareStream(ctx, stream)
	if err != nil {
		return SubscriptionResult{}, err
	}
	if _, err := i.persistSessionCoverage(ctx, key, cursor, prepared, indexstore.CompletenessStale, indexstore.ReasonSubscriptionLost, false); err != nil {
		return SubscriptionResult{}, err
	}
	subscription, err := i.relay.Subscribe(ctx, SubscribeRequest{
		Relay: key.Relay, Repository: key.Repository, Query: prepared.Query,
		ScanGeneration: prepared.ScanGeneration, BufferSize: i.options.SubscriptionBufferSize,
	})
	if err != nil {
		_, persistErr := i.persistSessionCoverage(ctx, key, cursor, prepared, indexstore.CompletenessStale, indexstore.ReasonSubscriptionLost, true)
		return SubscriptionResult{}, errors.Join(err, persistErr)
	}
	defer subscription.Close()

	backfill, backfillErr := i.BackfillStream(ctx, prepared)
	output := SubscriptionResult{Backfill: backfill, Cursor: backfill.Cursor}
	if backfillErr != nil {
		_ = subscription.Close()
	}

	for envelope := range subscription.Events() {
		envelope = completeEnvelope(envelope, key, prepared.ScanGeneration)
		outcome, ingestErr := i.Ingest(ctx, envelope)
		if ingestErr != nil {
			_ = subscription.Close()
			backfillErr = errors.Join(backfillErr, ingestErr)
			continue
		}
		output.Live = append(output.Live, outcome)
		advanceCursor(&output.Cursor, envelope)
	}
	terminal, ok := <-subscription.Done()
	if !ok {
		terminal = RelaySessionResult{
			Relay: key.Relay, Repository: key.Repository, Stream: key.Stream,
			FilterDigest: key.FilterDigest, ScanGeneration: prepared.ScanGeneration,
			Reason: indexstore.ReasonSubscriptionLost, Err: fmt.Errorf("subscription ended without terminal evidence"),
		}
	}
	if terminal.Reason == "" {
		terminal.Reason = indexstore.ReasonSubscriptionLost
	}
	output.Session = terminal
	output.Cursor.Key = key
	output.Cursor.ScanGeneration = prepared.ScanGeneration
	output.Cursor.LowerBound = prepared.LowerBound
	output.Cursor.UpperBound = prepared.UpperBound
	_, persistErr := i.persistSessionCoverage(ctx, key, output.Cursor, prepared, indexstore.CompletenessStale, terminal.Reason, true)
	return output, errors.Join(backfillErr, terminal.Err, persistErr)
}

func (i *Indexer) prepareStream(ctx context.Context, stream RepositoryStream) (RepositoryStream, indexstore.CursorKey, indexstore.RelayCursor, error) {
	if i == nil || i.relay == nil {
		return RepositoryStream{}, indexstore.CursorKey{}, indexstore.RelayCursor{}, fmt.Errorf("relay source is required")
	}
	stream.Repository = strings.TrimSpace(stream.Repository)
	stream.Relay = normalizeRelay(stream.Relay)
	if stream.Repository == "" || stream.Relay == "" || stream.Query.Digest == "" || len(stream.Query.Filters) == 0 {
		return RepositoryStream{}, indexstore.CursorKey{}, indexstore.RelayCursor{}, fmt.Errorf("repository, relay, filters, and filter digest are required")
	}
	if stream.UpperBound == 0 {
		stream.UpperBound = time.Now().UTC().Unix()
	}
	if stream.LowerBound > stream.UpperBound {
		return RepositoryStream{}, indexstore.CursorKey{}, indexstore.RelayCursor{}, fmt.Errorf("lower bound exceeds upper bound")
	}
	key := indexstore.CursorKey{Repository: stream.Repository, Relay: stream.Relay, Stream: stream.Query.Stream, FilterDigest: stream.Query.Digest}
	if stream.ScanGeneration == "" {
		stream.ScanGeneration = "scan-" + indexstore.DigestBytes([]byte(fmt.Sprintf("%s\n%s\n%s\n%s\n%d", key.Repository, key.Relay, key.Stream, key.FilterDigest, time.Now().UTC().UnixNano())))
	}
	cursor := indexstore.RelayCursor{Key: key}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		stored, found, err := tx.Cursor(ctx, key)
		if err == nil && found {
			cursor = stored
		}
		return err
	})
	if err != nil {
		return RepositoryStream{}, indexstore.CursorKey{}, indexstore.RelayCursor{}, err
	}
	if cursor.BoundarySecond > stream.LowerBound {
		stream.LowerBound = cursor.BoundarySecond
	}
	return stream, key, cursor, nil
}

func cursorPointer(cursor indexstore.RelayCursor) *indexstore.RelayCursor {
	if cursor.BoundarySecond == 0 && len(cursor.BoundaryIDs) == 0 && cursor.ScanGeneration == "" {
		return nil
	}
	copyCursor := cursor
	return &copyCursor
}

func completeEnvelope(envelope SourceEnvelope, key indexstore.CursorKey, generation string) SourceEnvelope {
	envelope.Relay = key.Relay
	envelope.Stream = key.Stream
	envelope.FilterDigest = key.FilterDigest
	envelope.ScanGeneration = generation
	if envelope.ReceivedAt.IsZero() {
		envelope.ReceivedAt = time.Now().UTC()
	}
	return envelope
}

func advanceCursor(cursor *indexstore.RelayCursor, envelope SourceEnvelope) {
	if envelope.Event == nil {
		return
	}
	createdAt := int64(envelope.Event.CreatedAt)
	id := envelope.Event.ID.Hex()
	if createdAt > cursor.BoundarySecond {
		cursor.BoundarySecond = createdAt
		cursor.BoundaryIDs = []string{id}
	} else if createdAt == cursor.BoundarySecond {
		cursor.BoundaryIDs = append(cursor.BoundaryIDs, id)
	}
	cursor.BoundaryIDs = indexstore.SortedUniqueStrings(cursor.BoundaryIDs)
}

func (i *Indexer) persistSessionCoverage(ctx context.Context, key indexstore.CursorKey, cursor indexstore.RelayCursor, stream RepositoryStream, network indexstore.Completeness, networkReason indexstore.ReasonCode, persistCursor bool) (indexstore.Coverage, error) {
	var gaps []indexstore.CoverageGap
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		gaps, err = tx.OpenGaps(ctx, key.Repository)
		return err
	}); err != nil {
		return indexstore.Coverage{}, err
	}
	now := time.Now().UTC()
	gapToOpen := (*indexstore.CoverageGap)(nil)
	if network != indexstore.CompletenessComplete && persistCursor {
		message := string(networkReason)
		gap := scanGap(key, stream.ScanGeneration, networkReason, message)
		gapToOpen = &gap
	}
	remaining := make([]indexstore.CoverageGap, 0, len(gaps)+1)
	closing := make([]string, 0)
	for _, gap := range gaps {
		if gap.Key == key && strings.HasPrefix(gap.ID, "scan-gap:") {
			closing = append(closing, gap.ID)
			continue
		}
		remaining = append(remaining, gap)
	}
	if gapToOpen != nil {
		remaining = append(remaining, *gapToOpen)
	}
	semantic, semanticReason := semanticCoverage(remaining, key)
	reason := networkReason
	if coverageRank(semantic) > coverageRank(network) {
		reason = semanticReason
	}
	openIDs := make([]string, 0, len(remaining))
	for _, gap := range remaining {
		if gap.Key.Repository == key.Repository {
			openIDs = append(openIDs, gap.ID)
		}
	}
	sort.Strings(openIDs)
	cursor.Key = key
	coverage := indexstore.Coverage{
		Key: key, NetworkState: network, SemanticState: semantic, Reason: reason,
		ScanGeneration: stream.ScanGeneration, LowerBound: stream.LowerBound, UpperBound: stream.UpperBound,
		Cursor: cursor, ObservedAt: now, OpenGapIDs: openIDs,
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, gapID := range closing {
			if err := tx.CloseGap(ctx, gapID, now); err != nil {
				return err
			}
		}
		if gapToOpen != nil {
			if err := tx.OpenGap(ctx, *gapToOpen); err != nil {
				return err
			}
		}
		if persistCursor {
			if err := tx.PutCursor(ctx, cursor); err != nil {
				return err
			}
		}
		return tx.PutCoverage(ctx, coverage)
	})
	return coverage, err
}
