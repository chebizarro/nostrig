package intake

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func key(n byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = n
	}
	return hex.EncodeToString(raw)
}

type scenario struct {
	owner      string
	submitter  string
	writer     string
	repository string
	policy     string
	policyEvt  string
	coordinate string
	other      string
	request    protocol.IntakeRequestV1
	revision   RequestRevision
}

func newScenario(t *testing.T) scenario {
	t.Helper()
	s := scenario{
		owner:     "be55e82474fd49b25a0722bc8325bf89eaa91a297b7d41ac350d338101cb48f5",
		submitter: "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420",
		writer:    "7d9fa451d60bea2158cd409d1c1cfcad20e6da815d8b8e076a09752a1ca3ffbb",
		policyEvt: key(0xc0),
	}
	s.repository = "30617:" + s.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.owner + ":" + policyD
	s.request = protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvt,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: s.submitter},
		Title:     "Docs build fails on a clean checkout",
	}
	canonical, err := protocol.CanonicalIntakeRequestV1(s.request)
	if err != nil {
		t.Fatal(err)
	}
	s.request = canonical
	if s.coordinate, err = protocol.IntakeRequestCoordinate(s.submitter, s.repository, canonical.IntakeID); err != nil {
		t.Fatal(err)
	}
	otherRequest := s.request
	otherRequest.IntakeID = ""
	otherRequest.Title = "Something else entirely"
	otherCanonical, err := protocol.CanonicalIntakeRequestV1(otherRequest)
	if err != nil {
		t.Fatal(err)
	}
	if s.other, err = protocol.IntakeRequestCoordinate(s.submitter, s.repository, otherCanonical.IntakeID); err != nil {
		t.Fatal(err)
	}
	s.revision = RequestRevision{
		EventID: key(0x11), Author: s.submitter, CreatedAt: 1_700_000_000,
		Coordinate: s.coordinate, Request: s.request,
		Evidence: protocol.IntakeEventEvidenceV1{Author: s.submitter, EventID: key(0x11)},
	}
	return s
}

func (s scenario) applied(settings *protocol.RepositoryIntakeSettingsV1) protocol.AppliedRepositoryPolicyV1 {
	return protocol.AppliedRepositoryPolicyV1{
		Repository: s.repository, Policy: s.policy, PolicyEventID: s.policyEvt,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{s.writer},
			CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationCoordinated, Authorities: []string{s.writer},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: settings,
		},
	}
}

func (s scenario) decision(eventID string, at int64, op protocol.OperationName, reason protocol.IntakeDecisionReasonV1, parents ...string) Decision {
	payload := protocol.IntakeDecisionV1{
		Schema: protocol.SchemaIntakeDecisionV1, Intake: s.coordinate,
		IntakeEventID: s.revision.EventID, Reason: reason,
		PreviousFrontierDigest: protocol.FrontierDigest(parents),
	}
	switch op {
	case protocol.OpTriageAccept:
		payload.LinkedTask = "manifest-1"
	case protocol.OpTriageSnooze:
		payload.SnoozeUntil = at + 3600
	case protocol.OpTriageRoute:
		payload.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "platform"}
	case protocol.OpTriageWithdraw:
		payload.Schema = protocol.SchemaIntakeDecisionV2
		reason = protocol.IntakeReasonRequesterWithdrawal
		payload.Reason = reason
	}
	author := s.writer
	if op == protocol.OpTriageWithdraw {
		author = s.submitter
	}
	return Decision{
		EventID: eventID, Author: author, CreatedAt: at, Op: op,
		Parents: append([]string(nil), parents...), Payload: payload,
	}
}

func (s scenario) input(decisions []Decision, settings *protocol.RepositoryIntakeSettingsV1) Input {
	return Input{
		Coordinate: s.coordinate, Revisions: []RequestRevision{s.revision}, Decisions: decisions,
		Policy: s.applied(settings), PolicyResolved: true,
		KnownRevisions: map[string]KnownRevision{
			s.revision.EventID: {Coordinate: s.coordinate, CreatedAt: s.revision.CreatedAt, Request: s.request},
		},
		KnownDecisionIntake: map[string]string{},
		EvaluationInstant:   1_700_100_000,
	}
}

