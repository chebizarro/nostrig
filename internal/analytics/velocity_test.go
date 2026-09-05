package analytics

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// velocityCorpus is two closed cycles and an open one on a single sequence
// chain: c1 closes through a rollover into c2 (mutual pins), c2 closes
// plainly with a derivable start scope (one task departed mid-cycle), and c3
// runs open. One deliberately unsettled membership operation makes c1's
// start-instant replay refuse, which is exactly the omitted-not-faked case.
//
// The signed close revisions are derived through cycle.PlanRollover and
// cycle.PlanClose against a staging index — the same path production signs —
// so every snapshot in the corpus is a genuine §5.3.3 close.
type velocityCorpus struct {
	owner       gonostr.SecretKey
	repository  string
	policy      string
	policyEvent string
	t0          int64
	events      []*gonostr.Event
	staging     *indexer.Indexer

	c1, c2, c3                            string
	c1CreateID, c2RootID, c3CreateID      string
	c1CloseID, c2CloseID                  string
	c1Snapshot, c2Snapshot                protocol.CycleCloseSnapshotV1
	lastByTask                            map[string]string
}

func (c *velocityCorpus) at(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }

func (c *velocityCorpus) date(days int) string {
	return time.Unix(c.t0, 0).UTC().AddDate(0, 0, days).Format("2006-01-02")
}

// add signs, records, and stages one event so later plans see it.
func (c *velocityCorpus) add(t *testing.T, event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	t.Helper()
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	c.events = append(c.events, event)
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.staging.Ingest(context.Background(), indexer.SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		t.Fatalf("stage %s: %v", event.ID.Hex(), err)
	}
	if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined &&
		result.Status != indexer.IngestPendingParent {
		t.Fatalf("stage %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
	}
	return event
}

func (c *velocityCorpus) operation(t *testing.T, taskID string, offset int64, op protocol.Operation, parents ...string) *gonostr.Event {
	t.Helper()
	op.Schema, op.Domain = protocol.SchemaOperationV1, protocol.DomainTask
	op.Repository, op.TaskID = c.repository, taskID
	op.Policy, op.PolicyEventID = c.policy, c.policyEvent
	op.Parents = append([]string(nil), parents...)
	event, err := nostrig.BuildManifestOperationEvent(op, c.at(offset))
	if err != nil {
		t.Fatal(err)
	}
	c.add(t, event, c.owner)
	c.lastByTask[taskID] = event.ID.Hex()
	return event
}

// chained runs one task operation with the task's previous event as parent.
func (c *velocityCorpus) chained(t *testing.T, taskID string, offset int64, op protocol.Operation) *gonostr.Event {
	t.Helper()
	var parents []string
	if previous := c.lastByTask[taskID]; previous != "" {
		parents = []string{previous}
	}
	return c.operation(t, taskID, offset, op, parents...)
}

func (c *velocityCorpus) field(t *testing.T, taskID string, offset int64, name string, value any) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return c.chained(t, taskID, offset, protocol.Operation{Op: protocol.OpFieldSet, Field: name, Value: raw})
}

func (c *velocityCorpus) member(t *testing.T, taskID string, offset int64, coordinate string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	return c.chained(t, taskID, offset, protocol.Operation{
		Op: protocol.OpFieldSet, Field: protocol.CycleMembershipField,
		Value: raw, Targets: []string{coordinate},
	})
}

func (c *velocityCorpus) depart(t *testing.T, taskID string, offset int64, coordinate string) *gonostr.Event {
	t.Helper()
	return c.chained(t, taskID, offset, protocol.Operation{
		Op: protocol.OpFieldClear, Field: protocol.CycleMembershipField, Targets: []string{coordinate},
	})
}

func (c *velocityCorpus) lifecycle(t *testing.T, taskID string, offset int64, status string, category protocol.StatusCategory, action string) *gonostr.Event {
	t.Helper()
	payload := map[string]any{"status": status, "status_category": category}
	if action != "" {
		payload["action"] = action
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return c.chained(t, taskID, offset, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: raw})
}

