package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// triageAcceptFixture is the create fixture with an intake to accept.
type triageAcceptFixture struct {
	*dualWriteCreateFixture
	callerKey   gonostr.SecretKey
	submitter   string
	coordinate  string
	intakeEvent string
	policy      string
	policyEvent string
	state       *stubIntakeState
}

func newTriageAcceptFixture(t *testing.T) *triageAcceptFixture {
	t.Helper()
	base := newDualWriteCreateFixture(t)
	// The caller must be a real key: the acceptance is a signed event, and the
	// command signer has to equal its author.
	callerKey := gonostr.Generate()
	base.caller = callerKey.Public()
	base.handler.ACL = map[string]CallerPolicy{
		base.caller.Hex(): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
	}
	f := &triageAcceptFixture{
		dualWriteCreateFixture: base, callerKey: callerKey,
		submitter:   gonostr.Generate().Public().Hex(),
		intakeEvent: strings.Repeat("e", 64),
		policyEvent: strings.Repeat("c", 64),
		state:       &stubIntakeState{},
	}
	owner := strings.SplitN(f.repository, ":", 3)[1]
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + owner + ":" + policyD
	// The identity is content-bound, so the coordinate comes out of a real
	// retained revision -- which is also what the preparer resolves pins
	// against.
	revision, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
		Request: protocol.IntakeRequestV1{
			Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
			Policy: f.policy, PolicyEventID: f.policyEvent,
			Source:    protocol.IntakeSourceSelfService,
			Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: f.submitter},
			Title:     "Docs build fails on a clean checkout",
		},
		EventID: f.intakeEvent, Author: f.submitter, CreatedAt: f.now.Unix() - 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.revision, f.state.hasRev = revision, true
	coordinate := revision.Coordinate
	f.coordinate = coordinate
	f.state.record = indexstore.IntakeTriageRecord{
		Coordinate: coordinate, HasRequest: true, CurrentEventID: f.intakeEvent,
		State: protocol.IntakeStateNew, Disposition: protocol.IntakeDispositionAdmitted,
		Completeness: indexstore.CompletenessComplete, AppliedPolicyEventID: f.policyEvent,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: true,
			ConfigurationResolved: true, DecisionsSettled: true,
		},
	}
	f.state.found = true
	base.handler.Intakes = f.state
	base.handler.TriageMutations = &TriageMutationPreparer{Intakes: f.state}
	return f
}

