package nostr

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

// scriptedFetcher answers per relay and can be taken down mid-run.
type scriptedFetcher struct {
	mu      sync.Mutex
	events  map[string][]gonostr.Event
	fail    map[string]error
	queried map[string]int
}

func newScriptedFetcher() *scriptedFetcher {
	return &scriptedFetcher{events: map[string][]gonostr.Event{}, fail: map[string]error{}, queried: map[string]int{}}
}

func (f *scriptedFetcher) fetch(_ context.Context, relay string, _ gonostr.Filter) ([]gonostr.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queried[relay]++
	if err := f.fail[relay]; err != nil {
		return append([]gonostr.Event(nil), f.events[relay]...), err
	}
	return append([]gonostr.Event(nil), f.events[relay]...), nil
}

func (f *scriptedFetcher) kill(relay string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[relay] = err
}

func (f *scriptedFetcher) count(relay string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.queried[relay]
}

func fanoutEvent(t *testing.T, content string) gonostr.Event {
	t.Helper()
	return *testEvent(t, content)
}

func newFanoutClient(t *testing.T, fetcher *scriptedFetcher, health *PoolHealth) *Client {
	t.Helper()
	client := &Client{fetchRelay: fetcher.fetch, queryTimeout: 5 * time.Second}
	return client.WithHealth(health)
}

// A relay killed mid-read must not produce phantom completeness. The surviving
// relay's events are usable; the dead relay is reported as an unproven gap.
func TestRelayKilledMidReadLeavesAStatedGapNotCompleteness(t *testing.T) {
	ctx := context.Background()
	fetcher := newScriptedFetcher()
	fetcher.events["wss://a.example"] = []gonostr.Event{fanoutEvent(t, "from a")}
	fetcher.events["wss://b.example"] = []gonostr.Event{fanoutEvent(t, "from b")}
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	client := newFanoutClient(t, fetcher, health)

	fetcher.kill("wss://b.example", &RelayQueryFailure{
		Relay: "wss://b.example", Stage: RelayStageStream, Cause: errors.New("subscription ended before end of stored events"),
	})
	relays := []string{"wss://a.example", "wss://b.example"}
	events, evidence, err := client.FetchManyWithEvidence(ctx, relays, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}})
	if err != nil {
		t.Fatalf("a fan-out one relay proved must still return: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("the surviving relay's events were discarded")
	}

	// The whole point: a usable result set that is explicitly not complete.
	if evidence.Complete() {
		t.Fatalf("evidence=%+v claims pool-wide completeness with a dead relay", evidence)
	}
	if evidence.ProvenRelays != 1 {
		t.Fatalf("proven relays=%d, want exactly the surviving one", evidence.ProvenRelays)
	}
	unproven := evidence.UnprovenRelays()
	if len(unproven) != 1 || unproven[0] != "wss://b.example" {
		t.Fatalf("unproven=%v, want the killed relay", unproven)
	}
	for _, outcome := range evidence.Relays {
		if outcome.Relay != "wss://b.example" {
			continue
		}
		if outcome.Proven || outcome.Stage != RelayStageStream || outcome.Reason != RelayReasonStreamLost {
			t.Fatalf("outcome=%+v, want an unproven stream-lost relay", outcome)
		}
	}
	// And the health machine learned it, so the next read can withhold the
	// timeout rather than paying it again.
	if status := health.Status("wss://b.example"); status.State == RelayConnected {
		t.Fatalf("status=%+v, want the killed relay to stop reading as connected", status)
	}
}

// A relay that answered within a stated bound is a truncation, not an outage:
// it stays unproven for coverage and does not accumulate failure weight as if
// it had refused.
func TestTruncatedRelayIsUnprovenButNotTreatedAsAnOutage(t *testing.T) {
	ctx := context.Background()
	fetcher := newScriptedFetcher()
	fetcher.events["wss://a.example"] = []gonostr.Event{fanoutEvent(t, "from a")}
	fetcher.events["wss://b.example"] = []gonostr.Event{fanoutEvent(t, "from b")}
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	client := newFanoutClient(t, fetcher, health)

	fetcher.kill("wss://b.example", &QueryTruncatedError{
		Relay: "wss://b.example", Reason: TruncatedByPageLimit, EventCount: 1,
	})
	_, evidence, err := client.FetchManyWithEvidence(ctx, []string{"wss://a.example", "wss://b.example"},
		[]gonostr.Filter{{Kinds: []gonostr.Kind{1}}})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if evidence.Complete() {
		t.Fatal("a truncated relay was counted as having proven the filter")
	}
	for _, outcome := range evidence.Relays {
		if outcome.Relay == "wss://b.example" && outcome.Reason != RelayReasonTruncated {
			t.Fatalf("outcome=%+v, want a stated truncation reason", outcome)
		}
	}
	status := health.Status("wss://b.example")
	if status.LastOutcome != OutcomePartial {
		t.Fatalf("status=%+v, want a partial answer rather than a failure", status)
	}
	if status.ConsecutiveFailures != 0 {
		t.Fatalf("status=%+v, a relay that answered must not count as a failed attempt", status)
	}
}