func (c *velocityCorpus) cyclePayload(t *testing.T, id string, sequence uint32, startDays, endDays int, predecessor, predecessorEvent string) protocol.CycleV1 {
	t.Helper()
	coordinate, err := protocol.CycleCoordinate(c.owner.Public().Hex(), c.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: c.repository, ID: id,
		CycleCoordinate: coordinate, Action: protocol.CycleActionCreate,
		Creator: c.owner.Public().Hex(), Policy: c.policy, PolicyEventID: c.policyEvent,
		Sequence: sequence, PredecessorCycle: predecessor, PredecessorEventID: predecessorEvent,
		Name: "Cycle " + id, TimeZone: "UTC",
		StartDate: c.date(startDays), EndDate: c.date(endDays), CooldownDays: 0,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentDisabled,
	}
}

func (c *velocityCorpus) signCycle(t *testing.T, payload protocol.CycleV1, offset int64) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildCycleEntityEvent(payload, c.at(offset))
	if err != nil {
		t.Fatal(err)
	}
	return c.add(t, event, c.owner)
}

func buildVelocityCorpus(t *testing.T) *velocityCorpus {
	t.Helper()
	ctx := context.Background()
	c := &velocityCorpus{policyEvent: strings.Repeat("d", 64), lastByTask: map[string]string{}}
	c.owner[31] = 81
	owner := c.owner.Public().Hex()
	c.repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + owner + ":" + policyD
	// A UTC-midnight anchor keeps the cycles' local-date boundaries equal to
	// the day arithmetic the assertions use.
	c.t0 = 1_700_006_400
	if time.Unix(c.t0, 0).UTC().Hour() != 0 {
		t.Fatal("corpus anchor must be a UTC midnight")
	}

	stagingStore, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "staging.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stagingStore.Close() })
	c.staging, err = indexer.New(stagingStore, seriesAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "velocity"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cycle one: days 0..7.
	c1Payload := c.cyclePayload(t, "c1", 1, 0, 7, "", "")
	c.c1 = c1Payload.CycleCoordinate
	c1Create := c.signCycle(t, c1Payload, -500)
	c.c1CreateID = c1Create.ID.Hex()

	// The unsettled membership operation: signed before the cycle starts,
	// causally pending forever. It is what makes c1's start-instant replay
	// refuse — and therefore what makes c1's start scope honestly absent.
	c.operation(t, "task-nine", -50, protocol.Operation{
		Op: protocol.OpFieldSet, Field: protocol.CycleMembershipField,
		Value: json.RawMessage(`"` + c.c1 + `"`), Targets: []string{c.c1},
	}, strings.Repeat("9", 64))

	c.field(t, "task-one", 100, "title", "One")
	c.field(t, "task-one", 110, "estimate_points", 3)
	c.member(t, "task-one", 120, c.c1)
	c.lifecycle(t, "task-one", 200, "in_progress", protocol.StatusStarted, "")
	c.lifecycle(t, "task-one", day, "done", protocol.StatusCompleted, "")

	c.field(t, "task-two", 150, "title", "Two")
	c.field(t, "task-two", 160, "estimate_points", 5)
	c.member(t, "task-two", 170, c.c1)
	c.lifecycle(t, "task-two", 250, "in_progress", protocol.StatusStarted, "")

	// task-six exists before c2 and joins it at the exact start instant; it
	// departs mid-cycle, which is the fact only a start scope can state.
	c.field(t, "task-six", 6*day, "title", "Six")
	c.field(t, "task-six", 6*day+10, "estimate_points", 4)
	c.lifecycle(t, "task-six", 6*day+20, "todo", protocol.StatusBacklog, "")

	// Roll c1 over into c2 at day 7, exactly as production would: derive the
	// plan from the staging projection, sign the successor, move the work,
	// finalize and sign the closing revision.
	plan, err := cycle.PlanRollover(ctx, cycle.IndexstoreTaskSnapshotSource{Store: stagingStore},
		c1Payload, c.c1CreateID, cycle.RolloverRequest{
			SuccessorID: "c2", SuccessorAuthor: owner,
			ClosedAt: c.at(7 * day), At: c.at(7 * day),
		})
	if err != nil {
		t.Fatal(err)
	}
	c.c2 = plan.Successor.CycleCoordinate
	c2Root := c.signCycle(t, plan.Successor, 7*day)
	c.c2RootID = c2Root.ID.Hex()

	c.member(t, "task-six", 7*day, c.c2)
	for _, taskID := range plan.MovedTaskIDs {
		c.member(t, taskID, 7*day, c.c2)
	}

	closing, err := cycle.FinalizeRolloverClosing(plan, c.c2RootID)
	if err != nil {
		t.Fatal(err)
	}
	c1Close := c.signCycle(t, closing, 7*day+5)
	c.c1CloseID = c1Close.ID.Hex()
	c.c1Snapshot = *closing.CloseSnapshot

	// Cycle two's own work: the rolled task completes, a new task joins and
	// stays unfinished, and task-six leaves again.
	c.lifecycle(t, "task-two", 8*day, "done", protocol.StatusCompleted, "")
	c.field(t, "task-four", 7*day+200, "title", "Four")
	c.field(t, "task-four", 7*day+210, "estimate_points", 2)
	c.member(t, "task-four", 7*day+220, c.c2)
	c.lifecycle(t, "task-four", 7*day+300, "in_progress", protocol.StatusStarted, "")
	c.depart(t, "task-six", 8*day+400, c.c2)

	// Close c2 plainly at day 14.
	closePlan, err := cycle.PlanClose(ctx, cycle.IndexstoreTaskSnapshotSource{Store: stagingStore},
		plan.Successor, c.c2RootID, c.at(14*day), c.at(14*day))
	if err != nil {
		t.Fatal(err)
	}
	c2Close := c.signCycle(t, closePlan.Revision, 14*day+5)
	c.c2CloseID = c2Close.ID.Hex()
	c.c2Snapshot = *closePlan.Revision.CloseSnapshot

	// Cycle three runs open: days 14..21.
	c3Payload := c.cyclePayload(t, "c3", 3, 14, 21, c.c2, c.c2CloseID)
	c.c3 = c3Payload.CycleCoordinate
	c3Create := c.signCycle(t, c3Payload, 14*day+10)
	c.c3CreateID = c3Create.ID.Hex()

	c.field(t, "task-seven", 14*day+100, "title", "Seven")
	c.field(t, "task-seven", 14*day+110, "estimate_points", 3)
	c.member(t, "task-seven", 14*day+120, c.c3)
	c.lifecycle(t, "task-seven", 14*day+200, "in_progress", protocol.StatusStarted, "")
	c.lifecycle(t, "task-seven", 16*day-100, "done", protocol.StatusCompleted, "")

	c.field(t, "task-eight", 14*day+150, "title", "Eight")
	c.field(t, "task-eight", 14*day+160, "estimate_points", 2)
	c.member(t, "task-eight", 14*day+170, c.c3)
	c.lifecycle(t, "task-eight", 14*day+180, "todo", protocol.StatusBacklog, "")

	return c
}

// open ingests one event list into a fresh store with healthy coverage, the
// same fixture rules the series corpus uses.
func (c *velocityCorpus) open(t *testing.T, path string, events []*gonostr.Event) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, seriesAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "velocity"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined &&
			result.Status != indexer.IngestPendingParent {
			t.Fatalf("ingest %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key:          indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ObservedAt: time.Unix(c.t0+30*day, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func pointByCoordinate(t *testing.T, trend VelocityTrend, coordinate string) VelocityPointV1 {
	t.Helper()
	for _, point := range trend.Points {
		if point.Coordinate == coordinate {
			return point
		}
	}
	t.Fatalf("no point for %s in %+v", coordinate, trend.Points)
	return VelocityPointV1{}
}

func aggregateBytes(t *testing.T, aggregate protocol.CycleScopeAggregateV1) string {
	t.Helper()
	encoded, err := json.Marshal(aggregate)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestVelocityTrendCopiesSignedSnapshotsAndPinsRollover(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	trend, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c1})
	if err != nil {
		t.Fatal(err)
	}
	if len(trend.Points) != 3 {
		t.Fatalf("points=%d", len(trend.Points))
	}
	if trend.Points[0].Coordinate != c.c1 || trend.Points[1].Coordinate != c.c2 || trend.Points[2].Coordinate != c.c3 {
		t.Fatalf("chain order=%v", []string{trend.Points[0].Coordinate, trend.Points[1].Coordinate, trend.Points[2].Coordinate})
	}

	// Closed points byte-match the signed snapshots' aggregates and pin the
	// close event.
	p1 := trend.Points[0]
	if !p1.Closed || p1.CycleEventID != c.c1CloseID || p1.CloseFactsDigest != c.c1Snapshot.FactsDigest {
		t.Fatalf("c1 point=%+v", p1)
	}
	for name, pair := range map[string][2]protocol.CycleScopeAggregateV1{
		"initial":   {p1.InitialScope, c.c1Snapshot.InitialScope},
		"final":     {p1.FinalScope, c.c1Snapshot.FinalScope},
		"completed": {p1.CompletedScope, c.c1Snapshot.CompletedScope},
	} {
		if aggregateBytes(t, pair[0]) != aggregateBytes(t, pair[1]) {
			t.Fatalf("c1 %s scope diverged from the signed snapshot", name)
		}
	}
	if p1.InitialScope.Tasks != 2 || p1.InitialScope.Points != 8 ||
		p1.CompletedScope.Tasks != 1 || p1.CompletedScope.Points != 3 ||
		p1.FinalScope.Tasks != 1 || p1.FinalScope.Points != 5 {
		t.Fatalf("c1 aggregates=%+v", p1)
	}

	// The rollover's mutual pins hold: result → successor root, intent →
	// the revision the close was derived against.
	if p1.Rollover == nil || p1.Rollover.SuccessorCycle != c.c2 || p1.Rollover.MovedTasks != 1 ||
		!p1.Rollover.ResultPinHolds || !p1.Rollover.IntentPinHolds {
		t.Fatalf("c1 rollover=%+v", p1.Rollover)
	}
	// c1's start scope is honestly absent: its start-instant replay holds an
	// operation it cannot causally place, and nothing here estimates.
	if p1.StartScope != nil {
		t.Fatalf("c1 start scope must be omitted, got %+v", p1.StartScope)
	}
	named := false
	for _, reason := range trend.CompletenessReasons {
		if reason == "cycle-start-scope-unavailable:"+c.c1 {
			named = true
		}
	}
	if !named || trend.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("absence not declared: completeness=%s reasons=%v", trend.Completeness, trend.CompletenessReasons)
	}

	// c2's close is copied as signed, and its start scope is present with the
	// departed work only a start-instant reading can state.
	p2 := trend.Points[1]
	if !p2.Closed || p2.CloseFactsDigest != c.c2Snapshot.FactsDigest ||
		p2.InitialScope.Tasks != 2 || p2.InitialScope.Points != 7 ||
		p2.CompletedScope.Tasks != 1 || p2.CompletedScope.Points != 5 {
		t.Fatalf("c2 point=%+v", p2)
	}
	if p2.StartScope == nil {
		t.Fatal("c2 start scope must be present")
	}
	if p2.StartScope.StartScope.Tasks != 2 || p2.StartScope.StartScope.Points != 9 ||
		p2.StartScope.DepartedScope.Tasks != 1 || p2.StartScope.DepartedScope.Points != 4 {
		t.Fatalf("c2 start scope=%+v", p2.StartScope)
	}
	if p2.Rollover != nil {
		t.Fatalf("c2 closed plainly, rollover=%+v", p2.Rollover)
	}

	// The open tip is a live reading and says so.
	p3 := trend.Points[2]
	if p3.Closed || p3.LiveScopeUnavailable || p3.LiveEvidenceDigest == "" {
		t.Fatalf("c3 point=%+v", p3)
	}
	if p3.InitialScope.Tasks != 2 || p3.InitialScope.Points != 5 ||
		p3.CompletedScope.Tasks != 1 || p3.CompletedScope.Points != 3 ||
		p3.FinalScope.Tasks != 1 || p3.FinalScope.Points != 2 {
		t.Fatalf("c3 live aggregates=%+v", p3)
	}

	// Every entry point onto the chain derives the same trend.
	fromTip, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c3})
	if err != nil {
		t.Fatal(err)
	}
	if fromTip.FactsDigest != trend.FactsDigest {
		t.Fatalf("entry point changed the trend: %s vs %s", fromTip.FactsDigest, trend.FactsDigest)
	}
}

