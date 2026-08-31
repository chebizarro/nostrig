package localdaemon

import (
	"context"
	"fmt"
	"sync"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ObservedSource records transport facts without changing RelaySource semantics.
type ObservedSource struct {
	source indexer.RelaySource
	status *Status
}

func NewObservedSource(source indexer.RelaySource, status *Status) (*ObservedSource, error) {
	if source == nil {
		return nil, fmt.Errorf("relay source is required")
	}
	return &ObservedSource{source: source, status: status}, nil
}

func (source *ObservedSource) Backfill(ctx context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	result, err := source.source.Backfill(ctx, request)
	if source.status != nil {
		source.status.BackfillFinished(request, result, err)
	}
	return result, err
}

func (source *ObservedSource) Subscribe(ctx context.Context, request indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	subscription, err := source.source.Subscribe(ctx, request)
	if err != nil {
		if source.status != nil {
			source.status.SubscriptionTerminal(request, indexer.RelaySessionResult{
				Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
				FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
				Reason: indexstore.ReasonSubscriptionLost,
			})
		}
		return nil, err
	}
	if source.status != nil {
		source.status.Subscribed(request)
	}
	wrapped := &observedSubscription{
		underlying: subscription, request: request, status: source.status,
		done: make(chan indexer.RelaySessionResult, 1),
	}
	go wrapped.observeTerminal()
	return wrapped, nil
}

type observedSubscription struct {
	underlying indexer.RelaySubscription
	request    indexer.SubscribeRequest
	status     *Status
	done       chan indexer.RelaySessionResult
	closeOnce  sync.Once
	closeErr   error
}

func (subscription *observedSubscription) Events() <-chan indexer.SourceEnvelope {
	return subscription.underlying.Events()
}

func (subscription *observedSubscription) Done() <-chan indexer.RelaySessionResult {
	return subscription.done
}

func (subscription *observedSubscription) Close() error {
	subscription.closeOnce.Do(func() { subscription.closeErr = subscription.underlying.Close() })
	return subscription.closeErr
}

func (subscription *observedSubscription) observeTerminal() {
	terminal, ok := <-subscription.underlying.Done()
	if !ok {
		terminal = indexer.RelaySessionResult{
			Relay: subscription.request.Relay, Repository: subscription.request.Repository,
			Stream: subscription.request.Query.Stream, FilterDigest: subscription.request.Query.Digest,
			ScanGeneration: subscription.request.ScanGeneration, Reason: indexstore.ReasonSubscriptionLost,
		}
	}
	if terminal.Reason == "" {
		terminal.Reason = indexstore.ReasonSubscriptionLost
	}
	if subscription.status != nil {
		subscription.status.SubscriptionTerminal(subscription.request, terminal)
	}
	subscription.done <- terminal
	close(subscription.done)
}