// fingerprint is the order-independent identity of one fold: everything a
// reader would act on, and nothing operational.
func fingerprint(t *testing.T, fold Fold) string {
	t.Helper()
	encoded, err := json.Marshal(struct {
		Fold         Fold                           `json:"fold"`
		Dispositions map[string]DecisionDisposition `json:"dispositions"`
		Reasons      map[string]ReasonCode          `json:"reasons"`
	}{Fold: fold, Dispositions: fold.Dispositions, Reasons: fold.Reasons})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func permute[T any](items []T) [][]T {
	if len(items) <= 1 {
		return [][]T{append([]T(nil), items...)}
	}
	var out [][]T
	for index := range items {
		rest := make([]T, 0, len(items)-1)
		rest = append(rest, items[:index]...)
		rest = append(rest, items[index+1:]...)
		for _, tail := range permute(rest) {
			out = append(out, append([]T{items[index]}, tail...))
		}
	}
	return out
}

// The acceptance criterion: the same signed decisions, folded in any order,
// produce the same triage state, the same dispositions, and the same SLA.
func TestTriageFoldIsPermutationIndependent(t *testing.T) {
	s := newScenario(t)
	decisions := []Decision{
		s.decision(key(0x21), 1_700_000_100, protocol.OpTriageSnooze, protocol.IntakeReasonDeferred),
		s.decision(key(0x22), 1_700_000_200, protocol.OpTriageAccept, protocol.IntakeReasonActionable, key(0x21)),
		s.decision(key(0x23), 1_700_000_300, protocol.OpTriageAdmissionSet, protocol.IntakeReasonSpam, key(0x22)),
		// A decision whose parent nobody has seen stays pending in every order.
		s.decision(key(0x24), 1_700_000_400, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, key(0x99)),
	}
	decisions[2].Payload.Disposition = protocol.IntakeDispositionQuarantined

	want := fingerprint(t, FoldIntake(s.input(decisions, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})))
	for index, permutation := range permute(decisions) {
		got := fingerprint(t, FoldIntake(s.input(permutation, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})))
		if got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}

	// And revision order does not matter either.
	second := s.revision
	second.EventID, second.CreatedAt = key(0x12), 1_700_000_050
	second.Evidence.EventID = second.EventID
	forward := s.input(decisions, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	forward.Revisions = []RequestRevision{s.revision, second}
	forward.KnownRevisions[second.EventID] = KnownRevision{Coordinate: s.coordinate, CreatedAt: second.CreatedAt, Request: s.request}
	backward := forward
	backward.Revisions = []RequestRevision{second, s.revision}
	if fingerprint(t, FoldIntake(forward)) != fingerprint(t, FoldIntake(backward)) {
		t.Fatal("revision order changed the fold")
	}
}

