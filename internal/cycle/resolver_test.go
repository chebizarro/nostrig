package cycle

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type resolverFixture struct {
	owner       string
	repository  string
	policy      string
	policyEvent string
	team        string
	generation  string
	store       indexstore.Store
}

func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()
	ctx := context.Background()
	f := &resolverFixture{
		owner: strings.Repeat("a", 64), policyEvent: strings.Repeat("c", 64),
		generation: "cycle-generation",
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store = store
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, f.repository, f.generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *resolverFixture) coordinate(t *testing.T, team, id string) string {
	t.Helper()
	scope, err := protocol.CycleScope(f.repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(f.owner, scope, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func (f *resolverFixture) payload(t *testing.T, team, id string, sequence uint32, start, end string) protocol.CycleV1 {
	t.Helper()
	predecessor, predecessorEvent := "", ""
	if sequence > protocol.MinCycleSequence {
		// The projection under test is written directly, so the pin only has to
		// be well-formed; whether it resolves is the indexer fold's question.
		predecessor = f.coordinate(t, team, "c-0"+string(rune('0'+sequence-1)))
		predecessorEvent = strings.Repeat("e", 64)
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: f.repository, Team: team, ID: id,
		CycleCoordinate: f.coordinate(t, team, id), Action: protocol.CycleActionCreate, Creator: f.owner,
		Policy: f.policy, PolicyEventID: f.policyEvent, Sequence: sequence,
		PredecessorCycle: predecessor, PredecessorEventID: predecessorEvent,
		Name: "Cycle " + id, TimeZone: "America/Vancouver", StartDate: start, EndDate: end,
		CooldownDays: 2, RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

// put projects one cycle with an explicit qualification, so the resolver's
// handling of each completeness value is exercised without reproducing the fold.
func (f *resolverFixture) put(t *testing.T, payload protocol.CycleV1, eventID string, createdAt int64, completeness indexstore.Completeness, reason, chainReason indexstore.ReasonCode) indexstore.CycleRecord {
	t.Helper()
	key, err := indexstore.CycleKeyForCoordinate(payload.CycleCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: f.generation, Cycle: payload, EventID: eventID,
		Author: f.owner, CreatedAt: createdAt, Completeness: completeness,
		Reason: reason, ChainReason: chainReason,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := uint64(0)
	if err := f.store.View(context.Background(), func(tx indexstore.ReadTx) error {
		existing, found, viewErr := tx.Cycle(ctx(), key, f.generation)
		if viewErr == nil && found {
			expected = existing.RowRevision
		}
		return viewErr
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.PutCycleRevision(ctx(), record); err != nil {
			return err
		}
		_, err := tx.ReplaceCycleProjection(ctx(), record, expected)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func ctx() context.Context { return context.Background() }

// A settled cycle resolves with both halves of its evidence complete.
func TestResolveCurrentReturnsSettledEvidence(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	payload := f.payload(t, "", "c-01", 1, "2026-01-05", "2026-01-19")
	record := f.put(t, payload, strings.Repeat("1", 64), 1_700_000_000, indexstore.CompletenessComplete, "", "")

	decision, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: record.Coordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found || !decision.Complete() {
		t.Fatalf("decision=%#v", decision)
	}
	if decision.EventID != record.EventID || decision.Cycle.ID != "c-01" {
		t.Fatalf("decision=%#v", decision)
	}
}

// The two halves of the evidence are reported apart, because a cycle can be a
// well-formed successor of its own previous revision and still sit behind a gap
// in its scope's numbering. A caller told only "incomplete" could not act.
func TestResolveCurrentSeparatesRecordAndChainEvidence(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	payload := f.payload(t, "", "c-02", 2, "2026-01-21", "2026-02-04")
	record := f.put(t, payload, strings.Repeat("2", 64), 1_700_000_100,
		indexstore.CompletenessPendingParents, ReasonCyclePredecessorUnresolved, ReasonCyclePredecessorUnresolved)

	decision, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: record.Coordinate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Evidence.RecordCompleteness != indexstore.CompletenessComplete {
		t.Fatalf("record completeness = %q, want complete: the revision itself is fine", decision.Evidence.RecordCompleteness)
	}
	if decision.Evidence.SequenceCompleteness != indexstore.CompletenessPendingParents {
		t.Fatalf("sequence completeness = %q", decision.Evidence.SequenceCompleteness)
	}
	if decision.Complete() {
		t.Fatal("a cycle behind an unresolved predecessor reported settled evidence")
	}

	// A caller demanding settled evidence is refused rather than handed a
	// qualification it might not read.
	strict, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: record.Coordinate, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strict.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("strict decision=%#v", strict)
	}
}

// An absent cycle is a decided no; an unretained pinned revision is a different
// answer with its own reason.
func TestResolveDistinguishesAbsentFromUnknownRevision(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	coordinate := f.coordinate(t, "", "c-01")

	absent, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{Repository: f.repository, Coordinate: coordinate})
	if err != nil {
		t.Fatal(err)
	}
	if absent.Resolution != indexstore.AuthorizationDenied || absent.Evidence.Reason != ReasonCycleAbsent {
		t.Fatalf("absent=%#v", absent)
	}

	unknown, err := resolver.ResolveRevision(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: coordinate, EventID: strings.Repeat("7", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Resolution != indexstore.AuthorizationDenied || unknown.Evidence.Reason != ReasonCycleRevisionUnknown {
		t.Fatalf("unknown=%#v", unknown)
	}
	if _, err := resolver.ResolveRevision(ctx(), ResolutionRequest{Repository: f.repository, Coordinate: coordinate}); err == nil {
		t.Fatal("a revision lookup with no event id was accepted")
	}
}

// A pinned revision stays answerable after the cycle has moved on, which is what
// makes a successor's sequence pin verifiable at replay time.
func TestResolveRevisionReadsASupersededRevision(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	root := f.payload(t, "", "c-01", 1, "2026-01-05", "2026-01-19")
	first := strings.Repeat("1", 64)
	f.put(t, root, first, 1_700_000_000, indexstore.CompletenessComplete, "", "")
	successor := root
	successor.Action = protocol.CycleActionUpdate
	successor.PreviousEventID = first
	successor.Name = "Cycle 1 (hardening)"
	f.put(t, successor, strings.Repeat("2", 64), 1_700_000_100, indexstore.CompletenessComplete, "", "")

	decision, err := resolver.ResolveRevision(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: root.CycleCoordinate, EventID: first,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Found || decision.Cycle.Name != "Cycle c-01" {
		t.Fatalf("decision=%#v", decision)
	}
}

// The current cycle is derived from signed dates in the cycle's own zone, and
// the answer is refused when the scope has not settled: "there is no current
// cycle" and "the current cycle has not reached this workspace" are answers a
// caller about to assign work must not confuse.
func TestCurrentForScopeIsPhaseDerivedAndFailsClosed(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, f.payload(t, "", "c-01", 1, "2026-01-05", "2026-01-19"), strings.Repeat("1", 64),
		1_700_000_000, indexstore.CompletenessComplete, "", "")
	f.put(t, f.payload(t, "", "c-02", 2, "2026-01-21", "2026-02-04"), strings.Repeat("2", 64),
		1_700_000_100, indexstore.CompletenessComplete, "", "")

	during := time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC)
	decision, err := resolver.CurrentForScope(ctx(), f.repository, "", during, true)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.Cycle.ID != "c-01" {
		t.Fatalf("decision=%#v", decision)
	}
	if decision.Phase != protocol.CyclePhaseCurrent {
		t.Fatalf("phase = %q", decision.Phase)
	}

	// The cooldown gap between the two cycles is not "current" for either.
	gap := time.Date(2026, 1, 20, 20, 0, 0, 0, time.UTC)
	quiet, err := resolver.CurrentForScope(ctx(), f.repository, "", gap, true)
	if err != nil {
		t.Fatal(err)
	}
	if quiet.Resolution != indexstore.AuthorizationDenied || quiet.Evidence.Reason != ReasonCycleAbsent {
		t.Fatalf("cooldown decision=%#v", quiet)
	}

	// One unsettled cycle anywhere in the scope refuses the whole question.
	f.put(t, f.payload(t, "", "c-03", 3, "2026-02-06", "2026-02-20"), strings.Repeat("3", 64),
		1_700_000_200, indexstore.CompletenessPendingParents, ReasonCyclePredecessorUnresolved, ReasonCyclePredecessorUnresolved)
	unsettled, err := resolver.CurrentForScope(ctx(), f.repository, "", during, true)
	if err != nil {
		t.Fatal(err)
	}
	if unsettled.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("unsettled decision=%#v", unsettled)
	}
	// A reader that accepts qualified evidence still gets the answer.
	relaxed, err := resolver.CurrentForScope(ctx(), f.repository, "", during, false)
	if err != nil {
		t.Fatal(err)
	}
	if relaxed.Resolution != indexstore.AuthorizationAllowed || relaxed.Cycle.ID != "c-01" {
		t.Fatalf("relaxed decision=%#v", relaxed)
	}
}

// A team scope and a repository scope are separate schedules. Asking one must
// never answer from the other.
func TestCurrentForScopeSeparatesTeamAndRepositorySchedules(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, f.payload(t, f.team, "c-01", 1, "2026-01-05", "2026-01-19"), strings.Repeat("1", 64),
		1_700_000_000, indexstore.CompletenessComplete, "", "")

	during := time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC)
	team, err := resolver.CurrentForScope(ctx(), f.repository, f.team, during, true)
	if err != nil {
		t.Fatal(err)
	}
	if team.Resolution != indexstore.AuthorizationAllowed || team.Cycle.Team != f.team {
		t.Fatalf("team decision=%#v", team)
	}
	repository, err := resolver.CurrentForScope(ctx(), f.repository, "", during, true)
	if err != nil {
		t.Fatal(err)
	}
	if repository.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("a team cycle answered the repository scope: %#v", repository)
	}
	if _, err := resolver.CurrentForScope(ctx(), f.repository, "30617:"+f.owner+":other", during, true); err == nil {
		t.Fatal("a team anchored elsewhere was accepted as a scope")
	}
}

// A repository with no projection generation has answered nothing yet, which is
// not the same as holding no cycles.
func TestResolveWithoutAnActiveGenerationIsUnresolved(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	other := "30617:" + strings.Repeat("b", 64) + ":elsewhere"
	coordinate, err := protocol.CycleCoordinate(f.owner, other, "c-01")
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{Repository: other, Coordinate: coordinate})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Evidence.Reason != indexstore.ReasonProjectionUnavailable {
		t.Fatalf("decision=%#v", decision)
	}
	if _, err := NewResolver(nil); err == nil {
		t.Fatal("a resolver was built with no store")
	}
}

// A scope holding a revision that has no projected winner is not settled. An
// identity whose only revision is waiting for the revision it replaces produces
// no projection row at all, so judging the scope by its projection alone would
// call it settled while holding a signed cycle it cannot place.
func TestCurrentForScopeSeesRevisionsWithNoProjectedWinner(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, f.payload(t, "", "c-01", 1, "2026-01-05", "2026-01-19"), strings.Repeat("1", 64),
		1_700_000_000, indexstore.CompletenessComplete, "", "")

	// A retained revision of another identity, pending its own predecessor, with
	// no projection row of its own.
	orphan := f.payload(t, "", "c-99", 1, "2026-01-05", "2026-01-19")
	orphan.Action = protocol.CycleActionUpdate
	orphan.PreviousEventID = strings.Repeat("d", 64)
	key, err := indexstore.CycleKeyForCoordinate(orphan.CycleCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: f.generation, Cycle: orphan,
		EventID: strings.Repeat("8", 64), Author: f.owner, CreatedAt: 1_700_000_500,
		Completeness: indexstore.CompletenessPendingParents, Reason: indexstore.ReasonMissingParent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx(), func(tx indexstore.WriteTx) error {
		return tx.PutCycleRevision(ctx(), record)
	}); err != nil {
		t.Fatal(err)
	}

	during := time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC)
	decision, err := resolver.CurrentForScope(ctx(), f.repository, "", during, true)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("a scope holding an unplaceable revision answered %q", decision.Resolution)
	}
}

