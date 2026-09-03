package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// cycleTestAuthorizer allows every cycle. Signer authority is proven in
// internal/coordination; this file exercises projection, not policy.
type cycleTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *cycleTestAuthorizer) DecideCycle(context.Context, AuthorizedEvent, protocol.CycleV1) (AuthorizationResult, error) {
	return a.decide()
}

type cycleScenario struct {
	owner       gonostr.SecretKey
	ownerPub    string
	rival       gonostr.SecretKey
	rivalPub    string
	repository  string
	policy      string
	policyEvent string
	at          time.Time
	events      []*gonostr.Event
}

func newCycleScenario(t *testing.T) *cycleScenario {
	t.Helper()
	var owner, rival gonostr.SecretKey
	owner[31], rival[31] = 71, 72
	s := &cycleScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		rival: rival, rivalPub: rival.Public().Hex(),
		policyEvent: hexKey(0xc1), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	return s
}

func (s *cycleScenario) coordinate(t *testing.T, author, id string) string {
	t.Helper()
	coordinate, err := protocol.CycleCoordinate(author, s.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

// cycle builds one repository-scoped cycle payload.
func (s *cycleScenario) cycle(t *testing.T, author, id string, sequence uint32, start, end, predecessor, predecessorEvent, previous string) protocol.CycleV1 {
	t.Helper()
	action := protocol.CycleActionCreate
	if previous != "" {
		action = protocol.CycleActionUpdate
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: s.repository, ID: id,
		CycleCoordinate: s.coordinate(t, author, id), Action: action, Creator: author,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		Sequence: sequence, PredecessorCycle: predecessor, PredecessorEventID: predecessorEvent,
		Name: "Cycle " + id, TimeZone: "America/Vancouver",
		StartDate: start, EndDate: end, CooldownDays: 2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

func (s *cycleScenario) sign(t *testing.T, payload protocol.CycleV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildCycleEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

// build assembles a three-cycle chain plus one successor revision, which is the
// smallest scenario that exercises both folds at once.
func (s *cycleScenario) build(t *testing.T) {
	t.Helper()
	first := s.sign(t, s.cycle(t, s.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), s.owner, s.at)
	// A successor revision of cycle 1: the chain pins the root revision, so this
	// also proves a pin stays verifiable after its target has been revised.
	renamed := s.cycle(t, s.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", first.ID.Hex())
	renamed.Name = "Cycle 1 (hardening)"
	s.sign(t, renamed, s.owner, s.at.Add(time.Minute))

	second := s.sign(t, s.cycle(t, s.ownerPub, "c-02", 2, "2026-01-21", "2026-02-04",
		s.coordinate(t, s.ownerPub, "c-01"), first.ID.Hex(), ""), s.owner, s.at.Add(2*time.Minute))
	s.sign(t, s.cycle(t, s.ownerPub, "c-03", 3, "2026-02-06", "2026-02-20",
		s.coordinate(t, s.ownerPub, "c-02"), second.ID.Hex(), ""), s.owner, s.at.Add(3*time.Minute))
}

func newCycleIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &cycleTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

// cycleFingerprint is the deterministic evidence two ingests must agree on. It
// includes both qualifications, because a projection that reached the same
// current revision by a different chain verdict is not the same answer.
func cycleFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		cycles, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: repository, IncludeClosed: true})
		if err != nil {
			return err
		}
		for _, record := range cycles {
			lines = append(lines, strings.Join([]string{
				"cycle", record.Key.Scope, record.Coordinate, record.EventID, record.ProjectionDigest,
				string(record.Completeness), string(record.Reason), string(record.ChainReason),
			}, ":"))
		}
		revisions, err := tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range revisions {
			lines = append(lines, strings.Join([]string{
				"revision", record.Coordinate, record.EventID,
				string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	body, err := json.Marshal(lines)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// ingestRetained ingests events whose chain the fold deliberately refuses. A
// refusal is the point of these scenarios, so the assertion is that the event is
// still accepted, validated, and retained -- not that it was applied.
func ingestRetained(t *testing.T, idx *Indexer, events []*gonostr.Event) {
	t.Helper()
	ctx := context.Background()
	for _, event := range events {
		result, err := idx.Ingest(ctx, SourceEnvelope{Event: event})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.EventID != event.ID.Hex() {
			t.Fatalf("ingest %s returned event %q", event.ID.Hex(), result.EventID)
		}
	}
}

func cycleRecordFor(t *testing.T, store indexstore.Store, repository, coordinate string) (indexstore.CycleRecord, bool) {
	t.Helper()
	ctx := context.Background()
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	var record indexstore.CycleRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Cycle(ctx, key, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

// TestCycleProjectionIsPermutationIndependent is the item's acceptance
// criterion: the same cycle events, ingested in any order, produce the same
// current revisions, the same sequence-chain qualifications, and the same
// projection digests.
//
// It matters more here than for a single-identity family because a cycle scope
// is folded as a whole: releasing cycle 3 depends on cycle 2, which depends on
// cycle 1, so an arrival order that walked the chain backwards is the case an
// incremental projection would get wrong.
func TestCycleProjectionIsPermutationIndependent(t *testing.T) {
	scenario := newCycleScenario(t)
	scenario.build(t)
	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "canonical.db"))
	ingestAll(t, idx, scenario.events)
	want := cycleFingerprint(t, store, scenario.repository)

	for index, permutation := range permuteEvents(scenario.events) {
		other, otherStore := newCycleIndexer(t, filepath.Join(t.TempDir(), "permutation.db"))
		ingestAll(t, other, permutation)
		if got := cycleFingerprint(t, otherStore, scenario.repository); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
}

// Every cycle in a settled chain is complete, and the chain qualification is
// empty. This pins what "settled" looks like so the failure cases below are
// distinguishable from a fold that qualifies everything.
func TestSettledCycleChainIsComplete(t *testing.T) {
	scenario := newCycleScenario(t)
	scenario.build(t)
	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "settled.db"))
	ingestAll(t, idx, scenario.events)

	for _, id := range []string{"c-01", "c-02", "c-03"} {
		coordinate := scenario.coordinate(t, scenario.ownerPub, id)
		record, found := cycleRecordFor(t, store, scenario.repository, coordinate)
		if !found {
			t.Fatalf("cycle %s is not projected", id)
		}
		if record.Completeness != indexstore.CompletenessComplete || record.Reason != "" || record.ChainReason != "" {
			t.Fatalf("cycle %s = %s/%s/%s", id, record.Completeness, record.Reason, record.ChainReason)
		}
	}
	// The successor revision won its identity, so cycle 1 renders as the later
	// revision while the chain still pins the root revision.
	record, _ := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-01"))
	if record.Cycle.Name != "Cycle 1 (hardening)" {
		t.Fatalf("cycle 1 current name = %q", record.Cycle.Name)
	}
}

// A cycle whose numbered predecessor has not arrived is retained and pending,
// and so is everything behind it. The predecessor's arrival releases the whole
// tail without a replay path.
func TestCyclePendingPredecessorReleasesOnArrival(t *testing.T) {
	scenario := newCycleScenario(t)
	scenario.build(t)
	// scenario.events[0] is cycle 1's root, which cycle 2 pins.
	root := scenario.events[0]
	withheld := make([]*gonostr.Event, 0, len(scenario.events)-1)
	for _, event := range scenario.events {
		if event.ID == root.ID {
			continue
		}
		withheld = append(withheld, event)
	}

	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "pending.db"))
	ingestAll(t, idx, withheld)
	for _, id := range []string{"c-02", "c-03"} {
		coordinate := scenario.coordinate(t, scenario.ownerPub, id)
		record, found := cycleRecordFor(t, store, scenario.repository, coordinate)
		if !found {
			t.Fatalf("cycle %s must stay readable while pending", id)
		}
		if record.Completeness != indexstore.CompletenessPendingParents {
			t.Fatalf("cycle %s completeness = %s, want pending", id, record.Completeness)
		}
		if record.ChainReason != indexstore.ReasonCyclePredecessorUnresolved {
			t.Fatalf("cycle %s chain reason = %q", id, record.ChainReason)
		}
	}

	ingestAll(t, idx, []*gonostr.Event{root})
	for _, id := range []string{"c-01", "c-02", "c-03"} {
		coordinate := scenario.coordinate(t, scenario.ownerPub, id)
		record, _ := cycleRecordFor(t, store, scenario.repository, coordinate)
		if record.Completeness != indexstore.CompletenessComplete || record.ChainReason != "" {
			t.Fatalf("cycle %s did not settle after its predecessor arrived: %s/%s", id, record.Completeness, record.ChainReason)
		}
	}
}

// Two cycles claiming one sequence are two equally signed statements. Neither is
// authoritative, and the cycle numbered after them inherits the conflict rather
// than reporting itself settled on a number nobody agreed on.
func TestCycleSequenceConflictPropagatesForward(t *testing.T) {
	scenario := newCycleScenario(t)
	first := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
	// A second cycle also claiming sequence 1 in the same scope.
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01-alt", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at.Add(time.Minute))
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02", 2, "2026-01-21", "2026-02-04",
		scenario.coordinate(t, scenario.ownerPub, "c-01"), first.ID.Hex(), ""), scenario.owner, scenario.at.Add(2*time.Minute))

	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "conflict.db"))
	ingestRetained(t, idx, scenario.events)

	for _, id := range []string{"c-01", "c-01-alt"} {
		record, found := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, id))
		if !found {
			t.Fatalf("cycle %s must stay readable while conflicted", id)
		}
		if record.ChainReason != indexstore.ReasonCycleSequenceConflict {
			t.Fatalf("cycle %s chain reason = %q, want a sequence conflict", id, record.ChainReason)
		}
		if record.Completeness == indexstore.CompletenessComplete {
			t.Fatalf("cycle %s reported settled despite a contested sequence", id)
		}
	}
	downstream, _ := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-02"))
	if downstream.ChainReason != indexstore.ReasonCycleSequenceConflict {
		t.Fatalf("cycle 2 chain reason = %q, want the inherited conflict", downstream.ChainReason)
	}
}

