package dailyjourney

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Day 2 -- three surfaces at once.
//
// A triager working from the CLI, a member working in the browser, and an
// installed integration all file work into the same repository on the same
// morning. The point of the day is that the repository cannot tell them apart
// where it should not, and refuses them precisely where it should:
//
//   - all three produce ordinary signed operations that fold into ordinary
//     tasks. There is no "web task" and no "integration task".
//   - each is admitted through the real coordinator seam for exactly the
//     methods its own authority names, and for nothing else.
//   - the integration's out-of-profile call is refused with the coordinator's
//     exact published words, because an integrator told only "denied" cannot
//     tell a missing profile from a typo.
//   - a signer the repository policy does not name is refused by the production
//     authorizer at ingest, with the same operation bytes that were accepted
//     from a writer.
func (w *week) day2ThreeSurfaces(t *testing.T) {
	w.phase("day 2: a triager, a member, and an integration file work into one repository")
	w.advanceTo(dayAt(2, 9*time.Hour))

	// 1. Each principal is admitted for the method its own surface uses, through
	//    the real AuthorizeMethod seam over the real signed grants.
	for _, who := range []*principal{w.triager, w.member, w.service} {
		if err := w.authorize(who, "task/create", nil); err != nil {
			t.Fatalf("%s (%s) could not create a task: %v", who.name, who.surface, err)
		}
	}

	// 2. Three tasks, three signers, three surfaces, one shape.
	w.createTask(t, w.triager, "task-relay-timeout", "Relay times out under load", "kind-bug")
	w.createTask(t, w.member, "task-board-empty", "Board shows nothing after reload", "kind-bug")
	w.createTask(t, w.service, "task-helpdesk-sync", "Sync helpdesk conversation refs", "kind-feature")

	// The week's work is planned into the cycle. Membership is a cycle-scoped
	// act rather than part of filing: a member may file work, and deciding which
	// cycle it belongs to is the schedule's owner's.
	w.planTheWorkIntoTheCycle(t)

	w.assertTheThreeTasksAreIndistinguishableAsState(t)
	w.assertEachSurfaceIsAdmittedForExactlyWhatItHolds(t)
	w.assertTheIntegrationCannotExceedItsInstallation(t)
	w.assertAnUngrantedSignerIsRefusedByThePolicyItNeverEntered(t)
}

// createTask files one issue as one principal, through the production planner
// the coordinator itself uses.
//
// The planner is given the caller's own signer, so the operations, the
// checkpoint, and the V2 compatibility projection are all signed by the
// principal that filed the work -- which is what makes "the actor is derived
// from the event signer, never trusted from content" true rather than stated.
func (w *week) createTask(t *testing.T, by *principal, id, title, label string) {
	t.Helper()
	desired := &beadspb.Issue{
		Id: id, Repository: w.repository, Title: title,
		Description: "Filed from " + string(by.surface) + ".",
		Status:      beadspb.Status_STATUS_OPEN, Priority: 2,
		IssueType: "task",
		Labels:    []string{label},
		CreatedBy: by.pub,
	}
	bundle := w.planAndPublish(t, by, desired, nil, dayAt(2, 9*time.Hour+time.Duration(len(w.facts.tasks))*time.Minute))
	w.facts.tasks[id] = &taskState{
		id: id, checkpointEvent: bundle.CheckpointEvent,
		replayBasis: bundle.ResultReplayBasis, surface: by.surface,
		authorization: allowMutation(),
	}
}

