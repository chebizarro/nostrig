package notificationworker

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
)

const (
	DefaultDaemonTimerInterval   = time.Minute
	DefaultDaemonAdapterInterval = 30 * time.Second
	DefaultDaemonShutdownTimeout = 30 * time.Second
	DefaultMaxAdapterJobs        = 256
	maxDaemonBackoff             = time.Minute
)

// DaemonEvent is the structured, secret-free result of one lane attempt.
type DaemonEvent struct {
	Schema      string          `json:"schema"`
	Lane        string          `json:"lane"`
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	Failures    int             `json:"failures,omitempty"`
	Backoff     time.Duration   `json:"backoff,omitempty"`
	Sources     *RunResult      `json:"sources,omitempty"`
	Timers      *TimerRunResult `json:"timers,omitempty"`
	AdapterJobs int             `json:"adapter_jobs,omitempty"`
	Delivered   int             `json:"delivered,omitempty"`
	Dead        int             `json:"dead,omitempty"`
}

// PassRunner is the pair of canonical worker lanes hosted by the daemon.
type PassRunner interface {
	Run(context.Context, RunRequest) (RunResult, error)
	RunDueTimers(context.Context, TimerRunRequest) (TimerRunResult, error)
}

// AdapterJobFeed is the durable source feed plus its pending adapter queue.
type AdapterJobFeed interface {
	SourceFeed
	ListDueAdapterJobs(context.Context, string, int64, int) ([]indexstore.NotificationAdapterJob, error)
}

// ListDueAdapterJobs reads pending due work from the active generation.
func (f IndexSourceFeed) ListDueAdapterJobs(ctx context.Context, repository string, dueAt int64, limit int) ([]indexstore.NotificationAdapterJob, error) {
	generation, found, err := f.ActiveGeneration(ctx, repository)
	if err != nil || !found {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("repository %s has no active generation", repository)
	}
	if limit <= 0 {
		limit = DefaultMaxAdapterJobs
	}
	var jobs []indexstore.NotificationAdapterJob
	err = f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		jobs, readErr = tx.ListNotificationAdapterJobs(ctx, generation, indexstore.NotificationAdapterQuery{
			Repository: repository, State: indexstore.NotificationAdapterPending,
			DueAt: dueAt, Limit: limit,
		})
		return readErr
	})
	return jobs, err
}

// DaemonConfig pins the three independent lane schedules for one repository.
type DaemonConfig struct {
	Repository      string
	WorkerIdentity  string
	Policy          notification.PolicyPin
	MaxEvents       int
	SourceInterval  time.Duration
	TimerInterval   time.Duration
	AdapterInterval time.Duration
	ShutdownTimeout time.Duration
	Now             func() time.Time
	Backoff         func(int) time.Duration
	Log             func(DaemonEvent)
}

// Daemon hosts source derivation, timer scheduling, and adapter draining.
type Daemon struct {
	Runner   PassRunner
	Feed     AdapterJobFeed
	Registry *AdapterRegistry
	Config   DaemonConfig
}

func (d *Daemon) validate() error {
	if d == nil || d.Runner == nil || d.Feed == nil {
		return fmt.Errorf("notification daemon is not configured")
	}
	if d.Config.Repository == "" || d.Config.WorkerIdentity == "" ||
		d.Config.Policy.Coordinate == "" || d.Config.Policy.EventID == "" {
		return fmt.Errorf("notification daemon requires repository, worker identity, and policy pin")
	}
	if d.Config.SourceInterval <= 0 || d.Config.TimerInterval <= 0 ||
		d.Config.AdapterInterval <= 0 || d.Config.ShutdownTimeout <= 0 {
		return fmt.Errorf("notification daemon intervals and shutdown timeout must be positive")
	}
	return nil
}