// The two qualifications are reported apart even when both hold at once: a
// revision waiting for its own predecessor can also sit behind a rejected chain,
// and reporting the rejection as pending would tell an operator to wait for
// something that will not arrive.
func TestEvidenceReportsBothQualificationsFaithfully(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	payload := f.payload(t, "", "c-02", 2, "2026-01-21", "2026-02-04")
	record := f.put(t, payload, strings.Repeat("2", 64), 1_700_000_100,
		indexstore.CompletenessPendingParents, indexstore.ReasonMissingParent, ReasonCycleSequenceGap)

	decision, err := resolver.ResolveCurrent(ctx(), ResolutionRequest{
		Repository: f.repository, Coordinate: record.Coordinate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Evidence.RecordCompleteness != indexstore.CompletenessPendingParents ||
		decision.Evidence.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("record evidence = %q/%q", decision.Evidence.RecordCompleteness, decision.Evidence.Reason)
	}
	if decision.Evidence.SequenceCompleteness != indexstore.CompletenessBoundedIncomplete ||
		decision.Evidence.SequenceReason != ReasonCycleSequenceGap {
		t.Fatalf("sequence evidence = %q/%q", decision.Evidence.SequenceCompleteness, decision.Evidence.SequenceReason)
	}
	if decision.Author != f.owner || decision.CreatedAt != 1_700_000_100 {
		t.Fatalf("provenance = %q/%d", decision.Author, decision.CreatedAt)
	}
}

// An unprojected repository must not read as one holding no cycles. A listing
// that returned an empty slice would be an authoritative empty schedule.
func TestListRefusesAnUnprojectedRepository(t *testing.T) {
	f := newResolverFixture(t)
	resolver, err := NewResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	other := "30617:" + strings.Repeat("b", 64) + ":elsewhere"
	if _, err := resolver.List(ctx(), indexstore.CycleQuery{Repository: other}); err == nil {
		t.Fatal("an unprojected repository listed as an empty schedule")
	}
	// The fixture repository is projected, so it lists -- empty is a real answer
	// there.
	if _, err := resolver.List(ctx(), indexstore.CycleQuery{Repository: f.repository}); err != nil {
		t.Fatal(err)
	}
}
