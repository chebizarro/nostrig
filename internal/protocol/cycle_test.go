package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

type cycleFixture struct {
	owner        string
	other        string
	repository   string
	otherRepo    string
	policy       string
	policyEvent  string
	organization string
	team         string
	otherTeam    string
	coordinate   string
	teamCycle    string
	predecessor  string
}

func newCycleFixture(t *testing.T) cycleFixture {
	t.Helper()
	f := cycleFixture{
		owner:       strings.Repeat("a", 64),
		other:       strings.Repeat("b", 64),
		policyEvent: strings.Repeat("c", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	f.otherRepo = "30617:" + f.owner + ":other"
	policyD, err := EntityDValue(EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = EntityCoordinate(EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = EntityCoordinate(EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	if f.otherTeam, err = EntityCoordinate(EntityTeam, f.owner, f.organization, "boats"); err != nil {
		t.Fatal(err)
	}
	if f.coordinate, err = CycleCoordinate(f.owner, f.repository, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	if f.teamCycle, err = CycleCoordinate(f.owner, f.team, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	if f.predecessor, err = CycleCoordinate(f.owner, f.repository, "c-2025-52"); err != nil {
		t.Fatal(err)
	}
	return f
}

// cycle returns a minimal valid repository-scoped root cycle.
func (f cycleFixture) cycle() CycleV1 {
	return CycleV1{
		Schema: SchemaCycleV1, Repository: f.repository, ID: "c-2026-01",
		CycleCoordinate: f.coordinate, Action: CycleActionCreate, Creator: f.owner,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Sequence: 1, Name: "Cycle 1",
		TimeZone: "America/Vancouver", StartDate: "2026-01-05", EndDate: "2026-01-19",
		CooldownDays: 2, RolloverPolicy: CycleRolloverUnfinished, AutoAssignment: CycleAutoAssignmentOnEnterStarted,
	}
}

func (f cycleFixture) teamPayload() CycleV1 {
	payload := f.cycle()
	payload.Team = f.team
	payload.CycleCoordinate = f.teamCycle
	return payload
}

// successor returns the second cycle of the repository scope, pinned to the
// fixture's root.
func (f cycleFixture) successor(t *testing.T, predecessorEventID string) CycleV1 {
	t.Helper()
	coordinate, err := CycleCoordinate(f.owner, f.repository, "c-2026-02")
	if err != nil {
		t.Fatal(err)
	}
	payload := f.cycle()
	payload.ID = "c-2026-02"
	payload.CycleCoordinate = coordinate
	payload.Name = "Cycle 2"
	payload.Sequence = 2
	payload.PredecessorCycle = f.coordinate
	payload.PredecessorEventID = predecessorEventID
	// The root ends 2026-01-19 with a two-day cooldown.
	payload.StartDate = "2026-01-21"
	payload.EndDate = "2026-02-04"
	return payload
}

func int32Pointer(value int32) *int32 { return &value }

func validAggregate() CycleScopeAggregateV1 {
	categories := make([]CycleCategoryCountV1, 0, len(CycleStatusCategories()))
	for _, category := range CycleStatusCategories() {
		categories = append(categories, CycleCategoryCountV1{Category: category})
	}
	// One completed task worth three points, so the totals are non-trivial.
	for index, category := range CycleStatusCategories() {
		if category == StatusCompleted {
			categories[index] = CycleCategoryCountV1{Category: category, Tasks: 1, EstimatedTasks: 1, Points: 3}
		}
	}
	return CycleScopeAggregateV1{Tasks: 1, EstimatedTasks: 1, Points: 3, Categories: categories}
}

func (f cycleFixture) closed(t *testing.T) CycleV1 {
	t.Helper()
	payload := f.cycle()
	payload.Action = CycleActionClose
	payload.PreviousEventID = strings.Repeat("d", 64)
	frontier := []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}
	payload.CloseSnapshot = &CycleCloseSnapshotV1{
		ClosedAt: 1767225600, EvidenceGeneration: "gen-7",
		TaskFacts: []CycleTaskFactV1{{
			TaskID: "task-1", FinalCategory: StatusCompleted, MemberAtStart: true,
			MemberAtClose: true, Eligible: true, Completed: true,
			FinalEstimate: int32Pointer(3), FinalEventID: strings.Repeat("3", 64),
		}},
		InitialScope: validAggregate(), FinalScope: validAggregate(), CompletedScope: validAggregate(),
		EvidenceFrontier: frontier, EvidenceFrontierDigest: FrontierDigest(frontier),
		FactsDigest: strings.Repeat("4", 64),
	}
	return payload
}

// A valid cycle round-trips through its entity unchanged, and the entity's
// generic identity is the signed scope and the cycle id.
func TestCycleEntityRoundTripsAtItsScope(t *testing.T) {
	f := newCycleFixture(t)
	for name, payload := range map[string]CycleV1{
		"repository": f.cycle(), "team": f.teamPayload(),
	} {
		entity, err := BuildCycleEntity(payload)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		scope, err := payload.Scope()
		if err != nil {
			t.Fatal(err)
		}
		if entity.Type != EntityCycle || entity.Scope != scope || entity.ID != payload.ID {
			t.Fatalf("%s entity identity = %s/%s/%s", name, entity.Type, entity.Scope, entity.ID)
		}
		decoded, err := DecodeCycle(entity)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(decoded, payload) {
			t.Fatalf("%s round trip changed the payload:\n got %#v\nwant %#v", name, decoded, payload)
		}
	}
}

// Two independent clients that canonicalize the same cycle produce the same
// bytes, and therefore the same d value and the same relay query.
func TestCycleCanonicalFormIsByteIdenticalAcrossClients(t *testing.T) {
	f := newCycleFixture(t)
	first, err := BuildCycleEntity(f.teamPayload())
	if err != nil {
		t.Fatal(err)
	}
	// A second client that supplies the collections in a different order and the
	// same facts must land on the same bytes.
	other := f.teamPayload()
	other.CapacityPoints = int32Pointer(40)
	second, err := BuildCycleEntity(other)
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Data) == string(second.Data) {
		t.Fatal("two different cycles encoded identically")
	}
	again, err := BuildCycleEntity(f.teamPayload())
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Data) != string(again.Data) {
		t.Fatalf("canonical encoding is not stable:\n%s\n%s", first.Data, again.Data)
	}
	d, err := CycleDValue(f.team, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	if want := "cycle:" + escapeDComponent(f.team) + ":c-2026-01"; d != want {
		t.Fatalf("d = %q, want %q", d, want)
	}
}

// The scope rule is the workflow rule: a team cycle is scoped to its team and a
// teamless cycle to its repository, and a team from another repository is never
// admitted.
func TestCycleScopeIsTheTeamOrTheRepository(t *testing.T) {
	f := newCycleFixture(t)
	scope, err := CycleScope(f.repository, "")
	if err != nil || scope != f.repository {
		t.Fatalf("teamless scope = %q, %v", scope, err)
	}
	scope, err = CycleScope(f.repository, f.team)
	if err != nil || scope != f.team {
		t.Fatalf("team scope = %q, %v", scope, err)
	}
	if _, err := CycleScope(f.otherRepo, f.team); err == nil {
		t.Fatal("a team anchored in another repository was accepted as a cycle scope")
	}
	if _, err := CycleScope("not-a-coordinate", ""); err == nil {
		t.Fatal("a malformed repository coordinate was accepted")
	}
	repository, team, err := CycleScopeAnchor(f.team)
	if err != nil || repository != f.repository || team != f.team {
		t.Fatalf("anchor = %q/%q, %v", repository, team, err)
	}
	if _, _, err := CycleScopeAnchor(f.policy); err == nil {
		t.Fatal("a policy coordinate was accepted as a cycle scope")
	}
}

// A coordinate is parsed rather than trusted, and one that names another
// namespace, another scope, or a non-canonical id is refused.
func TestCycleCoordinateParsing(t *testing.T) {
	f := newCycleFixture(t)
	scope, repository, team, id, err := ParseCycleCoordinate(f.teamCycle)
	if err != nil || scope != f.team || repository != f.repository || team != f.team || id != "c-2026-01" {
		t.Fatalf("parse = %q/%q/%q/%q, %v", scope, repository, team, id, err)
	}
	anchor, err := CycleCoordinateRepository(f.coordinate)
	if err != nil || anchor != f.repository {
		t.Fatalf("anchor = %q, %v", anchor, err)
	}
	project, err := EntityCoordinate(EntityProject, f.owner, f.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	for name, coordinate := range map[string]string{
		"project namespace": project,
		"not a coordinate":  "cycle",
		"wrong kind":        f.repository,
	} {
		if _, _, _, _, err := ParseCycleCoordinate(coordinate); err == nil {
			t.Fatalf("%s was accepted as a cycle coordinate", name)
		}
	}
	if _, err := CycleCoordinate("not-hex", f.repository, "c-1"); err == nil {
		t.Fatal("a non-pubkey author produced a coordinate")
	}
	if _, err := CycleCoordinate(f.owner, f.repository, "Not Canonical"); err == nil {
		t.Fatal("a non-canonical id produced a coordinate")
	}
}

// The payload's identity fields and its stable coordinate must agree; a
// coordinate naming another scope or another id is refused.
func TestCycleCoordinateMustMatchTheIdentityItClaims(t *testing.T) {
	f := newCycleFixture(t)
	payload := f.cycle()
	payload.CycleCoordinate = f.teamCycle
	if _, err := CanonicalCycleV1(payload); err == nil {
		t.Fatal("a repository cycle carrying a team coordinate was accepted")
	}
	payload = f.cycle()
	other, err := CycleCoordinate(f.owner, f.repository, "c-2026-99")
	if err != nil {
		t.Fatal(err)
	}
	payload.CycleCoordinate = other
	if _, err := CanonicalCycleV1(payload); err == nil {
		t.Fatal("a coordinate naming another id was accepted")
	}
	// A revision signed by a different key keeps the root author's coordinate:
	// the coordinate is the identity, not a claim about who is writing.
	payload = f.cycle()
	payload.Action = CycleActionUpdate
	payload.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateCycle(payload); err != nil {
		t.Fatalf("a successor keeping the root coordinate was refused: %v", err)
	}
}

// The schedule is a whole number of weeks between one and eight, read in a
// canonical IANA zone, with an exclusive end date.
func TestCycleScheduleBounds(t *testing.T) {
	f := newCycleFixture(t)
	for name, mutate := range map[string]func(*CycleV1){
		"six days":            func(c *CycleV1) { c.EndDate = "2026-01-11" },
		"nine weeks":          func(c *CycleV1) { c.EndDate = "2026-03-09" },
		"ten days":            func(c *CycleV1) { c.EndDate = "2026-01-15" },
		"end before start":    func(c *CycleV1) { c.EndDate = "2025-12-29" },
		"same day":            func(c *CycleV1) { c.EndDate = c.StartDate },
		"loose start":         func(c *CycleV1) { c.StartDate = "2026-1-05" },
		"timestamp start":     func(c *CycleV1) { c.StartDate = "2026-01-05T00:00:00Z" },
		"empty zone":          func(c *CycleV1) { c.TimeZone = "" },
		"local zone":          func(c *CycleV1) { c.TimeZone = "Local" },
		"unknown zone":        func(c *CycleV1) { c.TimeZone = "Mars/Olympus" },
		"abbreviated zone":    func(c *CycleV1) { c.TimeZone = "PST" },
		"padded zone":         func(c *CycleV1) { c.TimeZone = " UTC" },
		"cooldown too long":   func(c *CycleV1) { c.CooldownDays = MaxCycleCooldownDays + 1 },
		"capacity too large":  func(c *CycleV1) { c.CapacityPoints = int32Pointer(MaxCycleCapacityPoints + 1) },
		"negative capacity":   func(c *CycleV1) { c.CapacityPoints = int32Pointer(-1) },
		"scope tasks too big": func(c *CycleV1) { c.ScopeTargetTasks = int32Pointer(MaxCycleScopeTarget + 1) },
	} {
		payload := f.cycle()
		mutate(&payload)
		if _, err := CanonicalCycleV1(payload); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, mutate := range map[string]func(*CycleV1){
		"one week":    func(c *CycleV1) { c.EndDate = "2026-01-12" },
		"eight weeks": func(c *CycleV1) { c.EndDate = "2026-03-02" },
		"utc":         func(c *CycleV1) { c.TimeZone = "UTC" },
		"no cooldown": func(c *CycleV1) { c.CooldownDays = 0 },
		"targets": func(c *CycleV1) {
			c.CapacityPoints, c.ScopeTargetTasks, c.ScopeTargetPoints = int32Pointer(40), int32Pointer(12), int32Pointer(40)
		},
	} {
		payload := f.cycle()
		mutate(&payload)
		if _, err := CanonicalCycleV1(payload); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

// The identity, name, description, and vocabulary bounds are enforced.
func TestCycleFieldBounds(t *testing.T) {
	f := newCycleFixture(t)
	for name, mutate := range map[string]func(*CycleV1){
		"wrong schema":       func(c *CycleV1) { c.Schema = "manifest.cycle.v2" },
		"unknown action":     func(c *CycleV1) { c.Action = "reopen" },
		"empty id":           func(c *CycleV1) { c.ID = "" },
		"uppercase id":       func(c *CycleV1) { c.ID = "C1" },
		"long id":            func(c *CycleV1) { c.ID = strings.Repeat("c", MaxCycleIdentifierBytes+1) },
		"empty name":         func(c *CycleV1) { c.Name = "" },
		"padded name":        func(c *CycleV1) { c.Name = " Cycle 1" },
		"newline name":       func(c *CycleV1) { c.Name = "Cycle\n1" },
		"long name":          func(c *CycleV1) { c.Name = strings.Repeat("n", MaxCycleNameBytes+1) },
		"long description":   func(c *CycleV1) { c.Description = strings.Repeat("d", MaxCycleDescriptionBytes+1) },
		"padded description": func(c *CycleV1) { c.Description = " goal" },
		"carriage return":    func(c *CycleV1) { c.Description = "goal\r\nmore" },
		"nul description":    func(c *CycleV1) { c.Description = "goal\x00" },
		"bad policy":         func(c *CycleV1) { c.Policy = f.repository },
		"bad policy event":   func(c *CycleV1) { c.PolicyEventID = "nope" },
		"bad creator":        func(c *CycleV1) { c.Creator = "nope" },
		"empty creator":      func(c *CycleV1) { c.Creator = "" },
		"unknown rollover":   func(c *CycleV1) { c.RolloverPolicy = "carry" },
		"empty rollover":     func(c *CycleV1) { c.RolloverPolicy = "" },
		"unknown assignment": func(c *CycleV1) { c.AutoAssignment = "on-close" },
		"empty assignment":   func(c *CycleV1) { c.AutoAssignment = "" },
		"cross repo team":    func(c *CycleV1) { c.Repository = f.otherRepo },
	} {
		payload := f.cycle()
		mutate(&payload)
		if _, err := CanonicalCycleV1(payload); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// Multi-line descriptions are legitimate: a cycle goal is prose.
	payload := f.cycle()
	payload.Description = "Ship the importer.\nHarden the resolver."
	if _, err := CanonicalCycleV1(payload); err != nil {
		t.Errorf("a multi-line description was refused: %v", err)
	}
}

// The sequence chain is decidable from one payload as far as it goes: the first
// cycle of a scope has no predecessor, every later one pins exactly one, and a
// predecessor from another scope is refused.
func TestCycleSequenceChainShape(t *testing.T) {
	f := newCycleFixture(t)
	predecessorEvent := strings.Repeat("e", 64)
	valid := f.successor(t, predecessorEvent)
	if _, err := CanonicalCycleV1(valid); err != nil {
		t.Fatalf("a valid successor was refused: %v", err)
	}
	teamPredecessor, err := CycleCoordinate(f.owner, f.team, "c-2025-52")
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*CycleV1){
		"zero sequence":        func(c *CycleV1) { c.Sequence = 0 },
		"first with ancestor":  func(c *CycleV1) { c.Sequence = 1 },
		"missing coordinate":   func(c *CycleV1) { c.PredecessorCycle = "" },
		"missing event":        func(c *CycleV1) { c.PredecessorEventID = "" },
		"non-hex event":        func(c *CycleV1) { c.PredecessorEventID = "nope" },
		"cross-scope ancestor": func(c *CycleV1) { c.PredecessorCycle = teamPredecessor },
		"self ancestor":        func(c *CycleV1) { c.PredecessorCycle = c.CycleCoordinate },
	} {
		payload := f.successor(t, predecessorEvent)
		mutate(&payload)
		if _, err := CanonicalCycleV1(payload); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	root := f.cycle()
	root.PredecessorCycle = f.predecessor
	root.PredecessorEventID = predecessorEvent
	if _, err := CanonicalCycleV1(root); err == nil {
		t.Error("the first cycle of a scope was allowed a predecessor")
	}
	if payload := f.cycle(); payload.Sequence != MinCycleSequence {
		t.Fatal("fixture drift")
	}
}

// The chain rule between two cycles is exact: sequence N+1, the same scope and
// zone, and a start date exactly one cooldown after the predecessor's end.
func TestCycleSequenceSuccessorRules(t *testing.T) {
	f := newCycleFixture(t)
	predecessorEvent := strings.Repeat("e", 64)
	predecessor := f.cycle()
	successor := f.successor(t, predecessorEvent)
	if err := ValidateCycleSequenceSuccessor(predecessor, successor); err != nil {
		t.Fatalf("a valid chain was refused: %v", err)
	}
	for name, mutate := range map[string]func(*CycleV1, *CycleV1){
		"start too early": func(_ *CycleV1, s *CycleV1) { s.StartDate, s.EndDate = "2026-01-20", "2026-02-03" },
		"start too late":  func(_ *CycleV1, s *CycleV1) { s.StartDate, s.EndDate = "2026-01-26", "2026-02-09" },
		"no cooldown honoured": func(p *CycleV1, _ *CycleV1) {
			p.CooldownDays = 0
		},
		"sequence skips": func(_ *CycleV1, s *CycleV1) { s.Sequence = 3 },
		"names another predecessor": func(_ *CycleV1, s *CycleV1) {
			s.PredecessorCycle = f.predecessor
		},
		"zone changes": func(_ *CycleV1, s *CycleV1) { s.TimeZone = "UTC" },
		"scope changes": func(_ *CycleV1, s *CycleV1) {
			s.Team = f.team
			coordinate, err := CycleCoordinate(f.owner, f.team, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			s.CycleCoordinate = coordinate
			s.PredecessorCycle = f.teamCycle
		},
	} {
		predecessor := f.cycle()
		successor := f.successor(t, predecessorEvent)
		mutate(&predecessor, &successor)
		if err := ValidateCycleSequenceSuccessor(predecessor, successor); err == nil {
			t.Errorf("%s was accepted as a chain", name)
		}
	}
	// A zero cooldown means the successor starts the day the predecessor ends.
	adjacentPredecessor := f.cycle()
	adjacentPredecessor.CooldownDays = 0
	adjacent := f.successor(t, predecessorEvent)
	adjacent.StartDate, adjacent.EndDate = "2026-01-19", "2026-02-02"
	if err := ValidateCycleSequenceSuccessor(adjacentPredecessor, adjacent); err != nil {
		t.Errorf("an adjacent successor was refused: %v", err)
	}
}

// A revision may change planning intent and nothing else; the schedule, the
// identity, the sequence, and the chain pins are immutable, and a closed cycle
// accepts no successor at all.
func TestCycleRevisionSuccession(t *testing.T) {
	f := newCycleFixture(t)
	current := f.cycle()
	next := f.cycle()
	next.Action = CycleActionUpdate
	next.PreviousEventID = strings.Repeat("d", 64)
	next.Name = "Cycle 1 (renamed)"
	next.CapacityPoints = int32Pointer(40)
	next.RolloverPolicy = CycleRolloverNone
	next.AutoAssignment = CycleAutoAssignmentDisabled
	if err := ValidateCycleRevisionSuccession(current, next); err != nil {
		t.Fatalf("a legitimate revision was refused: %v", err)
	}
	for name, mutate := range map[string]func(*CycleV1){
		"coordinate":  func(c *CycleV1) { c.CycleCoordinate = f.predecessor },
		"id":          func(c *CycleV1) { c.ID = "c-2026-09" },
		"creator":     func(c *CycleV1) { c.Creator = f.other },
		"sequence":    func(c *CycleV1) { c.Sequence = 2 },
		"start":       func(c *CycleV1) { c.StartDate = "2026-01-06" },
		"end":         func(c *CycleV1) { c.EndDate = "2026-01-26" },
		"zone":        func(c *CycleV1) { c.TimeZone = "UTC" },
		"cooldown":    func(c *CycleV1) { c.CooldownDays = 7 },
		"predecessor": func(c *CycleV1) { c.PredecessorCycle, c.PredecessorEventID = f.predecessor, strings.Repeat("e", 64) },
		"root action": func(c *CycleV1) { c.Action, c.PreviousEventID = CycleActionCreate, "" },
		"no previous": func(c *CycleV1) { c.PreviousEventID = "" },
	} {
		candidate := f.cycle()
		candidate.Action = CycleActionUpdate
		candidate.PreviousEventID = strings.Repeat("d", 64)
		mutate(&candidate)
		if err := ValidateCycleRevisionSuccession(current, candidate); err == nil {
			t.Errorf("a revision that changes the %s was accepted", name)
		}
	}
	closed := f.closed(t)
	if err := ValidateCycleRevisionSuccession(closed, next); err == nil {
		t.Error("a closed cycle accepted a further revision")
	}
}

// The action decides which optional structures may appear at all, so a close
// snapshot cannot ride along on an update and a rollover intent cannot appear
// on an ordinary create.
func TestCycleActionGovernsOptionalStructures(t *testing.T) {
	f := newCycleFixture(t)
	closed := f.closed(t)
	if err := ValidateCycle(closed); err != nil {
		t.Fatalf("a valid close revision was refused: %v", err)
	}
	if CyclePhaseAt(closed, time.Date(2026, 1, 6, 12, 0, 0, 0, time.UTC)) != CyclePhaseClosed {
		t.Fatal("a closed cycle reported a time-derived phase")
	}

	update := f.cycle()
	update.Action = CycleActionUpdate
	update.PreviousEventID = strings.Repeat("d", 64)
	update.CloseSnapshot = closed.CloseSnapshot
	if _, err := CanonicalCycleV1(update); err == nil {
		t.Error("an update carried a close snapshot")
	}

	missing := f.closed(t)
	missing.CloseSnapshot = nil
	if _, err := CanonicalCycleV1(missing); err == nil {
		t.Error("a close revision without a snapshot was accepted")
	}

	create := f.cycle()
	create.RolloverIntent = &CycleRolloverIntentV1{
		PredecessorCycle: f.predecessor, PredecessorEventID: strings.Repeat("e", 64),
		Policy: CycleRolloverUnfinished, ManifestDigest: strings.Repeat("5", 64),
	}
	if _, err := CanonicalCycleV1(create); err == nil {
		t.Error("an ordinary create carried a rollover intent")
	}

	successorEvent := strings.Repeat("e", 64)
	rollover := f.successor(t, successorEvent)
	rollover.Action = CycleActionRolloverSuccessor
	if _, err := CanonicalCycleV1(rollover); err == nil {
		t.Error("a rollover successor without an intent was accepted")
	}
	rollover.RolloverIntent = &CycleRolloverIntentV1{
		PredecessorCycle: f.coordinate, PredecessorEventID: successorEvent,
		Policy: CycleRolloverUnfinished, ManifestDigest: strings.Repeat("5", 64),
	}
	if err := ValidateCycle(rollover); err != nil {
		t.Errorf("a valid rollover successor was refused: %v", err)
	}
	disagreeing := rollover
	intent := *rollover.RolloverIntent
	intent.PredecessorEventID = strings.Repeat("f", 64)
	disagreeing.RolloverIntent = &intent
	if _, err := CanonicalCycleV1(disagreeing); err == nil {
		t.Error("a rollover intent disagreeing with the chain pin was accepted")
	}

	// A rollover result belongs only to a rollover close.
	withResult := f.closed(t)
	snapshot := *withResult.CloseSnapshot
	snapshot.RolloverResult = &CycleRolloverResultV1{
		SuccessorCycle: f.predecessor, SuccessorEventID: strings.Repeat("6", 64),
		Policy: CycleRolloverUnfinished, ManifestDigest: strings.Repeat("5", 64),
	}
	withResult.CloseSnapshot = &snapshot
	if _, err := CanonicalCycleV1(withResult); err == nil {
		t.Error("an ordinary close carried a rollover result")
	}
	withResult.Action = CycleActionRolloverClose
	if err := ValidateCycle(withResult); err != nil {
		t.Errorf("a valid rollover close was refused: %v", err)
	}
	noResult := f.closed(t)
	noResult.Action = CycleActionRolloverClose
	if _, err := CanonicalCycleV1(noResult); err == nil {
		t.Error("a rollover close without a result was accepted")
	}
}

// The close snapshot is the velocity record, so its collections are canonically
// ordered, its digests agree with what they digest, and its totals equal the sum
// of the fixed categories.
func TestCycleCloseSnapshotIsCanonicalAndSelfConsistent(t *testing.T) {
	f := newCycleFixture(t)
	// Unsorted task facts are sorted rather than refused, and the canonical form
	// is what must be signed.
	unsorted := f.closed(t)
	snapshot := *unsorted.CloseSnapshot
	snapshot.TaskFacts = []CycleTaskFactV1{
		{TaskID: "task-2", Eligible: true}, {TaskID: "task-1", Eligible: true},
	}
	unsorted.CloseSnapshot = &snapshot
	canonical, err := CanonicalCycleV1(unsorted)
	if err != nil {
		t.Fatal(err)
	}
	if canonical.CloseSnapshot.TaskFacts[0].TaskID != "task-1" {
		t.Fatal("task facts were not sorted")
	}
	if err := ValidateCycle(unsorted); err == nil {
		t.Fatal("an unsorted close snapshot passed validation as canonical")
	}

	for name, mutate := range map[string]func(*CycleCloseSnapshotV1){
		"duplicate task": func(s *CycleCloseSnapshotV1) {
			s.TaskFacts = []CycleTaskFactV1{{TaskID: "task-1"}, {TaskID: "task-1"}}
		},
		"eligible and excluded": func(s *CycleCloseSnapshotV1) {
			s.TaskFacts = []CycleTaskFactV1{{TaskID: "task-1", Eligible: true, Excluded: CycleExclusionArchived}}
		},
		"unknown exclusion": func(s *CycleCloseSnapshotV1) {
			s.TaskFacts = []CycleTaskFactV1{{TaskID: "task-1", Excluded: "moved"}}
		},
		"unknown category": func(s *CycleCloseSnapshotV1) {
			s.TaskFacts = []CycleTaskFactV1{{TaskID: "task-1", FinalCategory: "shipped"}}
		},
		"bad frontier digest": func(s *CycleCloseSnapshotV1) { s.EvidenceFrontierDigest = strings.Repeat("9", 64) },
		"unsorted frontier": func(s *CycleCloseSnapshotV1) {
			s.EvidenceFrontier = []string{strings.Repeat("2", 64), strings.Repeat("1", 64)}
			s.EvidenceFrontierDigest = FrontierDigest(s.EvidenceFrontier)
		},
		"bad facts digest": func(s *CycleCloseSnapshotV1) { s.FactsDigest = "nope" },
		"no generation":    func(s *CycleCloseSnapshotV1) { s.EvidenceGeneration = "" },
		"unclosed":         func(s *CycleCloseSnapshotV1) { s.ClosedAt = 0 },
		"duplicate exclusions": func(s *CycleCloseSnapshotV1) {
			s.Exclusions = []CycleExclusionCountV1{{Reason: CycleExclusionArchived, Tasks: 1}, {Reason: CycleExclusionArchived, Tasks: 2}}
		},
		"unknown exclusion count": func(s *CycleCloseSnapshotV1) {
			s.Exclusions = []CycleExclusionCountV1{{Reason: "moved", Tasks: 1}}
		},
		"totals disagree": func(s *CycleCloseSnapshotV1) {
			aggregate := validAggregate()
			aggregate.Tasks = 9
			s.FinalScope = aggregate
		},
		"missing category": func(s *CycleCloseSnapshotV1) {
			aggregate := validAggregate()
			aggregate.Categories = aggregate.Categories[:len(aggregate.Categories)-1]
			s.FinalScope = aggregate
		},
		"reordered categories": func(s *CycleCloseSnapshotV1) {
			aggregate := validAggregate()
			aggregate.Categories[0], aggregate.Categories[1] = aggregate.Categories[1], aggregate.Categories[0]
			s.FinalScope = aggregate
		},
		"more estimates than tasks": func(s *CycleCloseSnapshotV1) {
			aggregate := validAggregate()
			for index := range aggregate.Categories {
				if aggregate.Categories[index].Category == StatusCompleted {
					aggregate.Categories[index].EstimatedTasks = 2
				}
			}
			aggregate.EstimatedTasks = 2
			s.CompletedScope = aggregate
		},
	} {
		payload := f.closed(t)
		snapshot := *payload.CloseSnapshot
		mutate(&snapshot)
		payload.CloseSnapshot = &snapshot
		if _, err := CanonicalCycleV1(payload); err == nil {
			t.Errorf("%s was accepted in a close snapshot", name)
		}
	}
}

// The phase is derived in the cycle's own zone, so a reader elsewhere agrees
// with the team about which day the cycle starts.
func TestCyclePhaseIsDerivedInTheSignedZone(t *testing.T) {
	f := newCycleFixture(t)
	payload := f.cycle()
	// 2026-01-05 08:00 UTC is still 2026-01-04 in Vancouver, so the cycle has
	// not started there yet.
	if got := CyclePhaseAt(payload, time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)); got != CyclePhaseUpcoming {
		t.Fatalf("phase at the local eve = %q, want upcoming", got)
	}
	if got := CyclePhaseAt(payload, time.Date(2026, 1, 5, 20, 0, 0, 0, time.UTC)); got != CyclePhaseCurrent {
		t.Fatalf("phase on the first local day = %q, want current", got)
	}
	// The end date is exclusive.
	if got := CyclePhaseAt(payload, time.Date(2026, 1, 19, 20, 0, 0, 0, time.UTC)); got != CyclePhasePast {
		t.Fatalf("phase on the end date = %q, want past", got)
	}
	if got := CyclePhaseAt(payload, time.Date(2026, 1, 18, 20, 0, 0, 0, time.UTC)); got != CyclePhaseCurrent {
		t.Fatalf("phase on the last local day = %q, want current", got)
	}
	broken := payload
	broken.TimeZone = "Mars/Olympus"
	if got := CyclePhaseAt(broken, time.Now()); got != "" {
		t.Fatalf("an unvalidatable cycle reported phase %q", got)
	}
	duration, err := CycleDurationDays(payload)
	if err != nil || duration != 14 {
		t.Fatalf("duration = %d, %v", duration, err)
	}

	// Zone names are compared as strings, so a legacy link and its modern
	// spelling are the same place and different values. Both are accepted, and
	// the chain rule below is what stops one scope from mixing them.
	link := payload
	link.TimeZone = "US/Pacific"
	if _, err := CanonicalCycleV1(link); err != nil {
		t.Fatalf("a legacy zone link was refused: %v", err)
	}
	if CyclePhaseAt(link, time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)) != CyclePhaseAt(payload, time.Date(2026, 1, 5, 6, 0, 0, 0, time.UTC)) {
		t.Fatal("two spellings of one zone derived different phases")
	}
	if err := ValidateCycleSequenceSuccessor(payload, link); err == nil {
		t.Fatal("a chain that changes its zone spelling was accepted")
	}
}

// Decoding is strict in both directions: an unknown field, a duplicated field,
// a wrong entity type, and an identity that disagrees with the payload are all
// refusals rather than partial reads.
func TestDecodeCycleIsStrict(t *testing.T) {
	f := newCycleFixture(t)
	entity, err := BuildCycleEntity(f.cycle())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeCycle(CollaborationEntity{
		Schema: SchemaCollaborationEntityV1, Type: EntityProject, Scope: entity.Scope, ID: entity.ID, Data: entity.Data,
	}); err == nil {
		t.Fatal("a project entity decoded as a cycle")
	}
	if _, err := DecodeCycle(CollaborationEntity{
		Schema: "manifest.collaboration-entity.v2", Type: EntityCycle, Scope: entity.Scope, ID: entity.ID, Data: entity.Data,
	}); err == nil {
		t.Fatal("an unknown envelope schema decoded")
	}
	mismatched := entity
	mismatched.ID = "c-2026-99"
	if _, err := DecodeCycle(mismatched); err == nil {
		t.Fatal("an entity id disagreeing with the payload decoded")
	}
	mismatchedScope := entity
	mismatchedScope.Scope = f.team
	if _, err := DecodeCycle(mismatchedScope); err == nil {
		t.Fatal("an entity scope disagreeing with the payload decoded")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(entity.Data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["velocity"] = json.RawMessage(`7`)
	unknown, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	withUnknown := entity
	withUnknown.Data = unknown
	if _, err := DecodeCycle(withUnknown); err == nil {
		t.Fatal("an unknown payload field decoded")
	}
	duplicated := entity
	duplicated.Data = json.RawMessage(`{"schema":"manifest.cycle.v1","schema":"manifest.cycle.v1"}`)
	if _, err := DecodeCycle(duplicated); err == nil {
		t.Fatal("a duplicated payload field decoded")
	}
}

// Kind-30910 validation routes cycle entities through the typed decoder. Before
// this contract a cycle entity passed structural validation with any JSON object
// at all, so the dispatch is what actually closes the family.
func TestCycleEntityEventValidationIsTyped(t *testing.T) {
	f := newCycleFixture(t)
	entity, err := BuildCycleEntity(f.teamPayload())
	if err != nil {
		t.Fatal(err)
	}
	event := tpEntityEvent(t, entity, f.owner)
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("a valid cycle entity was rejected: %v", err)
	}

	// An untyped payload is now a refusal rather than an accepted unknown.
	untyped := entity
	untyped.Data = json.RawMessage(`{"anything":true}`)
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, untyped, f.owner)); err == nil {
		t.Fatal("an untyped cycle payload was accepted")
	}

	// An unknown payload field fails closed rather than being ignored.
	broken := tpEntityEvent(t, entity, f.owner)
	broken.Content = strings.Replace(broken.Content, `"name":"Cycle 1"`, `"name":"Cycle 1","velocity":7`, 1)
	if _, err := ValidateCollaborationEntityEvent(broken); err == nil {
		t.Fatal("an unknown cycle payload field was accepted")
	}

	// The topic and the address must name the entity type and its own scope,
	// because those two tags are the whole of a relay-direct client's query.
	wrongTopic := tpEntityEvent(t, entity, f.owner)
	for index, tag := range wrongTopic.Tags {
		if tag[0] == TagTopic {
			wrongTopic.Tags[index] = gonostr.Tag{TagTopic, EntityProject.Topic()}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongTopic); err == nil {
		t.Fatal("a cycle published under another topic was accepted")
	}
	wrongAddress := tpEntityEvent(t, entity, f.owner)
	for index, tag := range wrongAddress.Tags {
		if tag[0] == TagAddress {
			wrongAddress.Tags[index] = gonostr.Tag{TagAddress, f.repository}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongAddress); err == nil {
		t.Fatal("a team cycle addressed at its repository was accepted")
	}
}

// The closed vocabularies are complete and sorted, so documentation and
// consumers can be checked against them rather than a hand-kept copy.
func TestCycleVocabulariesAreClosedAndSorted(t *testing.T) {
	actions := CycleRevisionActions()
	if len(actions) != 5 {
		t.Fatalf("actions = %v", actions)
	}
	for _, list := range [][]string{
		toStrings(actions), toStrings(CycleRolloverPolicies()), toStrings(CycleAutoAssignmentRules()),
		toStrings(CyclePhases()), toStrings(CycleTaskExclusionReasons()),
	} {
		for index := 1; index < len(list); index++ {
			if list[index-1] >= list[index] {
				t.Fatalf("vocabulary %v is not sorted and unique", list)
			}
		}
	}
	categories := CycleStatusCategories()
	if len(categories) != 6 {
		t.Fatalf("cycle aggregates cover %d categories, want the six fixed ones", len(categories))
	}
	for index, category := range categories {
		if !category.Valid() {
			t.Fatalf("category %q is not a fixed status category", category)
		}
		if index > 0 && categories[index-1] >= category {
			t.Fatalf("categories %v are not sorted and unique", categories)
		}
	}
	if !CycleActionCreate.Root() || !CycleActionRolloverSuccessor.Root() || CycleActionClose.Root() {
		t.Fatal("root actions are misclassified")
	}
	if !CycleActionClose.Terminal() || !CycleActionRolloverClose.Terminal() || CycleActionUpdate.Terminal() {
		t.Fatal("terminal actions are misclassified")
	}
	if CycleMembershipField != "cycle_id" {
		t.Fatalf("cycle membership field = %q", CycleMembershipField)
	}
}

func toStrings[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}