// A pool whose breakers are all open must report an unreachable query, never an
// empty complete result. This is the failure mode a breaker could otherwise
// introduce: silence that looks like an answer.
func TestAllBreakersOpenReportsUnreachableRatherThanEmptyCompleteness(t *testing.T) {
	ctx := context.Background()
	fetcher := newScriptedFetcher()
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	relays := []string{"wss://a.example", "wss://b.example"}
	for _, relay := range relays {
		for i := 0; i < 3; i++ {
			health.Observe(relay, OutcomeFailed, RelayReasonConnectRefused, "refused")
		}
	}
	client := newFanoutClient(t, fetcher, health)

	events, evidence, err := client.FetchManyWithEvidence(ctx, relays, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}})
	if !IsRelayUnreachable(err) {
		t.Fatalf("err=%v, want an unreachable-query refusal", err)
	}
	if len(events) != 0 || evidence.Complete() {
		t.Fatalf("events=%d evidence=%+v, want nothing established", len(events), evidence)
	}
	for _, outcome := range evidence.Relays {
		if outcome.Attempted || outcome.Reason != RelayReasonCircuitOpen {
			t.Fatalf("outcome=%+v, want a withheld attempt with a stated reason", outcome)
		}
	}
	// Withheld means withheld: the transport was never asked.
	for _, relay := range relays {
		if fetcher.count(relay) != 0 {
			t.Fatalf("relay %s was queried despite an open breaker", relay)
		}
	}
	// A withheld relay must be indistinguishable from an outage to the caller's
	// completeness logic, so the caller records the same gap either way.
	var unreachable *RelayUnreachableError
	if !errors.As(err, &unreachable) || !unreachable.NeverConnected() {
		t.Fatalf("err=%v, want a never-connected classification", err)
	}
}

// A relay whose breaker is open is skipped while its healthy neighbours are
// still queried, and the result is usable and explicitly partial.
func TestOpenBreakerSkipsOneRelayWithoutSuppressingTheRest(t *testing.T) {
	ctx := context.Background()
	fetcher := newScriptedFetcher()
	fetcher.events["wss://a.example"] = []gonostr.Event{fanoutEvent(t, "from a")}
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	for i := 0; i < 3; i++ {
		health.Observe("wss://b.example", OutcomeFailed, RelayReasonConnectRefused, "refused")
	}
	client := newFanoutClient(t, fetcher, health)

	events, evidence, err := client.FetchManyWithEvidence(ctx,
		[]string{"wss://a.example", "wss://b.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events=%d, want the healthy relay's contribution", len(events))
	}
	if evidence.Complete() || evidence.ProvenRelays != 1 {
		t.Fatalf("evidence=%+v, want one proven relay and an incomplete pool", evidence)
	}
	if fetcher.count("wss://b.example") != 0 {
		t.Fatal("the relay with an open breaker was queried anyway")
	}
	if fetcher.count("wss://a.example") != 1 {
		t.Fatal("the healthy relay was not queried")
	}
}

// Every relay failure stage maps to exactly one health reason, in both
// directions, so a stage added later cannot silently fall through to a default
// that means something else.
func TestRelayStageReasonMappingIsTotalAndDistinct(t *testing.T) {
	stages := []RelayFailureStage{RelayStageConnect, RelayStageSubscribe, RelayStageStream, RelayStageClosed}
	seen := map[RelayReason]RelayFailureStage{}
	for _, stage := range stages {
		reason := reasonForStage(stage)
		if reason == "" {
			t.Fatalf("stage %q maps to no reason", stage)
		}
		valid := false
		for _, candidate := range RelayReasons() {
			if candidate == reason {
				valid = true
			}
		}
		if !valid {
			t.Fatalf("stage %q maps to %q, which is not in the reason vocabulary", stage, reason)
		}
		if previous, duplicate := seen[reason]; duplicate {
			t.Fatalf("stages %q and %q both map to %q, so the reason cannot say which happened",
				previous, stage, reason)
		}
		seen[reason] = stage
	}
}

// A publish failure classifies into the shared vocabulary rather than being
// recorded as an undifferentiated error.
func TestPublishFailureReasonsAreClassified(t *testing.T) {
	cases := map[string]struct {
		err  error
		want RelayReason
	}{
		"deadline":  {context.DeadlineExceeded, RelayReasonTimeout},
		"cancelled": {context.Canceled, RelayReasonTimeout},
		"refused":   {fmt.Errorf("dial tcp: connection refused"), RelayReasonConnectRefused},
		"rejected":  {fmt.Errorf("relay said blocked: pubkey not allowed"), RelayReasonPublishRejected},
		"rate":      {fmt.Errorf("rate-limited: slow down"), RelayReasonPublishRejected},
		"none":      {nil, RelayReasonProven},
		// A transport error that merely contains a rejection word is not a
		// rejection: only NIP-01's machine-readable prefixes are.
		"lookalike": {fmt.Errorf("parse relay url: invalid host"), RelayReasonConnectRefused},
	}
	for name, testCase := range cases {
		if got := publishFailureReason(testCase.err); got != testCase.want {
			t.Errorf("%s: reason=%q, want %q", name, got, testCase.want)
		}
	}
}