// A pin that resolves to the wrong number is a gap, and one that resolves to a
// schedule the successor does not follow is an invalid chain. They are separate
// verdicts because an operator can fix one and not the other.
func TestCycleChainRejectsGapsAndInvalidAdjacency(t *testing.T) {
	for name, test := range map[string]struct {
		sequence uint32
		start    string
		end      string
		want     indexstore.ReasonCode
	}{
		"sequence skips a number": {sequence: 3, start: "2026-01-21", end: "2026-02-04", want: indexstore.ReasonCycleSequenceGap},
		"start ignores cooldown":  {sequence: 2, start: "2026-01-20", end: "2026-02-03", want: indexstore.ReasonCycleChainInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			scenario := newCycleScenario(t)
			root := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
			scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02", test.sequence, test.start, test.end,
				scenario.coordinate(t, scenario.ownerPub, "c-01"), root.ID.Hex(), ""), scenario.owner, scenario.at.Add(time.Minute))

			idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "chain.db"))
			ingestRetained(t, idx, scenario.events)
			record, found := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-02"))
			if !found {
				t.Fatal("a refused cycle must stay readable")
			}
			if record.ChainReason != test.want {
				t.Fatalf("chain reason = %q, want %q", record.ChainReason, test.want)
			}
			// The predecessor is untouched by its successor's problem.
			predecessor, _ := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-01"))
			if predecessor.Completeness != indexstore.CompletenessComplete {
				t.Fatalf("predecessor = %s/%s", predecessor.Completeness, predecessor.ChainReason)
			}
		})
	}
}

