package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubCycleState struct {
	revision cycle.Revision
	found    bool
	err      error
	list     []cycle.Revision
}

func (s *stubCycleState) LoadCycle(context.Context, string, string) (cycle.Revision, bool, error) {
	return s.revision, s.found, s.err
}

func (s *stubCycleState) ListCycles(context.Context, cycle.ListQuery) ([]cycle.Revision, error) {
	return s.list, s.err
}

type cycleMutationFixture struct {
	leadKey      gonostr.SecretKey
	otherKey     gonostr.SecretKey
	lead         string
	other        string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	coordinate   string
	teamCycle    string
	at           time.Time
	state        *stubCycleState
	preparer     *CycleMutationPreparer
}

func newCycleMutationFixture(t *testing.T) *cycleMutationFixture {
	t.Helper()
	var lead, other gonostr.SecretKey
	lead[31], other[31] = 51, 52
	f := &cycleMutationFixture{
		leadKey: lead, otherKey: other,
		lead: lead.Public().Hex(), other: other.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubCycleState{},
	}
	f.repository = "30617:" + f.lead + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.lead + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.lead, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.lead, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	if f.coordinate, err = protocol.CycleCoordinate(f.lead, f.repository, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	if f.teamCycle, err = protocol.CycleCoordinate(f.lead, f.team, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	f.preparer = &CycleMutationPreparer{State: f.state}
	return f
}

func (f *cycleMutationFixture) payload() protocol.CycleV1 {
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: f.repository, ID: "c-2026-01",
		CycleCoordinate: f.coordinate, Action: protocol.CycleActionCreate, Creator: f.lead,
		Policy: f.policy, PolicyEventID: f.policyEvent, Sequence: 1, Name: "Cycle 1",
		TimeZone: "America/Vancouver", StartDate: "2026-01-05", EndDate: "2026-01-19",
		CooldownDays: 2, RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

func (f *cycleMutationFixture) signed(t *testing.T, payload protocol.CycleV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildCycleEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *cycleMutationFixture) request(event *gonostr.Event, expected string) CycleEntityPublishRequest {
	return CycleEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: "command-1", CommandSigner: event.PubKey.Hex(),
	}
}

func (f *cycleMutationFixture) projected(event *gonostr.Event, payload protocol.CycleV1) cycle.Revision {
	return cycle.Revision{
		Key:       cycle.Key{Repository: f.repository, Coordinate: payload.CycleCoordinate},
		EventID:   event.ID.Hex(),
		Author:    event.PubKey.Hex(),
		CreatedAt: int64(event.CreatedAt),
		Cycle:     payload, Completeness: indexstore.CompletenessComplete,
	}
}

// This is the item's acceptance criterion for the publication seam: a signed
// cycle survives CAS preparation with its bytes untouched, a resubmission is
// idempotent, and a stale expectation is refused.
func TestCyclePublicationPreservesSignedBytesUnderCAS(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)

	root := f.payload()
	rootEvent := f.signed(t, root, f.leadKey, f.at)
	bundle, err := f.preparer.PrepareCycleCreate(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindCycle || bundle.ResourceID != f.coordinate || bundle.Unchanged {
		t.Fatalf("bundle = %#v", bundle)
	}
	if bundle.EntityEvent.ID != rootEvent.ID || bundle.EntityEvent.Sig != rootEvent.Sig ||
		bundle.EntityEvent.Content != rootEvent.Content {
		t.Fatal("the create bundle did not carry the caller's exact bytes")
	}
	f.state.revision, f.state.found = f.projected(rootEvent, root), true

	// An exact resubmission is the same statement, so a retried command is
	// idempotent rather than a conflict.
	repeat, err := f.preparer.PrepareCycleCreate(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !repeat.Unchanged {
		t.Fatal("an exact resubmission was not reported as unchanged")
	}

	next := root
	next.Action = protocol.CycleActionUpdate
	next.PreviousEventID = rootEvent.ID.Hex()
	next.Name = "Cycle 1 (hardening)"
	nextEvent := f.signed(t, next, f.otherKey, f.at.Add(time.Minute))
	updated, err := f.preparer.PrepareCycleUpdate(ctx, f.request(nextEvent, rootEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if updated.EntityEvent.Sig != nextEvent.Sig || updated.ResourceID != f.coordinate {
		t.Fatal("the update bundle did not carry the caller's exact successor")
	}

	stale := f.request(nextEvent, strings.Repeat("f", 64))
	if _, err := f.preparer.PrepareCycleUpdate(ctx, stale); err == nil {
		t.Fatal("a stale expectation was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictStaleProjection {
		t.Fatalf("stale expectation reason = %q", reason)
	}
}

// Every refusal a client must distinguish reports its own stable reason.
func TestCycleMutationConflictReasons(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.leadKey, f.at)

	// A create for a coordinate that is already projected.
	f.state.revision, f.state.found = f.projected(rootEvent, root), true
	other := root
	other.Name = "Cycle 1 again"
	otherEvent := f.signed(t, other, f.leadKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareCycleCreate(ctx, f.request(otherEvent, "")); err == nil {
		t.Fatal("a duplicate create was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictAlreadyExists {
		t.Fatalf("duplicate create reason = %q", reason)
	}

	// An update naming a cycle nothing has projected.
	f.state.found = false
	update := root
	update.Action = protocol.CycleActionUpdate
	update.PreviousEventID = rootEvent.ID.Hex()
	updateEvent := f.signed(t, update, f.leadKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareCycleUpdate(ctx, f.request(updateEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("an update to an absent cycle was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictAbsent {
		t.Fatalf("absent reason = %q", reason)
	}

	// A lineage claim that disagrees with the projection.
	f.state.revision, f.state.found = f.projected(rootEvent, root), true
	forked := root
	forked.Action = protocol.CycleActionUpdate
	forked.PreviousEventID = strings.Repeat("9", 64)
	forkedEvent := f.signed(t, forked, f.leadKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareCycleUpdate(ctx, f.request(forkedEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("a forked lineage was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictStaleRevision {
		t.Fatalf("forked lineage reason = %q", reason)
	}

	// A successor stamped at or before the revision it replaces would never win
	// replaceable resolution, so publishing it would report a change no reader
	// ever sees.
	backdated := root
	backdated.Action = protocol.CycleActionUpdate
	backdated.PreviousEventID = rootEvent.ID.Hex()
	backdatedEvent := f.signed(t, backdated, f.leadKey, f.at.Add(-time.Minute))
	if _, err := f.preparer.PrepareCycleUpdate(ctx, f.request(backdatedEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("a backdated successor was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictStaleTimestamp {
		t.Fatalf("backdated reason = %q", reason)
	}

	// A closed cycle is terminal.
	closed := root
	closed.Action = protocol.CycleActionClose
	closed.PreviousEventID = rootEvent.ID.Hex()
	frontier := []string{strings.Repeat("1", 64)}
	closed.CloseSnapshot = &protocol.CycleCloseSnapshotV1{
		ClosedAt: 1767225600, EvidenceGeneration: "gen-1",
		InitialScope: emptyCycleAggregate(), FinalScope: emptyCycleAggregate(), CompletedScope: emptyCycleAggregate(),
		EvidenceFrontier: frontier, EvidenceFrontierDigest: protocol.FrontierDigest(frontier),
		FactsDigest: strings.Repeat("4", 64),
	}
	closedEvent := f.signed(t, closed, f.leadKey, f.at.Add(time.Minute))
	f.state.revision, f.state.found = f.projected(closedEvent, closed), true
	if _, err := f.preparer.PrepareCycleUpdate(ctx, f.request(updateEvent, closedEvent.ID.Hex())); err == nil {
		t.Fatal("a closed cycle accepted an update")
	} else if reason := conflictReason(t, err); reason != CycleConflictClosed {
		t.Fatalf("closed reason = %q", reason)
	}

	// Another author's root holds the identity this create claims.
	foreign, err := protocol.CycleCoordinate(f.other, f.repository, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	conflicting := f.projected(rootEvent, root)
	conflicting.Key.Coordinate = foreign
	f.state.revision, f.state.found = conflicting, true
	if _, err := f.preparer.PrepareCycleCreate(ctx, f.request(rootEvent, "")); err == nil {
		t.Fatal("a create against a foreign root was accepted")
	} else if reason := conflictReason(t, err); reason != CycleConflictIdentityConflict {
		t.Fatalf("identity conflict reason = %q", reason)
	}
}

// A create fixes the stable coordinate, so it must claim its own signer's root:
// a create claiming another author's coordinate would attach a new lineage to an
// identity it does not own.
func TestCycleCreateMustClaimItsOwnRootCoordinate(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	payload := f.payload()
	// The payload names the lead's coordinate but is signed by another key.
	event := f.signed(t, payload, f.otherKey, f.at)
	if _, err := f.preparer.PrepareCycleCreate(ctx, f.request(event, "")); err == nil {
		t.Fatal("a create claiming another author's root coordinate was accepted")
	}
}

// The command and the signed action must agree: the action selects the method a
// grant is checked against, so an update published under create authority would
// be authorized against the wrong capability. Actions whose commands do not
// exist yet are refused outright rather than falling through.
func TestCycleCommandAndSignedActionMustAgree(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.leadKey, f.at)
	f.state.revision, f.state.found = f.projected(rootEvent, root), true

	update := root
	update.Action = protocol.CycleActionUpdate
	update.PreviousEventID = rootEvent.ID.Hex()
	updateEvent := f.signed(t, update, f.leadKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareCycleCreate(ctx, f.request(updateEvent, "")); err == nil {
		t.Fatal("cycle/create accepted an update revision")
	}

	f.state.found = false
	if _, err := f.preparer.PrepareCycleUpdate(ctx, f.request(rootEvent, "")); err == nil {
		t.Fatal("cycle/update accepted a create revision")
	}

	// A rollover successor has no command yet, so it must not be publishable
	// through create.
	successorCoordinate, err := protocol.CycleCoordinate(f.lead, f.repository, "c-2026-02")
	if err != nil {
		t.Fatal(err)
	}
	rollover := root
	rollover.ID = "c-2026-02"
	rollover.CycleCoordinate = successorCoordinate
	rollover.Action = protocol.CycleActionRolloverSuccessor
	rollover.Sequence = 2
	rollover.PredecessorCycle = f.coordinate
	rollover.PredecessorEventID = rootEvent.ID.Hex()
	rollover.StartDate, rollover.EndDate = "2026-01-21", "2026-02-04"
	rollover.RolloverIntent = &protocol.CycleRolloverIntentV1{
		PredecessorCycle: f.coordinate, PredecessorEventID: rootEvent.ID.Hex(),
		Policy: protocol.CycleRolloverUnfinished, ManifestDigest: strings.Repeat("5", 64),
	}
	rolloverEvent := f.signed(t, rollover, f.leadKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareCycleCreate(ctx, f.request(rolloverEvent, "")); err == nil {
		t.Fatal("cycle/create accepted a rollover-successor revision")
	}
}

// The signer of the command must be the signer of the entity, and the repository
// under authorization must be the one the entity names.
func TestCyclePublicationRefusesMismatchedSignerAndRepository(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	event := f.signed(t, f.payload(), f.leadKey, f.at)

	mismatched := f.request(event, "")
	mismatched.CommandSigner = f.other
	if _, err := f.preparer.PrepareCycleCreate(ctx, mismatched); err == nil {
		t.Fatal("a command signed by another key published this cycle")
	}

	foreign := f.request(event, "")
	foreign.Repository = "30617:" + f.lead + ":other"
	if _, err := f.preparer.PrepareCycleCreate(ctx, foreign); err == nil {
		t.Fatal("a cycle was published into a repository it does not name")
	}

	anonymous := f.request(event, "")
	anonymous.CommandID = ""
	if _, err := f.preparer.PrepareCycleCreate(ctx, anonymous); err == nil {
		t.Fatal("a command with no ID prepared a bundle")
	}

	unsigned, err := nostrig.BuildCycleEntityEvent(f.payload(), f.at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.preparer.PrepareCycleCreate(ctx, CycleEntityPublishRequest{
		Repository: f.repository, SignedEntity: *unsigned, CommandID: "command-1", CommandSigner: f.lead,
	}); err == nil {
		t.Fatal("an unsigned cycle entity was prepared")
	}
}

// The registry surface is the reviewed one: only methods with handlers are
// registered, each declares its resource and parameters, and none is
// offline-queueable.
func TestCycleMethodRegistrySurface(t *testing.T) {
	expected := map[string]struct {
		handler methodHandler
		mutates bool
	}{
		"cycle/create": {handleCyclePublish, true},
		"cycle/update": {handleCyclePublish, true},
		"cycle/list":   {handleCycleQuery, false},
	}
	seen := map[string]bool{}
	for _, descriptor := range MethodDescriptors() {
		if !strings.HasPrefix(descriptor.Name, "cycle/") {
			continue
		}
		want, ok := expected[descriptor.Name]
		if !ok {
			t.Fatalf("method %q is registered but has no handler in this item", descriptor.Name)
		}
		seen[descriptor.Name] = true
		if descriptor.Handler != want.handler {
			t.Errorf("method %q handler = %d", descriptor.Name, descriptor.Handler)
		}
		if descriptor.Resource != ResourceCycle {
			t.Errorf("method %q resource = %q", descriptor.Name, descriptor.Resource)
		}
		if descriptor.OfflineQueue != OfflineQueueNever {
			t.Errorf("method %q is offline-queueable; its CAS basis only exists at submission time", descriptor.Name)
		}
		if want.mutates {
			if descriptor.Mutation != MutationCycle {
				t.Errorf("method %q mutation = %q", descriptor.Name, descriptor.Mutation)
			}
			if !parameterRequired(descriptor, "cycle_event") || !parameterRequired(descriptor, "repo_addr") {
				t.Errorf("method %q does not require the signed entity and its repository", descriptor.Name)
			}
		}
	}
	for name := range expected {
		if !seen[name] {
			t.Errorf("method %q is not registered", name)
		}
	}
	if _, ok := MethodNameForCLIOperation("cycle-create"); !ok {
		t.Error("cycle-create has no registry method, so the CLI cannot reach it")
	}
}

func parameterRequired(descriptor MethodDescriptor, name string) bool {
	for _, parameter := range descriptor.Parameters.Required {
		if parameter == name {
			return true
		}
	}
	return false
}

// A cycle read refuses rather than reporting an empty schedule when no
// projection is attached, and refuses qualified evidence unless the caller
// accepted it.
func TestCycleListRefusesUnavailableAndQualifiedEvidence(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, ok := descriptorForMethod("cycle/list")
	if !ok {
		t.Fatal("cycle/list is not registered")
	}
	handler := &Handler{Audit: discardAudit{}}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{"repo_addr": f.repository}, f.at); err == nil {
		t.Fatal("a read with no projection reported a schedule")
	}

	root := f.payload()
	rootEvent := f.signed(t, root, f.leadKey, f.at)
	revision := f.projected(rootEvent, root)
	revision.Completeness = indexstore.CompletenessBoundedIncomplete
	revision.Reason = "cycle_sequence_gap"
	f.state.list = []cycle.Revision{revision}
	handler.Cycles = f.state

	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{"repo_addr": f.repository}, f.at); err == nil {
		t.Fatal("qualified evidence was reported as settled")
	}
	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "allow_incomplete": "true",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listed, ok := result.(CycleListResult)
	if !ok || listed.Schema != CycleListSchema || len(listed.Cycles) != 1 {
		t.Fatalf("result = %#v", result)
	}
	view := listed.Cycles[0]
	if view.Coordinate != f.coordinate || view.Phase != protocol.CyclePhaseUpcoming || view.DurationDay != 14 {
		t.Fatalf("view = %#v", view)
	}

	// A team scope is validated against the repository rather than passed
	// through: a team anchored elsewhere would otherwise silently list this
	// repository's cycles.
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "team": "30617:" + f.lead + ":other",
	}, f.at); err == nil {
		t.Fatal("a malformed team scope was accepted")
	}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "phase": "retired",
	}, f.at); err == nil {
		t.Fatal("an unknown phase was accepted")
	}
}

func descriptorForMethod(name string) (MethodDescriptor, bool) {
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Name == name {
			return descriptor, true
		}
	}
	return MethodDescriptor{}, false
}

func emptyCycleAggregate() protocol.CycleScopeAggregateV1 {
	categories := make([]protocol.CycleCategoryCountV1, 0, len(protocol.CycleStatusCategories()))
	for _, category := range protocol.CycleStatusCategories() {
		categories = append(categories, protocol.CycleCategoryCountV1{Category: category})
	}
	return protocol.CycleScopeAggregateV1{Categories: categories}
}
