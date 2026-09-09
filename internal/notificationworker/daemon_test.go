package notificationworker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
)

type daemonTestRunner struct {
	run       func(context.Context, RunRequest) (RunResult, error)
	runTimers func(context.Context, TimerRunRequest) (TimerRunResult, error)
}

func (r daemonTestRunner) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	return r.run(ctx, request)
}

func (r daemonTestRunner) RunDueTimers(ctx context.Context, request TimerRunRequest) (TimerRunResult, error) {
	if r.runTimers == nil {
		return TimerRunResult{}, nil
	}
	return r.runTimers(ctx, request)
}

type daemonTestFeed struct{ *stubFeed }

func (f daemonTestFeed) ListDueAdapterJobs(context.Context, string, int64, int) ([]indexstore.NotificationAdapterJob, error) {
	return nil, nil
}

func daemonTestConfig() DaemonConfig {
	return DaemonConfig{
		Repository: "30617:" + hex64(0x51) + ":repo", WorkerIdentity: "worker-1",
		Policy:    notification.PolicyPin{Coordinate: "policy", EventID: hex64(0x52)},
		MaxEvents: 10, SourceInterval: time.Hour, TimerInterval: time.Hour,
		AdapterInterval: time.Hour, ShutdownTimeout: time.Second,
		Now: func() time.Time { return time.Unix(1_800_000_000, 0).UTC() },
	}
}

func TestNotificationDaemonCancellationWaitsForInflightPublication(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	runner := daemonTestRunner{run: func(context.Context, RunRequest) (RunResult, error) {
		once.Do(func() { close(started) })
		<-release
		return RunResult{}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	daemon := &Daemon{Runner: runner, Feed: daemonTestFeed{newStubFeed("gen-1")}, Config: daemonTestConfig()}
	go func() { done <- daemon.Run(ctx) }()
	<-started
	cancel()
	select {
	case err := <-done:
		t.Fatalf("daemon exited before in-flight publication completed: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("daemon did not exit after in-flight publication completed")
	}
}

func TestNotificationDaemonPublisherErrorBacksOffAndContinues(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	retried := make(chan struct{})
	runner := daemonTestRunner{run: func(context.Context, RunRequest) (RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return RunResult{}, errors.New("publisher unavailable")
		}
		if calls == 2 {
			close(retried)
		}
		return RunResult{}, nil
	}}
	var eventsMu sync.Mutex
	var events []DaemonEvent
	config := daemonTestConfig()
	config.Backoff = func(int) time.Duration { return time.Millisecond }
	config.Log = func(event DaemonEvent) {
		eventsMu.Lock()
		events = append(events, event)
		eventsMu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	daemon := &Daemon{Runner: runner, Feed: daemonTestFeed{newStubFeed("gen-1")}, Config: config}
	go func() { done <- daemon.Run(ctx) }()
	select {
	case <-retried:
	case err := <-done:
		t.Fatalf("daemon exited on first publisher error: %v", err)
	case <-time.After(time.Second):
		t.Fatal("daemon did not retry publisher error")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	seenError, seenSuccess := false, false
	for _, event := range events {
		if event.Lane == "source" && event.Status == "error" && event.Error == "publisher unavailable" && event.Backoff > 0 {
			seenError = true
		}
		if event.Lane == "source" && event.Status == "ok" {
			seenSuccess = true
		}
	}
	if !seenError || !seenSuccess {
		t.Fatalf("source events = %#v", events)
	}
}