// Two authors claiming one logical identity is a conflict with a deterministic
// winner, not two cycles. Only the winning root's coordinate resolves, and the
// loser stays readable so a caller holding it can be told why.
func TestCycleRootCollisionKeepsOneCanonicalIdentity(t *testing.T) {
	scenario := newCycleScenario(t)
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
	scenario.sign(t, scenario.cycle(t, scenario.rivalPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.rival, scenario.at.Add(time.Minute))

	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "collision.db"))
	ingestRetained(t, idx, scenario.events)

	ownerCoordinate := scenario.coordinate(t, scenario.ownerPub, "c-01")
	rivalCoordinate := scenario.coordinate(t, scenario.rivalPub, "c-01")
	winner := ownerCoordinate
	if rivalCoordinate < ownerCoordinate {
		winner = rivalCoordinate
	}
	record, found := cycleRecordFor(t, store, scenario.repository, winner)
	if !found || record.Coordinate != winner {
		t.Fatalf("record=%#v found=%t want coordinate %s", record, found, winner)
	}
	// One row, one canonical identity: the losing root resolves to the winner's
	// row, which is how a caller holding it learns its cycle is not canonical.
	loser := rivalCoordinate
	if winner == rivalCoordinate {
		loser = ownerCoordinate
	}
	other, found := cycleRecordFor(t, store, scenario.repository, loser)
	if !found || other.Coordinate != winner {
		t.Fatalf("losing root resolved to %q, want the winner %q", other.Coordinate, winner)
	}
}

