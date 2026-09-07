package dailyjourney

import (
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/backup"
)

// day runs one phase and stops the week if it fails. The days are not
// independent: a Tuesday that ran against a Monday that did not happen would
// report failures nobody could read.
func (w *week) day(t *testing.T, name string, run func(*testing.T)) {
	t.Helper()
	if !t.Run(name, run) {
		t.Fatalf("%s failed; the rest of the week depends on it", name)
	}
}

// TestATeamOperatesAWholeWeekWithoutLinear is the Phase 3 criterion:
//
//	"A team can operate daily without Linear for issues, projects, cycles,
//	 views, triage, notifications, integrations, analytics, and administration."
//
// The days run in order against one corpus because that is what the criterion
// says. A suite of independent subtests, each with its own fixture, would prove
// that each subsystem works in isolation -- which every workstream already
// proved -- and would prove nothing about a week.
func TestATeamOperatesAWholeWeekWithoutLinear(t *testing.T) {
	w := newWeek(t)

	w.day(t, "day 1: administration", w.day1Administration)
	w.day(t, "day 1: the configuration is state, not cache", w.assertConfigurationSurvivesRederivation)
	w.day(t, "day 2: three surfaces", w.day2ThreeSurfaces)
	w.day(t, "day 3: the outside request", w.day3OutsideRequest)
	w.day(t, "day 4: work", w.day4Work)
	w.day(t, "day 5: the cycle closes", w.day5CycleCloses)
	w.day(t, "extra: import, reverse, export", w.extraImportAndExport)
	w.day(t, "the week is state, not cache", w.assertTheWeekSurvivesRederivation)
}

// assertTheWeekSurvivesRederivation closes the criterion.
//
// Everything above happened through one index in one order. This asserts the
// two things that make it a week a TEAM had rather than a week this process
// had: the same answers come back after the index re-derives its own history,
// and again from a reader that has only ever seen the signed events, in an
// order no relay promised.
//
// The comparison is the whole-repository projection fingerprint with
// generation-scoped metadata removed -- every task, project, cycle, saved view,
// dashboard, app registration, grant and intake record at once. A comparison
// that looked only at tasks would call a lost saved view a pass.
func (w *week) assertTheWeekSurvivesRederivation(t *testing.T) {
	live := w.fingerprint()

	w.rebuild()
	rebuilt := w.fingerprint()
	if rebuilt.Digest != live.Digest {
		t.Fatalf("rebuilding the week changed it: %s -> %s", live.Digest, rebuilt.Digest)
	}

	// A reader holding nothing but the signed events, in the order a relay
	// serves them.
	//
	// The order is publication order rather than a permutation, and the reason
	// is stated rather than assumed: by this point the corpus is a causal
	// operation stream, and a checkpoint names the exact replay basis it
	// continues. Handing a reader a task's checkpoint before the operations it
	// summarises is not an arrival order any relay can produce. Arrival-order
	// independence for that stream is proven where it belongs -- 285 frozen
	// orders in internal/materializer -- and for the replaceable entity families
	// by day 1, which replays the whole configuration with its entity stream
	// reversed. What this adds is that the composed week converges.
	store, _ := w.independentReader("week-reader", w.published)
	independent, err := backup.Fingerprint(w.ctx, store, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !independent.Present {
		t.Fatal("a reader replaying the week's events derived no projection at all")
	}
	if independent.Digest != rebuilt.Digest {
		t.Fatalf("a reader holding only the signed events derived a different week:\n  ours=%s\ntheirs=%s",
			rebuilt.Digest, independent.Digest)
	}

	// And a third reader, on a clock a decade further on again.
	//
	// Convergence must not depend on WHEN somebody syncs. Since nostrig-sx5v the
	// ingest fold reads no clock at all -- a signed event is judged at its own
	// signed instant, for skew and for whether the grants behind it have lapsed
	// since -- and this is the assertion that says so. If any wall-clock
	// comparison returns to the ingest path, two readers a decade apart will
	// disagree here long before an operator notices in production.
	distantStore, _ := w.independentReaderAt("week-reader-decade", w.published,
		func() time.Time { return weekStart.AddDate(10, 0, 0) })
	distant, err := backup.Fingerprint(w.ctx, distantStore, w.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !distant.Present || distant.Digest != rebuilt.Digest {
		t.Fatalf("a reader syncing ten years later derived a different week:\n  ours=%s\ntheirs=%s (present=%t)",
			rebuilt.Digest, distant.Digest, distant.Present)
	}

	t.Logf("the week converged: %d signed events, one projection digest %s",
		len(w.published), rebuilt.Digest[:16])
}
