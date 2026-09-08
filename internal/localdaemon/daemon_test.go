package localdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

const daemonTestRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:daemon-test"

type daemonFakeSource struct {
	mu        sync.Mutex
	backfills int
	subs      int
	immediate bool
	active    []*daemonFakeSubscription
}

func (source *daemonFakeSource) Backfill(_ context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	source.mu.Lock()
	source.backfills++
	source.mu.Unlock()
	return indexer.BackfillResult{Session: indexer.RelaySessionResult{
		Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
		FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
		LowerBound: request.LowerBound, UpperBound: request.UpperBound, CompletedAt: time.Now().UTC(),
	}}, nil
}

func (source *daemonFakeSource) Subscribe(ctx context.Context, request indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	subscription := &daemonFakeSubscription{
		events: make(chan indexer.SourceEnvelope), done: make(chan indexer.RelaySessionResult, 1),
		terminal: indexer.RelaySessionResult{
			Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
			FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration,
			Reason: indexstore.ReasonSubscriptionLost,
		},
	}
	source.mu.Lock()
	source.subs++
	source.active = append(source.active, subscription)
	immediate := source.immediate
	source.mu.Unlock()
	if immediate {
		subscription.terminate()
	} else {
		go func() {
			<-ctx.Done()
			subscription.terminate()
		}()
	}
	return subscription, nil
}

func (source *daemonFakeSource) terminateOne() bool {
	source.mu.Lock()
	defer source.mu.Unlock()
	for _, subscription := range source.active {
		if !subscription.closed() {
			subscription.terminate()
			return true
		}
	}
	return false
}

func (source *daemonFakeSource) counts() (int, int) {
	source.mu.Lock()
	defer source.mu.Unlock()
	return source.backfills, source.subs
}

type daemonFakeSubscription struct {
	events   chan indexer.SourceEnvelope
	done     chan indexer.RelaySessionResult
	terminal indexer.RelaySessionResult
	once     sync.Once
	mu       sync.Mutex
	isClosed bool
}

func (subscription *daemonFakeSubscription) Events() <-chan indexer.SourceEnvelope {
	return subscription.events
}
func (subscription *daemonFakeSubscription) Done() <-chan indexer.RelaySessionResult {
	return subscription.done
}
func (subscription *daemonFakeSubscription) Close() error {
	subscription.terminate()
	return nil
}
func (subscription *daemonFakeSubscription) terminate() {
	subscription.once.Do(func() {
		subscription.mu.Lock()
		subscription.isClosed = true
		subscription.mu.Unlock()
		close(subscription.events)
		subscription.terminal.CompletedAt = time.Now().UTC()
		subscription.done <- subscription.terminal
		close(subscription.done)
	})
}
func (subscription *daemonFakeSubscription) closed() bool {
	subscription.mu.Lock()
	defer subscription.mu.Unlock()
	return subscription.isClosed
}

// The daemon holds one live session per query in the read-side plan: one
// operations stream, one checkpoint stream, and one per repository-anchored
// entity round -- the landed shared-state round, the owner-keyed notification
// round, the intake round, and the template round. The count is asserted rather than derived
// because a session that silently stopped being maintained is exactly the
// failure readiness exists to surface.
func TestRunMaintainsOneSessionPerPlannedStreamDegradesReadinessAndCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	relay := "wss://example.com"
	source := &daemonFakeSource{}
	status := NewStatus(StatusConfig{
		Repository: daemonTestRepository, WorkspacePath: "/private/workspace/path", IndexPath: "/private/workspace/path/.manifest/index.db",
		SignerReferenceConfigured: true, LivenessStaleAfter: time.Second,
	}, store)
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, Config{
			Repository: daemonTestRepository, Relays: []string{relay}, IndexPath: "index.db",
			RetryBase: time.Second, RetryMax: time.Second, HeartbeatInterval: 10 * time.Millisecond,
		}, Dependencies{Store: store, Relay: source, Status: status, Jitter: func(value time.Duration) time.Duration { return value }})
	}()

	waitFor(t, 3*time.Second, func() bool {
		_ = status.Refresh(context.Background())
		snapshot := status.Snapshot()
		// Operations, checkpoints, and the seven repository-anchored entity rounds:
		// shared state, notification state, intake, templates, identity authority,
		// identity bindings, enforcement (abuse budget + retention policy).
		return snapshot.Ready && snapshot.ActiveSubscriptions == 9
	})
	waitFor(t, 3*time.Second, func() bool {
		backfills, subscriptions := source.counts()
		return backfills == 18 && subscriptions == 9
	})
	waitFor(t, 3*time.Second, func() bool {
		_ = status.Refresh(context.Background())
		return status.Snapshot().Ready
	})

	handler := NewHandler(status)
	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("ready status=%d body=%s", ready.Code, ready.Body.String())
	}
	statusResponse := httptest.NewRecorder()
	handler.ServeHTTP(statusResponse, httptest.NewRequest(http.MethodGet, "/status", nil))
	var snapshot Snapshot
	if err := json.Unmarshal(statusResponse.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	serialized := statusResponse.Body.String()
	for _, secret := range []string{"/private/workspace/path"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("status leaked %q: %s", secret, serialized)
		}
	}
	if !snapshot.SignerReferenceConfigured || snapshot.WorkspaceID == "" || snapshot.IndexID == "" || snapshot.ConfiguredSessions != 9 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	metrics := httptest.NewRecorder()
	handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(metrics.Body.String(), "password") || !strings.Contains(metrics.Body.String(), "manifest_daemon_active_subscriptions 9") {
		t.Fatalf("metrics=%s", metrics.Body.String())
	}

	if !source.terminateOne() {
		t.Fatal("no active subscription to terminate")
	}
	waitFor(t, time.Second, func() bool { return status.Snapshot().ActiveSubscriptions == 8 })
	degraded := httptest.NewRecorder()
	handler.ServeHTTP(degraded, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if degraded.Code != http.StatusServiceUnavailable {
		t.Fatalf("degraded readiness=%d body=%s", degraded.Code, degraded.Body.String())
	}
	live := httptest.NewRecorder()
	handler.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if live.Code != http.StatusOK {
		t.Fatalf("liveness=%d body=%s", live.Code, live.Body.String())
	}

	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("run error=%v", err)
	}
	for _, session := range status.Snapshot().Sessions {
		if session.State != SessionStopped || session.Connected {
			t.Fatalf("session after cancellation=%#v", session)
		}
	}
}

func TestRunReconnectsWithBoundedBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	source := &daemonFakeSource{immediate: true}
	status := NewStatus(StatusConfig{Repository: daemonTestRepository, IndexPath: "index.db"}, store)
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, Config{
			Repository: daemonTestRepository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
			RetryBase: time.Millisecond, RetryMax: 4 * time.Millisecond, HeartbeatInterval: time.Millisecond,
		}, Dependencies{Store: store, Relay: source, Status: status, Jitter: func(value time.Duration) time.Duration { return value }})
	}()
	waitFor(t, 3*time.Second, func() bool { return status.Snapshot().Counters.Reconnects >= 6 })
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("run error=%v", err)
	}
	_, subscriptions := source.counts()
	if subscriptions < 6 {
		t.Fatalf("subscriptions=%d", subscriptions)
	}
}

func TestStatusRequestsDoNotMaskStaleSupervisorHeartbeat(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	status := NewStatus(StatusConfig{
		Repository: daemonTestRepository, IndexPath: "index.db", LivenessStaleAfter: time.Second,
		Now: func() time.Time { return now },
	}, nil)
	handler := NewHandler(status)
	now = now.Add(2 * time.Second)

	statusResponse := httptest.NewRecorder()
	handler.ServeHTTP(statusResponse, httptest.NewRequest(http.MethodGet, "/status", nil))
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("status code=%d", statusResponse.Code)
	}
	live := httptest.NewRecorder()
	handler.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if live.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale liveness code=%d body=%s", live.Code, live.Body.String())
	}
	status.Beat()
	live = httptest.NewRecorder()
	handler.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if live.Code != http.StatusOK {
		t.Fatalf("restored liveness code=%d body=%s", live.Code, live.Body.String())
	}
}

func TestRedactRelayURLRemovesCredentialsQueryFragmentAndPath(t *testing.T) {
	redacted := RedactRelayURL("wss://user:password@example.com/private?token=secret#fragment")
	for _, secret := range []string{"user", "password", "private", "token", "secret", "fragment"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("redacted relay leaked %q: %s", secret, redacted)
		}
	}
	if !strings.HasPrefix(redacted, "wss://example.com/") {
		t.Fatalf("redacted relay=%s", redacted)
	}
}

func TestRetryDelayAndResourceBounds(t *testing.T) {
	identity := func(value time.Duration) time.Duration { return value }
	for attempt, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute} {
		if got := retryDelay(time.Second, time.Minute, attempt+1, identity); got != want {
			t.Fatalf("attempt=%d got=%s want=%s", attempt+1, got, want)
		}
	}
	if got := retryDelay(time.Second, time.Minute, 1, func(time.Duration) time.Duration { return 0 }); got != 800*time.Millisecond {
		t.Fatalf("low jitter=%s", got)
	}
	if got := retryDelay(time.Minute, time.Minute, 1, func(time.Duration) time.Duration { return 2 * time.Minute }); got != time.Minute {
		t.Fatalf("capped jitter=%s", got)
	}
	tooMany := make([]string, 17)
	for index := range tooMany {
		tooMany[index] = "wss://relay" + string(rune('a'+index)) + ".example"
	}
	if _, err := normalizeConfig(Config{Repository: daemonTestRepository, Relays: tooMany}); err == nil {
		t.Fatal("expected relay resource bound error")
	}
	if _, err := normalizeConfig(Config{Repository: daemonTestRepository, Relays: []string{"wss://relay.example"}, SubscriptionBuffer: MaxSubscriptionBuffer + 1}); err == nil {
		t.Fatal("expected subscription buffer resource bound error")
	}
}

func TestObservedSourceRecordsConnectionOnlyAfterSubscribeSuccess(t *testing.T) {
	query, err := indexer.OperationFilters(daemonTestRepository, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	status := NewStatus(StatusConfig{Repository: daemonTestRepository, IndexPath: "index.db"}, nil)
	status.RegisterSession("wss://relay.example", query)
	source := &daemonFakeSource{}
	observed, err := NewObservedSource(source, status)
	if err != nil {
		t.Fatal(err)
	}
	subscription, err := observed.Subscribe(context.Background(), indexer.SubscribeRequest{
		Relay: "wss://relay.example", Repository: daemonTestRepository, Query: query, BufferSize: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot := status.Snapshot(); snapshot.ActiveSubscriptions != 1 || !snapshot.Sessions[0].Connected {
		t.Fatalf("subscribed snapshot=%#v", snapshot)
	}
	source.terminateOne()
	waitFor(t, time.Second, func() bool { return status.Snapshot().ActiveSubscriptions == 0 })
	terminal := <-subscription.Done()
	if terminal.Reason != indexstore.ReasonSubscriptionLost {
		t.Fatalf("terminal=%#v", terminal)
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
