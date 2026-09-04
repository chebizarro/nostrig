package cycle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// stubSnapshots is one prepared reading of a cycle's membership. It stands in
// for the index so this file exercises the close and rollover decisions rather
// than the projection, which is proven in internal/indexer.
type stubSnapshots struct {
	members    map[string][]MemberTask
	generation string
	incomplete bool
	err        error
}

func (s *stubSnapshots) CycleMembers(_ context.Context, _, coordinate string) ([]MemberTask, string, bool, error) {
	if s.err != nil {
		return nil, "", false, s.err
	}
	return s.members[coordinate], s.generation, !s.incomplete, nil
}

func member(id string, category protocol.StatusCategory, estimate *int32, mutate ...func(*MemberTask)) MemberTask {
	task := MemberTask{
		TaskID: id, FrontierDigest: strings.Repeat("f", 64),
		Frontier:     []string{strings.Repeat(string(rune('a'+len(id)%6)), 64)},
		Completeness: indexstore.CompletenessComplete,
		State: protocol.TaskStateV3{
			ID: id, StatusCategory: category, EstimatePoints: estimate,
		},
	}
	for _, apply := range mutate {
		apply(&task)
	}
	return task
}

func points(value int32) *int32 { return &value }

func lifecycleFixture(t *testing.T) (protocol.CycleV1, string) {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(owner, repository, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: repository, ID: "c-2026-01",
		CycleCoordinate: coordinate, Action: protocol.CycleActionCreate, Creator: owner,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		Sequence: 1, Name: "Cycle 1", TimeZone: "America/Vancouver",
		StartDate: "2026-01-05", EndDate: "2026-01-19", CooldownDays: 2,
		CapacityPoints: points(10), ScopeTargetTasks: points(3),
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}, owner
}

// A close signs velocity facts that are reproducible from the same evidence:
// the three aggregates measure one membership three ways, a nil estimate counts
// as a task and no points, and every exclusion is named.
func TestCloseSnapshotMeasuresVelocityFromEvidence(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {
			member("t-done", protocol.StatusCompleted, points(3)),
			member("t-doing", protocol.StatusStarted, points(5)),
			member("t-unsized", protocol.StatusUnstarted, nil),
			member("t-dropped", protocol.StatusCanceled, points(8)),
			member("t-gone", protocol.StatusStarted, points(2), func(m *MemberTask) {
				deleted := int64(1_700_000_000)
				m.State.DeletedAt = &deleted
			}),
		},
	}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	plan, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	facts := plan.Revision.CloseSnapshot
	if facts == nil || plan.Revision.Action != protocol.CycleActionClose {
		t.Fatalf("revision=%#v", plan.Revision)
	}
	// Every member is in the denominator, including the ones excluded from live
	// work: a cycle that lost work to cancellation did hold it.
	if facts.InitialScope.Tasks != 5 || facts.InitialScope.EstimatedTasks != 4 || facts.InitialScope.Points != 18 {
		t.Fatalf("initial=%#v", facts.InitialScope)
	}
	// Only unfinished, live work carried over.
	if facts.FinalScope.Tasks != 2 || facts.FinalScope.Points != 5 {
		t.Fatalf("final=%#v", facts.FinalScope)
	}
	if facts.CompletedScope.Tasks != 1 || facts.CompletedScope.Points != 3 {
		t.Fatalf("completed=%#v", facts.CompletedScope)
	}
	exclusions := map[protocol.CycleTaskExclusionReason]int32{}
	for _, exclusion := range facts.Exclusions {
		exclusions[exclusion.Reason] = exclusion.Tasks
	}
	if exclusions[protocol.CycleExclusionCompleted] != 1 || exclusions[protocol.CycleExclusionCanceled] != 1 ||
		exclusions[protocol.CycleExclusionDeleted] != 1 {
		t.Fatalf("exclusions=%#v", facts.Exclusions)
	}
	// A deleted task is excluded for being deleted even though it was started:
	// "deleted" is the fact an operator needs.
	for _, fact := range facts.TaskFacts {
		if fact.TaskID == "t-gone" && fact.Excluded != protocol.CycleExclusionDeleted {
			t.Fatalf("deleted task excluded as %q", fact.Excluded)
		}
	}
	if err := protocol.ValidateCycle(plan.Revision); err != nil {
		t.Fatalf("a planned close is not publishable: %v", err)
	}

	// The same evidence produces the same facts, which is what lets a service
	// verify a caller-signed close instead of trusting it.
	again, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyCloseFacts(*plan.Revision.CloseSnapshot, *again.Revision.CloseSnapshot); err != nil {
		t.Fatalf("two readings of one generation disagreed: %v", err)
	}
	// A tampered figure no longer verifies.
	tampered := *again.Revision.CloseSnapshot
	tampered.CompletedScope.Points = 99
	if err := VerifyCloseFacts(*plan.Revision.CloseSnapshot, tampered); err == nil {
		t.Fatal("an adjusted velocity figure verified against the derived evidence")
	}
}

