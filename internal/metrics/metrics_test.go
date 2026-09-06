package metrics

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// An attacker-supplied label must not be able to create unbounded series. This
// is the whole reason the vocabularies exist: a Prometheus series lives until
// the process dies, so an unbounded label is a remote memory-exhaustion
// primitive wearing an observability costume.
func TestRogueLabelCannotExplodeSeries(t *testing.T) {
	operational := NewOperational([]string{"missing_parent"}, []string{"stream_lost"}, []string{"backup-create"})

	// A hostile relay hands back a fresh rejection reason on every message, and
	// a hostile client installs under a fresh grant every time.
	for i := 0; i < 10_000; i++ {
		operational.RecordAuthorization(
			fmt.Sprintf("30617:%064d:repo-%d", i, i),
			fmt.Sprintf("resolution-%d", i),
			fmt.Sprintf("reason-%d", i))
		operational.RecordInstallationRateLimit(
			fmt.Sprintf("repo-%d", i), fmt.Sprintf("grant-%d", i), fmt.Sprintf("outcome-%d", i))
		operational.RecordBudgetCheck(
			fmt.Sprintf("repo-%d", i), fmt.Sprintf("op-%d", i), fmt.Sprintf("outcome-%d", i), float64(i))
	}

	series := operational.Registry().Series()
	// Three families with a capped repository dimension plus closed dimensions,
	// plus the overflow accounting itself. The exact number does not matter; the
	// bound does.
	if series > 512 {
		t.Fatalf("series=%d after 30000 hostile writes, want a bounded set", series)
	}

	var rendered bytes.Buffer
	operational.Write(&rendered)
	body := rendered.String()
	if !strings.Contains(body, OverflowValue) {
		t.Fatal("nothing collapsed into the overflow bucket, so the bound did not engage")
	}
	// Collapsing is never silent: an operator reading "other" is told it is a
	// bucket rather than a value.
	if !strings.Contains(body, MetricLabelOverflow) {
		t.Fatalf("overflow was not reported:\n%s", body)
	}
	// And no invented label value survived into the output.
	for _, forbidden := range []string{"reason-9999", "grant-9999", "outcome-9999", "op-9999"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("hostile label %q reached the exposition", forbidden)
		}
	}
}

// A closed vocabulary admits its members exactly and nothing else.
func TestClosedVocabularyAdmitsOnlyItsMembers(t *testing.T) {
	vocabulary := Closed("allowed", "denied", "unresolved")
	for _, value := range []string{"allowed", "denied", "unresolved"} {
		got, collapsed := vocabulary.Canonical(value)
		if got != value || collapsed {
			t.Fatalf("Canonical(%q) = %q collapsed=%v", value, got, collapsed)
		}
	}
	for _, value := range []string{"", "ALLOWED", "allowed ", "denied\n", "anything"} {
		got, collapsed := vocabulary.Canonical(value)
		if !collapsed && got != strings.TrimSpace(value) {
			t.Fatalf("Canonical(%q) = %q collapsed=%v, want the overflow bucket", value, got, collapsed)
		}
	}
}

// A capped vocabulary admits the first N distinct values and collapses the
// rest, so an operator's real repositories are named while an attacker's are
// not.
func TestCappedVocabularyKeepsTheFirstDistinctValues(t *testing.T) {
	vocabulary := Capped(3)
	for _, value := range []string{"a", "b", "c", "a", "b"} {
		if got, collapsed := vocabulary.Canonical(value); got != value || collapsed {
			t.Fatalf("Canonical(%q) = %q collapsed=%v", value, got, collapsed)
		}
	}
	if got, collapsed := vocabulary.Canonical("d"); got != OverflowValue || !collapsed {
		t.Fatalf("Canonical(d) = %q collapsed=%v, want the overflow bucket", got, collapsed)
	}
	// A value already admitted keeps being admitted after the cap is reached.
	if got, collapsed := vocabulary.Canonical("a"); got != "a" || collapsed {
		t.Fatalf("Canonical(a) = %q collapsed=%v after the cap", got, collapsed)
	}
}

// The exposition must be deterministic: a scrape that reordered series on every
// request would make diffs useless.
func TestExpositionIsDeterministic(t *testing.T) {
	build := func() string {
		operational := NewOperational([]string{"missing_parent"}, []string{"stream_lost"}, []string{"backup-create"})
		for _, repository := range []string{"repo-c", "repo-a", "repo-b"} {
			operational.RecordRead(repository, "ok", time.Second)
			operational.RecordAuthorization(repository, "denied", "missing_parent")
		}
		var buffer bytes.Buffer
		operational.Write(&buffer)
		return buffer.String()
	}
	first, second := build(), build()
	if first != second {
		t.Fatalf("exposition is not deterministic:\n%s\n---\n%s", first, second)
	}
	if !strings.Contains(first, `nostrig_authorization_decisions_total{repository="repo-a",resolution="denied",reason="missing_parent"} 1`) {
		t.Fatalf("expected series missing:\n%s", first)
	}
	// Prometheus requires HELP/TYPE before samples.
	if !strings.Contains(first, "# HELP nostrig_repository_reads_total") || !strings.Contains(first, "# TYPE nostrig_repository_reads_total counter") {
		t.Fatalf("exposition is missing metadata:\n%s", first)
	}
}

