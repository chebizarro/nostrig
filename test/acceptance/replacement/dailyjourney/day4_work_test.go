package dailyjourney

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/analytics"
	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// Day 4 -- the week's actual work.
//
// Work moves along the workflow the team configured, from two surfaces, with
// comments; a merged pull request closes a task through the development
// automation principal; and the dashboard published on day 1 is rendered at the
// day's own frontier and picks all of it up.
//
// The property that ties the day together is that NOTHING here is a special
// case. A transition from the browser and a transition from the CLI produce the
// same operation; a close planned from a merged magic word is an ordinary
// signed close by an ordinary granted principal; and the dashboard derives its
// answers from the same projection every other read uses.
func (w *week) day4Work(t *testing.T) {
	w.phase("day 4: work moves, a merge closes a task, and the dashboard sees it")
	w.advanceTo(dayAt(4, 9*time.Hour))

	w.moveWorkAlongTheWorkflow(t)
	w.commentFromTwoSurfaces(t)
	w.assertAMergedMagicWordClosesTheTask(t)
	w.assertGreenCIClosesTheOtherTask(t)
	w.assertAParentSuggestionIsConservative(t)
	w.assertTheDashboardRendersAtTheDaysFrontier(t)
}

// moveWorkAlongTheWorkflow transitions two tasks from two surfaces, and refuses
// a third transition that the configured workflow does not allow.
func (w *week) moveWorkAlongTheWorkflow(t *testing.T) {
	t.Helper()
	configuration := w.currentWorkflow(t)

	// The member, in the browser, starts the board bug.
	w.transition(t, w.member, "task-board-empty", "building", w.moment(4, 9*time.Hour))
	// The triager, at the CLI, starts the relay bug and sends it to review.
	w.transition(t, w.triager, "task-relay-timeout", "building", w.moment(4, 9*time.Hour+5*time.Minute))

	// A transition the workflow does not define is refused BEFORE anything is
	// signed. The refusal is the production enforcement, not a rule this test
	// invented: triage does not connect to shipped.
	decision := workflow.ValidateMutation(configuration,
		workflow.MutationRequest{
			Task:               w.taskState(t, "task-helpdesk-sync"),
			DestinationStateID: "shipped",
		},
		workflow.ActorContext{
			Caller: w.triager.pub, RootPrincipal: w.triager.pub,
			Roles: []string{string(protocol.GrantRoleTriager)},
		})
	if decision.Allowed() {
		t.Fatal("the workflow allowed triage -> shipped, which it does not define")
	}
}

// transition moves one task to one workflow state, through the production
// enforcement and then through the ordinary signed mutation path.
func (w *week) transition(t *testing.T, by *principal, taskID, state string, at time.Time) {
	t.Helper()
	configuration := w.currentWorkflow(t)
	current := w.taskState(t, taskID)

	roles := []string{string(protocol.GrantRoleTeamMember)}
	if by == w.triager {
		roles = []string{string(protocol.GrantRoleTriager), string(protocol.GrantRoleTeamMember)}
	}
	decision := workflow.ValidateMutation(configuration,
		workflow.MutationRequest{Task: current, DestinationStateID: state},
		workflow.ActorContext{Caller: by.pub, RootPrincipal: by.pub, Roles: roles})
	if !decision.Allowed() {
		t.Fatalf("%s (%s) was refused %s -> %s: %+v",
			by.name, by.surface, current.WorkflowStateID, state, decision)
	}

	from := w.facts.tasks[taskID]
	desired := w.desiredFrom(t, current)
	desired.Status = statusForWorkflowState(configuration, state)
	bundle := w.planWorkflowMutation(t, by, desired, from, state, at)
	w.facts.tasks[taskID] = &taskState{
		id: taskID, checkpointEvent: bundle.CheckpointEvent,
		replayBasis: bundle.ResultReplayBasis, surface: by.surface,
		authorization: allowMutation(),
	}
	if got := w.taskState(t, taskID); got.WorkflowStateID != state {
		t.Fatalf("%s did not land in %s: %+v", taskID, state, got.WorkflowStateID)
	}
}

