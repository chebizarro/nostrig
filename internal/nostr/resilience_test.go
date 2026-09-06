package nostr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

// killableTransport is a relay pool a test can take down and bring back.
type killableTransport struct {
	mu       sync.Mutex
	down     map[string]bool
	accepted map[string][]gonostr.Event
	attempts map[string]int
}

func newKillableTransport(relays ...string) *killableTransport {
	transport := &killableTransport{
		down: map[string]bool{}, accepted: map[string][]gonostr.Event{}, attempts: map[string]int{},
	}
	for _, relay := range relays {
		transport.accepted[relay] = nil
	}
	return transport
}

func (t *killableTransport) Publish(_ context.Context, relayURL string, event gonostr.Event) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.attempts[relayURL]++
	if t.down[relayURL] {
		return fmt.Errorf("dial %s: connection refused", relayURL)
	}
	t.accepted[relayURL] = append(t.accepted[relayURL], event)
	return nil
}

func (t *killableTransport) kill(relays ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, relay := range relays {
		t.down[relay] = true
	}
}

func (t *killableTransport) revive(relays ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, relay := range relays {
		t.down[relay] = false
	}
}

func (t *killableTransport) held(relay string) []gonostr.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]gonostr.Event(nil), t.accepted[relay]...)
}

func testEvent(t *testing.T, content string) *gonostr.Event {
	t.Helper()
	event := &gonostr.Event{Kind: 1, CreatedAt: gonostr.Timestamp(1_800_000_000), Content: content, Tags: gonostr.Tags{}}
	if err := event.Sign([32]byte{7}); err != nil {
		t.Fatal(err)
	}
	return event
}