// Unproven coverage refuses before anything is signed. A close is terminal, so a
// number signed over partial evidence could never be corrected.
func TestCloseRefusesUnprovenCoverage(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)

	incomplete := &stubSnapshots{generation: "gen-1", incomplete: true}
	if _, err := PlanClose(context.Background(), incomplete, payload, strings.Repeat("1", 64), closedAt, closedAt); err == nil {
		t.Fatal("a close was planned over incomplete coverage")
	}

	unsettled := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {member("t-1", protocol.StatusStarted, points(1), func(m *MemberTask) {
			m.Completeness = indexstore.CompletenessPendingParents
		})},
	}}
	if _, err := PlanClose(context.Background(), unsettled, payload, strings.Repeat("1", 64), closedAt, closedAt); err == nil {
		t.Fatal("a close was planned over an unsettled task")
	}

	// A cycle that has not started has no velocity to record.
	early := &stubSnapshots{generation: "gen-1"}
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := PlanClose(context.Background(), early, payload, strings.Repeat("1", 64), before, before); err == nil {
		t.Fatal("an upcoming cycle was closed")
	}

	// A closed cycle is terminal.
	closed := payload
	closed.Action = protocol.CycleActionClose
	closed.CloseSnapshot = &protocol.CycleCloseSnapshotV1{}
	if _, err := PlanClose(context.Background(), early, closed, strings.Repeat("1", 64), closedAt, closedAt); err == nil {
		t.Fatal("a closed cycle was closed again")
	}
}

// A zero-task cycle closes cleanly. It is a real outcome -- a cycle nobody put
// work into -- and refusing it would leave the cycle open forever.
func TestCloseWithNoMembersIsValid(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1"}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	plan, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Revision.CloseSnapshot.InitialScope.Tasks != 0 || len(plan.Revision.CloseSnapshot.TaskFacts) != 0 {
		t.Fatalf("facts=%#v", plan.Revision.CloseSnapshot)
	}
	if err := protocol.ValidateCycle(plan.Revision); err != nil {
		t.Fatalf("an empty close is not publishable: %v", err)
	}
}

// Rollover eligibility is fixed and policy-aware: unfinished live work moves,
// finished and abandoned work does not, and an opt-out is honoured only under
// the policy that says so.
func TestRolloverEligibilityFollowsPolicy(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	optedOut := member("t-opt-out", protocol.StatusStarted, points(1), func(m *MemberTask) {
		m.State.Metadata = map[string]string{protocol.CycleRolloverOptOutMetadataKey: protocol.CycleRolloverOptOutValue}
	})
	members := []MemberTask{
		member("t-triage", protocol.StatusTriage, points(1)),
		member("t-backlog", protocol.StatusBacklog, points(1)),
		member("t-unstarted", protocol.StatusUnstarted, nil),
		member("t-started", protocol.StatusStarted, points(2)),
		member("t-done", protocol.StatusCompleted, points(3)),
		member("t-canceled", protocol.StatusCanceled, points(3)),
		optedOut,
	}
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{payload.CycleCoordinate: members}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)

	for name, test := range map[string]struct {
		policy protocol.CycleRolloverPolicy
		want   []string
	}{
		"unfinished moves every live task": {
			policy: protocol.CycleRolloverUnfinished,
			want:   []string{"t-backlog", "t-opt-out", "t-started", "t-triage", "t-unstarted"},
		},
		"opt-out honoured only under its own policy": {
			policy: protocol.CycleRolloverUnfinishedExceptOptOut,
			want:   []string{"t-backlog", "t-started", "t-triage", "t-unstarted"},
		},
		"none moves nothing": {policy: protocol.CycleRolloverNone, want: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			source := payload
			source.RolloverPolicy = test.policy
			plan, err := PlanRollover(context.Background(), snapshots, source, strings.Repeat("1", 64), RolloverRequest{
				SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.MovedTaskIDs) != len(test.want) {
				t.Fatalf("moved=%v want=%v", plan.MovedTaskIDs, test.want)
			}
			for index, id := range test.want {
				if plan.MovedTaskIDs[index] != id {
					t.Fatalf("moved=%v want=%v", plan.MovedTaskIDs, test.want)
				}
			}
			// Finished and abandoned work is named as skipped rather than
			// silently absent.
			if plan.Skipped["t-done"] != protocol.CycleExclusionCompleted ||
				plan.Skipped["t-canceled"] != protocol.CycleExclusionCanceled {
				t.Fatalf("skipped=%#v", plan.Skipped)
			}
			if test.policy == protocol.CycleRolloverUnfinishedExceptOptOut &&
				plan.Skipped["t-opt-out"] != protocol.CycleExclusionRolloverOptOut {
				t.Fatalf("opt-out was not recorded: %#v", plan.Skipped)
			}
		})
	}
}