// Run starts all three lanes and waits for cancellation. Runtime lane failures
// are logged and retried independently; they never tear down healthy lanes.
func (d *Daemon) Run(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("notification daemon context is required")
	}
	if err := d.validate(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}

	// Stop admission immediately on cancellation, but give work already admitted
	// a bounded chance to finish its durable write. The work context is cancelled
	// only when that grace period expires.
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()
	var lanes sync.WaitGroup
	lanes.Add(3)
	go func() { defer lanes.Done(); d.runSourceLane(ctx, workCtx) }()
	go func() { defer lanes.Done(); d.runTimerLane(ctx, workCtx) }()
	go func() { defer lanes.Done(); d.runAdapterLane(ctx, workCtx) }()

	<-ctx.Done()
	done := make(chan struct{})
	go func() { lanes.Wait(); close(done) }()
	timer := time.NewTimer(d.Config.ShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		d.log(DaemonEvent{Lane: "daemon", Status: "shutdown-timeout"})
		cancelWork()
		<-done
		return nil
	}
}

func (d *Daemon) runSourceLane(stop, work context.Context) {
	d.runLane(stop, d.Config.SourceInterval, func() (bool, error) {
		result, err := d.Runner.Run(work, RunRequest{
			Repository: d.Config.Repository, WorkerIdentity: d.Config.WorkerIdentity,
			Policy: d.Config.Policy, Now: d.now(), MaxEvents: d.Config.MaxEvents,
		})
		if err == nil {
			d.log(DaemonEvent{Lane: "source", Status: "ok", Sources: &result})
		}
		limit := d.Config.MaxEvents
		if limit <= 0 {
			limit = DefaultMaxEvents
		}
		return err == nil && result.SourcesScanned >= limit, err
	}, "source")
}

func (d *Daemon) runTimerLane(stop, work context.Context) {
	d.runLane(stop, d.Config.TimerInterval, func() (bool, error) {
		result, err := d.Runner.RunDueTimers(work, TimerRunRequest{
			Repository: d.Config.Repository, WorkerIdentity: d.Config.WorkerIdentity,
			Policy: d.Config.Policy, Now: d.now(),
		})
		if err == nil {
			d.log(DaemonEvent{Lane: "timer", Status: "ok", Timers: &result})
		}
		return false, err
	}, "timer")
}

func (d *Daemon) runAdapterLane(stop, work context.Context) {
	d.runLane(stop, d.Config.AdapterInterval, func() (bool, error) {
		now := d.now()
		jobs, err := d.Feed.ListDueAdapterJobs(work, d.Config.Repository, now.Unix(), DefaultMaxAdapterJobs)
		if err != nil {
			return false, err
		}
		delivered, dead, err := DrainAdapterJobs(work, d.Feed, d.Registry, jobs, now)
		if err == nil {
			d.log(DaemonEvent{Lane: "adapter", Status: "ok", AdapterJobs: len(jobs), Delivered: delivered, Dead: dead})
		}
		return err == nil && len(jobs) >= DefaultMaxAdapterJobs, err
	}, "adapter")
}

func (d *Daemon) runLane(stop context.Context, interval time.Duration, run func() (bool, error), name string) {
	failures := 0
	delay := time.Duration(0)
	for {
		if !waitDaemonLane(stop, delay) {
			return
		}
		immediate, err := run()
		if err != nil {
			if stop.Err() != nil {
				return
			}
			failures++
			delay = d.backoff(failures)
			d.log(DaemonEvent{Lane: name, Status: "error", Error: err.Error(), Failures: failures, Backoff: delay})
			continue
		}
		failures = 0
		if immediate {
			delay = 0
		} else {
			delay = interval
		}
	}
}

func waitDaemonLane(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (d *Daemon) now() time.Time {
	if d.Config.Now != nil {
		return d.Config.Now().UTC()
	}
	return time.Now().UTC()
}

func (d *Daemon) backoff(failures int) time.Duration {
	if d.Config.Backoff != nil {
		return d.Config.Backoff(failures)
	}
	delay := time.Second
	for attempt := 1; attempt < failures && delay < maxDaemonBackoff; attempt++ {
		delay *= 2
	}
	if delay > maxDaemonBackoff {
		return maxDaemonBackoff
	}
	return delay
}

func (d *Daemon) log(event DaemonEvent) {
	event.Schema = "manifest.notification-daemon-event.v1"
	if d.Config.Log != nil {
		d.Config.Log(event)
	}
}
