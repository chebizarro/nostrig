package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	internalnostr "github.com/chebizarro/nostrig/internal/nostr"
)

// NostrSource adapts the existing client without losing relay provenance. Every
// client call is deliberately scoped to one relay; decoded events are persisted
// as canonical Nostr JSON because the client does not expose the original wire
// frame.
type NostrSource struct {
	client *internalnostr.Client
}

// NewDefaultNostrSource constructs the standard verified relay transport.
func NewDefaultNostrSource() *NostrSource {
	return &NostrSource{client: internalnostr.NewClient()}
}

func NewNostrSource(client *internalnostr.Client) (*NostrSource, error) {
	if client == nil {
		return nil, fmt.Errorf("nostr client is required")
	}
	return &NostrSource{client: client}, nil
}

func (s *NostrSource) Backfill(ctx context.Context, request BackfillRequest) (BackfillResult, error) {
	result := BackfillResult{Session: RelaySessionResult{
		Relay: normalizeRelay(request.Relay), Repository: request.Repository,
		Stream: request.Query.Stream, FilterDigest: request.Query.Digest,
		ScanGeneration: request.ScanGeneration, LowerBound: request.LowerBound, UpperBound: request.UpperBound,
	}}
	if err := validateBackfillRequest(request); err != nil {
		result.Session.Err = err
		result.Session.CompletedAt = time.Now().UTC()
		return result, err
	}

	filters := boundedFilters(request)
	events, fetchErr := s.client.FetchManyPaginated(ctx, []string{result.Session.Relay}, filters, internalnostr.PaginationOptions{MaxEvents: request.MaxEvents})
	now := time.Now().UTC()
	result.Events = make([]SourceEnvelope, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		raw, err := json.Marshal(event)
		if err != nil {
			fetchErr = errors.Join(fetchErr, fmt.Errorf("marshal event %s: %w", event.ID.Hex(), err))
			continue
		}
		copyEvent := *event
		result.Events = append(result.Events, SourceEnvelope{
			Relay: result.Session.Relay, Event: &copyEvent, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: request.Query.Stream,
			FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration, ReceivedAt: now,
		})
	}
	result.Session.CompletedAt = time.Now().UTC()
	result.Session.Err = fetchErr
	if fetchErr != nil {
		result.Session.Reason, result.Session.Truncated = relayErrorReason(fetchErr)
	}
	return result, fetchErr
}

func validateBackfillRequest(request BackfillRequest) error {
	if normalizeRelay(request.Relay) == "" {
		return fmt.Errorf("relay is required")
	}
	if request.Repository == "" {
		return fmt.Errorf("repository is required")
	}
	if len(request.Query.Filters) == 0 || request.Query.Digest == "" {
		return fmt.Errorf("query filters and digest are required")
	}
	if request.UpperBound != 0 && request.LowerBound > request.UpperBound {
		return fmt.Errorf("lower bound exceeds upper bound")
	}
	return nil
}

func boundedFilters(request BackfillRequest) []gonostr.Filter {
	filters := make([]gonostr.Filter, len(request.Query.Filters))
	lower := request.LowerBound
	if request.Cursor != nil && request.Cursor.BoundarySecond > lower {
		lower = request.Cursor.BoundarySecond
	}
	for index, filter := range request.Query.Filters {
		filters[index] = filter.Clone()
		if lower > 0 && (filters[index].Since == 0 || gonostr.Timestamp(lower) > filters[index].Since) {
			filters[index].Since = gonostr.Timestamp(lower)
		}
		if request.UpperBound > 0 && (filters[index].Until == 0 || gonostr.Timestamp(request.UpperBound) < filters[index].Until) {
			filters[index].Until = gonostr.Timestamp(request.UpperBound)
		}
	}
	return filters
}

func relayErrorReason(err error) (indexstore.ReasonCode, bool) {
	// A relay that was never reached is a different fact from a relay that
	// answered and then stopped, and the gap that gets opened says which.
	var unreachable *internalnostr.RelayUnreachableError
	if errors.As(err, &unreachable) && unreachable.NeverConnected() {
		return indexstore.ReasonRelayUnreachable, false
	}
	var truncated *internalnostr.QueryTruncatedError
	if errors.As(err, &truncated) {
		switch truncated.Reason {
		case internalnostr.TruncatedByPageLimit:
			return indexstore.ReasonPageLimit, true
		case internalnostr.TruncatedByEventLimit:
			return indexstore.ReasonEventLimit, true
		case internalnostr.TruncatedAtTimestampBoundary:
			return indexstore.ReasonTimestampBoundary, true
		case internalnostr.TruncatedByLegacyFetcherLimit:
			return indexstore.ReasonLegacyFetcherLimit, true
		}
	}
	return indexstore.ReasonSubscriptionLost, false
}

