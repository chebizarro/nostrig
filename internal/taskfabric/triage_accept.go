package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Accepting an intake is two signed statements, and only one of them is the
// service's to make.
//
// The task is created through the ordinary signed task-creation path -- the same
// operations, the same checkpoint, the same compatibility event any other task
// gets -- because a task that came from an intake is not a different kind of
// task, and giving it a private creation path is how a second, unreduced
// meaning for "created" gets into the system. The acceptance itself is the
// triager's own signed decision, republished byte for byte.
//
// They travel as one durable mutation group, ordered task first and acceptance
// last. That ordering is the whole point, and it follows the two landed
// precedents: cycle rollover publishes the closing revision last because seeing
// it implies everything it names was durably planned ahead of it, and supersede
// publishes the replacement before the close for the same reason.
//
// Reversing it would be worse than merely unlucky. If the acceptance published
// first and the creation failed, the intake would read `accepted` with a
// `linked_task` naming a task that does not exist -- a dangling reference burned
// into an audit trail whose entire purpose is to be trustworthy. Task-first
// leaves the opposite failure: a created task whose intake back-link names a
// request that is still `new`. That is visible, it is repairable, and a retry
// republishes the byte-identical acceptance. One is an inconsistency; the other
// is a lie.
//
// Relay publication is not atomic and this does not pretend otherwise. What the
// journal guarantees is that both children are persisted whole before either is
// published, and that a retry resumes the byte-identical children rather than
// deciding again.

// triageAcceptCreationParams are the task-creation inputs an acceptance may
// carry. They are a subset of `task/create`'s own optional parameters, because
// the point is to travel the ordinary creation path rather than to grow a
// parallel one: anything not listed here is set afterwards with `task/update`,
// exactly as it would be for a task created any other way.
var triageAcceptCreationParams = []string{
	"description", "status", "priority", "parent", "assignee", "labels",
	"issue_type", "owner", "acceptance_criteria", "notes", "project", "queue",
	"estimate_points", "due_at", "design", "team_id", "alias",
}

// prepareTriageAcceptIntent prepares the two-child conversion.
func (h *Handler) prepareTriageAcceptIntent(ctx context.Context, event *gonostr.Event, request cascontextvm.Request, descriptor MethodDescriptor, params map[string]any, now time.Time) (*PreparedIntent, error) {
	caller := event.PubKey.Hex()
	if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
		return nil, err
	}
	if h.DualWrite == nil || !h.DualWrite.Enabled {
		return nil, fmt.Errorf("triage acceptance requires durable dual-write execution")
	}
	repository, _, err := h.resolveAuthorizationRepo(ctx, request.Method, params)
	if err != nil {
		return nil, err
	}
	acceptEvent, err := decodeSignedEventParam(params, "accept_event")
	if err != nil {
		return nil, err
	}
	if acceptEvent.PubKey.Hex() != caller {
		return nil, fmt.Errorf("command signer must equal triage acceptance signer")
	}
	operation, payload, err := validateTriageOperation(*acceptEvent)
	if err != nil {
		return nil, err
	}
	if operation.Op != protocol.OpTriageAccept {
		return nil, fmt.Errorf("triage acceptance requires a %s operation, got %s", protocol.OpTriageAccept, operation.Op)
	}
	taskID := strings.TrimPrefix(strings.TrimSpace(stringParam(params, "task_id")), "task:")
	if taskID == "" {
		return nil, fmt.Errorf("triage acceptance requires the task_id it converts to")
	}
	if payload.LinkedTask != taskID {
		// The signed decision names the task. A command that created a
		// different one would leave the intake pointing at a task nobody made.
		return nil, fmt.Errorf("triage acceptance names task %q but the command creates %q", payload.LinkedTask, taskID)
	}

	// One conversion per intake at a time on this coordinator. The frontier
	// check is a read against a projection that lags publication, so it is a
	// preflight rather than a compare-and-swap: two triagers accepting the same
	// frontier concurrently would each pass it and each create a task, and only
	// one acceptance would win the fold. Serializing here closes that window
	// for one coordinator, which is the case a single service actually has.
	//
	// It does not close it across coordinators, and nothing here pretends
	// otherwise. What survives that case is detectable rather than silent: the
	// losing task exists and back-links the intake, while the intake's own
	// `linked_task` names the winner, so `intake/list --linked-task` finds the
	// discrepancy. Reserving the frontier durably alongside the group would
	// close it properly and belongs with the executor.
	lock := relayMutationLock("triage|" + repository + "|" + payload.Intake)
	lock.Lock()
	defer lock.Unlock()

	// The task is prepared first, through the ordinary `task/create` dispatch,
	// so it is authorized as a creation as well as an acceptance: converting a
	// request into work requires both authorities, and borrowing one to skip
	// the other is exactly how a method comes to authorize something nobody
	// asked about.
	taskBundle, taskResultJSON, err := h.prepareTriageAcceptTask(ctx, event, request, params, payload, repository, taskID, now)
	if err != nil {
		return nil, err
	}

	preparer := h.TriageMutations
	if preparer == nil {
		preparer, _ = h.Ledger.(TriagePreparingLedger)
	}
	if preparer == nil {
		return nil, fmt.Errorf("handler does not support triage preparation")
	}
	decisionBundle, err := preparer.PrepareTriageDecision(ctx, TriageDecisionPublishRequest{
		Repository:             repository,
		ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"),
		SignedOperation:        cloneNostrEvent(*acceptEvent),
		CommandID:              event.ID.Hex(), CommandSigner: caller, Now: now.UTC(),
	})
	if err != nil {
		return nil, err
	}
	if decisionBundle == nil || len(decisionBundle.Operations) == 0 {
		return nil, fmt.Errorf("method %s did not prepare a triage acceptance bundle", request.Method)
	}

	// The acceptance is the primary result: the caller asked to accept a
	// request, and the task is how that was carried out.
	result := map[string]any{}
	_ = json.Unmarshal(decisionBundle.LegacyResult, &result)
	result["task_id"] = taskID
	result["created_task"] = json.RawMessage(taskResultJSON)
	legacyJSON, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode triage acceptance result: %w", err)
	}
	decisionBundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)

	bundles := []*MutationBundle{taskBundle, decisionBundle}
	return &PreparedIntent{
		Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
		Bundle: cloneMutationBundle(decisionBundle), Bundles: cloneMutationBundles(bundles),
		LegacyResult: append(json.RawMessage(nil), legacyJSON...),
	}, nil
}

