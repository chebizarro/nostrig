package liveacceptance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const (
	// DefaultReadyTimeout bounds readiness polling when the caller's context
	// carries no deadline of its own.
	DefaultReadyTimeout = 45 * time.Second
	// DefaultStopTimeout bounds shutdown so a wedged service fails the test
	// rather than hanging the suite.
	DefaultStopTimeout = 15 * time.Second

	readyPollInterval = 250 * time.Millisecond
	readyProbeTimeout = time.Second
)

// Service is one supervised taskfabric.Serve goroutine.
//
// It exists so a live test can restart the coordinator mid-workflow — which is
// the whole point of the durability assertions — without every suite
// reinventing the three things that are easy to get wrong: noticing that the
// service exited *before* it became ready, distinguishing an ordinary
// cancellation from a real serve failure, and closing twice.
type Service struct {
	addr   string
	cancel context.CancelFunc
	done   chan error

	mu      sync.Mutex
	exited  bool
	exitErr error
	closed  bool
}

// StartService launches taskfabric.Serve in the background. It returns as soon
// as the goroutine is running; readiness is a separate, explicit step so a
// caller can decide how long it is prepared to wait and can report a service
// that died during startup as a startup failure rather than a timeout.
func StartService(ctx context.Context, options taskfabric.ServeOptions, readyAddr string) (*Service, error) {
	return startService(ctx, readyAddr, func(runCtx context.Context) error {
		return taskfabric.Serve(runCtx, options)
	})
}

// startService is the injectable seam the package's own tests use. It keeps
// the supervision logic provable without a relay.
func startService(ctx context.Context, readyAddr string, run func(context.Context) error) (*Service, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if run == nil {
		return nil, errors.New("a service needs something to run")
	}
	addr := strings.TrimSpace(readyAddr)
	if addr == "" {
		return nil, errors.New("a service needs a readiness address")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(runCtx) }()
	return &Service{addr: addr, cancel: cancel, done: done}, nil
}

// Addr is the observability address readiness is probed on.
func (s *Service) Addr() string {
	if s == nil {
		return ""
	}
	return s.addr
}

// WaitReady polls the readiness endpoint until the service answers, the
// service exits, or the deadline passes.
//
// An exited service is reported as its own failure rather than as a timeout:
// "serve returned an authorization configuration error" is actionable, and
// "did not become ready in 45s" is not.
func (s *Service) WaitReady(ctx context.Context) error {
	if s == nil {
		return errors.New("service is nil")
	}
	ctx, cancel := withDefaultTimeout(ctx, DefaultReadyTimeout)
	defer cancel()

	url := "http://" + s.addr + "/readyz"
	for {
		if exited, err := s.pollExit(); exited {
			return fmt.Errorf("service exited before readiness: %w", orExitedCleanly(err))
		}
		if s.probeReady(ctx, url) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("service did not become ready at %s: %w", url, ctx.Err())
		case <-time.After(readyPollInterval):
		}
	}
}

// Exited reports whether the service goroutine has already returned, and with
// what. It never blocks, so a diagnostic snapshot can record service state
// without risking a hang while the suite is already failing.
func (s *Service) Exited() (bool, error) {
	if s == nil {
		return true, nil
	}
	return s.pollExit()
}

// Close cancels the service and waits for it to return. It is idempotent: a
// live test stops the service explicitly mid-flow and again from a cleanup
// hook, and the second call must not report a spurious failure.
func (s *Service) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	s.cancel()
	ctx, cancel := withDefaultTimeout(ctx, DefaultStopTimeout)
	defer cancel()
	if err := s.awaitExit(ctx); err != nil && !isExpectedShutdown(err) {
		return fmt.Errorf("stop service: %w", err)
	}
	return nil
}

func (s *Service) probeReady(ctx context.Context, url string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, readyProbeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// pollExit reads the exit value at most once and caches it, so WaitReady and
// Close can both ask without racing each other for the single channel send.
func (s *Service) pollExit() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exited {
		return true, s.exitErr
	}
	select {
	case err := <-s.done:
		s.exited, s.exitErr = true, err
		return true, err
	default:
		return false, nil
	}
}

func (s *Service) awaitExit(ctx context.Context) error {
	if exited, err := s.pollExit(); exited {
		return err
	}
	select {
	case err := <-s.done:
		s.mu.Lock()
		s.exited, s.exitErr = true, err
		s.mu.Unlock()
		return err
	case <-ctx.Done():
		return fmt.Errorf("service did not stop before deadline: %w", ctx.Err())
	}
}

// isExpectedShutdown recognizes the two ways an intentional cancellation
// surfaces: the context error itself, and the relay subscription noticing the
// socket went away first.
func isExpectedShutdown(err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	return strings.Contains(err.Error(), "subscription closed")
}

// orExitedCleanly gives a nil exit a describable form, because "exited before
// readiness: <nil>" reads as a harness bug rather than as a finding.
func orExitedCleanly(err error) error {
	if err == nil {
		return errors.New("serve returned without an error")
	}
	return err
}

// withDefaultTimeout applies a bound only when the caller supplied none, so an
// explicit deadline is always honored exactly.
func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}
