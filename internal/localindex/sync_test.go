package localindex

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

type fakeRelaySource struct {
	mu       sync.Mutex
	requests []indexer.BackfillRequest
	backfill func(indexer.BackfillRequest) (indexer.BackfillResult, error)
}

func (f *fakeRelaySource) Backfill(_ context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	if f.backfill == nil {
		return indexer.BackfillResult{}, nil
	}
	return f.backfill(request)
}

func (f *fakeRelaySource) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	return nil, errors.New("not used")
}

func TestRefreshCancellationStopsSubsequentScansAndCompatibility(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	compatibilityCalls := 0
	source := &fakeRelaySource{backfill: func(indexer.BackfillRequest) (indexer.BackfillResult, error) {
		cancel()
		return indexer.BackfillResult{}, nil
	}}
	report, err := Refresh(ctx, testConfig(), Dependencies{Store: store, Relay: source, Compatibility: func(context.Context) (CompatibilityReport, error) {
		compatibilityCalls++
		return CompatibilityReport{}, nil
	}})
	if !errors.Is(err, context.Canceled) || !report.Incomplete || compatibilityCalls != 0 || len(report.Scans) != 1 {
		t.Fatalf("report=%#v calls=%d err=%v", report, compatibilityCalls, err)
	}
}

func testConfig() Config {
	return Config{
		Repository: "30617:" + gonostr.Generate().Public().Hex() + ":repo",
		Relays:     []string{"wss://b.example", "wss://a.example"}, IndexPath: "index.db",
		UpperBound: 100, MaxEvents: 100,
	}
}

func TestRefreshScansDeterministicallyRebuildsAndThenRunsCompatibility(t *testing.T) {
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := &fakeRelaySource{}
	compatibilityCalls := 0
	dependencies := Dependencies{
		Store: store, Relay: source, Now: func() time.Time { return time.Unix(200, 0).UTC() },
		Compatibility: func(context.Context) (CompatibilityReport, error) {
			compatibilityCalls++
			return CompatibilityReport{TaskCount: 2, EventCount: 3, CachePath: ".manifest/task-cache.jsonl"}, nil
		},
	}
	config := testConfig()
	report, err := Refresh(ctx, config, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if report.Schema != ReportSchemaV1 || report.Incomplete || !report.Rebuild.Activated || report.ActiveGeneration == "" {
		t.Fatalf("report=%#v", report)
	}
	// Two relays times nine queries: operations, checkpoints, and the seven
	// repository-anchored entity rounds (shared state, notification state,
	// intake, templates, identity authority, identity bindings, enforcement).
	if report.Compatibility.State != CompatibilityUpdated || compatibilityCalls != 1 || len(report.Scans) != 18 {
		t.Fatalf("compatibility=%#v calls=%d scans=%d", report.Compatibility, compatibilityCalls, len(report.Scans))
	}
	source.mu.Lock()
	requests := append([]indexer.BackfillRequest(nil), source.requests...)
	source.mu.Unlock()
	wantRelays := []string{"wss://a.example", "wss://b.example"}
	// Seven entity rounds, not one: the landed shared-state round, the
	// owner-keyed notification round, the intake round, the template round, the
	// two identity rounds, and the enforcement round. They are separate
	// FilterSets so the landed round's digest -- and therefore its cursor and its
	// coverage row -- does not move when a family is added beside it.
	wantStreams := []indexstore.RelayStream{
		indexstore.RelayStreamOperations, indexstore.RelayStreamCheckpoints,
		indexstore.RelayStreamEntities, indexstore.RelayStreamEntities,
		indexstore.RelayStreamEntities, indexstore.RelayStreamEntities,
		indexstore.RelayStreamEntities, indexstore.RelayStreamEntities,
		indexstore.RelayStreamEntities,
	}
	perRelay := len(wantStreams)
	for index, request := range requests {
		if request.Relay != wantRelays[index/perRelay] || request.Query.Stream != wantStreams[index%perRelay] || request.UpperBound != config.UpperBound {
			t.Fatalf("request[%d]=%#v", index, request)
		}
	}

	second, err := Refresh(ctx, config, dependencies)
	if err != nil || !second.Rebuild.Activated || compatibilityCalls != 2 {
		t.Fatalf("second=%#v calls=%d err=%v", second, compatibilityCalls, err)
	}
}

func TestRefreshPersistsPartialEvidenceAndGatesCompatibility(t *testing.T) {
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := &fakeRelaySource{backfill: func(request indexer.BackfillRequest) (indexer.BackfillResult, error) {
		if request.Query.Stream == indexstore.RelayStreamCheckpoints {
			return indexer.BackfillResult{}, errors.New("relay unavailable")
		}
		return indexer.BackfillResult{}, nil
	}}
	compatibilityCalls := 0
	config := testConfig()
	report, err := Refresh(ctx, config, Dependencies{Store: store, Relay: source, Compatibility: func(context.Context) (CompatibilityReport, error) {
		compatibilityCalls++
		return CompatibilityReport{}, nil
	}})
	if !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("error=%v, want ErrHistoryIncomplete", err)
	}
	if !report.Incomplete || report.Compatibility.State != CompatibilityNotUpdatedIncomplete || compatibilityCalls != 0 || !report.Rebuild.Activated {
		t.Fatalf("report=%#v calls=%d", report, compatibilityCalls)
	}
	if report.Coverage.State == indexstore.CompletenessComplete || len(report.Coverage.OpenGaps) == 0 {
		t.Fatalf("coverage=%#v", report.Coverage)
	}

	config.AllowIncomplete = true
	report, err = Refresh(ctx, config, Dependencies{Store: store, Relay: source})
	if err != nil || !report.Incomplete || report.Compatibility.State != CompatibilityNotUpdatedIncomplete {
		t.Fatalf("qualified report=%#v err=%v", report, err)
	}
}