// planAndPublish runs one task mutation through taskfabric.PlanTaskMutation and
// puts every event it produced into the index, in the order the bundle stages
// them. It returns the bundle so a caller can continue from its exact basis.
func (w *week) planAndPublish(t *testing.T, by *principal, desired *beadspb.Issue, from *taskState, at time.Time) *taskfabric.MutationBundle {
	t.Helper()
	intent := taskfabric.TaskMutationIntent{
		CommandID:  commandID(by.pub, desired.Id, at),
		Repository: w.repository,
		Desired:    desired,
		Policy:     taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
		At:         at,
		// A repository that has configured a workflow does not have tasks
		// outside it. A create lands in the configuration's own initial state,
		// pinned to the revision that declared it -- which is what lets day 4
		// move the task along transitions rather than guess where it started.
		ProtocolDelta: &taskfabric.TaskProtocolDelta{
			Lifecycle: &taskfabric.TaskLifecycleMutation{
				Action:          materializer.LifecycleActionTransition,
				Status:          "Triage",
				StatusCategory:  protocol.StatusBacklog,
				WorkflowStateID: "triage",
			},
		},
		Workflow: w.facts.workflowCoord, WorkflowEventID: w.facts.workflowEventID,
	}
	request := taskfabric.TaskMutationPlanRequest{
		Intent: intent,
		Config: materializer.Config{
			ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
		},
		Signer:        by.signer,
		Authorization: allowMutation(),
	}
	if from != nil {
		basis := from.replayBasis
		request.Intent.ReplayBasis = &basis
		request.CurrentCheckpointEvent = from.checkpointEvent
		request.CurrentCheckpointAuthorization = from.authorization
	}
	bundle, err := taskfabric.PlanTaskMutation(w.ctx, request)
	if err != nil {
		t.Fatalf("%s could not plan a mutation on %s: %v", by.name, desired.Id, err)
	}
	for _, operation := range bundle.Operations {
		event := operation.Event
		w.ingest(&event)
	}
	if bundle.CheckpointEvent == nil {
		t.Fatalf("%s planned %s with no checkpoint", by.name, desired.Id)
	}
	w.ingest(bundle.CheckpointEvent)

	// The V2 compatibility projection is asserted rather than ingested: an old
	// kind-30900 reader is the audience for it, and this index is a V3 reader.
	// Parsing it here is what keeps "old clients keep working" a checked claim.
	if bundle.CompatibilityEvent == nil {
		t.Fatalf("%s planned %s with no V2 compatibility projection", by.name, desired.Id)
	}
	if _, err := manifestnostr.ParseTaskStateEvent(bundle.CompatibilityEvent); err != nil {
		t.Fatalf("the V2 projection for %s does not parse: %v", desired.Id, err)
	}
	return bundle
}

// authorize asks the real coordinator seam one question.
func (w *week) authorize(by *principal, method string, params map[string]any) error {
	w.t.Helper()
	if params == nil {
		params = map[string]any{"repo_addr": w.repository, "task_id": "task-relay-timeout"}
	}
	_, err := w.handler.AuthorizeMethod(w.ctx, taskfabric.MethodAuthorizationRequest{
		Method: method, Signer: by.pub, Repository: w.repository,
		Params: params, CommandAt: w.now,
	})
	return err
}

// --- assertions ---

// assertTheThreeTasksAreIndistinguishableAsState is the day's first claim: the
// surface a task was filed from leaves no trace in the state, only in the
// signature.
func (w *week) assertTheThreeTasksAreIndistinguishableAsState(t *testing.T) {
	t.Helper()
	if projected := len(w.projection(t).Tasks); projected != 3 {
		t.Fatalf("the repository projected %d tasks after three creations", projected)
	}
	signers := map[string]string{}
	for id, state := range w.facts.tasks {
		task, ok := w.task(t, id)
		if !ok {
			t.Fatalf("task %s (%s) did not project", id, state.surface)
		}
		if task.Title == "" || task.Status == "" {
			t.Fatalf("task %s projected without a title or a status: %+v", id, task)
		}
		// The projection carries no field naming a client, and this is the
		// assertion that keeps it that way: if a "surface" or "client" field is
		// ever added to task state, this loop is where somebody has to argue for
		// it.
		if task.CreatedBy == "" {
			t.Fatalf("task %s projected with no creator; the actor must come from the signer", id)
		}
		signers[task.CreatedBy] = id
	}
	if len(signers) != 3 {
		t.Fatalf("three principals filed three tasks but the projection records %d creators: %+v", len(signers), signers)
	}
	for _, who := range []*principal{w.triager, w.member, w.service} {
		if _, ok := signers[who.pub]; !ok {
			t.Fatalf("%s (%s) filed a task the projection does not attribute to it", who.name, who.surface)
		}
	}
	// The member's work really did travel through the browser signer, and the
	// journey never held the member's key to do it.
	if w.memberBrowser.signed == 0 {
		t.Fatal("the member's task was signed without the browser signer")
	}
}