func TestVelocityTrendIgnoresLiveTamperingAfterClose(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	baseline := c.open(t, filepath.Join(t.TempDir(), "baseline.db"), c.events)
	before, err := DeriveVelocityTrend(ctx, baseline, VelocityRequest{Repository: c.repository, Cycle: c.c2})
	if err != nil {
		t.Fatal(err)
	}

	// Tamper with live state after the closes: pull the completed task out of
	// the closed c1 and finish more work inside the closed c2. If any closed
	// point moved, velocity would be recomputed from live state — the exact
	// thing a signed close exists to prevent.
	tampered := append([]*gonostr.Event(nil), c.events...)
	sign := func(event *gonostr.Event) *gonostr.Event {
		if err := event.Sign(c.owner); err != nil {
			t.Fatal(err)
		}
		return event
	}
	clearOne, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask,
		Repository: c.repository, TaskID: "task-one", Policy: c.policy, PolicyEventID: c.policyEvent,
		Op: protocol.OpFieldClear, Field: protocol.CycleMembershipField, Targets: []string{c.c1},
		Parents: []string{c.lastByTask["task-one"]},
	}, c.at(20*day))
	if err != nil {
		t.Fatal(err)
	}
	tampered = append(tampered, sign(clearOne))
	completeFour, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask,
		Repository: c.repository, TaskID: "task-four", Policy: c.policy, PolicyEventID: c.policyEvent,
		Op: protocol.OpLifecycleTransition, Value: json.RawMessage(`{"status":"done","status_category":"completed"}`),
		Parents: []string{c.lastByTask["task-four"]},
	}, c.at(20*day+10))
	if err != nil {
		t.Fatal(err)
	}
	tampered = append(tampered, sign(completeFour))

	store := c.open(t, filepath.Join(t.TempDir(), "tampered.db"), tampered)
	after, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c2})
	if err != nil {
		t.Fatal(err)
	}
	for _, coordinate := range []string{c.c1, c.c2} {
		was, now := pointByCoordinate(t, before, coordinate), pointByCoordinate(t, after, coordinate)
		wasBytes, _ := json.Marshal(was)
		nowBytes, _ := json.Marshal(now)
		if string(wasBytes) != string(nowBytes) {
			t.Fatalf("closed point %s moved under live tampering:\n%s\n%s", coordinate, wasBytes, nowBytes)
		}
	}
}

