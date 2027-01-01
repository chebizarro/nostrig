package nostr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

type testSigner struct{}

func (testSigner) SignEvent(_ context.Context, ev *gonostr.Event) error {
	ev.ID = ev.GetID()
	return nil
}

func TestPublisherContinuesAfterOneRelayRefuses(t *testing.T) {
	secret := gonostr.Generate()
	accepting := fakerelay.Start(t, fakerelay.Script{})
	refusing := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "rate-limited"})
	publisher := NewPublisher()

	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: gonostr.KindTextNote, Content: "hello"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results, err := publisher.Publish(ctx, []string{accepting.URL(), refusing.URL()}, testSigner{}, []*gonostr.Event{&event})
	if err != nil {
		t.Fatalf("publish returned unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	var acceptingOK, refusingFailed bool
	for _, r := range results {
		if r.Relay == accepting.URL() && r.OK {
			acceptingOK = true
		}
		if r.Relay == refusing.URL() && !r.OK && r.Error != "" {
			refusingFailed = true
		}
	}
	if !acceptingOK {
		t.Errorf("accepting relay should report OK=true, got results: %+v", results)
	}
	if !refusingFailed {
		t.Errorf("refusing relay should report OK=false with error, got results: %+v", results)
	}
	if accepting.Publications() != 1 {
		t.Errorf("accepting relay expected 1 publication, got %d", accepting.Publications())
	}
	if refusing.Publications() != 1 {
		t.Errorf("refusing relay expected 1 publication (event was received, just refused), got %d", refusing.Publications())
	}
}

func TestPublisherAllRelaysSucceedReportsAllOK(t *testing.T) {
	secret := gonostr.Generate()
	relay1 := fakerelay.Start(t, fakerelay.Script{})
	relay2 := fakerelay.Start(t, fakerelay.Script{})
	publisher := NewPublisher()

	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: gonostr.KindTextNote, Content: "hello"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results, err := publisher.Publish(ctx, []string{relay1.URL(), relay2.URL()}, testSigner{}, []*gonostr.Event{&event})
	if err != nil {
		t.Fatalf("publish returned unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if !r.OK {
			t.Errorf("relay %s should report OK=true, got error=%q", r.Relay, r.Error)
		}
	}
	if relay1.Publications() != 1 || relay2.Publications() != 1 {
		t.Errorf("expected 1 publication each, got relay1=%d relay2=%d", relay1.Publications(), relay2.Publications())
	}
}

func TestPublisherBothRelaysFailReportsAllErrors(t *testing.T) {
	secret := gonostr.Generate()
	bad1 := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "blocked"})
	bad2 := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "blocked"})
	publisher := NewPublisher()

	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: gonostr.KindTextNote, Content: "hello"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results, err := publisher.Publish(ctx, []string{bad1.URL(), bad2.URL()}, testSigner{}, []*gonostr.Event{&event})
	if err != nil {
		t.Fatalf("publish should not return error for pre-conditions, got: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if r.OK {
			t.Errorf("relay %s should report OK=false", r.Relay)
		}
	}
}

func TestPublisherSingleRelayFailureDoesNotBlockOtherRelays(t *testing.T) {
	secret := gonostr.Generate()
	relay1 := fakerelay.Start(t, fakerelay.Script{})
	relay2 := fakerelay.Start(t, fakerelay.Script{})
	relay3 := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "blocked"})
	publisher := NewPublisher()

	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: gonostr.KindTextNote, Content: "hello"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results, err := publisher.Publish(ctx, []string{relay1.URL(), relay2.URL(), relay3.URL()}, testSigner{}, []*gonostr.Event{&event})
	if err != nil {
		t.Fatalf("publish returned unexpected error: %v", err)
	}
	okCount := 0
	failCount := 0
	for _, r := range results {
		if r.OK {
			okCount++
		} else {
			failCount++
		}
	}
	if okCount != 2 {
		t.Errorf("expected 2 OK results, got %d: %+v", okCount, results)
	}
	if failCount != 1 {
		t.Errorf("expected 1 failed result, got %d: %+v", failCount, results)
	}
}

func TestPublisherPublishSignedSingleEventAllRelaysReportsCorrectly(t *testing.T) {
	secret := gonostr.Generate()
	accepting := fakerelay.Start(t, fakerelay.Script{})
	refusing := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "blocked"})
	publisher := NewPublisher()

	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: gonostr.KindTextNote, Content: "pre-signed"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	results, err := publisher.PublishSigned(ctx, []string{accepting.URL(), refusing.URL()}, &event)
	if err != nil {
		t.Fatalf("PublishSigned returned unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	for _, r := range results {
		if r.Relay == accepting.URL() && !r.OK {
			t.Errorf("accepting relay should be OK")
		}
		if r.Relay == refusing.URL() && r.OK {
			t.Errorf("refusing relay should not be OK")
		}
	}
}

func TestPublisherCloseCallsPublish(t *testing.T) {
	publisher := NewPublisher()
	if publisher == nil {
		t.Fatal("expected non-nil publisher")
	}
}

func TestPublisherNilRelaySliceReturnsError(t *testing.T) {
	publisher := NewPublisher()
	_, err := publisher.Publish(context.Background(), nil, testSigner{}, nil)
	if err == nil {
		t.Fatal("expected error for nil relays")
	}
}

func TestPublisherEmptyRelaySliceReturnsError(t *testing.T) {
	publisher := NewPublisher()
	_, err := publisher.Publish(context.Background(), []string{}, testSigner{}, nil)
	if err == nil {
		t.Fatal("expected error for empty relays")
	}
}

func TestPublisherNilSignerReturnsError(t *testing.T) {
	publisher := NewPublisher()
	_, err := publisher.Publish(context.Background(), []string{"ws://fake"}, nil, nil)
	if err == nil {
		t.Fatal("expected error for nil signer")
	}
}

func TestRelayPublishResultSerialization(t *testing.T) {
	r := RelayPublishResult{Relay: "wss://example.com", OK: true}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var r2 RelayPublishResult
	if err := json.Unmarshal(data, &r2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r2.Relay != r.Relay || r2.OK != r.OK || r2.Error != r.Error {
		t.Fatalf("round-trip mismatch: %+v vs %+v", r, r2)
	}
	refused := RelayPublishResult{Relay: "wss://bad", OK: false, Error: "rate-limited"}
	data, err = json.Marshal(refused)
	if err != nil {
		t.Fatalf("marshal refused: %v", err)
	}
	if !strings.Contains(string(data), "rate-limited") {
		t.Errorf("refused JSON missing error: %s", string(data))
	}
}