// assertEachSurfaceIsAdmittedForExactlyWhatItHolds walks the real authorization
// seam for each principal, admitted and refused, and requires the refusals to be
// refusals rather than silence.
//
// The interesting boundary is not between the CLI and the browser -- neither
// exists on the wire -- but between the roles the team granted. A Linear-style
// member both files work and does it, and in the signed vocabulary that is two
// roles: team-member narrows onto the worker service role, which executes, and
// dispatcher is what files. The teammate holds only the first, and the walk
// states exactly what that costs rather than assuming it.
//
// Triage authority is deliberately NOT probed here. triage/* derives the
// repository under authorization from the signed decision itself, so a bare
// probe would be asking about a decision nobody made; day 3 asks the question
// with a real one.
func (w *week) assertEachSurfaceIsAdmittedForExactlyWhatItHolds(t *testing.T) {
	t.Helper()

	// Filing work needs dispatcher. The member holds it; the teammate does not.
	for _, who := range []*principal{w.triager, w.member} {
		if err := w.authorize(who, "task/create", nil); err != nil {
			t.Fatalf("%s (%s) could not file work: %v", who.name, who.surface, err)
		}
	}
	if err := w.authorize(w.teammate, "task/create", nil); err == nil {
		t.Fatal("a principal holding team-member alone filed work; " +
			"team-member narrows onto worker, which executes rather than files")
	}

	// The refusal has to be about creating, not about being unknown: the same
	// teammate is admitted to the methods worker does carry. Without this the
	// assertion above would pass just as well for a principal nobody granted
	// anything, and would be proving the wrong thing.
	for _, method := range []string{"task/comment-add", "task/note-add"} {
		if err := w.authorize(w.teammate, method, map[string]any{
			"repo_addr": w.repository, "task_id": "task-relay-timeout",
		}); err != nil {
			t.Fatalf("the teammate was refused %s, which team-member does carry: %v", method, err)
		}
	}

	// And the two refusals a teammate meets are different refusals, which is
	// worth stating because a single "denied" would hide the distinction:
	// task/create is refused by ROLE, while updating somebody else's task is
	// refused by the worker-assignee field rule -- the teammate may update its
	// own work and not other people's.
	createErr := w.authorize(w.teammate, "task/create", nil)
	updateErr := w.authorize(w.teammate, "task/update", map[string]any{
		"repo_addr": w.repository, "task_id": "task-relay-timeout", "title": "not mine",
	})
	if createErr == nil || updateErr == nil {
		t.Fatalf("expected both refusals, got create=%v update=%v", createErr, updateErr)
	}
	if !strings.Contains(createErr.Error(), "method_denied") {
		t.Fatalf("task/create should be refused by role, got %v", createErr)
	}
	if !strings.Contains(updateErr.Error(), "worker_not_assignee") {
		t.Fatalf("task/update on another principal's task should be refused by the "+
			"worker-assignee rule, got %v", updateErr)
	}

	// None of them administers the repository. Grant issuance is the owner's.
	for _, who := range []*principal{w.triager, w.member, w.teammate} {
		if err := w.authorize(who, "grant/issue", map[string]any{
			"repo_addr": w.repository, "team": w.team,
		}); err == nil {
			t.Fatalf("%s (%s) was admitted to issue grants", who.name, who.surface)
		}
	}
}

// assertTheIntegrationCannotExceedItsInstallation is the Phase 3 API criterion
// standing inside a working week rather than in its own suite.
//
// The installation consented to task:write and comment:write. Everything those
// two profiles enumerate is admitted; everything else is refused, and the
// refusal is the coordinator's exact published wording -- compared against the
// exported message builder, so a change to the wording that forgot this walk
// fails here rather than surprising an integrator.
func (w *week) assertTheIntegrationCannotExceedItsInstallation(t *testing.T) {
	t.Helper()
	// Canonical order, because the grant projection stores the profiles sorted
	// and the refusal names them in the order it read them. Comparing against a
	// hand-ordered list would be comparing against a string the coordinator
	// never produces.
	installed := []protocol.AppScopeProfile{protocol.AppScopeCommentWrite, protocol.AppScopeTaskWrite}
	admitted, err := protocol.AppScopeProfileSetMethods(installed)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(admitted)

	for _, method := range admitted {
		if err := w.authorize(w.service, method, map[string]any{
			"repo_addr": w.repository, "task_id": "task-helpdesk-sync",
		}); err != nil {
			// A method the profile admits may still be refused for a reason that
			// has nothing to do with the app -- an unserved method, say. What must
			// never appear is the scope refusal.
			if strings.Contains(err.Error(), "do not admit") {
				t.Fatalf("the installation refused %s, which task:write ∪ comment:write enumerates: %v", method, err)
			}
		}
	}

	// task/delete is deliberately outside task:write: an app that files bugs must
	// not also be able to erase them.
	err = w.authorize(w.service, "task/delete", map[string]any{
		"repo_addr": w.repository, "task_id": "task-helpdesk-sync",
	})
	if err == nil {
		t.Fatal("the installation was admitted to delete a task; task:write deliberately excludes deletion")
	}
	want := taskfabric.AppInstallationScopeExceededMessage(installed, "task/delete", admitted)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("the scope refusal did not carry the coordinator's published wording.\n got: %v\nwant: %s", err, want)
	}

	// task/get is DECLARED by the registration and was not consented to at
	// installation. Declaring a profile is not consent to it.
	err = w.authorize(w.service, "task/get", map[string]any{
		"repo_addr": w.repository, "task_id": "task-helpdesk-sync",
	})
	if err == nil {
		t.Fatal("a declared-but-uninstalled profile admitted a method; consent would then be decorative")
	}
	if !strings.Contains(err.Error(), "do not admit") {
		t.Fatalf("a declared-but-uninstalled method was refused for the wrong reason: %v", err)
	}
}

