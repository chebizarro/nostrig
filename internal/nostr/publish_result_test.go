package nostr

import (
	"errors"
	"strings"
	"testing"
)

// TestPublishResultErrorTreatsTotalRefusalAsFailure pins the reason this helper
// exists. Publish returns a nil error whenever its arguments were well-formed,
// so every relay can refuse and err is still nil. A caller that checks only err
// is not checking whether anything was published -- which is exactly how the
// live acceptance tiers came to report success while certifying nothing.
func TestPublishResultErrorTreatsTotalRefusalAsFailure(t *testing.T) {
	allRefused := []RelayPublishResult{
		{Relay: "wss://a.invalid", Error: "blocked: pubkey not allowed"},
		{Relay: "wss://b.invalid", Error: "rate-limited"},
	}
	err := PublishResultError(allRefused, nil)
	if err == nil {
		t.Fatal("PublishResultError(all refused, nil) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "blocked: pubkey not allowed") {
		t.Errorf("error does not name the first relay reason: %v", err)
	}
}

func TestPublishResultErrorAcceptsPartialSuccess(t *testing.T) {
	partial := []RelayPublishResult{
		{Relay: "wss://a.invalid", Error: "rate-limited"},
		{Relay: "wss://b.invalid", OK: true},
	}
	if err := PublishResultError(partial, nil); err != nil {
		t.Fatalf("PublishResultError(one relay accepted, nil) = %v, want nil", err)
	}
}

func TestPublishResultErrorPropagatesTransportError(t *testing.T) {
	sentinel := errors.New("no relays provided")
	if err := PublishResultError(nil, sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("PublishResultError(nil, sentinel) = %v, want the sentinel", err)
	}
}

// An empty result set means nothing was attempted rather than that everything
// refused; Publish only returns zero results alongside a non-nil error.
func TestPublishResultErrorIgnoresEmptyResults(t *testing.T) {
	if err := PublishResultError(nil, nil); err != nil {
		t.Fatalf("PublishResultError(nil, nil) = %v, want nil", err)
	}
}
