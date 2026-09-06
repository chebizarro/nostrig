package nostr

import (
	"path/filepath"
	"testing"
	"time"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestHealth(t *testing.T, clock *testClock, store *RelayHealthStore) *PoolHealth {
	t.Helper()
	health, err := NewPoolHealth(HealthOptions{
		FailureLimit: 3, DegradedThreshold: 1, DecayHalfLife: time.Minute,
		BaseCooldown: 30 * time.Second, MaxCooldown: 4 * time.Minute,
		Store: store, Now: clock.Now,
		// A fixed jitter keeps the cooldown deterministic; the jitter itself is
		// asserted separately.
		Jitter: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	return health
}

// A relay in the pool that nothing has attempted is not healthy and is not
// broken. Reporting it as either is the boolean lie this vocabulary exists to
// remove.
func TestUnobservedRelayIsDegradedNotConnected(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	health.Track("wss://a.example")

	status := health.Status("wss://a.example")
	if status.State != RelayDegraded || status.Reason != RelayReasonNeverObserved {
		t.Fatalf("status=%+v, want degraded/never_observed", status)
	}
	if !status.Admitted() {
		t.Fatal("a relay nobody has tried must still be attempted")
	}
	snapshot := health.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Relay != "wss://a.example" {
		t.Fatalf("snapshot=%+v, want the tracked relay reported", snapshot)
	}
}

// A relay that answers within a stated bound is reachable and doubtful at the
// same time. Calling that an outage would trip breakers on relays doing exactly
// what they were configured to do.
func TestTruncatedAnswerIsDegradedAndNeverTripsAlone(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	for i := 0; i < 4; i++ {
		health.Observe("wss://a.example", OutcomePartial, RelayReasonTruncated, "page limit")
		clock.advance(time.Second)
	}
	status := health.Status("wss://a.example")
	if status.State != RelayDegraded || status.Reason != RelayReasonTruncated {
		t.Fatalf("status=%+v, want degraded/truncated", status)
	}
	if !status.Admitted() {
		t.Fatal("a relay that keeps answering must keep being asked")
	}
}

// The breaker trips on accumulated failure weight, withholds attempts, and
// reopens for a single probe once the cooldown expires.
func TestBreakerTripsWithholdsAndHalfOpens(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)

	for i := 0; i < 2; i++ {
		health.Observe("wss://a.example", OutcomeFailed, RelayReasonConnectRefused, "dial tcp: refused")
	}
	if allowed, status := health.Admit("wss://a.example"); !allowed || status.State != RelayDegraded {
		t.Fatalf("allowed=%v status=%+v, want a degraded but still admitted relay", allowed, status)
	}
	health.Observe("wss://a.example", OutcomeFailed, RelayReasonConnectRefused, "dial tcp: refused")

	allowed, status := health.Admit("wss://a.example")
	if allowed || status.State != RelayFailed || status.Reason != RelayReasonCircuitOpen {
		t.Fatalf("allowed=%v status=%+v, want a withheld failed relay", allowed, status)
	}
	if !status.RetryAfter.After(clock.now) {
		t.Fatalf("retry_after=%s is not in the future", status.RetryAfter)
	}

	// The cooldown is read from the status rather than assumed: it is jittered,
	// and a test that hardcoded it would be asserting the jitter.
	cooldown := status.RetryAfter.Sub(clock.now)
	clock.advance(cooldown - time.Second)
	if allowed, _ := health.Admit("wss://a.example"); allowed {
		t.Fatal("the breaker reopened before its cooldown expired")
	}
	clock.advance(2 * time.Second)
	allowed, status = health.Admit("wss://a.example")
	if !allowed || status.State != RelayDegraded || status.Reason != RelayReasonRecovering {
		t.Fatalf("allowed=%v status=%+v, want a half-open probe", allowed, status)
	}
}

// A success does not erase the history that preceded it. A relay that fails,
// succeeds once, and fails again is flapping, and the old delete-on-success
// breaker reported exactly that relay as pristine.
func TestSuccessDampensRatherThanErasesFailureEvidence(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	for i := 0; i < 2; i++ {
		health.Observe("wss://a.example", OutcomeFailed, RelayReasonStreamLost, "stream died")
	}
	health.Observe("wss://a.example", OutcomeProven, RelayReasonProven, "")

	status := health.Status("wss://a.example")
	if status.FailureWeight == 0 {
		t.Fatal("one success erased every failure, which is how a flapping relay reads as healthy")
	}
	// Two failures then one proof is not a clean relay: it is a relay carrying
	// retained doubt, and it says which doubt.
	if status.State != RelayDegraded || status.Reason != RelayReasonStreamLost {
		t.Fatalf("status=%+v, want degraded with the retained failure reason", status)
	}
	// A single failure followed by a proof is under the threshold and reads clean.
	health.Observe("wss://b.example", OutcomeFailed, RelayReasonStreamLost, "stream died")
	health.Observe("wss://b.example", OutcomeProven, RelayReasonProven, "")
	if clean := health.Status("wss://b.example"); clean.State != RelayConnected || clean.Reason != RelayReasonProven {
		t.Fatalf("status=%+v, want connected after one bad attempt and a proof", clean)
	}
	// One more failure carries the retained doubt over the limit immediately.
	health.Observe("wss://a.example", OutcomeFailed, RelayReasonStreamLost, "stream died")
	health.Observe("wss://a.example", OutcomeFailed, RelayReasonStreamLost, "stream died")
	if allowed, status := health.Admit("wss://a.example"); allowed {
		t.Fatalf("status=%+v, want a flapping relay to trip", status)
	}
}

// Failure evidence decays: an outage an hour ago stops being an argument
// against a relay that has worked since, without pretending it never happened.
func TestFailureEvidenceDecaysOverTime(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	health.Observe("wss://a.example", OutcomeFailed, RelayReasonConnectRefused, "refused")
	health.Observe("wss://a.example", OutcomeFailed, RelayReasonConnectRefused, "refused")
	before := health.Status("wss://a.example").FailureWeight

	clock.advance(2 * time.Minute) // two half-lives
	after := health.Status("wss://a.example").FailureWeight
	if after >= before/2+0.01 || after <= 0 {
		t.Fatalf("weight decayed from %f to %f, want roughly a quarter and still positive", before, after)
	}
	if state := health.Status("wss://a.example").State; state != RelayDegraded {
		t.Fatalf("state=%s, want degraded while decayed evidence remains", state)
	}
	clock.advance(30 * time.Minute)
	if weight := health.Status("wss://a.example").FailureWeight; weight != 0 {
		t.Fatalf("weight=%f after a long quiet period, want fully decayed", weight)
	}
}

// The cooldown grows with repeated trips and is jittered, so a pool of relays
// that all failed together does not retry in lockstep.
func TestCooldownGrowsAndIsJittered(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	jitter := 0.0
	health, err := NewPoolHealth(HealthOptions{
		FailureLimit: 1, DecayHalfLife: time.Hour, BaseCooldown: time.Minute,
		MaxCooldown: 8 * time.Minute, Now: clock.Now, Jitter: func() float64 { return jitter },
	})
	if err != nil {
		t.Fatal(err)
	}
	first := health.Observe("wss://a.example", OutcomeFailed, RelayReasonTimeout, "deadline").RetryAfter.Sub(clock.now)
	clock.advance(first + time.Second)
	second := health.Observe("wss://a.example", OutcomeFailed, RelayReasonTimeout, "deadline").RetryAfter.Sub(clock.now)
	if second <= first {
		t.Fatalf("cooldown did not grow: %s then %s", first, second)
	}

	// Equal jitter, not full jitter: the shortest cooldown a breaker may produce
	// is half the bound, because a cooldown that can be nearly zero is not one.
	jitter = 0.0
	low := health.cooldownLocked(1)
	jitter = 0.999
	high := health.cooldownLocked(1)
	if low != 30*time.Second {
		t.Fatalf("minimum cooldown=%s, want half the one-minute bound", low)
	}
	if high <= low || high > time.Minute {
		t.Fatalf("jittered cooldown=%s, want (%s, 1m]", high, low)
	}
}

// A circuit breaker that forgets on restart is not a circuit breaker.
func TestBreakerStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-health.json")
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}

	store, err := OpenRelayHealthStore(path)
	if err != nil {
		t.Fatal(err)
	}
	health := newTestHealth(t, clock, store)
	for i := 0; i < 3; i++ {
		health.Observe("wss://a.example", OutcomeFailed, RelayReasonConnectRefused, "refused")
	}
	if allowed, _ := health.Admit("wss://a.example"); allowed {
		t.Fatal("the breaker did not trip before the restart")
	}
	if err := health.PersistError(); err != nil {
		t.Fatalf("persist: %v", err)
	}

	// A different process, reading the same document.
	reopened, err := OpenRelayHealthStore(path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := newTestHealth(t, clock, reopened)
	allowed, status := restarted.Admit("wss://a.example")
	if allowed || status.State != RelayFailed {
		t.Fatalf("allowed=%v status=%+v, want the breaker still open after restart", allowed, status)
	}
	// And it still expires on schedule rather than being frozen by the reload.
	clock.advance(time.Minute)
	if allowed, _ := restarted.Admit("wss://a.example"); !allowed {
		t.Fatal("the restored breaker never reopened")
	}
}

// A health document this binary does not understand is refused rather than
// reinterpreted: guessing at a breaker record is guessing at which relays are
// safe to hammer.
func TestUnknownHealthVersionIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-health.json")
	store, err := OpenRelayHealthStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.file.Store(relayHealthDisk{Version: relayHealthVersion + 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("an unsupported health version loaded without complaint")
	}
}

// Every reason in the closed vocabulary must be reachable as a status reason,
// and every state must be produced by some sequence. A vocabulary with members
// nothing emits is a vocabulary that has drifted from the code.
func TestHealthVocabularyIsProduced(t *testing.T) {
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	health := newTestHealth(t, clock, nil)
	seenStates := map[RelayState]bool{}
	seenReasons := map[RelayReason]bool{}
	record := func(status RelayStatus) {
		seenStates[status.State] = true
		seenReasons[status.Reason] = true
	}

	health.Track("wss://fresh.example")
	record(health.Status("wss://fresh.example"))
	record(health.Observe("wss://proven.example", OutcomeProven, RelayReasonProven, ""))
	record(health.Observe("wss://partial.example", OutcomePartial, RelayReasonTruncated, "page limit"))
	for _, reason := range []RelayReason{
		RelayReasonConnectRefused, RelayReasonSubscribeRefused, RelayReasonStreamLost,
		RelayReasonClosedByRelay, RelayReasonTimeout, RelayReasonPublishRejected,
	} {
		relay := "wss://" + string(reason) + ".example"
		record(health.Observe(relay, OutcomeFailed, reason, "detail"))
	}
	tripped := "wss://tripped.example"
	for i := 0; i < 3; i++ {
		record(health.Observe(tripped, OutcomeFailed, RelayReasonConnectRefused, "refused"))
	}
	clock.advance(time.Minute)
	record(health.Status(tripped))

	for _, state := range RelayStates() {
		if !seenStates[state] {
			t.Errorf("state %q is in the vocabulary but nothing produced it", state)
		}
	}
	for _, reason := range RelayReasons() {
		if !seenReasons[reason] {
			t.Errorf("reason %q is in the vocabulary but nothing produced it", reason)
		}
	}
}
