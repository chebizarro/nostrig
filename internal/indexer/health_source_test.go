package indexer

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	internalnostr "github.com/chebizarro/nostrig/internal/nostr"
)

type scriptedRelaySource struct {
	events    map[string][]SourceEnvelope
	fail      map[string]error
	truncated map[string]bool
	calls     map[string]int
}

func newScriptedRelaySource() *scriptedRelaySource {
	return &scriptedRelaySource{
		events: map[string][]SourceEnvelope{}, fail: map[string]error{},
		truncated: map[string]bool{}, calls: map[string]int{},
	}
}

func (s *scriptedRelaySource) Backfill(_ context.Context, request BackfillRequest) (BackfillResult, error) {
	s.calls[request.Relay]++
	session := RelaySessionResult{
		Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
		FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
		CompletedAt: time.Unix(1_800_000_000, 0).UTC(),
	}
	if s.truncated[request.Relay] {
		session.Truncated = true
		session.Reason = indexstore.ReasonPageLimit
		return BackfillResult{Events: s.events[request.Relay], Session: session}, nil
	}
	if err := s.fail[request.Relay]; err != nil {
		session.Err = err
		return BackfillResult{Session: session}, err
	}
	return BackfillResult{Events: s.events[request.Relay], Session: session}, nil
}

func (s *scriptedRelaySource) Subscribe(context.Context, SubscribeRequest) (RelaySubscription, error) {
	return nil, errors.New("unexpected subscription")
}

func newHealthForTest(t *testing.T, now func() time.Time) *internalnostr.PoolHealth {
	t.Helper()
	health, err := internalnostr.NewPoolHealth(internalnostr.HealthOptions{
		FailureLimit: 2, DecayHalfLife: time.Minute, BaseCooldown: 30 * time.Second,
		Now: now, Jitter: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	return health
}

// A relay whose breaker is open must leave the same open coverage gap a refused
// connection would have left. A breaker that suppressed the gap would be a
// breaker that manufactured completeness.
func TestWithheldScanRecordsTheSameGapAnOutageWould(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0).UTC()
	source := newScriptedRelaySource()
	source.fail["wss://dead.example"] = &internalnostr.RelayUnreachableError{
		Relays: []string{"wss://dead.example"},
		Failures: []*internalnostr.RelayQueryFailure{{
			Relay: "wss://dead.example", Stage: internalnostr.RelayStageConnect,
			Cause: errors.New("connection refused"),
		}},
	}
	health := newHealthForTest(t, func() time.Time { return now })
	gated := HealthGatedSource{Source: source, Health: health, Now: func() time.Time { return now }}
	indexer, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, gated, nil)

	filters, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	stream := RepositoryStream{
		Repository: testRepository, Relay: "wss://dead.example", Query: filters,
		UpperBound: 1_900_000_000, ScanGeneration: "scan-1",
	}

	// Two real outages trip the breaker.
	outageGaps := 0
	for i := 0; i < 2; i++ {
		result, scanErr := indexer.BackfillStream(ctx, stream)
		if scanErr == nil {
			t.Fatal("an unreachable relay reported a proven scan")
		}
		if result.Coverage.NetworkState == indexstore.CompletenessComplete {
			t.Fatalf("coverage=%+v, want withheld completeness", result.Coverage)
		}
		outageGaps = len(result.Coverage.OpenGapIDs)
	}
	if outageGaps == 0 {
		t.Fatal("an outage recorded no open gap")
	}
	callsBefore := source.calls["wss://dead.example"]

	// The third scan is withheld by the breaker. It must be indistinguishable to
	// the index from the two that preceded it.
	result, scanErr := indexer.BackfillStream(ctx, stream)
	if scanErr == nil {
		t.Fatal("a withheld scan reported success")
	}
	if source.calls["wss://dead.example"] != callsBefore {
		t.Fatal("the breaker did not withhold the transport call")
	}
	if result.Coverage.NetworkState == indexstore.CompletenessComplete {
		t.Fatalf("coverage=%+v, want a withheld scan to withhold completeness", result.Coverage)
	}
	if result.Coverage.Reason != indexstore.ReasonRelayUnreachable {
		t.Fatalf("reason=%q, want %q", result.Coverage.Reason, indexstore.ReasonRelayUnreachable)
	}
	if len(result.Coverage.OpenGapIDs) != outageGaps {
		t.Fatalf("gaps=%d, want the same %d an outage records", len(result.Coverage.OpenGapIDs), outageGaps)
	}

	// The gap is durable and readable from the index, not just from the result.
	coverage, gaps := readCoverage(t, ctx, store, testRepository)
	if len(gaps) == 0 {
		t.Fatal("the index holds no open gap for the withheld relay")
	}
	state, reason := indexstore.AggregateCoverage(coverage, gaps)
	if state == indexstore.CompletenessComplete {
		t.Fatalf("aggregate=%s/%s, want an incomplete repository", state, reason)
	}
}

