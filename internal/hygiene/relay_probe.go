package hygiene

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// RelayEventFetcher is the narrow relay seam the probe uses. It matches the
// existing client's Fetch signature so no new transport is introduced.
type RelayEventFetcher interface {
	Fetch(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error)
}

// BoundedRelayProbe performs one small, independent, read-only query per relay.
// It never ingests returned events, never subscribes long-term, never
// publishes, and never applies acknowledgement semantics: it answers only
// "did this relay complete a bounded query for this repository".
type BoundedRelayProbe struct {
	Fetcher RelayEventFetcher
}

// Probe queries each relay independently. A successful end-of-stored-events
// with zero matching events still counts as connected: an empty repository is
// not an unreachable relay.
func (p BoundedRelayProbe) Probe(ctx context.Context, request RelayProbeRequest) ([]RelayProbeResult, error) {
	if p.Fetcher == nil {
		return nil, fmt.Errorf("relay fetcher is required")
	}
	relays := sortedUniqueRelays(request.Relays)
	if len(relays) == 0 {
		return []RelayProbeResult{}, nil
	}
	timeout := request.Timeout
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	concurrency := request.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultRelayConcurrency
	}
	if concurrency > len(relays) {
		concurrency = len(relays)
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindOperation)},
		Tags:  gonostr.TagMap{protocol.TagAddress: []string{request.Repository}},
		Limit: 1,
	}

	results := make([]RelayProbeResult, len(relays))
	semaphore := make(chan struct{}, concurrency)
	var group sync.WaitGroup
	for index, relay := range relays {
		group.Add(1)
		go func(index int, relay string) {
			defer group.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			results[index] = probeOneRelay(ctx, p.Fetcher, relay, filter, timeout)
		}(index, relay)
	}
	group.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Relay < results[j].Relay })
	return results, nil
}

func probeOneRelay(ctx context.Context, fetcher RelayEventFetcher, relay string,
	filter gonostr.Filter, timeout time.Duration) RelayProbeResult {
	result := RelayProbeResult{Relay: relay}
	if err := validateRelayURL(relay); err != nil {
		result.Detail = err.Error()
		return result
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	events, err := fetcher.Fetch(probeCtx, []string{relay}, filter)
	if err != nil {
		if len(events) != 0 {
			// The relay demonstrably answered; only the observation failed to
			// complete. Calling that "unreachable" would fail Doctor on a
			// healthy but slow relay.
			result.Connected, result.Events = true, len(events)
			result.Detail = "incomplete observation: " + err.Error()
			return result
		}
		result.Detail = err.Error()
		return result
	}
	result.Connected, result.Events = true, len(events)
	return result
}

func validateRelayURL(relay string) error {
	parsed, err := url.Parse(strings.TrimSpace(relay))
	if err != nil {
		return fmt.Errorf("malformed relay URL: %v", err)
	}
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return fmt.Errorf("relay URL scheme must be ws or wss, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("relay URL has no host")
	}
	return nil
}
