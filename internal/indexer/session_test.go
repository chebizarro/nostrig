package indexer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	internalnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type fakeRelaySource struct {
	mu        sync.Mutex
	requests  []BackfillRequest
	backfill  func(BackfillRequest) (BackfillResult, error)
	subscribe func(SubscribeRequest) (RelaySubscription, error)
}

func (f *fakeRelaySource) Backfill(_ context.Context, request BackfillRequest) (BackfillResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	return f.backfill(request)
}
func (f *fakeRelaySource) Subscribe(_ context.Context, request SubscribeRequest) (RelaySubscription, error) {
	if f.subscribe == nil {
		return nil, errors.New("subscription unavailable")
	}
	return f.subscribe(request)
}

type fakeSubscription struct {
	events chan SourceEnvelope
	done   chan RelaySessionResult
}

func (s *fakeSubscription) Events() <-chan SourceEnvelope   { return s.events }
func (s *fakeSubscription) Done() <-chan RelaySessionResult { return s.done }
func (s *fakeSubscription) Close() error                    { return nil }

func testRepositoryStream(t *testing.T, relay string) RepositoryStream {
	t.Helper()
	query, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	return RepositoryStream{
		Repository: testRepository, Relay: relay, Query: query,
		LowerBound: 1, UpperBound: 200, ScanGeneration: "scan-session",
	}
}

func TestBackfillPersistsEveryTruncationReason(t *testing.T) {
	cases := []struct {
		name       string
		truncation internalnostr.QueryTruncationReason
		reason     indexstore.ReasonCode
	}{
		{"page", internalnostr.TruncatedByPageLimit, indexstore.ReasonPageLimit},
		{"event", internalnostr.TruncatedByEventLimit, indexstore.ReasonEventLimit},
		{"timestamp", internalnostr.TruncatedAtTimestampBoundary, indexstore.ReasonTimestampBoundary},
		{"legacy", internalnostr.TruncatedByLegacyFetcherLimit, indexstore.ReasonLegacyFetcherLimit},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			relay := &fakeRelaySource{backfill: func(request BackfillRequest) (BackfillResult, error) {
				err := &internalnostr.QueryTruncatedError{Reason: test.truncation, Relay: request.Relay}
				return BackfillResult{}, err
			}}
			indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, relay, nil)
			result, err := indexer.BackfillStream(context.Background(), testRepositoryStream(t, "wss://relay.example"))
			if err == nil {
				t.Fatal("expected truncation error")
			}
			if result.Coverage.NetworkState != indexstore.CompletenessBoundedIncomplete || result.Coverage.Reason != test.reason {
				t.Fatalf("coverage=%s reason=%s", result.Coverage.NetworkState, result.Coverage.Reason)
			}
			coverage, err := indexer.Coverage(context.Background(), testRepository)
			if err != nil {
				t.Fatal(err)
			}
			if coverage.State != indexstore.CompletenessBoundedIncomplete || len(coverage.OpenGaps) != 1 {
				t.Fatalf("aggregate=%s gaps=%d", coverage.State, len(coverage.OpenGaps))
			}
		})
	}
}