// State and disposition are independent dimensions. Folding them together --
// "latest decision wins everything" -- would let a moderation override erase a
// triager's decline, or a stale accept undo a quarantine.
func TestStateAndDispositionFoldIndependently(t *testing.T) {
	s := newScenario(t)
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}

	// accept, then a causally later quarantine.
	accept := s.decision(key(0x31), 1_700_000_100, protocol.OpTriageAccept, protocol.IntakeReasonActionable)
	quarantine := s.decision(key(0x32), 1_700_000_200, protocol.OpTriageAdmissionSet, protocol.IntakeReasonAbuse, accept.EventID)
	quarantine.Payload.Disposition = protocol.IntakeDispositionQuarantined
	fold := FoldIntake(s.input([]Decision{accept, quarantine}, settings))
	if fold.State != protocol.IntakeStateAccepted {
		t.Fatalf("state = %q; moderating a queue erased the acceptance", fold.State)
	}
	if fold.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("disposition = %q; the later quarantine did not take", fold.Disposition)
	}
	if fold.LinkedTask != "manifest-1" {
		t.Fatalf("linked task = %q", fold.LinkedTask)
	}

	// quarantine, then a causally later accept: accepting is itself a statement
	// that the request was admissible.
	quarantineFirst := s.decision(key(0x41), 1_700_000_100, protocol.OpTriageAdmissionSet, protocol.IntakeReasonSpam)
	quarantineFirst.Payload.Disposition = protocol.IntakeDispositionQuarantined
	acceptSecond := s.decision(key(0x42), 1_700_000_200, protocol.OpTriageAccept, protocol.IntakeReasonActionable, quarantineFirst.EventID)
	fold = FoldIntake(s.input([]Decision{quarantineFirst, acceptSecond}, settings))
	if fold.State != protocol.IntakeStateAccepted || fold.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("state=%q disposition=%q", fold.State, fold.Disposition)
	}

	// A superseded state decision leaves no stale field behind: a snooze that
	// was later declined must not still carry a wake-up time.
	snooze := s.decision(key(0x51), 1_700_000_100, protocol.OpTriageSnooze, protocol.IntakeReasonDeferred)
	decline := s.decision(key(0x52), 1_700_000_200, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, snooze.EventID)
	fold = FoldIntake(s.input([]Decision{snooze, decline}, settings))
	if fold.State != protocol.IntakeStateDeclined {
		t.Fatalf("state = %q", fold.State)
	}
	if fold.SnoozeUntil != 0 || fold.RouteTarget != nil || fold.LinkedTask != "" {
		t.Fatalf("a superseded snooze left state behind: %+v", fold)
	}

	// Withdrawal changes only lifecycle state. It cannot release a quarantined
	// request, and as a causal successor it clears the accepted task pointer
	// without attempting to delete or undo the task that was already created.
	withdraw := s.decision(key(0x53), 1_700_000_300, protocol.OpTriageWithdraw, protocol.IntakeReasonRequesterWithdrawal, quarantine.EventID)
	fold = FoldIntake(s.input([]Decision{accept, quarantine, withdraw}, settings))
	if fold.State != protocol.IntakeStateWithdrawn || fold.StateEventID != withdraw.EventID {
		t.Fatalf("withdrawal state = %q event=%q", fold.State, fold.StateEventID)
	}
	if fold.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("withdrawal changed quarantine to %q", fold.Disposition)
	}
	if fold.LinkedTask != "" || fold.MergeTarget != nil || fold.SnoozeUntil != 0 || fold.RouteTarget != nil {
		t.Fatalf("withdrawal retained another state's fields: %+v", fold)
	}
}

