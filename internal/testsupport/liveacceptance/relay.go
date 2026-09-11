package liveacceptance

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
)

const (
	// DefaultRelayTimeout bounds relay readiness when the caller's context
	// carries no deadline.
	DefaultRelayTimeout = 45 * time.Second

	relayPollInterval  = 250 * time.Millisecond
	relayProbeTimeout  = 2 * time.Second
	relayProbeContent  = "manifest live-acceptance relay readiness probe"
	relayProbeKindNote = 1
)

// FreeLoopbackAddress reserves and immediately releases a loopback port.
//
// Binding first and releasing is racy in principle, and deliberately preferred
// to a fixed port: two suites running concurrently on one machine would
// otherwise collide every time, whereas the kernel hands out a different
// ephemeral port to each caller.
func FreeLoopbackAddress() (string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("reserve a loopback port: %w", err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", fmt.Errorf("release the reserved port: %w", err)
	}
	return addr, nil
}

// WaitRelay blocks until the relay acknowledges a signed event.
//
// Readiness is proved by a real accepted publication rather than by a TCP
// connect: a container can accept connections seconds before it is willing to
// store an event, and a suite that started publishing at that moment would
// report a product failure for an infrastructure one.
func WaitRelay(ctx context.Context, relayURL string, signer manifestnostr.Signer) error {
	url := strings.TrimSpace(relayURL)
	if url == "" {
		return errors.New("a relay URL is required")
	}
	if signer == nil {
		return errors.New("a signer is required to probe a relay")
	}
	ctx, cancel := withDefaultTimeout(ctx, DefaultRelayTimeout)
	defer cancel()

	publisher := manifestnostr.NewPublisher()
	var lastErr error
	for {
		probeCtx, probeCancel := context.WithTimeout(ctx, relayProbeTimeout)
		probe := &gonostr.Event{
			Kind:      gonostr.Kind(relayProbeKindNote),
			CreatedAt: gonostr.Timestamp(time.Now().Unix()),
			Content:   relayProbeContent,
		}
		_, lastErr = publisher.Publish(probeCtx, []string{url}, signer, []*gonostr.Event{probe})
		probeCancel()
		if lastErr == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("relay %s did not acknowledge a readiness event: %w",
				RedactURL(url), errors.Join(lastErr, ctx.Err()))
		case <-time.After(relayPollInterval):
		}
	}
}

// WaitRelays proves every relay in the set is ready. It reports the first
// failure with the relay named, because "one of three relays never came up" is
// the diagnosis a live failure needs.
func WaitRelays(ctx context.Context, relayURLs []string, signer manifestnostr.Signer) error {
	if len(relayURLs) == 0 {
		return errors.New("at least one relay is required")
	}
	for _, url := range relayURLs {
		if err := WaitRelay(ctx, url, signer); err != nil {
			return err
		}
	}
	return nil
}
