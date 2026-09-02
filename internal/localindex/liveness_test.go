package localindex

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// A refresh that never reached a relay must not report authoritative coverage.
//
// This is the regression for nostrig-no7: a workspace pointed at a relay that
// is not listening used to finish with no error, complete coverage and no open
// gaps, which is the exact evidence a read relies on to answer authoritatively.
// An outage has to read as a withheld answer, not as an empty repository.
func TestRefreshAgainstAnUnreachableRelayWithholdsCoverage(t *testing.T) {
	ctx := context.Background()
	report, err := refreshAgainst(ctx, t, fakerelay.ClosedPortURL(), false)

	if !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("err=%v, want an incomplete-history error", err)
	}
	if !report.Incomplete {
		t.Fatal("the report claims a complete refresh over a relay it never reached")
	}
	if report.Coverage.State == indexstore.CompletenessComplete {
		t.Fatalf("coverage=%s, want anything but complete", report.Coverage.State)
	}
	if len(report.Coverage.OpenGaps) == 0 {
		t.Fatal("no gap records why the refresh proved nothing")
	}
	for _, gap := range report.Coverage.OpenGaps {
		if gap.Reason != indexstore.ReasonRelayUnreachable {
			t.Fatalf("gap %s reason=%s, want %s", gap.ID, gap.Reason, indexstore.ReasonRelayUnreachable)
		}
	}
	if len(report.Scans) == 0 {
		t.Fatal("no scan was recorded")
	}
	for _, scan := range report.Scans {
		if scan.Error == "" || scan.Coverage.NetworkState == indexstore.CompletenessComplete {
			t.Fatalf("scan=%#v, want a recorded failure and incomplete network state", scan)
		}
	}
}

// An unreachable relay is still reported rather than raised when the caller
// asked for a qualified partial refresh, so offline and degraded workflows keep
// working: they are told the reads are stale instead of being refused outright.
func TestRefreshAgainstAnUnreachableRelayStaysReportableWhenIncompleteIsAllowed(t *testing.T) {
	ctx := context.Background()
	report, err := refreshAgainst(ctx, t, fakerelay.ClosedPortURL(), true)
	if err != nil {
		t.Fatalf("err=%v, want a reported partial refresh", err)
	}
	if !report.Incomplete || report.Compatibility.State != CompatibilityNotUpdatedIncomplete {
		t.Fatalf("report=%#v, want an incomplete refresh that gated the compatibility projection", report)
	}
}

// The control that keeps the fix honest: a relay that is reachable and holds
// nothing matching the query has answered it. That is complete coverage over an
// empty history, and a repository with no tasks yet must stay readable.
func TestRefreshAgainstAReachableEmptyRelayRecordsCompleteCoverage(t *testing.T) {
	ctx := context.Background()
	relay := fakerelay.Start(t, fakerelay.Script{})
	report, err := refreshAgainst(ctx, t, relay.URL(), false)
	if err != nil {
		t.Fatalf("err=%v, want a complete refresh", err)
	}
	if report.Incomplete {
		t.Fatalf("report=%#v, want a complete refresh over an empty relay", report)
	}
	if report.Coverage.State != indexstore.CompletenessComplete || len(report.Coverage.OpenGaps) != 0 {
		t.Fatalf("coverage=%s gaps=%d, want complete and gap-free", report.Coverage.State, len(report.Coverage.OpenGaps))
	}
	if relay.Requests() == 0 {
		t.Fatal("the relay was never asked anything")
	}
}

// A relay that drops the stream before acknowledging it has proven nothing
// either, and the recorded gap says that it was a lost stream rather than an
// unreachable host.
func TestRefreshAgainstARelayThatDiesMidStreamWithholdsCoverage(t *testing.T) {
	ctx := context.Background()
	relay := fakerelay.Start(t, fakerelay.Script{Behavior: fakerelay.BehaviorDropBeforeEOSE})
	report, err := refreshAgainst(ctx, t, relay.URL(), false)
	if !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("err=%v, want an incomplete-history error", err)
	}
	if !report.Incomplete || report.Coverage.State == indexstore.CompletenessComplete {
		t.Fatalf("report=%#v, want withheld coverage", report)
	}
	for _, gap := range report.Coverage.OpenGaps {
		if gap.Reason != indexstore.ReasonSubscriptionLost {
			t.Fatalf("gap %s reason=%s, want %s", gap.ID, gap.Reason, indexstore.ReasonSubscriptionLost)
		}
	}
}

// refreshAgainst runs one real verified refresh through the production relay
// transport, which is the seam the defect lived behind.
func refreshAgainst(ctx context.Context, t *testing.T, relay string, allowIncomplete bool) (SyncReport, error) {
	t.Helper()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	config := Config{
		Repository:      "30617:" + gonostr.Generate().Public().Hex() + ":repo",
		Relays:          []string{relay},
		IndexPath:       "index.db",
		UpperBound:      100,
		MaxEvents:       100,
		AllowIncomplete: allowIncomplete,
	}
	return Refresh(ctx, config, Dependencies{Store: store, Relay: indexer.NewDefaultNostrSource()})
}