func TestBurnupDerivesSampledScopeAndCompletion(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)

	facts, err := DeriveBurnup(ctx, store, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil {
		t.Fatal(err)
	}
	if facts.CycleEventID != c.c3CreateID || facts.WindowFrom != c.t0+14*day || facts.WindowTo != c.t0+21*day {
		t.Fatalf("burnup window=%+v", facts)
	}
	if len(facts.Buckets) != 7 {
		t.Fatalf("buckets=%d", len(facts.Buckets))
	}
	// Manual timeline inspection: both tasks join on day 14; task-seven
	// completes just before the day-16 boundary. So the day-15 sample holds
	// two open tasks, and every later sample holds one completed and one
	// remaining.
	first := facts.Buckets[0]
	if first.ScopeTasks != 2 || first.ScopePoints != 5 || first.CompletedTasks != 0 ||
		first.RemainingTasks != 2 || first.RemainingPoints != 5 {
		t.Fatalf("day-15 sample=%+v", first)
	}
	for index := 1; index < 7; index++ {
		sample := facts.Buckets[index]
		if sample.ScopeTasks != 2 || sample.ScopePoints != 5 ||
			sample.CompletedTasks != 1 || sample.CompletedPoints != 3 ||
			sample.RemainingTasks != 1 || sample.RemainingPoints != 2 {
			t.Fatalf("sample %d=%+v", index, sample)
		}
	}
	if got := first.MemberTaskIDs; len(got) != 2 || got[0] != "task-eight" || got[1] != "task-seven" {
		t.Fatalf("members=%v", got)
	}
	// The corpus deliberately holds one membership operation whose parent
	// never arrives, and the indexer opens a gap for it. The burnup must
	// DECLARE that hole rather than read clean over it.
	if facts.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s reasons=%v", facts.Completeness, facts.CompletenessReasons)
	}
	declared := false
	for _, reason := range facts.CompletenessReasons {
		if strings.Contains(reason, "missing_parent") {
			declared = true
		}
	}
	if !declared {
		t.Fatalf("unsettled corpus not declared: %v", facts.CompletenessReasons)
	}

	// Byte-identical re-derivation.
	again, err := DeriveBurnup(ctx, store, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil {
		t.Fatal(err)
	}
	firstBytes, _ := json.Marshal(facts)
	secondBytes, _ := json.Marshal(again)
	if string(firstBytes) != string(secondBytes) {
		t.Fatalf("re-derivation changed bytes")
	}
}