// The successor a rollover creates follows the chain rule exactly, so a
// rollover cannot produce a successor the sequence fold would then refuse.
func TestRolloverSuccessorSatisfiesTheChainRule(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1"}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	plan, err := PlanRollover(context.Background(), snapshots, payload, strings.Repeat("1", 64), RolloverRequest{
		SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := protocol.ValidateCycleSequenceSuccessor(payload, plan.Successor); err != nil {
		t.Fatalf("a rollover produced a successor its own chain rule refuses: %v", err)
	}
	if plan.Successor.Sequence != payload.Sequence+1 || plan.Successor.StartDate != "2026-01-21" {
		t.Fatalf("successor=%#v", plan.Successor)
	}
	if err := protocol.ValidateCycle(plan.Successor); err != nil {
		t.Fatalf("a planned successor is not publishable: %v", err)
	}
}

// This is the workstream's acceptance criterion: a rollover's whole transition
// is reconstructible from the signed events alone.
//
// Nothing here reads a projection. Given the successor entity, the closing
// entity, and the task operations, a reader recovers which cycle closed, what it
// measured, which tasks moved, and where they went -- with both revisions naming
// the same manifest digest, which is what identifies them as one transition
// rather than two unrelated cycles.
func TestRolloverIsReconstructibleFromSignedEventsAlone(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {
			member("t-carry", protocol.StatusStarted, points(5)),
			member("t-done", protocol.StatusCompleted, points(3)),
		},
	}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	sourceEvent := strings.Repeat("1", 64)
	plan, err := PlanRollover(context.Background(), snapshots, payload, sourceEvent, RolloverRequest{
		SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	successorEvent := strings.Repeat("2", 64)
	closing, err := FinalizeRolloverClosing(plan, successorEvent)
	if err != nil {
		t.Fatal(err)
	}

	// Both signed revisions are publishable on their own.
	for name, revision := range map[string]protocol.CycleV1{"successor": plan.Successor, "closing": closing} {
		if err := protocol.ValidateCycle(revision); err != nil {
			t.Fatalf("%s revision is not publishable: %v", name, err)
		}
		if _, err := protocol.BuildCycleEntity(revision); err != nil {
			t.Fatalf("%s revision does not build an entity: %v", name, err)
		}
	}

	// Round-trip both through their wire form: everything below is read back
	// from bytes, not from the plan that produced them.
	successorEntity, err := protocol.BuildCycleEntity(plan.Successor)
	if err != nil {
		t.Fatal(err)
	}
	closingEntity, err := protocol.BuildCycleEntity(closing)
	if err != nil {
		t.Fatal(err)
	}
	decodedSuccessor, err := protocol.DecodeCycle(successorEntity)
	if err != nil {
		t.Fatal(err)
	}
	decodedClosing, err := protocol.DecodeCycle(closingEntity)
	if err != nil {
		t.Fatal(err)
	}

	intent := decodedSuccessor.RolloverIntent
	result := decodedClosing.CloseSnapshot.RolloverResult
	if intent == nil || result == nil {
		t.Fatal("the wire form lost the rollover")
	}
	if intent.ManifestDigest != result.ManifestDigest {
		t.Fatal("the two revisions describe different transitions")
	}
	if intent.PredecessorCycle != payload.CycleCoordinate || intent.PredecessorEventID != sourceEvent {
		t.Fatalf("intent=%#v", intent)
	}
	if result.SuccessorCycle != decodedSuccessor.CycleCoordinate || result.SuccessorEventID != successorEvent {
		t.Fatalf("result=%#v", result)
	}
	if len(result.MovedTaskIDs) != 1 || result.MovedTaskIDs[0] != "t-carry" {
		t.Fatalf("moved=%v", result.MovedTaskIDs)
	}
	// The velocity facts survive the round trip: this is the reconstructible
	// source data the workstream exists to produce.
	facts := decodedClosing.CloseSnapshot
	if facts.CompletedScope.Points != 3 || facts.FinalScope.Points != 5 || facts.InitialScope.Tasks != 2 {
		t.Fatalf("facts=%#v", facts)
	}
	if facts.EvidenceGeneration != "gen-1" || facts.EvidenceFrontierDigest == "" {
		t.Fatalf("evidence=%#v", facts)
	}

	// A service re-deriving the same plan accepts the caller's signed pair, and
	// rejects one that names a different transition.
	derived, err := PlanRollover(context.Background(), snapshots, payload, sourceEvent, RolloverRequest{
		SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRolloverPlan(derived, decodedSuccessor, decodedClosing); err != nil {
		t.Fatalf("a faithfully derived rollover was refused: %v", err)
	}
	forged := decodedClosing
	forgedFacts := *forged.CloseSnapshot
	forgedResult := *forgedFacts.RolloverResult
	forgedResult.MovedTaskIDs = []string{"t-carry", "t-done"}
	forgedFacts.RolloverResult = &forgedResult
	forged.CloseSnapshot = &forgedFacts
	if err := VerifyRolloverPlan(derived, decodedSuccessor, forged); err == nil {
		t.Fatal("a rollover moving tasks the evidence does not admit was accepted")
	}
}

// A rollover larger than one group can carry fails before anything is signed
// rather than truncating the manifest.
func TestRolloverRefusesMoreTasksThanOneGroupCarries(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	members := make([]MemberTask, 0, protocol.MaxCycleRolloverGroupTasks+1)
	for index := 0; index <= protocol.MaxCycleRolloverGroupTasks; index++ {
		members = append(members, member("t-"+string(rune('a'+index%26))+"-"+itoa(index), protocol.StatusStarted, points(1)))
	}
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{payload.CycleCoordinate: members}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	_, err := PlanRollover(context.Background(), snapshots, payload, strings.Repeat("1", 64), RolloverRequest{
		SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt,
	})
	if err == nil {
		t.Fatal("a rollover larger than one group can carry was planned")
	}
}

// Live scope measures with exactly the definitions a close signs, so a team
// watching progress during a cycle sees the number the close will record.
func TestLiveScopeAgreesWithTheCloseItPredicts(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {
			member("t-done", protocol.StatusCompleted, points(6)),
			member("t-doing", protocol.StatusStarted, points(8)),
		},
	}}
	snapshot, err := ReadSnapshot(context.Background(), snapshots, payload.Repository, payload.CycleCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	scope := MeasureLiveScope(payload, snapshot)
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	plan, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if scope.CompletedScope.Points != plan.Revision.CloseSnapshot.CompletedScope.Points {
		t.Fatalf("live scope and close disagree: %d vs %d",
			scope.CompletedScope.Points, plan.Revision.CloseSnapshot.CompletedScope.Points)
	}
	// The cycle's capacity is 10 points and it holds 14, which is reported and
	// never enforced.
	if !scope.OverCapacity {
		t.Fatalf("scope=%#v", scope)
	}
	if scope.ScopeTargetTasks == nil || scope.OverScopeTaskTarget {
		t.Fatalf("a two-task cycle is not over a three-task target: %#v", scope)
	}
}

func itoa(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// Every derived field of a close snapshot is covered by its digest. A digest
// that only covered the aggregates would let an edited exclusion tally or a
// trimmed evidence frontier travel under an honest-looking digest.
func TestCloseVerificationCoversEveryDerivedField(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {
			member("t-done", protocol.StatusCompleted, points(3)),
			member("t-doing", protocol.StatusStarted, points(5)),
		},
	}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	plan, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	derived := *plan.Revision.CloseSnapshot

	for name, mutate := range map[string]func(*protocol.CycleCloseSnapshotV1){
		"edited aggregate": func(s *protocol.CycleCloseSnapshotV1) { s.CompletedScope.Points = 99 },
		"edited exclusion": func(s *protocol.CycleCloseSnapshotV1) {
			s.Exclusions = []protocol.CycleExclusionCountV1{{Reason: protocol.CycleExclusionCompleted, Tasks: 9}}
		},
		"dropped exclusion": func(s *protocol.CycleCloseSnapshotV1) { s.Exclusions = nil },
		"trimmed frontier":  func(s *protocol.CycleCloseSnapshotV1) { s.EvidenceFrontier = nil },
		"edited fact":       func(s *protocol.CycleCloseSnapshotV1) { s.TaskFacts[0].Completed = !s.TaskFacts[0].Completed },
	} {
		t.Run(name, func(t *testing.T) {
			// Deep-copy the parts a mutation reaches so cases stay independent.
			tampered := derived
			tampered.TaskFacts = append([]protocol.CycleTaskFactV1(nil), derived.TaskFacts...)
			tampered.Exclusions = append([]protocol.CycleExclusionCountV1(nil), derived.Exclusions...)
			tampered.EvidenceFrontier = append([]string(nil), derived.EvidenceFrontier...)
			mutate(&tampered)
			if err := VerifyCloseFacts(derived, tampered); err == nil {
				t.Fatalf("%s verified against the derived evidence", name)
			}
		})
	}
}

// A close derived in another workspace verifies here.
//
// This is the companion to the tamper table above, and it is the case that
// matters in production: a coordinator maintains its own index, rebuilds it on
// its own schedule, and therefore never shares the caller's generation name.
// The rule pinned here is that the generation is provenance rather than
// evidence -- a differing one changes nothing, while every derived fact stays
// covered by the tamper table.
//
// It replaces an "other generation" tamper case that required the opposite.
// That case passed only because the fixture let one workspace play both roles;
// the rule it encoded meant no real coordinator could ever accept a
// caller-signed close.
func TestCloseVerificationIgnoresTheSubmittersGenerationName(t *testing.T) {
	payload, _ := lifecycleFixture(t)
	members := []MemberTask{
		member("t-done", protocol.StatusCompleted, points(3)),
		member("t-doing", protocol.StatusStarted, points(5)),
	}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	derive := func(generation string) protocol.CycleCloseSnapshotV1 {
		t.Helper()
		snapshots := &stubSnapshots{generation: generation, members: map[string][]MemberTask{
			payload.CycleCoordinate: members,
		}}
		plan, err := PlanClose(context.Background(), snapshots, payload, strings.Repeat("1", 64), closedAt, closedAt)
		if err != nil {
			t.Fatal(err)
		}
		return *plan.Revision.CloseSnapshot
	}

	// Two workspaces, the same signed evidence, different local projections --
	// which is what two independent rebuilds always produce.
	caller := derive("rebuild-aaaaaaaaaaaa-1700000000000000000")
	coordinator := derive("rebuild-bbbbbbbbbbbb-1799999999999999999")

	if caller.EvidenceGeneration == coordinator.EvidenceGeneration {
		t.Fatal("the fixture gave both workspaces one generation; the test would prove nothing")
	}
	if caller.FactsDigest != coordinator.FactsDigest {
		t.Fatalf("two workspaces derived different facts digests from the same evidence:\n caller %s\n coordinator %s",
			caller.FactsDigest, coordinator.FactsDigest)
	}
	if err := VerifyCloseFacts(coordinator, caller); err != nil {
		t.Fatalf("a coordinator refused a close derived in the caller's workspace: %v", err)
	}
	if err := VerifyCloseFacts(caller, coordinator); err != nil {
		t.Fatalf("verification is not symmetric: %v", err)
	}
}

// The same rule holds for a whole rollover, which is where it could most easily
// have been reintroduced: the closing revision is compared as an entire
// canonical payload, and the generation lives inside that payload.
func TestRolloverVerificationIgnoresTheSubmittersGenerationName(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	members := map[string][]MemberTask{
		payload.CycleCoordinate: {member("t-carry", protocol.StatusStarted, points(5))},
	}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	request := RolloverRequest{SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt}
	plan := func(generation string) RolloverPlan {
		t.Helper()
		out, err := PlanRollover(context.Background(),
			&stubSnapshots{generation: generation, members: members},
			payload, strings.Repeat("1", 64), request)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	callerPlan := plan("rebuild-aaaaaaaaaaaa-1700000000000000000")
	coordinatorPlan := plan("rebuild-bbbbbbbbbbbb-1799999999999999999")
	closing, err := FinalizeRolloverClosing(callerPlan, strings.Repeat("2", 64))
	if err != nil {
		t.Fatal(err)
	}
	if closing.CloseSnapshot.EvidenceGeneration == coordinatorPlan.Closing.CloseSnapshot.EvidenceGeneration {
		t.Fatal("the fixture gave both workspaces one generation; the test would prove nothing")
	}
	if callerPlan.ManifestDigest != coordinatorPlan.ManifestDigest {
		t.Fatal("two workspaces derived different rollover manifests from the same evidence")
	}
	if err := VerifyRolloverPlan(coordinatorPlan, callerPlan.Successor, closing); err != nil {
		t.Fatalf("a coordinator refused a rollover prepared in the caller's workspace: %v", err)
	}
}

// A rollover is verified as a whole payload, not as a handful of fields. A
// successor inherits most of its content from the cycle it follows, so the
// fields nobody thought to compare are exactly the ones a caller could change.
func TestRolloverVerificationComparesWholePayloads(t *testing.T) {
	payload, owner := lifecycleFixture(t)
	snapshots := &stubSnapshots{generation: "gen-1", members: map[string][]MemberTask{
		payload.CycleCoordinate: {member("t-carry", protocol.StatusStarted, points(5))},
	}}
	closedAt := time.Date(2026, 1, 19, 0, 0, 0, 0, time.UTC)
	request := RolloverRequest{SuccessorID: "c-2026-02", SuccessorAuthor: owner, ClosedAt: closedAt, At: closedAt}
	plan, err := PlanRollover(context.Background(), snapshots, payload, strings.Repeat("1", 64), request)
	if err != nil {
		t.Fatal(err)
	}
	successorEvent := strings.Repeat("2", 64)
	closing, err := FinalizeRolloverClosing(plan, successorEvent)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := PlanRollover(context.Background(), snapshots, payload, strings.Repeat("1", 64), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRolloverPlan(derived, plan.Successor, closing); err != nil {
		t.Fatalf("a faithful rollover was refused: %v", err)
	}

	for name, mutate := range map[string]func(*protocol.CycleV1){
		"changed capacity": func(c *protocol.CycleV1) { c.CapacityPoints = points(999) },
		"changed policy":   func(c *protocol.CycleV1) { c.RolloverPolicy = protocol.CycleRolloverNone },
		"changed rule":     func(c *protocol.CycleV1) { c.AutoAssignment = protocol.CycleAutoAssignmentDisabled },
		"changed cooldown": func(c *protocol.CycleV1) { c.CooldownDays = 0 },
		"changed sequence": func(c *protocol.CycleV1) { c.Sequence = 9 },
		"changed intent policy": func(c *protocol.CycleV1) {
			intent := *c.RolloverIntent
			intent.Policy = protocol.CycleRolloverNone
			c.RolloverIntent = &intent
		},
	} {
		t.Run("successor "+name, func(t *testing.T) {
			forged := plan.Successor
			mutate(&forged)
			if err := VerifyRolloverPlan(derived, forged, closing); err == nil {
				t.Fatalf("a successor with a %s was accepted", name)
			}
		})
	}

	// The closing revision's own inherited state is compared too.
	forgedClosing := closing
	forgedClosing.Name = "Cycle 1 (renamed after the fact)"
	if err := VerifyRolloverPlan(derived, plan.Successor, forgedClosing); err == nil {
		t.Fatal("a closing revision with edited content was accepted")
	}
	// And the result's own policy statement.
	policyForged := closing
	facts := *policyForged.CloseSnapshot
	result := *facts.RolloverResult
	result.Policy = protocol.CycleRolloverNone
	facts.RolloverResult = &result
	policyForged.CloseSnapshot = &facts
	if err := VerifyRolloverPlan(derived, plan.Successor, policyForged); err == nil {
		t.Fatal("a rollover result claiming another policy was accepted")
	}
}
