package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubIntakeState struct {
	record    indexstore.IntakeTriageRecord
	found     bool
	revision  indexstore.IntakeRequestRecord
	byEvent   map[string]indexstore.IntakeRequestRecord
	hasRev    bool
	list      []indexstore.IntakeTriageRecord
	lastQuery indexstore.IntakeRequestQuery
	err       error
}

func (s *stubIntakeState) LoadIntakeTriage(context.Context, string, string) (indexstore.IntakeTriageRecord, bool, error) {
	return s.record, s.found, s.err
}

func (s *stubIntakeState) LoadIntakeRequestRevision(_ context.Context, _, eventID string) (indexstore.IntakeRequestRecord, bool, error) {
	if record, ok := s.byEvent[eventID]; ok {
		return record, true, s.err
	}
	return s.revision, s.hasRev, s.err
}

func (s *stubIntakeState) ListIntakeTriage(_ context.Context, query indexstore.IntakeRequestQuery) ([]indexstore.IntakeTriageRecord, error) {
	s.lastQuery = query
	return s.list, s.err
}

type triageFixture struct {
	triagerKey       gonostr.SecretKey
	triager          string
	submitter        string
	repository       string
	policy           string
	policyEvent      string
	coordinate       string
	other            string
	intakeEvent      string
	survivorEvent    string
	subjectRevision  indexstore.IntakeRequestRecord
	survivorRevision indexstore.IntakeRequestRecord
	at               time.Time
	state            *stubIntakeState
	preparer         *TriageMutationPreparer
}

func newTriageFixture(t *testing.T) *triageFixture {
	t.Helper()
	var triager, submitter gonostr.SecretKey
	triager[31], submitter[31] = 61, 62
	f := &triageFixture{
		triagerKey: triager, triager: triager.Public().Hex(), submitter: submitter.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), intakeEvent: strings.Repeat("e", 64),
		survivorEvent: strings.Repeat("d", 64),
		at:            time.Unix(1_700_000_000, 0).UTC(), state: &stubIntakeState{},
	}
	f.repository = "30617:" + f.triager + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.triager + ":" + policyD
	// The identity is content-bound, so the fixture derives both coordinates
	// the way every client must rather than inventing them.
	f.subjectRevision = f.requestRevision(t, "Docs build fails on a clean checkout", f.intakeEvent, f.at.Unix()-60)
	f.coordinate = f.subjectRevision.Coordinate
	f.survivorRevision = f.requestRevision(t, "Docs build fails on macOS", f.survivorEvent, f.at.Unix()-60)
	f.other = f.survivorRevision.Coordinate
	f.preparer = &TriageMutationPreparer{Intakes: f.state}
	f.resetWith(t)
	return f
}

// requestRevision is a real retained revision, because the preparer resolves
// the decision's pins against one rather than trusting them. The coordinate
// comes out of the content, exactly as it does on the wire.
func (f *triageFixture) requestRevision(t *testing.T, title, eventID string, at int64) indexstore.IntakeRequestRecord {
	t.Helper()
	payload := protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: f.submitter},
		Title:     title,
	}
	record, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
		Request: payload, EventID: eventID, Author: f.submitter, CreatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// reset puts the stub into the ordinary state: one observed request with an
// empty, settled triage stream.
func (f *triageFixture) reset() {
	f.state.record = indexstore.IntakeTriageRecord{
		Coordinate: f.coordinate, HasRequest: true, CurrentEventID: f.intakeEvent,
		State: protocol.IntakeStateNew, Disposition: protocol.IntakeDispositionAdmitted,
		Completeness: indexstore.CompletenessComplete, AppliedPolicyEventID: f.policyEvent,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: true,
			ConfigurationResolved: true, DecisionsSettled: true,
		},
	}
	f.state.found = true
	f.state.hasRev = true
}

// resetWith completes the stub once the fixture can build a real revision.
func (f *triageFixture) resetWith(t *testing.T) {
	t.Helper()
	f.reset()
	f.state.revision = f.subjectRevision
}