func trendBytesWithoutGeneration(t *testing.T, trend VelocityTrend) string {
	t.Helper()
	trend.EvidenceGeneration = ""
	encoded, err := json.Marshal(trend)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func burnupBytesWithoutGeneration(t *testing.T, facts BurnupFacts) string {
	t.Helper()
	facts.EvidenceGeneration = ""
	encoded, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestVelocityAndBurnupArePermutationIndependent(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	canonicalStore := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	wantTrend, err := DeriveVelocityTrend(ctx, canonicalStore, VelocityRequest{Repository: c.repository, Cycle: c.c1})
	if err != nil {
		t.Fatal(err)
	}
	wantBurnup, err := DeriveBurnup(ctx, canonicalStore, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil {
		t.Fatal(err)
	}

	permutations := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(c.events))
	for index := len(c.events) - 1; index >= 0; index-- {
		reversed = append(reversed, c.events[index])
	}
	permutations = append(permutations, reversed)
	for shift := 1; shift < len(c.events); shift += 11 {
		permutations = append(permutations, append(append([]*gonostr.Event(nil), c.events[shift:]...), c.events[:shift]...))
	}
	for index, permutation := range permutations {
		store := c.open(t, filepath.Join(t.TempDir(), "permutation.db"), permutation)
		trend, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c1})
		if err != nil {
			t.Fatalf("permutation %d trend: %v", index, err)
		}
		if trendBytesWithoutGeneration(t, trend) != trendBytesWithoutGeneration(t, wantTrend) {
			t.Fatalf("permutation %d changed trend bytes", index)
		}
		burnup, err := DeriveBurnup(ctx, store, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
		if err != nil {
			t.Fatalf("permutation %d burnup: %v", index, err)
		}
		if burnupBytesWithoutGeneration(t, burnup) != burnupBytesWithoutGeneration(t, wantBurnup) {
			t.Fatalf("permutation %d changed burnup bytes", index)
		}
	}
}

func TestVelocityAndBurnupDeclareCoverageGaps(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "gapped.db"), c.events)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, indexstore.CoverageGap{
			ID:  "gap-1",
			Key: indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			Reason: indexstore.ReasonSubscriptionLost, OpenedAt: time.Unix(c.t0, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	trend, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c1})
	if err != nil {
		t.Fatal(err)
	}
	burnup, err := DeriveBurnup(ctx, store, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]struct {
		completeness indexstore.Completeness
		reasons      []string
		digest       string
	}{
		"trend":  {trend.Completeness, trend.CompletenessReasons, trend.FactsDigest},
		"burnup": {burnup.Completeness, burnup.CompletenessReasons, burnup.FactsDigest},
	} {
		if result.completeness != indexstore.CompletenessBoundedIncomplete {
			t.Fatalf("%s completeness=%s", name, result.completeness)
		}
		named := false
		for _, reason := range result.reasons {
			if strings.Contains(reason, "gap-1") && strings.Contains(reason, "wss://relay.sharegap.net") {
				named = true
			}
		}
		if !named {
			t.Fatalf("%s gap not named: %v", name, result.reasons)
		}
	}
	// Coverage is workspace-local: neither facts digest moves.
	clean := c.open(t, filepath.Join(t.TempDir(), "clean.db"), c.events)
	cleanTrend, err := DeriveVelocityTrend(ctx, clean, VelocityRequest{Repository: c.repository, Cycle: c.c1})
	if err != nil || cleanTrend.FactsDigest != trend.FactsDigest {
		t.Fatalf("coverage leaked into trend digest err=%v", err)
	}
	cleanBurnup, err := DeriveBurnup(ctx, clean, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil || cleanBurnup.FactsDigest != burnup.FactsDigest {
		t.Fatalf("coverage leaked into burnup digest err=%v", err)
	}
}