// planWorkflowMutation plans and publishes one transition with the exact
// workflow revision it was validated against pinned into the operation.
func (w *week) planWorkflowMutation(t *testing.T, by *principal, desired *beadspb.Issue, from *taskState, state string, at time.Time) *taskfabric.MutationBundle {
	t.Helper()
	configuration := w.currentWorkflow(t)
	basis := from.replayBasis
	bundle, err := taskfabric.PlanTaskMutation(w.ctx, taskfabric.TaskMutationPlanRequest{
		Intent: taskfabric.TaskMutationIntent{
			CommandID: commandID(by.pub, desired.Id+state, at), Repository: w.repository,
			Desired: desired, Policy: taskfabric.PolicyReference{Coordinate: w.policy, EventID: w.policyEventID},
			At: at, ReplayBasis: &basis,
			ProtocolDelta: &taskfabric.TaskProtocolDelta{
				Lifecycle: &taskfabric.TaskLifecycleMutation{
					Action:          materializer.LifecycleActionTransition,
					Status:          stateName(configuration, state),
					StatusCategory:  stateCategory(configuration, state),
					WorkflowStateID: state,
				},
			},
			// The revision the transition was judged against travels with it, so
			// an already-signed operation stays re-checkable against the rules it
			// actually ran under.
			Workflow: w.facts.workflowCoord, WorkflowEventID: w.facts.workflowEventID,
		},
		Config:                         materializerConfigFor(),
		Signer:                         by.signer,
		Authorization:                  allowMutation(),
		CurrentCheckpointEvent:         from.checkpointEvent,
		CurrentCheckpointAuthorization: from.authorization,
	})
	if err != nil {
		t.Fatalf("%s could not plan a transition on %s: %v", by.name, desired.Id, err)
	}
	w.publishBundle(t, bundle)
	return bundle
}

// commentFromTwoSurfaces adds one comment from the browser and one from the CLI
// as ordinary caller-signed comment operations.
func (w *week) commentFromTwoSurfaces(t *testing.T) {
	t.Helper()
	w.comment(t, w.member, "task-board-empty", "Reproduced after a hard reload.",
		w.moment(4, 10*time.Hour))
	w.comment(t, w.triager, "task-relay-timeout", "Confirmed against the staging relay.",
		w.moment(4, 10*time.Hour+time.Minute))

	for _, id := range []string{"task-board-empty", "task-relay-timeout"} {
		if count := w.commentCount(t, id); count != 1 {
			t.Fatalf("task %s projected %d comments", id, count)
		}
	}
}

func (w *week) comment(t *testing.T, by *principal, taskID, body string, at time.Time) {
	t.Helper()
	raw, err := json.Marshal(protocol.CommentAppendPayload{
		Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		Body: body, Format: protocol.CommentFormatMarkdown,
	})
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
		Repository: w.repository, TaskID: taskID,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Value: raw,
	}
	// Canonicalize through the production validator before signing, so a body
	// this walk could not actually publish fails here rather than at ingest.
	if _, canonical, err := protocol.CanonicalCommentAppendPayload(&operation); err != nil {
		t.Fatalf("comment payload: %v", err)
	} else {
		operation.Value = canonical
	}
	event, err := manifestnostr.BuildManifestOperationEvent(operation, at)
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, by)
	w.ingest(event)
}

