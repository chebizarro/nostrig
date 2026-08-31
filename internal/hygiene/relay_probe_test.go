package hygiene

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type fakeFetcher struct {
	mu       sync.Mutex
	relays   []string
	filters  []gonostr.Filter
	inFlight int
	peak     int
	respond  func(relay string) ([]*gonostr.Event, error)
	deadline map[string]time.Duration
}

func (f *fakeFetcher) Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	f.mu.Lock()
	f.relays = append(f.relays, relays...)
	f.filters = append(f.filters, filter)
	f.inFlight++
	if f.inFlight > f.peak {
		f.peak = f.inFlight
	}
	if deadline, ok := ctx.Deadline(); ok {
		if f.deadline == nil {
			f.deadline = map[string]time.Duration{}
		}
		f.deadline[relays[0]] = time.Until(deadline).Round(time.Second)
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}()
	// Give the scheduler a chance to overlap probes so the concurrency bound is
	// actually observable.
	time.Sleep(5 * time.Millisecond)
	if f.respond == nil {
		return nil, nil
	}
	return f.respond(relays[0])
}

func TestBoundedRelayProbeTreatsEmptyResultsAsConnected(t *testing.T) {
	fetcher := &fakeFetcher{}
	results, err := BoundedRelayProbe{Fetcher: fetcher}.Probe(context.Background(),
		RelayProbeRequest{Repository: fakeRepository, Relays: []string{"wss://b.example", "wss://a.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Relay != "wss://a.example" || results[1].Relay != "wss://b.example" {
		t.Fatalf("results must be sorted by relay: %#v", results)
	}
	for _, result := range results {
		if !result.Connected || result.Events != 0 {
			t.Fatalf("a completed query with zero events is still connected: %#v", result)
		}
	}
	// The probe must stay a bounded, repository-scoped, single-event query.
	for _, filter := range fetcher.filters {
		if filter.Limit != 1 || len(filter.Kinds) != 1 || filter.Kinds[0] != gonostr.Kind(protocol.KindOperation) {
			t.Fatalf("probe filter is not bounded: %#v", filter)
		}
		if got := filter.Tags[protocol.TagAddress]; len(got) != 1 || got[0] != fakeRepository {
			t.Fatalf("probe filter is not repository scoped: %#v", filter)
		}
	}
}

func TestBoundedRelayProbeMarksFailuresPerRelay(t *testing.T) {
	fetcher := &fakeFetcher{respond: func(relay string) ([]*gonostr.Event, error) {
		if relay == "wss://down.example" {
			return nil, errors.New("dial tcp: connection refused")
		}
		return []*gonostr.Event{{}}, nil
	}}
	results, err := BoundedRelayProbe{Fetcher: fetcher}.Probe(context.Background(), RelayProbeRequest{
		Repository: fakeRepository,
		Relays:     []string{"wss://up.example", "wss://down.example", "http://wrong-scheme.example", "://malformed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	byRelay := map[string]RelayProbeResult{}
	for _, result := range results {
		byRelay[result.Relay] = result
	}
	if up := byRelay["wss://up.example"]; !up.Connected || up.Events != 1 {
		t.Fatalf("up relay=%#v", up)
	}
	if down := byRelay["wss://down.example"]; down.Connected || down.Detail == "" {
		t.Fatalf("down relay=%#v", down)
	}
	for _, relay := range []string{"http://wrong-scheme.example", "://malformed"} {
		if result := byRelay[relay]; result.Connected || result.Detail == "" {
			t.Fatalf("malformed relay %s = %#v", relay, result)
		}
	}
	// A malformed URL must never reach the transport.
	for _, queried := range fetcher.relays {
		if queried == "http://wrong-scheme.example" || queried == "://malformed" {
			t.Fatalf("probe dialled an invalid relay URL %q", queried)
		}
	}
}

func TestBoundedRelayProbeBoundsConcurrencyAndPerRelayTimeout(t *testing.T) {
	fetcher := &fakeFetcher{}
	relays := []string{"wss://a.example", "wss://b.example", "wss://c.example", "wss://d.example", "wss://e.example", "wss://f.example"}
	results, err := BoundedRelayProbe{Fetcher: fetcher}.Probe(context.Background(), RelayProbeRequest{
		Repository: fakeRepository, Relays: relays, Concurrency: 2, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(relays) {
		t.Fatalf("results=%#v", results)
	}
	if fetcher.peak > 2 {
		t.Fatalf("peak concurrency = %d, want at most 2", fetcher.peak)
	}
	for relay, remaining := range fetcher.deadline {
		if remaining != 3*time.Second {
			t.Fatalf("relay %s deadline = %s, want 3s", relay, remaining)
		}
	}
	sorted := make([]string, len(results))
	for index, result := range results {
		sorted[index] = result.Relay
	}
	if !sort.StringsAreSorted(sorted) {
		t.Fatalf("results are not sorted: %v", sorted)
	}
}

func TestBoundedRelayProbeRequiresAFetcherAndHandlesNoRelays(t *testing.T) {
	if _, err := (BoundedRelayProbe{}).Probe(context.Background(), RelayProbeRequest{Relays: []string{"wss://a.example"}}); err == nil {
		t.Fatal("a nil fetcher was accepted")
	}
	results, err := BoundedRelayProbe{Fetcher: &fakeFetcher{}}.Probe(context.Background(), RelayProbeRequest{})
	if err != nil || len(results) != 0 {
		t.Fatalf("results=%#v err=%v", results, err)
	}
}

func TestBoundedRelayProbePropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := BoundedRelayProbe{Fetcher: &fakeFetcher{}}.Probe(ctx,
		RelayProbeRequest{Repository: fakeRepository, Relays: []string{"wss://a.example"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}

func TestBoundedRelayProbeTreatsPartialResultsWithEventsAsConnected(t *testing.T) {
	fetcher := &fakeFetcher{respond: func(string) ([]*gonostr.Event, error) {
		// A relay that answered but did not reach end-of-stored-events is
		// demonstrably reachable, so it must not be reported as unreachable.
		return []*gonostr.Event{{}}, errors.New("nostr fetch incomplete after 1 event(s): context deadline exceeded")
	}}
	results, err := BoundedRelayProbe{Fetcher: fetcher}.Probe(context.Background(),
		RelayProbeRequest{Repository: fakeRepository, Relays: []string{"wss://slow.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].Connected || results[0].Events != 1 {
		t.Fatalf("results=%#v", results)
	}
	if !strings.Contains(results[0].Detail, "incomplete observation") {
		t.Fatalf("a partial observation must stay visible in the detail: %q", results[0].Detail)
	}
}

func TestBoundedRelayProbeTreatsPartialResultsWithoutEventsAsUnreachable(t *testing.T) {
	fetcher := &fakeFetcher{respond: func(string) ([]*gonostr.Event, error) {
		return nil, errors.New("context deadline exceeded")
	}}
	results, err := BoundedRelayProbe{Fetcher: fetcher}.Probe(context.Background(),
		RelayProbeRequest{Repository: fakeRepository, Relays: []string{"wss://dead.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Connected {
		t.Fatalf("results=%#v", results)
	}
}