// Missing evidence and refused evidence are different, because only one is
// repaired by more discovery.
func TestPendingAndRejectedAreDistinct(t *testing.T) {
	s := newScenario(t)
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}

	// A pin nobody has seen: pending, and it releases when the revision lands.
	unseen := s.decision(key(0x61), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope)
	unseen.Payload.IntakeEventID = key(0x77)
	input := s.input([]Decision{unseen}, settings)
	fold := FoldIntake(input)
	if fold.DecisionOutcome(unseen.EventID) != DecisionPending || fold.Reason(unseen.EventID) != ReasonIntakeRevisionUnknown {
		t.Fatalf("an unseen pin was not pending: %v/%v", fold.DecisionOutcome(unseen.EventID), fold.Reason(unseen.EventID))
	}
	if fold.Completeness.DecisionsSettled || fold.State != protocol.IntakeStateNew {
		t.Fatalf("a pending decision took effect: %+v", fold)
	}
	released := input
	extra := s.revision
	extra.EventID, extra.CreatedAt = key(0x77), 1_699_999_000
	extra.Evidence.EventID = extra.EventID
	released.Revisions = append([]RequestRevision{}, s.revision, extra)
	released.KnownRevisions = map[string]KnownRevision{
		s.revision.EventID: {Coordinate: s.coordinate, CreatedAt: s.revision.CreatedAt, Request: s.request},
		extra.EventID:      {Coordinate: s.coordinate, CreatedAt: extra.CreatedAt, Request: s.request},
	}
	if released := FoldIntake(released); released.DecisionOutcome(unseen.EventID) != DecisionApplied {
		t.Fatalf("the pinned revision arrived and the decision stayed %v", released.DecisionOutcome(unseen.EventID))
	}

	// A pin that is known and belongs to somebody else: rejected forever. Left
	// pending it would keep the projection permanently unsettled.
	foreign := s.decision(key(0x62), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope)
	foreign.Payload.IntakeEventID = key(0x88)
	mismatch := s.input([]Decision{foreign}, settings)
	mismatch.KnownRevisions[key(0x88)] = KnownRevision{Coordinate: s.other, CreatedAt: 1_699_999_000, Request: s.request}
	fold = FoldIntake(mismatch)
	if fold.DecisionOutcome(foreign.EventID) != DecisionRejected || fold.Reason(foreign.EventID) != ReasonIntakePinMismatch {
		t.Fatalf("a known foreign pin was not rejected: %v", fold.Reason(foreign.EventID))
	}
	if !fold.Completeness.DecisionsSettled {
		t.Fatal("a permanently refused decision left the fold unsettled")
	}

	// A parent that is a known decision about another intake: rejected, not a
	// wait that never ends.
	foreignParent := s.decision(key(0x63), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, key(0xaa))
	withForeign := s.input([]Decision{foreignParent}, settings)
	withForeign.KnownDecisionIntake[key(0xaa)] = s.other
	fold = FoldIntake(withForeign)
	if fold.DecisionOutcome(foreignParent.EventID) != DecisionRejected || fold.Reason(foreignParent.EventID) != ReasonIntakeForeignParent {
		t.Fatalf("a foreign parent was not rejected: %v", fold.Reason(foreignParent.EventID))
	}

	// A decision descending from a rejected one cannot inherit authority its
	// ancestor never had.
	heir := s.decision(key(0x64), 1_700_000_200, protocol.OpTriageAccept, protocol.IntakeReasonActionable, foreignParent.EventID)
	withHeir := s.input([]Decision{foreignParent, heir}, settings)
	withHeir.KnownDecisionIntake[key(0xaa)] = s.other
	fold = FoldIntake(withHeir)
	if fold.DecisionOutcome(heir.EventID) != DecisionRejected || fold.Reason(heir.EventID) != ReasonIntakeInvalidAncestry {
		t.Fatalf("a descendant of a rejected decision applied: %v", fold.Reason(heir.EventID))
	}

	// A decision signed before the revision it claims to have decided is
	// incoherent, not late.
	backdated := s.decision(key(0x65), s.revision.CreatedAt-1, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope)
	fold = FoldIntake(s.input([]Decision{backdated}, settings))
	if fold.DecisionOutcome(backdated.EventID) != DecisionRejected || fold.Reason(backdated.EventID) != ReasonIntakeDecisionIncoherent {
		t.Fatalf("a backdated decision applied: %v", fold.Reason(backdated.EventID))
	}
}

// Admission is derived from the policy in force, and it is recomputed rather
// than frozen. "I could not tell" is never reported as "this is spam".
func TestBaselineAdmissionIsDerivedAndRecomputed(t *testing.T) {
	s := newScenario(t)

	open := FoldIntake(s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}))
	if open.Disposition != protocol.IntakeDispositionAdmitted || !open.Completeness.AdmissionResolved {
		t.Fatalf("an open repository produced %+v", open)
	}
	closed := FoldIntake(s.input(nil, nil))
	if closed.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("a closed repository produced %q", closed.Disposition)
	}
	if len(closed.Baseline.Reasons) != 1 || closed.Baseline.Reasons[0] != protocol.IntakeReasonDisabled {
		t.Fatalf("reasons = %v", closed.Baseline.Reasons)
	}
	// Reopening re-admits the very same signed request: the disposition is a
	// conclusion about current policy, not a mark burned into the event.
	reopened := FoldIntake(s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}))
	if reopened.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatal("reopening intake did not re-admit an existing request")
	}

	unresolved := s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	unresolved.PolicyResolved = false
	fold := FoldIntake(unresolved)
	if fold.Completeness.AdmissionResolved || fold.Completeness.Complete() {
		t.Fatal("an unresolved policy produced a settled admission")
	}
	if fold.Disposition != "" {
		t.Fatalf("an unresolved policy produced disposition %q instead of none", fold.Disposition)
	}
}