// assertAnUngrantedSignerIsRefusedByThePolicyItNeverEntered proves the ingest
// side of the same claim. The stranger signs an operation with the same shape
// the triager's was accepted with; the production policy authorizer refuses it,
// and refuses it as a decision rather than as a parse failure.
func (w *week) assertAnUngrantedSignerIsRefusedByThePolicyItNeverEntered(t *testing.T) {
	t.Helper()
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpFieldSet,
		Repository: w.repository, TaskID: "task-relay-timeout",
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Field: "title", Value: []byte(`"Relay times out under load (edited by nobody)"`),
	}
	event, err := manifestnostr.BuildManifestOperationEvent(operation, dayAt(2, 10*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.stranger)
	result := w.offer(event)
	if result.Status == indexer.IngestApplied {
		t.Fatal("an operation from a signer the repository policy does not name was applied")
	}
	verdict := strings.ToLower(string(result.Status) + " " + string(result.Reason))
	if !strings.Contains(verdict, "reject") && !strings.Contains(verdict, "unauthorized") &&
		!strings.Contains(verdict, "authorization") {
		t.Fatalf("the stranger's operation was not refused on authorization grounds: status=%q reason=%q",
			result.Status, result.Reason)
	}
	// And the title the stranger tried to write is not in the projection.
	if task, ok := w.task(t, "task-relay-timeout"); ok && strings.Contains(task.Title, "nobody") {
		t.Fatalf("the refused operation changed state anyway: %q", task.Title)
	}
}

// --- shared helpers ---

// allowMutation is the authorization decision the production coordinator embeds
// in a planned operation. It is the planning-side declaration; the INGEST side
// re-decides against the signed policy through the production authorizer, which
// is why an operation planned with this decision can still be refused.
func allowMutation() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
}

// commandID derives a deterministic 64-hex command identifier, so a replay of
// the week produces the same bundles rather than new ones.
func commandID(signer, task string, at time.Time) string {
	digest := gonostr.Event{
		Kind: 1, CreatedAt: gonostr.Timestamp(at.Unix()),
		Content: signer + "|" + task,
	}
	return digest.GetID().Hex()
}

// planTheWorkIntoTheCycle sets each task's scalar cycle_id through the ordinary
// signed task path.
//
// Membership lives only on the task, so there is no member list anywhere that
// could disagree with the tasks themselves -- and it is set now rather than at
// close, because work added to a cycle after it finished is excluded from that
// cycle's delivery, which is the right answer and would be a dishonest week.
func (w *week) planTheWorkIntoTheCycle(t *testing.T) {
	t.Helper()
	for index, id := range []string{"task-relay-timeout", "task-board-empty", "task-helpdesk-sync"} {
		at := dayAt(2, 10*time.Hour+time.Duration(index)*time.Minute)
		from := w.facts.tasks[id]
		basis := from.replayBasis
		raw, err := json.Marshal(w.facts.cycleCoord)
		if err != nil {
			t.Fatal(err)
		}
		bundle, err := taskfabric.PlanTaskMutation(w.ctx, taskfabric.TaskMutationPlanRequest{
			Intent: taskfabric.TaskMutationIntent{
				CommandID:  commandID(w.owner.pub, id+"cycle", at),
				Repository: w.repository, Desired: w.desiredFrom(t, w.taskState(t, id)),
				Policy: taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
				At:     at, ReplayBasis: &basis,
				ProtocolDelta: &taskfabric.TaskProtocolDelta{
					Scalars: []protocol.TaskScalarMutation{{
						Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarSet, Value: raw,
					}},
					// Restating the state the task is already in is not
					// decoration: the V2 issue a mutation is compiled from
					// carries a status, not a workflow state, so a mutation that
					// said nothing about the workflow would silently clear it.
					Lifecycle: w.currentLifecycle(t, id),
				},
			},
			Config:                         materializerConfigFor(),
			Signer:                         w.owner.signer,
			Authorization:                  allowMutation(),
			CurrentCheckpointEvent:         from.checkpointEvent,
			CurrentCheckpointAuthorization: from.authorization,
		})
		if err != nil {
			t.Fatalf("could not plan %s into the cycle: %v", id, err)
		}
		w.publishBundle(t, bundle)
		w.facts.tasks[id] = &taskState{
			id: id, checkpointEvent: bundle.CheckpointEvent,
			replayBasis: bundle.ResultReplayBasis, surface: from.surface,
			authorization: allowMutation(),
		}
	}
}