// A full rebuild must re-derive cycle state from the same retained inputs, not
// copy the generation it replaces, and the repository snapshot must carry cycles
// so a divergent rebuild cannot compare equal.
func TestCycleRebuildReproducesTheLiveProjection(t *testing.T) {
	ctx := context.Background()
	scenario := newCycleScenario(t)
	scenario.build(t)
	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "rebuild.db"))
	ingestAll(t, idx, scenario.events)
	before := cycleFingerprint(t, store, scenario.repository)

	result, err := idx.RebuildRepository(ctx, scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}
	if after := cycleFingerprint(t, store, scenario.repository); after != before {
		t.Fatalf("rebuild changed cycle evidence:\n got %s\nwant %s", after, before)
	}

	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(ctx, scenario.repository, generation)
		if err != nil {
			return err
		}
		if len(snapshot.Cycles) != 3 {
			t.Fatalf("snapshot cycles = %#v", snapshot.Cycles)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A workspace whose authorizer predates cycles must leave them unresolved rather
// than admitting them. The typed authorizer is optional by construction, so this
// is the fail-closed path a partially upgraded deployment actually takes.
func TestCycleWithoutAuthorizerIsUnresolved(t *testing.T) {
	ctx := context.Background()
	scenario := newCycleScenario(t)
	event := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "unauthorized.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// A plain authorizer with no DecideCycle method: exactly what a binary that
	// predates this workstream provides.
	idx, err := New(store, &teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}, nil,
		Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Raw: raw, Relay: "wss://relay.example"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == IngestApplied {
		t.Fatalf("a cycle was applied with no cycle authorizer: %#v", result)
	}
	if _, found := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-01")); found {
		t.Fatal("an unauthorized cycle was projected")
	}
}

// A sequence pin must name a revision its own identity actually accepted. A pin
// at a losing root's revision, or at one the lineage refused, names a revision
// no reader will ever treat as that cycle, so a chain resting on it can never
// settle -- and must not be reported as though it had.
func TestCycleChainRejectsAPinAtANonEligibleRevision(t *testing.T) {
	scenario := newCycleScenario(t)
	owner := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
	rival := scenario.sign(t, scenario.cycle(t, scenario.rivalPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.rival, scenario.at.Add(time.Minute))

	ownerCoordinate := scenario.coordinate(t, scenario.ownerPub, "c-01")
	rivalCoordinate := scenario.coordinate(t, scenario.rivalPub, "c-01")
	loserCoordinate, loserEvent := ownerCoordinate, owner
	if rivalCoordinate > ownerCoordinate {
		loserCoordinate, loserEvent = rivalCoordinate, rival
	}
	// Cycle 2 pins the losing root's revision.
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02", 2, "2026-01-21", "2026-02-04",
		loserCoordinate, loserEvent.ID.Hex(), ""), scenario.owner, scenario.at.Add(2*time.Minute))

	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "losing-pin.db"))
	ingestRetained(t, idx, scenario.events)

	record, found := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-02"))
	if !found {
		t.Fatal("a refused cycle must stay readable")
	}
	if record.ChainReason != indexstore.ReasonCycleChainInvalid {
		t.Fatalf("chain reason = %q, want an invalid chain", record.ChainReason)
	}
	if record.Completeness == indexstore.CompletenessComplete {
		t.Fatal("a cycle pinned to a losing root reported settled evidence")
	}
}

// A settled claimant of a sequence is not settled while another cycle claims the
// same number and is only waiting for its predecessor. If it were, a workspace
// would authorize work against a number that a later arrival contests.
func TestCycleSettledSequenceIsQualifiedByAPendingClaimant(t *testing.T) {
	scenario := newCycleScenario(t)
	root := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
	// A settled cycle 2.
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02", 2, "2026-01-21", "2026-02-04",
		scenario.coordinate(t, scenario.ownerPub, "c-01"), root.ID.Hex(), ""), scenario.owner, scenario.at.Add(time.Minute))
	// A rival cycle 2 whose pinned predecessor revision has not been observed.
	scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02-alt", 2, "2026-01-21", "2026-02-04",
		scenario.coordinate(t, scenario.ownerPub, "c-01"), strings.Repeat("f", 64), ""), scenario.owner, scenario.at.Add(2*time.Minute))

	idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "contested.db"))
	ingestRetained(t, idx, scenario.events)

	settled, found := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-02"))
	if !found {
		t.Fatal("cycle 2 is not projected")
	}
	if settled.Completeness == indexstore.CompletenessComplete {
		t.Fatal("a sequence contested by a pending claimant reported settled evidence")
	}
	if settled.ChainReason != indexstore.ReasonCyclePredecessorUnresolved {
		t.Fatalf("chain reason = %q", settled.ChainReason)
	}
	// The first cycle is untouched: the contest is at sequence 2.
	first, _ := cycleRecordFor(t, store, scenario.repository, scenario.coordinate(t, scenario.ownerPub, "c-01"))
	if first.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("cycle 1 = %s/%s", first.Completeness, first.ChainReason)
	}
}