// Republications share a coordinate but are not interchangeable: created_at
// drives the SLA clock and the nonce carries the work.
func TestCurrentRevisionIsTheReplaceableWinner(t *testing.T) {
	s := newScenario(t)
	later := s.revision
	later.EventID, later.CreatedAt = key(0x13), s.revision.CreatedAt+100
	later.Evidence.EventID = later.EventID

	input := s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	input.Revisions = []RequestRevision{s.revision, later}
	fold := FoldIntake(input)
	if fold.CurrentEventID != later.EventID || fold.SubmittedAt != later.CreatedAt {
		t.Fatalf("current revision = %s at %d", fold.CurrentEventID, fold.SubmittedAt)
	}
	if len(fold.RetainedRevisions) != 2 {
		t.Fatalf("the losing revision was dropped: %v", fold.RetainedRevisions)
	}
	// The loser stays resolvable, because a decision may have pinned it.
	decision := s.decision(key(0x71), later.CreatedAt+10, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope)
	decision.Payload.IntakeEventID = s.revision.EventID
	input.Decisions = []Decision{decision}
	input.KnownRevisions[later.EventID] = KnownRevision{Coordinate: s.coordinate, CreatedAt: later.CreatedAt, Request: s.request}
	fold = FoldIntake(input)
	if fold.DecisionOutcome(decision.EventID) != DecisionApplied {
		t.Fatalf("a decision pinning a non-winning revision was %v; the words are identical at one coordinate", fold.DecisionOutcome(decision.EventID))
	}
	if fold.State != protocol.IntakeStateDeclined {
		t.Fatalf("state = %q", fold.State)
	}
}