func normalizeRelay(relay string) string { return gonostr.NormalizeURL(relay) }

func (s *NostrSource) Subscribe(ctx context.Context, request SubscribeRequest) (RelaySubscription, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	request.Relay = normalizeRelay(request.Relay)
	if request.Relay == "" || request.Repository == "" || len(request.Query.Filters) == 0 || request.Query.Digest == "" {
		return nil, fmt.Errorf("relay, repository, filters, and filter digest are required")
	}
	bufferSize := request.BufferSize
	if bufferSize <= 0 {
		bufferSize = 256
	}
	subCtx, cancel := context.WithCancel(ctx)
	inputs := make([]<-chan gonostr.RelayEvent, 0, len(request.Query.Filters))
	for _, filter := range request.Query.Filters {
		stream, err := s.client.Subscribe(subCtx, []string{request.Relay}, filter)
		if err != nil {
			cancel()
			return nil, err
		}
		inputs = append(inputs, stream)
	}

	subscription := &nostrSubscription{
		events: make(chan SourceEnvelope, bufferSize), done: make(chan RelaySessionResult, 1), cancel: cancel,
	}
	go subscription.run(subCtx, request, inputs)
	return subscription, nil
}

type nostrSubscription struct {
	events    chan SourceEnvelope
	done      chan RelaySessionResult
	cancel    context.CancelFunc
	closeOnce sync.Once
}

func (s *nostrSubscription) Events() <-chan SourceEnvelope   { return s.events }
func (s *nostrSubscription) Done() <-chan RelaySessionResult { return s.done }
func (s *nostrSubscription) Close() error {
	s.closeOnce.Do(s.cancel)
	return nil
}

func (s *nostrSubscription) run(ctx context.Context, request SubscribeRequest, inputs []<-chan gonostr.RelayEvent) {
	merged := make(chan gonostr.RelayEvent)
	ended := make(chan int, len(inputs))
	for filterIndex, input := range inputs {
		go func(index int, channel <-chan gonostr.RelayEvent) {
			for {
				select {
				case <-ctx.Done():
					return
				case event, ok := <-channel:
					if !ok {
						if ctx.Err() == nil {
							ended <- index
						}
						return
					}
					select {
					case merged <- event:
					case <-ctx.Done():
						return
					}
				}
			}
		}(filterIndex, input)
	}

	terminal := RelaySessionResult{
		Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
		FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
		Reason: indexstore.ReasonSubscriptionLost,
	}
	defer func() {
		// Cancelling here terminates every other constituent subscription before
		// the logical FilterSet publishes its terminal evidence.
		s.closeOnce.Do(s.cancel)
		terminal.CompletedAt = time.Now().UTC()
		close(s.events)
		s.done <- terminal
		close(s.done)
	}()

	for {
		select {
		case <-ctx.Done():
			terminal.Err = ctx.Err()
			return
		case filterIndex := <-ended:
			failedFilter := request.Query.Filters[filterIndex].Clone()
			terminal.FailedFilterIndex = &filterIndex
			terminal.FailedFilter = &failedFilter
			// Client.Subscribe currently exposes only an event channel, not the
			// relay's CLOSED reason. Once the vendored pool stops hiding CLOSED via
			// auto-resubscribe, that channel closure reaches this terminal path.
			terminal.Err = fmt.Errorf("relay subscription filter %d closed without terminal reason", filterIndex)
			return
		case relayEvent := <-merged:
			event := relayEvent.Event
			raw, err := json.Marshal(&event)
			if err != nil {
				terminal.Err = err
				return
			}
			envelope := SourceEnvelope{
				Relay: request.Relay, Event: &event, Raw: raw,
				Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: request.Query.Stream,
				FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration, ReceivedAt: time.Now().UTC(),
			}
			select {
			case s.events <- envelope:
			default:
				terminal.Reason = indexstore.ReasonSubscriptionOverflow
				terminal.Err = fmt.Errorf("subscription buffer overflow")
				return
			}
		}
	}
}