func TestVerifyVelocityTrendAndBurnupRefuseTampering(t *testing.T) {
	ctx := context.Background()
	c := buildVelocityCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "verify.db"), c.events)
	trend, err := DeriveVelocityTrend(ctx, store, VelocityRequest{Repository: c.repository, Cycle: c.c1})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyVelocityTrend(trend, trend); err != nil {
		t.Fatalf("honest trend refused: %v", err)
	}
	inflated := trend
	inflated.Points = append([]VelocityPointV1(nil), trend.Points...)
	inflated.Points[0].CompletedScope.Points += 5
	if err := VerifyVelocityTrend(trend, inflated); err == nil {
		t.Fatal("an inflated closed point under the honest digest was accepted")
	}
	recomputed := inflated
	digest, err := velocityFactsDigest(recomputed)
	if err != nil {
		t.Fatal(err)
	}
	recomputed.FactsDigest = digest
	if err := VerifyVelocityTrend(trend, recomputed); err == nil {
		t.Fatal("an inflated closed point with a recomputed digest was accepted")
	}
	stripped := trend
	stripped.Points = trend.Points[:len(trend.Points)-1]
	if err := VerifyVelocityTrend(trend, stripped); err == nil {
		t.Fatal("a stripped point list was accepted")
	}
	foreign := trend
	foreign.EvidenceFrontierDigest = strings.Repeat("f", 64)
	if err := VerifyVelocityTrend(trend, foreign); err == nil {
		t.Fatal("a foreign evidence frontier was accepted")
	}

	burnup, err := DeriveBurnup(ctx, store, BurnupRequest{Repository: c.repository, Cycle: c.c3, Bucket: BucketDay})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyBurnupFacts(burnup, burnup); err != nil {
		t.Fatalf("honest burnup refused: %v", err)
	}
	inflatedBurnup := burnup
	inflatedBurnup.Buckets = append([]BurnupBucketV1(nil), burnup.Buckets...)
	inflatedBurnup.Buckets[0].CompletedPoints += 3
	if err := VerifyBurnupFacts(burnup, inflatedBurnup); err == nil {
		t.Fatal("an inflated burnup sample under the honest digest was accepted")
	}
	strippedBurnup := burnup
	strippedBurnup.TaskFacts = burnup.TaskFacts[:len(burnup.TaskFacts)-1]
	if err := VerifyBurnupFacts(burnup, strippedBurnup); err == nil {
		t.Fatal("a stripped burnup fact list was accepted")
	}
}