// decision signs one decision against the fixture's observed frontier.
func (f *triageFixture) decision(t *testing.T, op protocol.OperationName, mutate func(*protocol.IntakeDecisionV1), parents []string, at time.Time) *gonostr.Event {
	t.Helper()
	payload := protocol.IntakeDecisionV1{
		Intake: f.coordinate, IntakeEventID: f.intakeEvent,
		Reason: protocol.IntakeReasonOutOfScope,
	}
	switch op {
	case protocol.OpTriageAccept:
		payload.Reason, payload.LinkedTask = protocol.IntakeReasonActionable, "manifest-1"
	case protocol.OpTriageSnooze:
		payload.Reason, payload.SnoozeUntil = protocol.IntakeReasonDeferred, at.Unix()+3600
	case protocol.OpTriageRoute:
		payload.Reason = protocol.IntakeReasonOwnedElsewhere
		payload.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "platform"}
	case protocol.OpTriageMerge:
		payload.Reason = protocol.IntakeReasonDuplicate
		payload.MergeTarget = &protocol.IntakeMergeTargetV1{
			Type: protocol.IntakeMergeIntoIntake, Intake: f.other, IntakeEventID: f.survivorEvent,
		}
	}
	if mutate != nil {
		mutate(&payload)
	}
	event, err := nostrig.BuildIntakeDecisionEvent(op, payload, f.policy, f.policyEvent, "", parents, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.triagerKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *triageFixture) request(event *gonostr.Event) TriageDecisionPublishRequest {
	return TriageDecisionPublishRequest{
		Repository: f.repository, SignedOperation: *event,
		CommandID: strings.Repeat("a", 64), CommandSigner: f.triager, Now: f.at,
	}
}

// A decision is republished byte for byte. The service validates and plans; it
// never signs a judgement it did not make.
func TestPrepareTriageDecisionRepublishesCallerBytes(t *testing.T) {
	f := newTriageFixture(t)
	for _, op := range []protocol.OperationName{
		protocol.OpTriageDecline, protocol.OpTriageSnooze, protocol.OpTriageRoute, protocol.OpTriageMerge,
	} {
		f.resetWith(t)
		if op == protocol.OpTriageMerge {
			// A merge resolves its survivor as well as its subject, so the stub
			// answers with whichever the preparer is asking about.
			f.state.byEvent = map[string]indexstore.IntakeRequestRecord{
				f.intakeEvent: f.subjectRevision, f.survivorEvent: f.survivorRevision,
			}
		}
		event := f.decision(t, op, nil, nil, f.at)
		bundle, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if bundle.ResourceKind != ResourceKindTriage || bundle.ResourceID != f.coordinate {
			t.Fatalf("%s bundle = %+v", op, bundle)
		}
		if len(bundle.Operations) != 1 {
			t.Fatalf("%s prepared %d operations", op, len(bundle.Operations))
		}
		published := bundle.Operations[0].Event
		if published.ID != event.ID || published.Sig != event.Sig || published.Content != event.Content {
			t.Fatalf("%s: the service rewrote the caller's bytes", op)
		}
	}
}

// The decision extends the OBSERVED frontier. Extending the applied one would
// fork past a branch this workspace merely failed to resolve.
func TestPrepareTriageDecisionRequiresTheObservedFrontier(t *testing.T) {
	f := newTriageFixture(t)
	head := strings.Repeat("7", 64)
	// An applied head: extending it is ordinary. An unapplied one is refused
	// by TestPrepareTriageDecisionRefusesAnUnsettledFrontier.
	f.state.record.ObservedFrontier = []string{head}
	f.state.record.AppliedFrontier = []string{head}
	f.state.record.AppliedEventIDs = []string{head}

	// Signed against the empty frontier: refused, because the stream has moved.
	stale := f.decision(t, protocol.OpTriageDecline, nil, nil, f.at)
	_, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(stale))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictStaleFrontier {
		t.Fatalf("a decision that would land beside the head was accepted: %v", err)
	}

	// Signed against the observed head: accepted.
	current := f.decision(t, protocol.OpTriageDecline, nil, []string{head}, f.at)
	if _, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(current)); err != nil {
		t.Fatalf("a decision extending the observed head was refused: %v", err)
	}

	// The caller's own expectation is checked too, so a client that read one
	// frontier and signed against another is caught rather than silently
	// resolved.
	request := f.request(current)
	request.ExpectedFrontierDigest = protocol.FrontierDigest([]string{strings.Repeat("8", 64)})
	_, err = f.preparer.PrepareTriageDecision(context.Background(), request)
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictStaleFrontier {
		t.Fatalf("a disagreeing expectation was accepted: %v", err)
	}
}