// SLA deadlines are derived from the current revision's signed instant and the
// pinned window; a request naming no policy has no deadline at all.
func TestSLAIsDerivedAndNamesItsAnswer(t *testing.T) {
	s := newScenario(t)
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}

	silent := FoldIntake(s.input(nil, settings))
	if silent.SLA.Applies || silent.SLA.RespondBy != 0 {
		t.Fatalf("a request naming no sla acquired one: %+v", silent.SLA)
	}

	configuration := protocol.IntakeConfigurationV1{
		Schema: protocol.SchemaIntakeConfigurationV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvt,
		SLAPolicies:      []protocol.IntakeSLAPolicyV1{{ID: "standard", RespondWithinSeconds: 100, ResolveWithinSeconds: 1000}},
		DefaultSLAPolicy: "standard",
	}
	configurationEvent := key(0xc9)
	pinned := s.request
	pinned.IntakeID = ""
	pinned.SLAPolicy, pinned.ConfigurationEventID = "standard", configurationEvent
	canonical, err := protocol.CanonicalIntakeRequestV1(pinned)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(s.submitter, s.repository, canonical.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	revision := RequestRevision{
		EventID: key(0x14), Author: s.submitter, CreatedAt: 1_700_000_000,
		Coordinate: coordinate, Request: canonical,
		Evidence: protocol.IntakeEventEvidenceV1{Author: s.submitter, EventID: key(0x14)},
	}
	input := Input{
		Coordinate: coordinate, Revisions: []RequestRevision{revision},
		Policy: s.applied(settings), PolicyResolved: true,
		Configuration: configuration, ConfigurationEventID: configurationEvent, ConfigurationResolved: true,
		KnownRevisions:      map[string]KnownRevision{revision.EventID: {Coordinate: coordinate, CreatedAt: revision.CreatedAt, Request: canonical}},
		KnownDecisionIntake: map[string]string{},
		EvaluationInstant:   1_700_000_150,
	}
	fold := FoldIntake(input)
	if !fold.SLA.Applies || fold.SLA.RespondBy != 1_700_000_100 || fold.SLA.ResolveBy != 1_700_001_000 {
		t.Fatalf("sla = %+v", fold.SLA)
	}
	// Breach is derived by the reader, at the instant they read, so a stale
	// projection cannot report yesterday's answer and a rebuild cannot disagree
	// with a live fold purely because it ran later.
	if !fold.SLA.RespondBreachedAt(1_700_000_150) || fold.SLA.ResolveBreachedAt(1_700_000_150) {
		t.Fatalf("unanswered at 150: %+v", fold.SLA)
	}
	if fold.SLA.RespondBreachedAt(1_700_000_100) {
		t.Fatal("a deadline was reported breached at the instant it fell due")
	}

	// An answer inside the window clears the response breach and names the
	// event that gave it.
	answer := Decision{
		EventID: key(0x81), Author: s.writer, CreatedAt: 1_700_000_050,
		Op: protocol.OpTriageSnooze,
		Payload: protocol.IntakeDecisionV1{
			Schema: protocol.SchemaIntakeDecisionV1, Intake: coordinate, IntakeEventID: revision.EventID,
			Reason: protocol.IntakeReasonDeferred, SnoozeUntil: 1_700_003_650,
			PreviousFrontierDigest: protocol.FrontierDigest(nil),
		},
	}
	input.Decisions = []Decision{answer}
	fold = FoldIntake(input)
	if fold.SLA.RespondBreachedAt(1_700_000_150) || fold.SLA.RespondedEventID != answer.EventID {
		t.Fatalf("an in-window answer did not clear the breach: %+v", fold.SLA)
	}
	// Snoozing answers but does not resolve.
	if fold.SLA.ResolvedEventID != "" {
		t.Fatalf("a snooze resolved the request: %+v", fold.SLA)
	}

	// Withdrawal satisfies both promises at its signed instant. Arriving before
	// both deadlines clears both breaches; arriving late preserves both.
	withdrawal := Decision{
		EventID: key(0x84), Author: s.submitter, CreatedAt: 1_700_000_050,
		Op: protocol.OpTriageWithdraw,
		Payload: protocol.IntakeDecisionV1{
			Schema: protocol.SchemaIntakeDecisionV2, Intake: coordinate, IntakeEventID: revision.EventID,
			Reason: protocol.IntakeReasonRequesterWithdrawal, PreviousFrontierDigest: protocol.FrontierDigest(nil),
		},
	}
	input.Decisions = []Decision{withdrawal}
	fold = FoldIntake(input)
	if fold.SLA.RespondedEventID != withdrawal.EventID || fold.SLA.ResolvedEventID != withdrawal.EventID ||
		fold.SLA.RespondBreachedAt(1_700_002_000) || fold.SLA.ResolveBreachedAt(1_700_002_000) {
		t.Fatalf("in-window withdrawal did not settle both deadlines: %+v", fold.SLA)
	}
	late := withdrawal
	late.EventID, late.CreatedAt = key(0x85), 1_700_001_001
	input.Decisions = []Decision{late}
	fold = FoldIntake(input)
	if !fold.SLA.RespondBreachedAt(1_700_002_000) || !fold.SLA.ResolveBreachedAt(1_700_002_000) {
		t.Fatalf("late withdrawal erased a breach: %+v", fold.SLA)
	}

	// A pending decision leaves the SLA unsettled: reporting a breach over an
	// unsettled stream accuses a team of missing a deadline they may have met.
	input.Decisions = append(input.Decisions, Decision{
		EventID: key(0x82), Author: s.writer, CreatedAt: 1_700_000_060,
		Op: protocol.OpTriageDecline, Parents: []string{key(0xfe)},
		Payload: protocol.IntakeDecisionV1{
			Schema: protocol.SchemaIntakeDecisionV1, Intake: coordinate, IntakeEventID: revision.EventID,
			Reason: protocol.IntakeReasonOutOfScope, PreviousFrontierDigest: protocol.FrontierDigest([]string{key(0xfe)}),
		},
	})
	fold = FoldIntake(input)
	if fold.SLA.Settled {
		t.Fatal("a pending decision left the sla reported as settled")
	}
	// And an unsettled SLA never accuses anybody: the pending decision may be
	// the very answer that arrived in time.
	if fold.SLA.RespondBreachedAt(1_700_009_999) {
		t.Fatal("an unsettled sla reported a breach")
	}

	// A pending decision that could not answer either deadline does not unsettle
	// them. Moderating a queue is not answering the request, so leaving the SLA
	// unsettled for it would suppress a real breach for an unrelated reason.
	input.Decisions = []Decision{answer, {
		EventID: key(0x83), Author: s.writer, CreatedAt: 1_700_000_070,
		Op: protocol.OpTriageAdmissionSet, Parents: []string{key(0xfd)},
		Payload: protocol.IntakeDecisionV1{
			Schema: protocol.SchemaIntakeDecisionV1, Intake: coordinate, IntakeEventID: revision.EventID,
			Reason: protocol.IntakeReasonSpam, Disposition: protocol.IntakeDispositionQuarantined,
			PreviousFrontierDigest: protocol.FrontierDigest([]string{key(0xfd)}),
		},
	}}
	fold = FoldIntake(input)
	if !fold.SLA.Settled {
		t.Fatalf("a pending moderation unsettled the sla: %+v", fold.SLA)
	}

	// A pinned configuration nobody has observed makes the deadline unresolved
	// rather than guessed.
	input.Decisions = nil
	input.ConfigurationResolved = false
	fold = FoldIntake(input)
	if fold.SLA.Applies || fold.Completeness.ConfigurationResolved {
		t.Fatalf("an unobserved configuration produced a deadline: %+v", fold.SLA)
	}
}