// prepareTriageAcceptTask runs the ordinary task-creation dispatch and returns
// the bundle it prepared.
//
// The intake back-link is added here, from the decision itself, rather than
// accepted from the caller: the task and the decision must name each other, and
// a caller-supplied link is one more thing that can disagree.
func (h *Handler) prepareTriageAcceptTask(ctx context.Context, event *gonostr.Event, request cascontextvm.Request, params map[string]any, payload protocol.IntakeDecisionV1, repository, taskID string, now time.Time) (*MutationBundle, json.RawMessage, error) {
	preparer, ok := h.Ledger.(PreparingLedger)
	if !ok {
		return nil, nil, fmt.Errorf("handler ledger does not support mutation preparation")
	}
	title := strings.TrimSpace(stringParam(params, "title"))
	if title == "" {
		return nil, nil, fmt.Errorf("triage acceptance requires the title of the task it creates")
	}
	create := map[string]any{
		"repo_addr": repository, "task_id": taskID, "title": title,
		"set_intake_refs": []any{payload.Intake},
	}
	for _, name := range triageAcceptCreationParams {
		if value, present := params[name]; present {
			create[name] = value
		}
	}
	raw, err := json.Marshal(create)
	if err != nil {
		return nil, nil, fmt.Errorf("encode triage acceptance creation: %w", err)
	}

	policy := PolicyReference{}
	if h.DualWrite != nil {
		policy = h.DualWrite.PolicyReferences[repository]
	}
	adapter := &preparationLedger{PreparingLedger: preparer, ctx: ctx}
	adapter.taskRequest = TaskMutationRequest{
		CommandID: event.ID.Hex(), Repository: repository, TaskID: taskID,
		At: now.UTC(), Policy: policy,
		Actor: h.requestWorkflowActor(ctx, event, "task/create", create, event.PubKey.Hex(), now.UTC()),
	}
	adapter.queueRequest = QueueMutationRequest{
		CommandID: event.ID.Hex(), Repository: repository,
		Queue: queueName(stringParam(create, "queue")), At: now.UTC(),
	}
	preparedHandler := *h
	preparedHandler.Ledger = adapter
	result, err := preparedHandler.dispatch(ctx, event, "task/create", raw, event.PubKey.Hex(), now.UTC())
	if err != nil {
		return nil, nil, err
	}
	if adapter.bundle == nil {
		return nil, nil, fmt.Errorf("triage acceptance did not prepare a task creation bundle")
	}
	legacyJSON, err := json.Marshal(result)
	if err != nil {
		return nil, nil, fmt.Errorf("encode triage acceptance task result: %w", err)
	}
	adapter.bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
	return cloneMutationBundle(adapter.bundle), legacyJSON, nil
}