// An unsettled stream cannot be extended: some observed head could not be
// resolved, and its evidence may change what the stream says.
func TestPrepareTriageDecisionRefusesAnUnsettledFrontier(t *testing.T) {
	f := newTriageFixture(t)
	// A head this workspace observed but could not apply. Extending it would
	// decide against a state nobody can read, and every later decision would
	// inherit the problem.
	pending := strings.Repeat("9", 64)
	f.state.record.ObservedFrontier = []string{pending}
	f.state.record.PendingEventIDs = []string{pending}
	f.state.record.AppliedEventIDs = nil
	event := f.decision(t, protocol.OpTriageDecline, nil, []string{pending}, f.at)
	_, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictUnsettledFrontier {
		t.Fatalf("a decision was taken against a stream nobody could read: %v", err)
	}
}

// A decision whose pinned revision this workspace does not hold would be
// admitted here and then sit pending forever, reporting success for something
// that never takes effect.
func TestPrepareTriageDecisionRequiresAResolvablePin(t *testing.T) {
	f := newTriageFixture(t)
	f.state.hasRev = false
	event := f.decision(t, protocol.OpTriageDecline, nil, nil, f.at)
	_, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictStaleRevision {
		t.Fatalf("an unresolvable pin was accepted: %v", err)
	}

	// A revision that resolves at another coordinate is the same refusal.
	f.state.hasRev = true
	f.state.revision = f.survivorRevision
	_, err = f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictStaleRevision {
		t.Fatalf("a pin belonging to another intake was accepted: %v", err)
	}
}

// Deciding a request whose words this workspace has never seen would be
// triaging a title nobody read.
func TestPrepareTriageDecisionRequiresAnObservedRequest(t *testing.T) {
	f := newTriageFixture(t)
	f.state.found = false
	event := f.decision(t, protocol.OpTriageDecline, nil, nil, f.at)
	_, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictIntakeAbsent {
		t.Fatalf("a decision about an unknown intake was accepted: %v", err)
	}

	f.resetWith(t)
	f.state.record.HasRequest = false
	_, err = f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictIntakeAbsent {
		t.Fatalf("a decision about a request with no observed revision was accepted: %v", err)
	}
}

// A decision stamped far from now was replayed or backdated. The comparison is
// only meaningful at preparation; the index must keep accepting historical
// events forever.
func TestPrepareTriageDecisionBoundsClockSkew(t *testing.T) {
	f := newTriageFixture(t)
	event := f.decision(t, protocol.OpTriageDecline, nil, nil, f.at.Add(-time.Hour))
	_, err := f.preparer.PrepareTriageDecision(context.Background(), f.request(event))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictClockSkew {
		t.Fatalf("a backdated decision was accepted: %v", err)
	}
}

// The signer of the command must be the signer of the decision.
func TestPrepareTriageDecisionRequiresTheDecisionSigner(t *testing.T) {
	f := newTriageFixture(t)
	event := f.decision(t, protocol.OpTriageDecline, nil, nil, f.at)
	request := f.request(event)
	request.CommandSigner = f.submitter
	if _, err := f.preparer.PrepareTriageDecision(context.Background(), request); err == nil {
		t.Fatal("a decision relayed by somebody other than its signer was accepted")
	}
}

// A method and the operation it carries must agree, or the five method scopes
// would be interchangeable at the wire and a grant naming only triage/snooze
// would authorize a decline.
func TestTriageMethodOperationPairingIsClosed(t *testing.T) {
	for _, method := range []string{"triage/accept", "triage/decline", "triage/merge", "triage/snooze", "triage/route"} {
		op, ok := triageOperationForMethod(method)
		if !ok {
			t.Fatalf("method %q maps to no operation", method)
		}
		if string(op) != method {
			t.Fatalf("method %q maps to %q", method, op)
		}
		descriptor, registered := methodDescriptor(method)
		if !registered {
			t.Fatalf("method %q is not registered", method)
		}
		if descriptor.Resource != ResourceTriage {
			t.Fatalf("method %q declares resource %q", method, descriptor.Resource)
		}
	}
	if _, ok := triageOperationForMethod("triage/admission-set"); ok {
		t.Fatal("triage/admission-set has no command behind it and must not be registered")
	}
	if _, registered := methodDescriptor("triage/admission-set"); registered {
		t.Fatal("a method with no handler was registered")
	}
}