// Both frontiers are exposed because they answer different questions.
func TestObservedAndAppliedFrontiersDiffer(t *testing.T) {
	s := newScenario(t)
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}
	applied := s.decision(key(0x91), 1_700_000_100, protocol.OpTriageSnooze, protocol.IntakeReasonDeferred)
	pending := s.decision(key(0x92), 1_700_000_200, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, key(0xee))

	fold := FoldIntake(s.input([]Decision{applied, pending}, settings))
	if !reflect.DeepEqual(fold.AppliedFrontier, []string{applied.EventID}) {
		t.Fatalf("applied frontier = %v", fold.AppliedFrontier)
	}
	// The pending branch is observed. A client parenting only onto the applied
	// frontier would silently fork past it.
	if len(fold.ObservedFrontier) != 2 {
		t.Fatalf("observed frontier = %v", fold.ObservedFrontier)
	}
	if !reflect.DeepEqual(fold.Pending, []string{pending.EventID}) {
		t.Fatalf("pending = %v", fold.Pending)
	}
}

// Decisions can arrive before the request they decide. That is a wait, not a
// refusal, and it is reported as its own completeness dimension.
func TestDecisionsWithoutARequestArePending(t *testing.T) {
	s := newScenario(t)
	input := s.input([]Decision{s.decision(key(0xa1), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope)}, nil)
	input.Revisions = nil
	input.KnownRevisions = map[string]KnownRevision{}
	fold := FoldIntake(input)
	if fold.HasRequest || fold.Completeness.RequestObserved {
		t.Fatal("a fold with no revisions claimed one")
	}
	if fold.DecisionOutcome(key(0xa1)) != DecisionPending {
		t.Fatalf("a decision without its request was %v", fold.DecisionOutcome(key(0xa1)))
	}
	if fold.Completeness.Complete() {
		t.Fatal("a fold missing its request reported itself complete")
	}
	if fold.State != protocol.IntakeStateNew {
		t.Fatalf("state = %q", fold.State)
	}
}

