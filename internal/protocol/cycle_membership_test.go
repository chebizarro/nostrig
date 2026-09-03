package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func membershipOperation(t *testing.T, f cycleFixture, op OperationName, coordinate string, value bool) *Operation {
	t.Helper()
	operation := &Operation{
		Schema: SchemaOperationV1, Domain: DomainTask, Op: op,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		TaskID: "t-1", Field: CycleMembershipField, Targets: []string{coordinate},
	}
	if value {
		encoded, err := json.Marshal(coordinate)
		if err != nil {
			t.Fatal(err)
		}
		operation.Value = encoded
	}
	return operation
}

// Membership travels by exactly one convention. The target and the value must
// be the same stable coordinate, because a relay indexes the target and the
// materializer writes the value: letting them disagree would make a task
// discoverable under one cycle while counting toward another.
func TestCycleMembershipOperationConvention(t *testing.T) {
	f := newCycleFixture(t)
	if err := ValidateCycleMembershipOperation(membershipOperation(t, f, OpFieldSet, f.coordinate, true)); err != nil {
		t.Fatalf("a well-formed assignment was refused: %v", err)
	}
	if err := ValidateCycleMembershipOperation(membershipOperation(t, f, OpFieldClear, f.coordinate, false)); err != nil {
		t.Fatalf("a well-formed departure was refused: %v", err)
	}
	// An operation naming another field is not this convention's business.
	other := membershipOperation(t, f, OpFieldSet, f.coordinate, true)
	other.Field = "design"
	if err := ValidateCycleMembershipOperation(other); err != nil {
		t.Fatalf("an unrelated field was judged: %v", err)
	}

	foreign, err := CycleCoordinate(f.owner, f.otherRepo, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	project, err := EntityCoordinate(EntityProject, f.owner, f.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Operation){
		"no target":             func(o *Operation) { o.Targets = nil },
		"two targets":           func(o *Operation) { o.Targets = []string{f.coordinate, f.teamCycle} },
		"repository target":     func(o *Operation) { o.Targets = []string{f.repository} },
		"project target":        func(o *Operation) { o.Targets = []string{project} },
		"foreign repository":    func(o *Operation) { o.Targets = []string{foreign} },
		"value disagrees":       func(o *Operation) { o.Value = json.RawMessage(`"` + f.teamCycle + `"`) },
		"value is not a string": func(o *Operation) { o.Value = json.RawMessage(`7`) },
		"set without a value":   func(o *Operation) { o.Value = nil },
		"wrong operation":       func(o *Operation) { o.Op = OpSetAdd },
	} {
		operation := membershipOperation(t, f, OpFieldSet, f.coordinate, true)
		mutate(operation)
		if err := ValidateCycleMembershipOperation(operation); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// A departure carries no value: the target already names the cycle.
	clear := membershipOperation(t, f, OpFieldClear, f.coordinate, true)
	if err := ValidateCycleMembershipOperation(clear); err == nil {
		t.Error("a departure carrying a value was accepted")
	}
}

// cycle_id is a direct rich scalar whose value must be a resolvable coordinate.
// Admitting a free string would let a task claim membership in something no
// reference could resolve and no velocity record could count.
func TestCycleMembershipFieldIsACoordinateScalar(t *testing.T) {
	f := newCycleFixture(t)
	if !TaskFieldCycleID.Valid() || !TaskFieldCycleID.DirectRichScalar() {
		t.Fatal("cycle_id is not a direct rich scalar")
	}
	if TaskFieldCycleID.RichStringSet() {
		t.Fatal("cycle_id is a set; a task must be in at most one cycle")
	}
	value, err := json.Marshal(f.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldCycleID, Action: TaskScalarSet, Value: value,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical.Value) != string(value) {
		t.Fatalf("canonical value = %s", canonical.Value)
	}
	if _, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldCycleID, Action: TaskScalarSet, Value: json.RawMessage(`"cycle-7"`),
	}); err == nil {
		t.Fatal("a free string was accepted as a cycle membership")
	}
	if _, err := CanonicalTaskScalarMutation(TaskScalarMutation{
		Field: TaskFieldCycleID, Action: TaskScalarClear,
	}); err != nil {
		t.Fatalf("a departure was refused: %v", err)
	}
}

// The rollover manifest digest is a function of the decided plan, so a retry of
// the same plan produces the same digest and a changed plan cannot reuse it.
func TestCycleRolloverManifestDigestIdentifiesThePlan(t *testing.T) {
	f := newCycleFixture(t)
	event := strings.Repeat("1", 64)
	base := CycleRolloverManifestDigest(f.coordinate, event, f.predecessor, CycleRolloverUnfinished, []string{"t-2", "t-1"})
	// Task order is not part of the plan; the set is.
	if again := CycleRolloverManifestDigest(f.coordinate, event, f.predecessor, CycleRolloverUnfinished, []string{"t-1", "t-2"}); again != base {
		t.Fatal("the same plan produced two digests")
	}
	for name, digest := range map[string]string{
		"different task set":  CycleRolloverManifestDigest(f.coordinate, event, f.predecessor, CycleRolloverUnfinished, []string{"t-1"}),
		"different policy":    CycleRolloverManifestDigest(f.coordinate, event, f.predecessor, CycleRolloverNone, []string{"t-1", "t-2"}),
		"different source":    CycleRolloverManifestDigest(f.teamCycle, event, f.predecessor, CycleRolloverUnfinished, []string{"t-1", "t-2"}),
		"different revision":  CycleRolloverManifestDigest(f.coordinate, strings.Repeat("2", 64), f.predecessor, CycleRolloverUnfinished, []string{"t-1", "t-2"}),
		"different successor": CycleRolloverManifestDigest(f.coordinate, event, f.teamCycle, CycleRolloverUnfinished, []string{"t-1", "t-2"}),
	} {
		if digest == base {
			t.Errorf("a %s produced the same manifest digest", name)
		}
	}
}

// A successor's schedule follows the chain rule, so a rollover cannot produce a
// successor the sequence fold would then refuse.
func TestNextCycleScheduleFollowsTheChainRule(t *testing.T) {
	f := newCycleFixture(t)
	payload := f.cycle()
	start, end, err := NextCycleSchedule(payload)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture ends 2026-01-19 with a two-day cooldown and runs two weeks.
	if start != "2026-01-21" || end != "2026-02-04" {
		t.Fatalf("schedule = %s..%s", start, end)
	}
	adjacent := payload
	adjacent.CooldownDays = 0
	start, _, err = NextCycleSchedule(adjacent)
	if err != nil {
		t.Fatal(err)
	}
	if start != "2026-01-19" {
		t.Fatalf("a zero cooldown starts %s", start)
	}
}