// The digest-is-cursor rule: a disconnect updates the coverage row the filter
// digest already identifies. It never mints a new one, so a flapping relay
// cannot accumulate a fresh gap per disconnect and strand the old ones.
func TestDisconnectUpdatesTheExistingCoverageDigestRatherThanMintingOne(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0).UTC()
	clock := func() time.Time { return now }
	source := newScriptedRelaySource()
	health := newHealthForTest(t, clock)
	gated := HealthGatedSource{Source: source, Health: health, Now: clock}
	indexer, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, gated, nil)

	filters, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	stream := RepositoryStream{
		Repository: testRepository, Relay: "wss://flaky.example", Query: filters,
		UpperBound: 1_900_000_000, ScanGeneration: "scan-1",
	}
	if _, err := indexer.BackfillStream(ctx, stream); err != nil {
		t.Fatalf("healthy scan: %v", err)
	}
	coverage, gaps := readCoverage(t, ctx, store, testRepository)
	if len(coverage) != 1 || len(gaps) != 0 {
		t.Fatalf("coverage=%d gaps=%d after a proven scan, want one row and no gaps", len(coverage), len(gaps))
	}
	digest := coverage[0].Key.FilterDigest

	source.fail["wss://flaky.example"] = errors.New("subscription ended before end of stored events")
	for i := 0; i < 2; i++ {
		if _, err := indexer.BackfillStream(ctx, stream); err == nil {
			t.Fatal("a lost stream reported a proven scan")
		}
	}
	coverage, gaps = readCoverage(t, ctx, store, testRepository)
	if len(coverage) != 1 {
		t.Fatalf("coverage rows=%d, want the one digest still identifying this query", len(coverage))
	}
	if coverage[0].Key.FilterDigest != digest {
		t.Fatalf("digest moved from %s to %s: a disconnect minted a new cursor identity", digest, coverage[0].Key.FilterDigest)
	}
	if len(gaps) != 1 {
		t.Fatalf("gaps=%d, want exactly one open gap for one relay and one filter", len(gaps))
	}

	// Recovery closes that same gap rather than leaving it stranded. The two
	// disconnects tripped the breaker, so the clock advances past its cooldown:
	// recovery is a real half-open probe, not a breaker that was never armed.
	delete(source.fail, "wss://flaky.example")
	now = now.Add(2 * time.Minute)
	if _, err := indexer.BackfillStream(ctx, stream); err != nil {
		t.Fatalf("recovery scan: %v", err)
	}
	coverage, gaps = readCoverage(t, ctx, store, testRepository)
	if len(gaps) != 0 {
		t.Fatalf("gaps=%d after recovery, want the gap closed by replacement evidence", len(gaps))
	}
	if coverage[0].NetworkState != indexstore.CompletenessComplete {
		t.Fatalf("coverage=%+v, want complete after a proven replacement scan", coverage[0])
	}
}

// A truncated scan is a partial answer: it qualifies coverage without counting
// as an outage against the relay.
func TestTruncatedScanIsPartialNotAnOutage(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0).UTC()
	source := newScriptedRelaySource()
	source.truncated["wss://bounded.example"] = true
	health := newHealthForTest(t, func() time.Time { return now })
	gated := HealthGatedSource{Source: source, Health: health, Now: func() time.Time { return now }}
	indexer, _ := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, gated, nil)

	filters, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := indexer.BackfillStream(ctx, RepositoryStream{
			Repository: testRepository, Relay: "wss://bounded.example", Query: filters,
			UpperBound: 1_900_000_000, ScanGeneration: fmt.Sprintf("scan-%d", i),
		}); err != nil {
			t.Fatalf("truncated scan %d: %v", i, err)
		}
	}
	status := health.Status("wss://bounded.example")
	if !status.Admitted() {
		t.Fatalf("status=%+v, want a relay that keeps answering to keep being asked", status)
	}
	if status.LastOutcome != internalnostr.OutcomePartial {
		t.Fatalf("status=%+v, want a partial outcome", status)
	}
	if source.calls["wss://bounded.example"] != 4 {
		t.Fatalf("calls=%d, want every truncated scan attempted", source.calls["wss://bounded.example"])
	}
}

// Every coverage reason a relay scan can produce maps to exactly one health
// reason, and every mapped health reason is in the vocabulary. A default that
// quietly absorbed a new coverage reason would report the wrong thing about a
// relay forever.
func TestHealthReasonMappingIsTotal(t *testing.T) {
	vocabulary := map[internalnostr.RelayReason]bool{}
	for _, reason := range internalnostr.RelayReasons() {
		vocabulary[reason] = true
	}
	for _, coverage := range ScanCoverageReasons() {
		mapped := HealthReasonForCoverage(coverage)
		if mapped == "" {
			t.Errorf("coverage reason %q maps to nothing", coverage)
			continue
		}
		if !vocabulary[mapped] {
			t.Errorf("coverage reason %q maps to %q, which is not a health reason", coverage, mapped)
		}
	}
	// The two vocabularies are separate on purpose, and the bridge must not
	// silently claim a coverage reason means the relay proved something.
	for _, coverage := range ScanCoverageReasons() {
		if HealthReasonForCoverage(coverage) == internalnostr.RelayReasonProven {
			t.Errorf("coverage reason %q maps to proven, which no failure reason may", coverage)
		}
	}
}

func readCoverage(t *testing.T, ctx context.Context, store indexstore.Store, repository string) ([]indexstore.Coverage, []indexstore.CoverageGap) {
	t.Helper()
	var coverage []indexstore.Coverage
	var gaps []indexstore.CoverageGap
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		coverage, err = tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err = tx.OpenGaps(ctx, repository)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return coverage, gaps
}
