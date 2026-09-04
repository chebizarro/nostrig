package team

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// Criterion (d): board, list, cycle, and project clients recover subscription
// gaps before claiming freshness.
//
// A "gap" here is not a metaphor. It is the difference between a relay that
// answered a subscription and had nothing more to send, and a relay that never
// acknowledged the subscription at all — a difference that only exists in the
// connection lifecycle, which is why this suite runs against a real websocket
// relay (in-process, scripted) rather than a stubbed source.
//
// The property has two halves and both are proved here:
//
//  1. While a gap is open, no freshness is claimed. The refresh reports itself
//     incomplete, refuses outright unless the caller explicitly opted into a
//     qualified answer, and the cycle and project reads a board is built from
//     return "unresolved" rather than an answer that looks authoritative.
//  2. The gap is recoverable. A later refresh that does complete closes it, and
//     only then do the same reads qualify.
//
// Written the other way round — assert the good case only — the suite would
// pass against an implementation that never checked anything.
func TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishWorkflow()
	f.publishProjects()
	f.publishCycles()

	script := make([]gonostr.Event, 0, len(f.published))
	for _, event := range f.published {
		script = append(script, *event)
	}

	indexPath := filepath.Join(t.TempDir(), "client-index.db")
	upperBound := f.at.Add(time.Hour).Unix()

	// A relay that delivers the events and then severs the connection without
	// acknowledging the subscription: the client has some of the history and no
	// evidence that it has all of it.
	gappy := fakerelay.Start(t, fakerelay.Script{
		Events: script, Behavior: fakerelay.BehaviorDropBeforeEOSE,
		PauseBeforeTermination: 10 * time.Millisecond,
	})

	// Default behaviour first: a refresh that cannot prove coverage refuses.
	// This is the part of the criterion that matters most — the client does not
	// have to remember to check.
	if _, err := f.refresh(indexPath, []string{gappy.URL()}, upperBound, false); err == nil {
		t.Fatal("a refresh with an unacknowledged subscription reported success")
	} else if !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("refusal reason = %v, want an incomplete-history error", err)
	}

	// A caller that explicitly opted into a qualified answer gets one, and it
	// says so in every field a client reads.
	report, err := f.refresh(indexPath, []string{gappy.URL()}, upperBound, true)
	if err != nil {
		t.Fatalf("qualified refresh: %v", err)
	}
	if !report.Incomplete {
		t.Fatalf("a dropped subscription produced a complete report: %+v", report.Coverage)
	}
	if report.Compatibility.State != localindex.CompatibilityNotUpdatedIncomplete {
		t.Fatalf("compatibility state = %q, want the incomplete state", report.Compatibility.State)
	}
	if report.Coverage.State == indexstore.CompletenessComplete && len(report.Coverage.OpenGaps) == 0 {
		t.Fatalf("coverage claimed completeness over a dropped subscription: %+v", report.Coverage)
	}
	// Worth stating exactly, because it is easy to assume the opposite: an
	// incomplete refresh still activates a generation. That is deliberate — a
	// client with partial history is better off reading it than reading
	// nothing — and it is precisely why completeness has to travel with the
	// read rather than with the existence of a generation. The next assertion
	// is the one that matters.
	if report.ActiveGeneration == "" {
		t.Fatal("a qualified refresh produced no generation to qualify")
	}

	// And the reads a board, a list, a cycle view, and a project view are built
	// from decline to answer. Not an empty answer: an unresolved one.
	store, err := indexsqlite.Open(f.ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	assertReadsAreUnresolved(t, f, store)

	// Recovery. The same client, the same index, and — this is the part that
	// matters — the same relay, now answering properly. A gap is recorded
	// against the relay it was opened on, so recovering it against a different
	// relay would prove nothing: the original gap would stay open forever, and
	// the client would be right to keep refusing.
	gappy.Recover(fakerelay.BehaviorComplete)
	recovered, err := f.refresh(indexPath, []string{gappy.URL()}, upperBound, false)
	if err != nil {
		t.Fatalf("recovery refresh: %v coverage=%+v", err, recovered.Coverage)
	}
	if recovered.Incomplete {
		t.Fatalf("the recovery refresh stayed incomplete: %+v", recovered.Coverage)
	}
	if recovered.Coverage.State != indexstore.CompletenessComplete || len(recovered.Coverage.OpenGaps) != 0 {
		t.Fatalf("recovered coverage = %+v", recovered.Coverage)
	}
	if recovered.ActiveGeneration == "" {
		t.Fatal("a complete refresh activated no generation")
	}

	// Only now do the same reads qualify.
	assertReadsQualify(t, f, store)
}

// refresh runs one production local refresh against one relay.
func (f *teamFixture) refresh(indexPath string, relays []string, upperBound int64, allowIncomplete bool) (localindex.SyncReport, error) {
	f.t.Helper()
	store, err := indexsqlite.Open(f.ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	features := store.Features()
	return localindex.Refresh(f.ctx, localindex.Config{
		Repository: f.repository, Relays: append([]string(nil), relays...), IndexPath: indexPath,
		UpperBound: upperBound, MaxEvents: localindex.DefaultMaxEvents,
		ProtocolVersion:     localindex.DefaultProtocolVersion,
		MaterializerVersion: localindex.DefaultMaterializerVersion,
		AllowIncomplete:     allowIncomplete,
	}, localindex.Dependencies{
		Store: store, Relay: indexer.NewDefaultNostrSource(), Authorizer: acceptanceAuthorizer{},
		FTS5Available: features.FTS5Available, FTS5Enabled: features.FTS5Enabled,
	})
}

func assertReadsAreUnresolved(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	cycles, err := cycle.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := cycles.ResolveCurrent(f.ctx, cycle.ResolutionRequest{
		Repository: f.repository, Coordinate: f.cycleCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution == indexstore.AuthorizationAllowed {
		t.Fatalf("a cycle read answered over an open subscription gap: %#v", decision)
	}

	projects, err := project.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	projectDecision, err := projects.ResolveCurrent(f.ctx, project.ResolutionRequest{
		Repository: f.repository, Coordinate: f.projectCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if projectDecision.Resolution == indexstore.AuthorizationAllowed {
		t.Fatalf("a project read answered over an open subscription gap: %#v", projectDecision)
	}
}

func assertReadsQualify(t *testing.T, f *teamFixture, store indexstore.Store) {
	t.Helper()
	cycles, err := cycle.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := cycles.ResolveCurrent(f.ctx, cycle.ResolutionRequest{
		Repository: f.repository, Coordinate: f.cycleCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
		t.Fatalf("a recovered cycle read = %#v", decision)
	}

	projects, err := project.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	projectDecision, err := projects.ResolveCurrent(f.ctx, project.ResolutionRequest{
		Repository: f.repository, Coordinate: f.projectCoordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if projectDecision.Resolution != indexstore.AuthorizationAllowed || !projectDecision.Found {
		t.Fatalf("a recovered project read = %#v", projectDecision)
	}
}