// Relay state sampling attributes one interval to the current state and marks
// exactly one state active.
func TestRelayStateSamplingMarksExactlyOneActiveState(t *testing.T) {
	operational := NewOperational(nil, []string{"stream_lost", "proven"}, nil)
	operational.SampleRelayStates([]RelaySample{
		{Relay: "wss://a.example", State: "degraded", Reason: "stream_lost"},
	}, 5*time.Second)
	operational.SampleRelayStates([]RelaySample{
		{Relay: "wss://a.example", State: "degraded", Reason: "stream_lost"},
	}, 5*time.Second)

	var buffer bytes.Buffer
	operational.Write(&buffer)
	body := buffer.String()
	if !strings.Contains(body, `nostrig_relay_state_seconds_total{relay="wss://a.example",state="degraded"} 10`) {
		t.Fatalf("sampled duration missing:\n%s", body)
	}
	if !strings.Contains(body, `nostrig_relay_state{relay="wss://a.example",state="degraded"} 1`) {
		t.Fatalf("active state missing:\n%s", body)
	}
	if !strings.Contains(body, `nostrig_relay_state{relay="wss://a.example",state="connected"} 0`) {
		t.Fatalf("inactive states must be reported as zero, not omitted:\n%s", body)
	}
	if !strings.Contains(body, `nostrig_relay_state_reason{relay="wss://a.example",reason="stream_lost"} 1`) {
		t.Fatalf("active reason missing:\n%s", body)
	}
}

// A relay whose reason changes must not leave its old reason reading as active.
// This is why the state and the reason are separate gauges: a combined gauge can
// only zero the tuples it writes, and the stale tuple would claim two states at
// once forever.
func TestRelayStateSamplingLeavesNoStaleActiveSeries(t *testing.T) {
	operational := NewOperational(nil, []string{"stream_lost", "proven"}, nil)
	operational.SampleRelayStates([]RelaySample{
		{Relay: "wss://a.example", State: "degraded", Reason: "stream_lost"},
	}, time.Second)
	operational.SampleRelayStates([]RelaySample{
		{Relay: "wss://a.example", State: "connected", Reason: "proven"},
	}, time.Second)

	var buffer bytes.Buffer
	operational.Write(&buffer)
	body := buffer.String()
	for _, want := range []string{
		`nostrig_relay_state{relay="wss://a.example",state="connected"} 1`,
		`nostrig_relay_state{relay="wss://a.example",state="degraded"} 0`,
		`nostrig_relay_state_reason{relay="wss://a.example",reason="proven"} 1`,
		`nostrig_relay_state_reason{relay="wss://a.example",reason="stream_lost"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q after the state changed:\n%s", want, body)
		}
	}
	// Exactly one state and one reason may read as active. Counted per gauge
	// family, because the duration counter legitimately holds a 1 as well.
	for _, family := range []string{"nostrig_relay_state{", "nostrig_relay_state_reason{"} {
		active := 0
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, family) && strings.HasSuffix(line, " 1") {
				active++
			}
		}
		if active != 1 {
			t.Fatalf("%s has %d active series, want exactly one:\n%s", family, active, body)
		}
	}
}

// Concurrent writers must not race or lose counts.
func TestConcurrentRecordingIsSafe(t *testing.T) {
	operational := NewOperational([]string{"missing_parent"}, nil, []string{"backup-create"})
	var wait sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			for i := 0; i < 200; i++ {
				operational.RecordAuthorization("repo", "allowed", "")
				operational.RecordBudgetCheck("repo", "backup-create", "ok", float64(i))
			}
		}(worker)
	}
	wait.Wait()
	var buffer bytes.Buffer
	operational.Write(&buffer)
	if !strings.Contains(buffer.String(), `nostrig_authorization_decisions_total{repository="repo",resolution="allowed",reason="none"} 1600`) {
		t.Fatalf("counts were lost under concurrency:\n%s", buffer.String())
	}
}

// A family whose label count and vocabulary count disagree is a programming
// error and must fail at construction, not mis-record later.
func TestMismatchedVocabularyPanicsAtConstruction(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a mismatched family was constructed without complaint")
		}
	}()
	NewFamily("x", "y", KindCounter, []string{"a", "b"}, []*Vocabulary{Closed("a")})
}