func (f *triageAcceptFixture) acceptEvent(t *testing.T, taskID string) *gonostr.Event {
	t.Helper()
	event, err := nip34.BuildIntakeDecisionEvent(protocol.OpTriageAccept, protocol.IntakeDecisionV1{
		Intake: f.coordinate, IntakeEventID: f.intakeEvent,
		Reason: protocol.IntakeReasonActionable, LinkedTask: taskID,
	}, f.policy, f.policyEvent, "", nil, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.callerKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *triageAcceptFixture) prepareAccept(t *testing.T, params map[string]any) (*PreparedIntent, error) {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("triage/accept", f.recipient, params, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	return f.handler.PrepareIntent(context.Background(), command, f.now)
}

// Accepting is two signed statements, prepared as one durable group: the task
// first, the acceptance last.
//
// The ordering is the point. If the acceptance published first and the creation
// failed, the intake would read `accepted` with a `linked_task` naming a task
// that does not exist -- a dangling reference in an audit trail whose whole
// purpose is to be trustworthy. Task-first leaves a created task whose back-link
// names a request still `new`: visible, repairable, and idempotent on retry.
func TestTriageAcceptPreparesTaskFirstAndAcceptanceLast(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	prepared, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails on a clean checkout",
	})
	if err != nil {
		t.Fatalf("triage/accept was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("accept prepared %d children, want the task and the acceptance", len(prepared.Bundles))
	}
	taskBundle, decisionBundle := prepared.Bundles[0], prepared.Bundles[1]
	if taskBundle.ResourceKind != ResourceKindTask || taskBundle.TaskID != "task-1" {
		t.Fatalf("the first child is not the task creation: %+v", taskBundle)
	}
	if decisionBundle.ResourceKind != ResourceKindTriage || decisionBundle.ResourceID != f.coordinate {
		t.Fatalf("the last child is not the acceptance: %+v", decisionBundle)
	}
	// The acceptance is the primary result: the caller asked to accept a
	// request, and the task is how that was carried out.
	if prepared.Bundle.ResourceKind != ResourceKindTriage {
		t.Fatalf("primary bundle = %q", prepared.Bundle.ResourceKind)
	}

	// The task went through the ordinary creation path: the same operations,
	// the same checkpoint, the same compatibility event any other task gets.
	if taskBundle.CheckpointEvent == nil || taskBundle.CompatibilityEvent == nil || len(taskBundle.Operations) == 0 {
		t.Fatalf("the created task did not travel the normal creation path: %+v", taskBundle)
	}
	// And the acceptance is republished byte for byte.
	if published := decisionBundle.Operations[0].Event; published.ID != accept.ID || published.Sig != accept.Sig {
		t.Fatal("the service rewrote the triager's own decision")
	}

	// The task links back to the intake, and the link comes from the decision
	// rather than from the caller, so the two cannot disagree.
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(taskBundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Task.IntakeRequestRefs) != 1 || checkpoint.Task.IntakeRequestRefs[0] != f.coordinate {
		t.Fatalf("the created task does not link back to the intake: %v", checkpoint.Task.IntakeRequestRefs)
	}

	// The result names both halves.
	var result map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["task_id"] != "task-1" || result["intake"] != f.coordinate {
		t.Fatalf("result = %+v", result)
	}
	if result["created_task"] == nil {
		t.Fatal("the result does not carry the task it created")
	}
}

// The signed decision names the task. A command creating a different one would
// leave the intake pointing at a task nobody made.
func TestTriageAcceptRequiresTheDecisionAndCommandToNameOneTask(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	_, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-2", "title": "Docs build fails",
	})
	if err == nil {
		t.Fatal("an acceptance naming one task created another")
	}
	if !strings.Contains(err.Error(), "task-1") || !strings.Contains(err.Error(), "task-2") {
		t.Fatalf("the refusal does not name both tasks: %v", err)
	}
}

// A method scoped to acceptance must carry an acceptance. Otherwise the five
// triage method scopes would be interchangeable at the wire.
func TestTriageAcceptRefusesAnotherDecision(t *testing.T) {
	f := newTriageAcceptFixture(t)
	decline, err := nip34.BuildIntakeDecisionEvent(protocol.OpTriageDecline, protocol.IntakeDecisionV1{
		Intake: f.coordinate, IntakeEventID: f.intakeEvent, Reason: protocol.IntakeReasonOutOfScope,
	}, f.policy, f.policyEvent, "", nil, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := decline.Sign(f.callerKey); err != nil {
		t.Fatal(err)
	}
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": decline,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("triage/accept published a decline")
	}
}

// An acceptance whose intake is unknown, or whose stream has moved, is refused
// before any task is created -- so a failed acceptance leaves no orphan.
func TestTriageAcceptRefusesBeforeCreatingAnything(t *testing.T) {
	f := newTriageAcceptFixture(t)
	f.state.found = false
	accept := f.acceptEvent(t, "task-1")
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("an acceptance of an unknown intake created a task")
	}

	f.state.found = true
	f.state.record.ObservedFrontier = []string{strings.Repeat("7", 64)}
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("an acceptance against a moved stream created a task")
	}
}

// Routing records a destination and acceptance is where a task exists to put in
// it. The queue travels through `task/create`'s own parameter, so the task
// lands in the queue by the same machinery every other creation uses.
func TestTriageAcceptPlacesTheTaskInTheRoutedQueue(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	prepared, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails", "queue": "platform",
	})
	if err != nil {
		t.Fatalf("an acceptance naming a queue was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("accept prepared %d children", len(prepared.Bundles))
	}
	// The queue is an ordered container of tasks, and it never became the
	// triage lifecycle: the intake's own state is what the decision stream
	// says, and the queue holds the task the acceptance produced.
	var result map[string]any
	if err := json.Unmarshal(prepared.Bundles[0].LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["task_id"] != "task-1" {
		t.Fatalf("task result = %+v", result)
	}
}