// Every dimension names itself, so a caller can route the one that concerns it
// instead of being handed one undifferentiated "incomplete".
func TestCompletenessNamesEachDimension(t *testing.T) {
	s := newScenario(t)
	pending := s.decision(key(0xb1), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, key(0xef))
	input := s.input([]Decision{pending}, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	input.PolicyResolved = false
	input.Revisions = nil
	input.KnownRevisions = map[string]KnownRevision{}
	fold := FoldIntake(input)
	reasons := fold.Completeness.Reasons()
	want := []ReasonCode{ReasonIntakeRequestAbsent, ReasonIntakeAdmissionUnresolved, ReasonIntakeDecisionsPending}
	if !reflect.DeepEqual(reasons, want) {
		t.Fatalf("reasons = %v, want %v", reasons, want)
	}
	if fold.Completeness.Reason() != ReasonIntakeRequestAbsent {
		t.Fatalf("single reason = %q", fold.Completeness.Reason())
	}

	settled := FoldIntake(s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}))
	if len(settled.Completeness.Reasons()) != 0 || settled.Completeness.Reason() != "" {
		t.Fatalf("a settled fold reported %v", settled.Completeness.Reasons())
	}

	// A pinned template is reported without making the fold incomplete: no
	// amount of discovery here settles what another workstream owns.
	templated := s.request
	templated.IntakeID = ""
	template, err := protocol.EntityCoordinate(protocol.EntityTemplate, s.owner, s.repository, "bug-report")
	if err != nil {
		t.Fatal(err)
	}
	templated.Form.TemplateRef, templated.Form.TemplateEventID = template, key(0xd1)
	canonical, err := protocol.CanonicalIntakeRequestV1(templated)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(s.submitter, s.repository, canonical.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	revision := s.revision
	revision.Coordinate, revision.Request = coordinate, canonical
	withTemplate := s.input(nil, &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	withTemplate.Coordinate, withTemplate.Revisions = coordinate, []RequestRevision{revision}
	fold = FoldIntake(withTemplate)
	if !fold.Completeness.TemplateDeferred || !fold.Completeness.Complete() {
		t.Fatalf("template deferral = %+v", fold.Completeness)
	}
	if fold.Completeness.Reason() != ReasonIntakeTemplateDeferred {
		t.Fatalf("reason = %q", fold.Completeness.Reason())
	}
}

// The fold carries the current revision's own description of itself, so a
// projection can identify a submission without refetching the request event.
//
// A coordinate with no observed request leaves both empty rather than
// inventing a default: "no request seen yet" and "a request that says
// self-service" are different answers, and intake's evidence discipline
// depends on a reader being able to tell them apart.
func TestFoldCarriesTheCurrentRevisionTitleAndSource(t *testing.T) {
	s := newScenario(t)
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}

	fold := FoldIntake(s.input(nil, settings))
	if fold.Title != s.request.Title {
		t.Fatalf("the fold dropped the request title: %q", fold.Title)
	}
	if fold.Source != s.request.Source {
		t.Fatalf("the fold dropped the request source: %q", fold.Source)
	}

	absent := s.input(nil, settings)
	absent.Revisions = nil
	if bare := FoldIntake(absent); bare.Title != "" || bare.Source != "" {
		t.Fatalf("a coordinate with no request described itself: %+v", bare)
	}
}

func TestFoldReasonsAreClosedCodes(t *testing.T) {
	codes := []ReasonCode{
		ReasonMissingParent, ReasonIntakeRevisionUnknown, ReasonIntakePinMismatch,
		ReasonIntakeDecisionIncoherent, ReasonIntakeSurvivorUnknown, ReasonIntakeForeignParent,
		ReasonIntakeInvalidAncestry, ReasonIntakeAdmissionUnresolved,
		ReasonIntakeConfigurationUnresolved, ReasonIntakeRequestAbsent,
		ReasonIntakeDecisionsPending, ReasonIntakeTemplateDeferred,
	}
	seen := map[ReasonCode]bool{}
	for _, code := range codes {
		if code == "" {
			t.Fatal("an intake reason code is empty")
		}
		if seen[code] {
			t.Fatalf("intake reason code %q is repeated", code)
		}
		seen[code] = true
		if fmt.Sprintf("%s", code) != string(code) {
			t.Fatal("reason codes must render as themselves")
		}
	}
}
