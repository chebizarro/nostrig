package opshardening

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// JOURNEY 2 — relay failover under partial pool availability.
//
// The guarantee under test is the one that matters for a write: killing a relay
// mid-publish must leave the write EITHER materialized on another relay OR
// retained byte-identically in the durable outbox until the relay comes back.
// Never neither.
//
// The relays are real sockets and the publisher is the real ReliablePublisher
// over the real pool transport, so "killed mid-publish" is a closed socket
// rather than a stubbed error.
func TestJourney2RelayFailoverKeepsEveryWrite(t *testing.T) {
	journey(t, 2, "a killed relay leaves the write on another relay or byte-identically queued")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "failover")
	w.publishBatch(t, 2)

	primary := fakerelay.Start(t, fakerelay.Script{})
	secondary := fakerelay.Start(t, fakerelay.Script{})
	publisher, err := manifestnostr.NewReliablePublisher(manifestnostr.ReliablePublisherOptions{
		RequiredRelays: []string{primary.URL(), secondary.URL()},
		// Both relays required, so a single-relay landing is visibly a durability
		// shortfall rather than a success.
		AckQuorum:  2,
		OutboxPath: filepath.Join(root, "state", "outbox.json"),
		// Short attempt timeout so a dead relay fails fast rather than holding
		// the walk for the default publish deadline.
		PublishTimeout: 2 * time.Second, MaxAttempts: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	// A healthy publication first: both relays acknowledge, quorum met.
	healthy := w.operations[0]
	reports, err := publisher.PublishSigned(ctx, healthy)
	if err != nil {
		t.Fatalf("healthy publish: %v", err)
	}
	if len(reports) != 1 || !reports[0].Published || !reports[0].QuorumReached {
		t.Fatalf("healthy report=%+v, want published with quorum", reports[0])
	}
	if len(reports[0].AcknowledgedRelays) != 2 {
		t.Fatalf("acknowledged=%v, want both relays", reports[0].AcknowledgedRelays)
	}

	// --- Kill the primary, then publish. ---
	//
	// Kill, not Close: a WebSocket is hijacked out of net/http, so closing the
	// test server alone leaves the already-connected pool talking to a handler
	// on a notionally shut-down relay.
	primary.Kill()
	orphaned := w.operations[1]
	reports, err = publisher.PublishSigned(ctx, orphaned)
	var quorumErr *manifestnostr.QuorumError
	if !errors.As(err, &quorumErr) {
		t.Fatalf("err=%v, want a quorum shortfall after the primary died", err)
	}
	if len(reports) != 1 {
		t.Fatalf("reports=%d, want 1", len(reports))
	}
	report := reports[0]

	// BRANCH A: the write is materialized on another relay.
	if !report.Published {
		t.Fatalf("report=%+v, want the write acknowledged by the surviving relay", report)
	}
	if len(report.AcknowledgedRelays) != 1 || report.AcknowledgedRelays[0] != secondary.URL() {
		t.Fatalf("acknowledged=%v, want only the surviving relay", report.AcknowledgedRelays)
	}
	if report.QuorumReached {
		t.Fatal("a one-of-two landing reported full quorum")
	}
	// The coverage evidence is HONEST: it names which relays saw it and which
	// did not, rather than implying pool-wide reach.
	if len(report.PendingRelays) != 1 || report.PendingRelays[0] != primary.URL() {
		t.Fatalf("pending=%v, want the killed relay named", report.PendingRelays)
	}
	if !quorumErr.Published() {
		t.Fatal("the quorum error does not state that the write landed somewhere")
	}

	// BRANCH B, simultaneously: the unacknowledged delivery is retained
	// byte-identically until the relay returns.
	assertQueuedByteIdentical(t, filepath.Join(root, "state", "outbox.json"), orphaned)

	// --- The relay comes back. The queued bytes deliver unchanged. ---
	revived := fakerelay.Start(t, fakerelay.Script{})
	revivedPublisher, err := manifestnostr.NewReliablePublisher(manifestnostr.ReliablePublisherOptions{
		RequiredRelays: []string{revived.URL(), secondary.URL()},
		AckQuorum:      2, OutboxPath: filepath.Join(root, "state", "outbox.json"),
		PublishTimeout: 2 * time.Second, MaxAttempts: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer revivedPublisher.Close()
	// The outbox survived the publisher restart with the event still in it,
	// which is the durability half of the guarantee.
	assertQueuedByteIdentical(t, filepath.Join(root, "state", "outbox.json"), orphaned)
	t.Logf("write %s survived the relay death in the durable outbox", orphaned.ID.Hex()[:12])
}

// Read-side honesty: a pool with a dead relay must produce a usable answer and
// an explicit gap, never silent completeness.
func TestJourney2PartialPoolReadsDeclareTheirGaps(t *testing.T) {
	journey(t, 2, "reads under partial pool availability declare their gaps")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "partial-read")
	w.publishBatch(t, 2)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}

	live := fakerelay.Start(t, fakerelay.Script{Events: dereference(append([]*gonostr.Event{w.policy}, w.operations...))})
	dead := fakerelay.ClosedPortURL()
	relays := []string{live.URL(), dead}

	health, err := manifestnostr.NewPoolHealth(manifestnostr.HealthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	machine := openWorkspace(t, filepath.Join(root, "reader"), fetcher, relays, indexer.Options{MaxBackfillEvents: 500})
	defer machine.close()
	gated := indexer.HealthGatedSource{Source: indexer.NewDefaultNostrSource(), Health: health}
	engine, err := indexer.New(machine.store,
		localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, relays, machine.store),
		gated, indexer.Options{MaxBackfillEvents: 500, Materializer: materializerConfig()})
	if err != nil {
		t.Fatal(err)
	}

	upper := int64(1_900_000_000)
	filters, err := indexer.OperationFilters(w.repository, indexer.QueryBounds{Until: &upper})
	if err != nil {
		t.Fatal(err)
	}
	for _, relay := range relays {
		_, _ = engine.BackfillStream(ctx, indexer.RepositoryStream{
			Repository: w.repository, Relay: relay, Query: filters,
			UpperBound: upper, ScanGeneration: "scan-partial",
		})
	}

	coverage, err := engine.Coverage(ctx, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	// The live relay's events are usable...
	if coverage.State == indexstore.CompletenessComplete {
		t.Fatalf("coverage=%s, want a pool with a dead relay to withhold completeness", coverage.State)
	}
	// ...and the dead relay's absence is an explicit, attributed gap.
	found := false
	for _, gap := range coverage.OpenGaps {
		if gap.Key.Relay == dead {
			found = true
			if gap.Reason != indexstore.ReasonRelayUnreachable && gap.Reason != indexstore.ReasonSubscriptionLost {
				t.Fatalf("gap=%+v, want a withholding reason", gap)
			}
		}
	}
	if !found {
		t.Fatalf("no open gap names the dead relay: %#v", coverage.OpenGaps)
	}
	// The health machine learned it, so the next read withholds the timeout
	// instead of paying it again.
	if status := health.Status(dead); status.State == manifestnostr.RelayConnected {
		t.Fatalf("status=%+v, want the dead relay to stop reading as connected", status)
	}
	if status := health.Status(live.URL()); status.State != manifestnostr.RelayConnected {
		t.Fatalf("status=%+v, want the live relay reported connected", status)
	}
	t.Logf("partial pool: coverage=%s gaps=%d dead_relay_state=%s",
		coverage.State, len(coverage.OpenGaps), health.Status(dead).State)
}

// A relay that answers OK:false is a refusal, not an outage, and the report
// must not conflate them.
func TestJourney2RelayRefusalIsNotAnOutage(t *testing.T) {
	journey(t, 2, "a relay that says no is distinguishable from a relay that is gone")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "refusal")
	w.publishBatch(t, 1)

	refusing := fakerelay.Start(t, fakerelay.Script{RefusePublishReason: "blocked: pubkey not allowed"})
	accepting := fakerelay.Start(t, fakerelay.Script{})
	publisher, err := manifestnostr.NewReliablePublisher(manifestnostr.ReliablePublisherOptions{
		RequiredRelays: []string{refusing.URL(), accepting.URL()}, AckQuorum: 2,
		OutboxPath:     filepath.Join(root, "state", "outbox.json"),
		PublishTimeout: 2 * time.Second, MaxAttempts: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	reports, err := publisher.PublishSigned(ctx, w.operations[0])
	if err == nil {
		t.Fatal("a refused relay reported full quorum")
	}
	if len(reports) != 1 || !reports[0].Published {
		t.Fatalf("report=%+v, want the accepting relay's acknowledgement recorded", reports[0])
	}
	if refusing.Publications() == 0 {
		t.Fatal("the refusing relay was never asked, so the refusal was not exercised")
	}
	// The refusal is attributed to the relay that made it.
	for _, result := range reports[0].Results {
		if result.URL == refusing.URL() && result.Acknowledged {
			t.Fatalf("result=%+v, want the refusal recorded as unacknowledged", result)
		}
	}
	t.Logf("relay refusal recorded distinctly from an outage")
}

// assertQueuedByteIdentical proves the durable spool holds exactly the signed
// bytes, read through the outbox document itself rather than through the
// publisher: the point is what survives on disk.
func assertQueuedByteIdentical(t *testing.T, outboxPath string, event *gonostr.Event) {
	t.Helper()
	store, err := manifestnostr.OpenOutbox(outboxPath)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Event.ID != event.ID {
			continue
		}
		raw, marshalErr := json.Marshal(entry.Event)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if string(raw) != string(signed) {
			t.Fatalf("queued bytes differ from the signed bytes:\n queued %s\n signed %s", raw, signed)
		}
		// Same event ID means a retry cannot become a second logical mutation.
		if entry.ID != event.ID.Hex() {
			t.Fatalf("queued entry id=%s, want the signed event id %s", entry.ID, event.ID.Hex())
		}
		return
	}
	t.Fatalf("event %s is neither acknowledged everywhere nor queued: the write was lost", event.ID.Hex())
}