func newResiliencePublisher(t *testing.T, transport RelayTransport, clock *testClock, dir string, relays []string, quorum int) *ReliablePublisher {
	t.Helper()
	healthStore, err := OpenRelayHealthStore(filepath.Join(dir, "relay-health.json"))
	if err != nil {
		t.Fatal(err)
	}
	health, err := NewPoolHealth(HealthOptions{
		FailureLimit: 3, DecayHalfLife: time.Minute, BaseCooldown: 30 * time.Second,
		Store: healthStore, Now: clock.Now, Jitter: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays: relays, AckQuorum: quorum, OutboxPath: filepath.Join(dir, "outbox.json"),
		MaxAttempts: 50, Health: health,
		transport: transport, now: clock.Now, jitter: func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	return publisher
}

// Killing a relay mid-publish must not lose the write: it either landed on
// another relay, or it is still queued byte-identically. Here it does both, and
// the report says exactly which relays hold it.
func TestRelayKilledMidPublishKeepsTheWriteAndReportsHonestReach(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	relays := []string{"wss://a.example", "wss://b.example"}
	transport := newKillableTransport(relays...)
	dir := t.TempDir()
	publisher := newResiliencePublisher(t, transport, clock, dir, relays, 2)

	transport.kill("wss://b.example")
	event := testEvent(t, "mid-publish kill")
	reports, err := publisher.PublishSigned(ctx, event)
	if err == nil {
		t.Fatal("a publish that reached one of two required relays reported full quorum")
	}
	var quorumErr *QuorumError
	if !errors.As(err, &quorumErr) {
		t.Fatalf("err=%v, want a quorum error", err)
	}
	if len(reports) != 1 {
		t.Fatalf("reports=%d, want 1", len(reports))
	}
	report := reports[0]

	// The write happened: it is on a relay, readable by any peer, and
	// republishing it would be a duplicate rather than a new mutation.
	if !report.Published {
		t.Fatalf("report=%+v, want published: one relay acknowledged it", report)
	}
	if report.QuorumReached {
		t.Fatalf("report=%+v, want the durability target reported as unmet", report)
	}
	// And the coverage evidence names which relays saw it rather than implying
	// pool-wide reach.
	if len(report.AcknowledgedRelays) != 1 || report.AcknowledgedRelays[0] != "wss://a.example" {
		t.Fatalf("acknowledged=%v, want only the surviving relay", report.AcknowledgedRelays)
	}
	if len(report.PendingRelays) != 1 || report.PendingRelays[0] != "wss://b.example" {
		t.Fatalf("pending=%v, want the killed relay", report.PendingRelays)
	}
	if !quorumErr.Published() || !strings.Contains(quorumErr.Error(), "wss://a.example") {
		t.Fatalf("quorum error does not state where the write landed: %v", err)
	}
	if held := transport.held("wss://a.example"); len(held) != 1 || held[0].ID != event.ID {
		t.Fatalf("the surviving relay does not hold the event: %+v", held)
	}

	// The other half of the guarantee: the unacknowledged delivery is still
	// queued, byte-identically.
	assertQueuedByteIdentical(t, publisher, event)

	// When the relay comes back the queued bytes are delivered unchanged, and
	// the same event ID means no second logical mutation was created.
	transport.revive("wss://b.example")
	clock.advance(time.Minute)
	if _, err := publisher.DrainOnce(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	held := transport.held("wss://b.example")
	if len(held) != 1 || held[0].ID != event.ID {
		t.Fatalf("revived relay holds %+v, want the original event", held)
	}
	if signedEventDigest(held[0]) != signedEventDigest(*event) {
		t.Fatal("the recovered relay received different bytes than were signed")
	}
}

// A pool-wide outage must never lose a write. Every event stays queued
// byte-identically until any relay returns.
func TestPoolWideOutageQueuesEveryWriteByteIdentically(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	relays := []string{"wss://a.example", "wss://b.example"}
	transport := newKillableTransport(relays...)
	dir := t.TempDir()
	publisher := newResiliencePublisher(t, transport, clock, dir, relays, 1)

	transport.kill(relays...)
	events := []*gonostr.Event{
		testEvent(t, "outage one"), testEvent(t, "outage two"), testEvent(t, "outage three"),
	}
	for _, event := range events {
		if _, err := publisher.PublishSigned(ctx, event); err == nil {
			t.Fatalf("publish of %s succeeded during a total outage", event.ID.Hex())
		}
	}
	for _, event := range events {
		assertQueuedByteIdentical(t, publisher, event)
	}
	snapshot, err := publisher.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.QueueDepth != len(events) {
		t.Fatalf("queue depth=%d, want %d", snapshot.QueueDepth, len(events))
	}
	// Every relay is reported, and none of them is reported as merely "not open".
	if len(snapshot.Circuits) != len(relays) {
		t.Fatalf("circuits=%+v, want one per relay", snapshot.Circuits)
	}
	for _, circuit := range snapshot.Circuits {
		if circuit.State != RelayFailed || circuit.Reason != RelayReasonCircuitOpen {
			t.Fatalf("circuit=%+v, want a failed relay with a stated reason", circuit)
		}
	}

	// One relay returns. The queued bytes deliver unchanged and nothing was lost.
	transport.revive("wss://b.example")
	clock.advance(2 * time.Minute)
	if _, err := publisher.DrainOnce(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	held := transport.held("wss://b.example")
	if len(held) != len(events) {
		t.Fatalf("recovered relay holds %d events, want %d", len(held), len(events))
	}
	wanted := map[string]bool{}
	for _, event := range events {
		wanted[signedEventDigest(*event)] = true
	}
	for _, delivered := range held {
		if !wanted[signedEventDigest(delivered)] {
			t.Fatalf("relay received bytes nothing signed: %s", delivered.ID.Hex())
		}
	}
}

// Breakers must survive a restart, or a crash-looping process hammers an outage
// exactly as hard as one that never learned anything.
func TestPublisherBreakersHoldAcrossRestart(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	relays := []string{"wss://a.example", "wss://b.example"}
	transport := newKillableTransport(relays...)
	dir := t.TempDir()

	publisher := newResiliencePublisher(t, transport, clock, dir, relays, 1)
	transport.kill("wss://b.example")
	for i := 0; i < 3; i++ {
		if _, err := publisher.PublishSigned(ctx, testEvent(t, fmt.Sprintf("trip-%d", i))); err != nil {
			// Quorum of one is met by the healthy relay; the killed one still fails.
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if _, open := publisher.circuitOpen("wss://b.example", clock.now); !open {
		t.Fatal("the breaker never tripped on the dead relay")
	}
	attemptsBeforeRestart := transport.attempts["wss://b.example"]
	publisher.Close()

	// A fresh process over the same state directory.
	restarted := newResiliencePublisher(t, transport, clock, dir, relays, 1)
	if _, open := restarted.circuitOpen("wss://b.example", clock.now); !open {
		t.Fatal("the breaker was forgotten across the restart")
	}
	if _, err := restarted.DrainOnce(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if transport.attempts["wss://b.example"] != attemptsBeforeRestart {
		t.Fatalf("the restarted publisher attempted the dead relay %d more times, want the breaker to withhold",
			transport.attempts["wss://b.example"]-attemptsBeforeRestart)
	}
	// The healthy relay is untouched by its neighbour's breaker.
	if allowed, _ := restarted.Health().Admit("wss://a.example"); !allowed {
		t.Fatal("one relay's outage withheld attempts against another")
	}
}

// A publisher configured with nothing but an outbox path must still get a
// durable breaker. Without this the persistence exists only for callers that
// opted in, and the shipped path forgets on every restart.
func TestDefaultPublisherPersistsBreakerStateBesideTheOutbox(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	outboxPath := filepath.Join(dir, "outbox.json")
	relays := []string{"wss://a.example"}
	transport := newKillableTransport(relays...)
	transport.kill(relays...)

	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays: relays, OutboxPath: outboxPath, MaxAttempts: 50,
		CircuitFailureLimit: 2, transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := publisher.PublishSigned(ctx, testEvent(t, fmt.Sprintf("default-%d", i))); err == nil {
			t.Fatalf("publish %d succeeded against a dead relay", i)
		}
	}
	publisher.Close()

	healthPath := RelayHealthPathFor(outboxPath)
	if healthPath != filepath.Join(dir, "relay-health.json") {
		t.Fatalf("health path=%s, want it beside the outbox", healthPath)
	}
	store, err := OpenRelayHealthStore(healthPath)
	if err != nil {
		t.Fatal(err)
	}
	records, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 {
		t.Fatal("the default publisher persisted no relay health at all")
	}
	restarted, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays: relays, OutboxPath: outboxPath, MaxAttempts: 50,
		CircuitFailureLimit: 2, transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if allowed, status := restarted.Health().Admit(relays[0]); allowed {
		t.Fatalf("status=%+v, want the default breaker still open after restart", status)
	}
}

// assertQueuedByteIdentical proves the spool still holds exactly the signed
// bytes, not a re-encoding of them.
func assertQueuedByteIdentical(t *testing.T, publisher *ReliablePublisher, event *gonostr.Event) {
	t.Helper()
	entries, err := publisher.store.List()
	if err != nil {
		t.Fatal(err)
	}
	want := signedEventDigest(*event)
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.ID != event.ID.Hex() {
			continue
		}
		if got := signedEventDigest(entry.Event); got != want {
			t.Fatalf("queued digest=%s, signed digest=%s", got, want)
		}
		queued, marshalErr := json.Marshal(entry.Event)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if string(queued) != string(raw) {
			t.Fatalf("queued bytes differ from the signed bytes:\nqueued %s\nsigned %s", queued, raw)
		}
		return
	}
	t.Fatalf("event %s is neither acknowledged everywhere nor queued: the write was lost", event.ID.Hex())
}