// assertAMergedMagicWordClosesTheTask is the development-automation leg.
//
// The planner is the production one and every input it reads is real signed
// state: the task and its checkpoint come from the projection, the workflow from
// the resolver, and the automation principal's authority from the grant it
// actually holds. What the planner returns is then applied as an ORDINARY
// signed close -- nothing about the resulting operation says it came from a
// robot reading a pull request.
func (w *week) assertAMergedMagicWordClosesTheTask(t *testing.T) {
	t.Helper()
	const taskID = "task-relay-timeout"
	at := w.moment(4, 11*time.Hour)

	landing := developmentautomation.LandingObservation{
		RepositoryBinding: "primary", Repository: w.repository,
		Provider: "gitea", CommitSHA: "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0",
		DefaultBranch: "main", DefaultBranchLanded: true,
		PullRequest: &developmentautomation.ForgePullRequest{
			Number: 41, Body: "Closes " + taskID, BaseBranch: "main",
			Merged: true, MergedAt: at,
		},
	}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := developmentautomation.Observation{
		LogicalKey: developmentautomation.LogicalCommitKey("primary", landing.CommitSHA),
		Reference: developmentautomation.SourceReference{
			Binding: "primary", ExternalID: "pr:41", Revision: "r1", Digest: "r1",
		},
		Payload: payload,
	}
	refs := []developmentautomation.TaskReference{{CanonicalTaskID: taskID}}
	snapshot := w.magicWordSnapshot(t, taskID)

	decisions, err := developmentautomation.PlanMagicWordActions(
		w.ctx, observation, refs, snapshot, developmentautomation.MagicWordsConfig{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].Action == nil {
		t.Fatalf("a merged pull request naming the task planned nothing: %+v", decisions)
	}
	action := decisions[0].Action
	if action.Method != "task/close" {
		t.Fatalf("the magic word planned %q", action.Method)
	}
	if got := action.Params["workflow_state_id"]; got != "shipped" {
		t.Fatalf("the planned close targets state %v, want the workflow's completed state", got)
	}
	if got := action.Params["task_id"]; got != taskID {
		t.Fatalf("the planned close names task %v", got)
	}
	// The plan pins the exact evidence it was made against: the workflow
	// revision, the task checkpoint, the policy revision, and the grant. A plan
	// that named none of them could not be re-checked later against the rules it
	// actually ran under.
	if action.Workflow != w.facts.workflowCoord || action.WorkflowEventID != w.facts.workflowEventID {
		t.Fatalf("the plan pinned workflow %s@%s", action.Workflow, action.WorkflowEventID)
	}
	if action.TaskCheckpoint != snapshot.Evidence.TaskCheckpoint {
		t.Fatalf("the plan pinned checkpoint %s", action.TaskCheckpoint)
	}
	if action.GrantReference == "" || action.PolicyEventID != w.policyEventID {
		t.Fatalf("the plan pinned grant=%q policy=%q", action.GrantReference, action.PolicyEventID)
	}

	// A pull request that mentions the task without a magic word plans nothing.
	// The word is the instruction; naming a task is not.
	mention := landing
	mention.PullRequest = &developmentautomation.ForgePullRequest{
		Number: 42, Body: "Related to " + taskID, BaseBranch: "main", Merged: true, MergedAt: at,
	}
	mentionPayload, err := json.Marshal(mention)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := developmentautomation.PlanMagicWordActions(w.ctx,
		developmentautomation.Observation{
			LogicalKey: developmentautomation.LogicalCommitKey("primary", mention.CommitSHA),
			Reference: developmentautomation.SourceReference{
				Binding: "primary", ExternalID: "pr:42", Revision: "r2", Digest: "r2",
			},
			Payload: mentionPayload,
		}, refs, snapshot, developmentautomation.MagicWordsConfig{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, decision := range quiet {
		if decision.Action != nil {
			t.Fatalf("a pull request that merely mentioned the task planned %q", decision.Action.Method)
		}
	}

	// A planned action is not state. It becomes state only when the exact signed
	// operation it describes is published and folded -- and here it is the
	// automation principal that signs it, under the method-scoped grant day 1
	// issued.
	if err := w.authorize(w.automation, "task/close", map[string]any{
		"repo_addr": w.repository, "task_id": taskID,
	}); err != nil {
		t.Fatalf("the automation principal cannot close under its own grant: %v", err)
	}
	current := w.taskState(t, taskID)
	desired := w.desiredFrom(t, current)
	desired.Status = beadspb.Status_STATUS_CLOSED
	desired.CloseReason = "merged in pull request 41"
	from := w.facts.tasks[taskID]
	bundle := w.planWorkflowMutation(t, w.automation, desired, from, "shipped", at)
	w.facts.tasks[taskID] = &taskState{
		id: taskID, checkpointEvent: bundle.CheckpointEvent,
		replayBasis: bundle.ResultReplayBasis, surface: w.automation.surface,
		authorization: allowMutation(),
	}

	closed := w.taskState(t, taskID)
	if closed.WorkflowStateID != "shipped" || closed.StatusCategory != protocol.StatusCompleted {
		t.Fatalf("the merge did not close the task: state=%q category=%q",
			closed.WorkflowStateID, closed.StatusCategory)
	}
	if closed.CreatedBy == w.automation.pub {
		t.Fatal("the automation principal became the task's creator by closing it")
	}
}

// magicWordSnapshot builds the planner's input entirely out of signed state.
func (w *week) magicWordSnapshot(t *testing.T, taskID string) developmentautomation.MagicWordSnapshot {
	t.Helper()
	evidence := w.automationEvidence(t)
	evidence.WorkflowRequired = true
	evidence.Workflow, evidence.WorkflowEventID = w.facts.workflowCoord, w.facts.workflowEventID
	evidence.TaskCheckpoint = w.facts.tasks[taskID].checkpointEvent.ID.Hex()

	return developmentautomation.MagicWordSnapshot{
		Complete: true, Generation: evidence.Generation, Repository: w.repository,
		Evidence:                 evidence,
		ConfiguredCoordinator:    w.owner.pub,
		ConfiguredPrincipal:      w.automation.pub,
		ConfiguredGrantReference: evidence.GrantReference,
		Tasks: []developmentautomation.TaskPlanningRecord{{
			Reference:  developmentautomation.TaskReference{CanonicalTaskID: taskID},
			State:      w.taskState(t, taskID),
			Checkpoint: evidence.TaskCheckpoint,
			Complete:   true,
			Evidence:   evidence,
		}},
		Workflows: []developmentautomation.WorkflowPlanningRecord{{
			Scope: w.repository, Coordinate: w.facts.workflowCoord, EventID: w.facts.workflowEventID,
			Configuration: w.currentWorkflow(t), Completeness: indexstore.CompletenessComplete,
		}},
	}
}

// assertTheDashboardRendersAtTheDaysFrontier renders the signed dashboard day 1
// published, over the state days 2 to 4 produced.
//
// The dashboard is a stored QUESTION whose answer is derived at render, so what
// is asserted is that the answer moves with the state and cites the frontier it
// was derived at -- not that some number was stored somewhere.
func (w *week) assertTheDashboardRendersAtTheDaysFrontier(t *testing.T) {
	t.Helper()
	// The dashboard is looked at after the day's work, not during it: a window
	// that ended at the instant of the last close would exclude it, because a
	// bucket is half-open.
	at := w.moment(4, 14*time.Hour)
	record, found, err := taskfabric.IndexstoreDashboardStateRepository{Store: w.store}.
		LoadDashboard(w.ctx, w.repository, w.facts.dashboardCoord)
	if err != nil || !found {
		t.Fatalf("the dashboard published on day 1 is not projected: found=%v err=%v", found, err)
	}
	render, err := analytics.RenderDashboard(w.ctx, w.store, analytics.DashboardRenderRequest{
		Repository: w.repository, Dashboard: record.Dashboard,
		DashboardEventID: record.EventID,
		// The window is the week so far, and the instant is the day's own. A
		// render that read the wall clock would answer a different question
		// every time it ran.
		WindowFrom: dayAt(1, 0).Unix(), WindowTo: at.Unix(),
		EvaluatedAt: at.Unix(),
	})
	if err != nil {
		t.Fatalf("render dashboard: %v", err)
	}
	if len(render.Widgets) != 1 {
		t.Fatalf("the dashboard rendered %d widgets", len(render.Widgets))
	}
	widget := render.Widgets[0]
	if widget.Refused != "" {
		t.Fatalf("the throughput widget refused: %s", widget.Refused)
	}
	if widget.Series == nil {
		t.Fatalf("the throughput widget derived no series: %+v", widget)
	}
	// Every derivation cites the frontier it was taken at. A dashboard that
	// could not say what it read is a number nobody can re-derive or dispute.
	if render.EvidenceFrontierDigest == "" || render.EvidenceGeneration == "" {
		t.Fatalf("the render cites no evidence: generation=%q digest=%q",
			render.EvidenceGeneration, render.EvidenceFrontierDigest)
	}
	if render.DashboardEventID != record.EventID {
		t.Fatalf("the render pinned dashboard revision %s, want %s",
			render.DashboardEventID, record.EventID)
	}
	// The week closed exactly one task so far -- the relay bug, by the merge --
	// so a throughput series that saw nothing would mean the dashboard is not
	// reading the state the rest of the day produced.
	if completed := widget.Series.Totals.Aggregate.Tasks; completed < 1 {
		t.Fatalf("throughput counted %d completions after a task was closed: %+v",
			completed, widget.Series.Totals)
	}
}

// --- shared day-4 helpers ---

func (w *week) currentWorkflow(t *testing.T) protocol.WorkflowConfigurationV1 {
	t.Helper()
	resolver, err := workflow.NewResolver(w.store)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := resolver.ResolveCurrent(w.ctx, workflow.ResolutionRequest{
		Repository: w.repository, RequireComplete: true,
	})
	if err != nil || !decision.Found {
		t.Fatalf("workflow resolution: found=%v err=%v", decision.Found, err)
	}
	return decision.Configuration()
}

func (w *week) taskState(t *testing.T, id string) protocol.TaskStateV3 {
	t.Helper()
	state, ok := w.task(t, id)
	if !ok {
		t.Fatalf("task %s is not projected", id)
	}
	return state
}

// desiredFrom rebuilds the V2 issue the planner mutates from, out of the task's
// own current materialized state.
func (w *week) desiredFrom(t *testing.T, state protocol.TaskStateV3) *beadspb.Issue {
	t.Helper()
	issue := &beadspb.Issue{
		Id: state.ID, Repository: w.repository, Title: state.Title,
		Description: state.Description, Status: beadspb.Status_STATUS_OPEN,
		IssueType: state.IssueType, CreatedBy: state.CreatedBy, Owner: state.Owner,
		Labels: append([]string(nil), state.Labels...),
	}
	if state.Priority != nil {
		issue.Priority = beadspb.Priority(*state.Priority)
	}
	switch state.StatusCategory {
	case protocol.StatusStarted:
		issue.Status = beadspb.Status_STATUS_IN_PROGRESS
	case protocol.StatusCompleted:
		issue.Status = beadspb.Status_STATUS_CLOSED
	}
	return issue
}

func (w *week) commentCount(t *testing.T, id string) int {
	t.Helper()
	for _, record := range w.projection(t).Tasks {
		if record.Key.TaskID == id {
			return len(record.Comments)
		}
	}
	t.Fatalf("task %s is not projected", id)
	return 0
}

// publishBundle puts every event one planned bundle produced into the index.
func (w *week) publishBundle(t *testing.T, bundle *taskfabric.MutationBundle) {
	t.Helper()
	for _, operation := range bundle.Operations {
		event := operation.Event
		w.ingest(&event)
	}
	if bundle.CheckpointEvent != nil {
		w.ingest(bundle.CheckpointEvent)
	}
	if bundle.CompatibilityEvent != nil {
		if _, err := manifestnostr.ParseTaskStateEvent(bundle.CompatibilityEvent); err != nil {
			t.Fatalf("the V2 projection does not parse: %v", err)
		}
	}
}

// materializerConfigFor is the walk's one materializer configuration. It is a
// function so every planner in the week uses the same protocol and version.
// currentLifecycle restates the workflow state a task is already in, so a
// mutation about something else does not clear it.
func (w *week) currentLifecycle(t *testing.T, id string) *taskfabric.TaskLifecycleMutation {
	t.Helper()
	state := w.taskState(t, id)
	if state.WorkflowStateID == "" {
		return nil
	}
	return &taskfabric.TaskLifecycleMutation{
		Action:          materializer.LifecycleActionTransition,
		Status:          state.Status,
		StatusCategory:  state.StatusCategory,
		WorkflowStateID: state.WorkflowStateID,
	}
}

func materializerConfigFor() materializer.Config {
	return materializer.Config{
		ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	}
}

func stateName(configuration protocol.WorkflowConfigurationV1, state string) string {
	for _, definition := range configuration.States {
		if definition.ID == state {
			return definition.Name
		}
	}
	return state
}

func stateCategory(configuration protocol.WorkflowConfigurationV1, state string) protocol.StatusCategory {
	for _, definition := range configuration.States {
		if definition.ID == state {
			return definition.Category
		}
	}
	return protocol.StatusBacklog
}

func statusForWorkflowState(configuration protocol.WorkflowConfigurationV1, state string) beadspb.Status {
	for _, definition := range configuration.States {
		if definition.ID != state {
			continue
		}
		switch definition.Category {
		case protocol.StatusCompleted, protocol.StatusCanceled:
			return beadspb.Status_STATUS_CLOSED
		case protocol.StatusStarted:
			return beadspb.Status_STATUS_IN_PROGRESS
		}
	}
	return beadspb.Status_STATUS_OPEN
}

var _ = gonostr.Event{}

// assertGreenCIClosesTheOtherTask is the second automation leg, and it is a
// different mechanism from the magic word rather than a second spelling of it.
//
// A magic word is an INSTRUCTION somebody wrote in a pull request. A CI
// transition is a CONCLUSION derived from every required context reporting
// success on a commit that landed on the default branch. Both end in an
// ordinary signed operation, and neither is authority until that operation is
// folded.
func (w *week) assertGreenCIClosesTheOtherTask(t *testing.T) {
	t.Helper()
	const taskID = "task-board-empty"
	at := w.moment(4, 13*time.Hour)
	commit := "b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0"

	// The branch is generated by the production namer from the task's own
	// identity, which is what makes the association derivable rather than
	// guessed at from a string somebody typed.
	branch, err := developmentautomation.GenerateBranchName(developmentautomation.BranchNameInput{
		Repository: w.repository, CanonicalTaskID: taskID,
		Title: w.taskState(t, taskID).Title,
	})
	if err != nil {
		t.Fatal(err)
	}

	landing := developmentautomation.LandingObservation{
		RepositoryBinding: "primary", Repository: w.repository, Provider: "gitea",
		CommitSHA: commit, DefaultBranch: "main", DefaultBranchLanded: true,
		// The association comes from the BRANCH, not from a magic word: the body
		// gives no instruction at all. That is the distinction between the two
		// automation rules -- one obeys what somebody wrote, the other concludes
		// from what the build did on a branch that names the work.
		PullRequest: &developmentautomation.ForgePullRequest{
			Number: 43, Body: "Board reload fix", HeadBranch: branch,
			BaseBranch: "main", Merged: true, MergedAt: at,
		},
		CI: []developmentautomation.CIObservation{
			{Repository: w.repository, CommitSHA: commit, Context: "build", Provider: "gitea",
				ProviderRevision: "1", RevisionTimestamp: 1, State: developmentautomation.CISuccess, EvidenceID: "1"},
			{Repository: w.repository, CommitSHA: commit, Context: "test", Provider: "gitea",
				ProviderRevision: "2", RevisionTimestamp: 2, State: developmentautomation.CISuccess, EvidenceID: "2"},
		},
	}
	payload, err := json.Marshal(landing)
	if err != nil {
		t.Fatal(err)
	}
	observation := developmentautomation.Observation{
		LogicalKey: developmentautomation.LogicalCommitKey("primary", commit),
		Reference: developmentautomation.SourceReference{
			Binding: "primary", ExternalID: "pr:43", Revision: "r3", Digest: "r3",
		},
		Payload: payload,
	}
	rule := developmentautomation.CITransitionRule{
		RequiredContexts: []string{"build", "test"},
		Conclusion:       developmentautomation.CIConclusionSuccess,
		TargetStateID:    "shipped", RequireDefaultBranch: true, RequireMergedPR: true,
	}
	snapshot := w.magicWordSnapshot(t, taskID)
	aggregate := developmentautomation.AggregateCI(
		developmentautomation.CICommit{Repository: w.repository, SHA: commit},
		rule.RequiredContexts, landing.CI)

	decision, err := developmentautomation.PlanCITransition(w.ctx, observation, aggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Action == nil {
		t.Fatalf("a complete green matrix on a merged default-branch commit planned nothing: %q",
			decision.Suppression)
	}
	if decision.Action.ExpectedLifecycle == nil ||
		decision.Action.ExpectedLifecycle.WorkflowStateID != "shipped" {
		t.Fatalf("the CI transition does not name the state it expects: %+v", decision.Action.ExpectedLifecycle)
	}

	// One missing context is not a failure and is not a pass: it is incomplete,
	// and incomplete evidence must not transition anything.
	partial := developmentautomation.AggregateCI(
		developmentautomation.CICommit{Repository: w.repository, SHA: commit},
		rule.RequiredContexts, landing.CI[:1])
	if incomplete, err := developmentautomation.PlanCITransition(
		w.ctx, observation, partial, snapshot, rule); err != nil {
		t.Fatal(err)
	} else if incomplete.Action != nil {
		t.Fatal("a CI matrix missing a required context still planned a transition")
	}

	// The plan becomes state only as an ordinary signed close by the automation
	// principal, under the same method-scoped grant.
	current := w.taskState(t, taskID)
	desired := w.desiredFrom(t, current)
	desired.Status = beadspb.Status_STATUS_CLOSED
	desired.CloseReason = "ci green on " + commit[:12]
	bundle := w.planWorkflowMutation(t, w.automation, desired, w.facts.tasks[taskID], "shipped", at)
	w.facts.tasks[taskID] = &taskState{
		id: taskID, checkpointEvent: bundle.CheckpointEvent,
		replayBasis: bundle.ResultReplayBasis, surface: w.automation.surface,
		authorization: allowMutation(),
	}
	if closed := w.taskState(t, taskID); closed.StatusCategory != protocol.StatusCompleted {
		t.Fatalf("the green matrix did not close the task: %+v", closed.StatusCategory)
	}
}

// assertAParentSuggestionIsConservative covers the last automation rule.
//
// A parent suggestion is a NOTE, never a transition: automation may observe that
// every child of a parent has finished and say so, and it may not decide what
// that means. The walk's tasks have no parent, so the honest assertion is that
// the planner suggests nothing -- which is the property the rule is built
// around, since a suggester that fired without children would be inventing
// hierarchy.
func (w *week) assertAParentSuggestionIsConservative(t *testing.T) {
	t.Helper()
	decision, err := developmentautomation.PlanParentSuggestion(w.ctx,
		developmentautomation.ActionRecord{},
		developmentautomation.ParentPlanningSnapshot{
			Complete: true, Repository: w.repository, Generation: "g",
		})
	if err == nil && decision.Action != nil {
		t.Fatalf("a parent suggestion was planned with no materialized child "+
			"lifecycle operation behind it: %+v", decision.Action)
	}
	if err == nil {
		return
	}
	// Refusing outright is the stronger answer, and it is the one the rule
	// gives: a suggestion is only ever triggered by an exact materialized child
	// transition, so being asked without one is a programming error rather than
	// a case with an empty result.
	if !strings.Contains(err.Error(), "materialized child lifecycle operation") {
		t.Fatalf("the parent suggester refused for an unexpected reason: %v", err)
	}
}
