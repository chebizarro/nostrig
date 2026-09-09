package notificationworker

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type daemonLaneFeed struct {
	*stubFeed
	mu sync.Mutex
}

func (f *daemonLaneFeed) ListDueAdapterJobs(context.Context, string, int64, int) ([]indexstore.NotificationAdapterJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]indexstore.NotificationAdapterJob(nil), f.jobs...), nil
}

func (f *daemonLaneFeed) StageAdapterJob(ctx context.Context, job indexstore.NotificationAdapterJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stubFeed.StageAdapterJob(ctx, job)
}

type daemonLaneAdapter struct {
	delivered chan struct{}
	once      sync.Once
}

func (*daemonLaneAdapter) Channel() protocol.NotificationChannelV1 {
	return protocol.NotificationChannelEmail
}

func (a *daemonLaneAdapter) Deliver(context.Context, string, AdapterMessage) error {
	a.once.Do(func() { close(a.delivered) })
	return nil
}

func TestNotificationDaemonHostsTimerAndAdapterLanes(t *testing.T) {
	sourceRan, timerRan, adapterRan := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var sourceOnce, timerOnce sync.Once
	runner := daemonTestRunner{
		run: func(context.Context, RunRequest) (RunResult, error) {
			sourceOnce.Do(func() { close(sourceRan) })
			return RunResult{}, nil
		},
		runTimers: func(context.Context, TimerRunRequest) (TimerRunResult, error) {
			timerOnce.Do(func() { close(timerRan) })
			return TimerRunResult{}, nil
		},
	}
	feed := &daemonLaneFeed{stubFeed: newStubFeed("gen-1")}
	feed.jobs = []indexstore.NotificationAdapterJob{{
		Repository: "repo", State: indexstore.NotificationAdapterPending,
		Channel: protocol.NotificationChannelEmail, IdempotencyKey: "delivery-1",
	}}
	registry, err := NewAdapterRegistry(&daemonLaneAdapter{delivered: adapterRan})
	if err != nil {
		t.Fatal(err)
	}
	config := daemonTestConfig()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	daemon := &Daemon{Runner: runner, Feed: feed, Registry: registry, Config: config}
	go func() { done <- daemon.Run(ctx) }()
	for lane, ran := range map[string]<-chan struct{}{"source": sourceRan, "timer": timerRan, "adapter": adapterRan} {
		select {
		case <-ran:
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("%s lane did not run", lane)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	feed.mu.Lock()
	defer feed.mu.Unlock()
	if len(feed.jobs) != 1 || feed.jobs[0].State != indexstore.NotificationAdapterDelivered || feed.jobs[0].Attempts != 1 {
		t.Fatalf("adapter jobs = %#v", feed.jobs)
	}
}