func TestBackfillCursorIsInclusiveAtBoundarySecond(t *testing.T) {
	first := signedOperation(t, 100, "task-cursor", protocol.OpFieldSet, "title", "first")
	second := signedOperation(t, 100, "task-cursor", protocol.OpFieldSet, "description", "second")
	call := 0
	relay := &fakeRelaySource{backfill: func(request BackfillRequest) (BackfillResult, error) {
		call++
		event := first
		if call == 2 {
			event = second
		}
		return BackfillResult{Events: []SourceEnvelope{{Event: event}}}, nil
	}}
	indexer, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, relay, nil)
	stream := testRepositoryStream(t, "https://relay.example/")
	firstScan, err := indexer.BackfillStream(context.Background(), stream)
	if err != nil {
		t.Fatal(err)
	}
	if firstScan.Cursor.BoundarySecond != 100 {
		t.Fatalf("boundary=%d", firstScan.Cursor.BoundarySecond)
	}
	secondScan, err := indexer.BackfillStream(context.Background(), stream)
	if err != nil {
		t.Fatal(err)
	}
	if secondScan.Cursor.BoundarySecond != 100 || len(secondScan.Cursor.BoundaryIDs) != 2 {
		t.Fatalf("cursor=%#v", secondScan.Cursor)
	}
	relay.mu.Lock()
	request := relay.requests[1]
	relay.mu.Unlock()
	if request.LowerBound != 100 || request.Cursor == nil || request.Cursor.BoundarySecond != 100 {
		t.Fatalf("resume request=%#v", request)
	}
	if request.Relay != "wss://relay.example" {
		t.Fatalf("relay not normalized: %s", request.Relay)
	}
	for _, event := range []string{first.ID.Hex(), second.ID.Hex()} {
		if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
			_, found, err := tx.ValidEvent(context.Background(), event)
			if err == nil && !found {
				t.Errorf("event %s not durable", event)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRelayEvidenceDoesNotMaskAnotherRelayGap(t *testing.T) {
	relay := &fakeRelaySource{backfill: func(request BackfillRequest) (BackfillResult, error) {
		if request.Relay == "wss://relay-b.example" {
			err := &internalnostr.QueryTruncatedError{Reason: internalnostr.TruncatedByEventLimit, Relay: request.Relay}
			return BackfillResult{}, err
		}
		return BackfillResult{}, nil
	}}
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, relay, nil)
	if _, err := indexer.BackfillStream(context.Background(), testRepositoryStream(t, "wss://relay-a.example")); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.BackfillStream(context.Background(), testRepositoryStream(t, "wss://relay-b.example")); err == nil {
		t.Fatal("expected relay B truncation")
	}
	coverage, err := indexer.Coverage(context.Background(), testRepository)
	if err != nil {
		t.Fatal(err)
	}
	if len(coverage.Records) != 2 || coverage.State != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("records=%d aggregate=%s", len(coverage.Records), coverage.State)
	}
}

func TestSubscriptionTerminationPersistsStaleOrOverflowGap(t *testing.T) {
	for _, reason := range []indexstore.ReasonCode{indexstore.ReasonSubscriptionLost, indexstore.ReasonSubscriptionOverflow} {
		t.Run(string(reason), func(t *testing.T) {
			relay := &fakeRelaySource{backfill: func(BackfillRequest) (BackfillResult, error) { return BackfillResult{}, nil }}
			relay.subscribe = func(request SubscribeRequest) (RelaySubscription, error) {
				sub := &fakeSubscription{events: make(chan SourceEnvelope), done: make(chan RelaySessionResult, 1)}
				close(sub.events)
				sub.done <- RelaySessionResult{
					Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
					FilterDigest: request.Query.Digest, Reason: reason, Err: errors.New("terminal"), CompletedAt: time.Now().UTC(),
				}
				close(sub.done)
				return sub, nil
			}
			indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, relay, nil)
			result, err := indexer.RecoverAndSubscribe(context.Background(), testRepositoryStream(t, "wss://relay.example"))
			if err == nil {
				t.Fatal("expected terminal error")
			}
			if result.Session.Reason != reason {
				t.Fatalf("reason=%s", result.Session.Reason)
			}
			coverage, err := indexer.Coverage(context.Background(), testRepository)
			if err != nil {
				t.Fatal(err)
			}
			wantState := indexstore.CompletenessStale
			if reason == indexstore.ReasonSubscriptionOverflow {
				wantState = indexstore.CompletenessBoundedIncomplete
			}
			if coverage.State != wantState || len(coverage.OpenGaps) != 1 || coverage.OpenGaps[0].Reason != reason {
				t.Fatalf("coverage=%s gaps=%#v", coverage.State, coverage.OpenGaps)
			}
		})
	}
}
