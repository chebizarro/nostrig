package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"google.golang.org/protobuf/types/known/timestamppb"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// TaskWorkflowActor is the already-resolved authority of the caller behind one
// task mutation. It is assembled where authorization happens and carried into
// preparation unchanged: enforcement intersects configured actor requirements
// with proven authority, and never re-resolves grants.
type TaskWorkflowActor struct {
	Caller           string
	RootPrincipal    string
	Roles            []Role
	WorkerIdentity   string
	ReviewerIdentity string
	Capabilities     []materializer.AuthorityCapability
	GrantReference   string
}

func (a *TaskWorkflowActor) context() workflow.ActorContext {
	if a == nil {
		return workflow.ActorContext{}
	}
	roles := make([]string, 0, len(a.Roles))
	for _, role := range a.Roles {
		roles = append(roles, string(role))
	}
	return workflow.ActorContext{
		Caller: a.Caller, RootPrincipal: a.RootPrincipal, Roles: roles,
		WorkerIdentity: a.WorkerIdentity, ReviewerIdentity: a.ReviewerIdentity,
		Capabilities: append([]materializer.AuthorityCapability(nil), a.Capabilities...),
	}
}

// requestWorkflowActor renders the authority a request already resolved.
//
// It deliberately carries no materializer capability: an RPC caller holds the
// authority its grant or ACL entry proves, and the coordination capability
// belongs to the epoch authority itself. A configured `coordinator` transition
// is therefore not satisfiable from the request surface, which is the
// fail-closed reading of "only the coordinator may take this edge".
func (h *Handler) requestWorkflowActor(ctx context.Context, ev *gonostr.Event, method string, params map[string]any, caller string, now time.Time) *TaskWorkflowActor {
	if h == nil {
		return nil
	}
	repository := stringParam(params, "repo_addr")
	authority, reason, err := h.resolveAuthority(ctx, ev, caller, repository, method, params, now)
	if err != nil || reason != "" {
		// The dispatch that follows performs the authoritative check and will
		// refuse. An actor built from an unresolved authority would be a guess,
		// so only the caller identity travels.
		return &TaskWorkflowActor{Caller: strings.ToLower(strings.TrimSpace(caller))}
	}
	worker := strings.TrimSpace(authority.workerIdentity)
	if worker == "" {
		worker = h.workerIdentity(caller)
	}
	return &TaskWorkflowActor{
		Caller: strings.ToLower(strings.TrimSpace(caller)), RootPrincipal: authority.rootPrincipal,
		Roles: append([]Role(nil), authority.roles...), WorkerIdentity: worker,
		ReviewerIdentity: authority.reviewerIdentity, GrantReference: authority.grantID,
	}
}

// WorkflowMutationResolver reads the configuration that governs one task.
type WorkflowMutationResolver interface {
	ResolveCurrent(context.Context, workflow.ResolutionRequest) (workflow.ResolutionDecision, error)
}

// WorkflowPolicyModeResolver reads the workflow mode of an exact repository
// policy revision. The mode is the owner's activation statement, so it is read
// from the same pinned revision the mutation is signed under.
type WorkflowPolicyModeResolver interface {
	ResolveRevision(context.Context, string, string) (coordination.ResolvedPolicy, error)
}

// WorkflowEnforcer applies a repository's active workflow configuration to task
// mutations before anything is signed.
//
// It is opt-in: an unconfigured enforcer leaves every mutation exactly as it
// was, and a configured one enforces only where the pinned repository policy
// says workflow evidence is required. That is the whole activation boundary —
// publishing a configuration changes nothing until an owner turns it on.
type WorkflowEnforcer struct {
	Configurations WorkflowMutationResolver
	Policies       WorkflowPolicyModeResolver
}

// WorkflowEnforcementError is a refusal carrying a stable reason. Enforcement
// never publishes anything, so a refusal means nothing reached a relay.
type WorkflowEnforcementError struct {
	Reason     workflow.Reason
	Detail     string
	Unresolved bool
	Decision   workflow.MutationDecision
	Scope      string
	Workflow   string
	EventID    string
}

func (e *WorkflowEnforcementError) Error() string {
	if e == nil {
		return "workflow enforcement error"
	}
	if strings.TrimSpace(e.Detail) == "" {
		return string(e.Reason)
	}
	return fmt.Sprintf("%s: %s", e.Reason, e.Detail)
}

// workflowMutationInput is everything enforcement needs about one mutation.
type workflowMutationInput struct {
	Repository      string
	Policy          PolicyReference
	Current         protocol.TaskStateV3
	DesiredStatus   string
	DesiredCategory protocol.StatusCategory
	Destination     string
	Priority        *int32
	Labels          workflow.LabelDelta
	Create          bool
	Actor           *TaskWorkflowActor
}

// workflowMutationOutcome is the evidence a permitted mutation carries forward.
type workflowMutationOutcome struct {
	Enforced      bool
	Coordinate    string
	EventID       string
	Decision      workflow.MutationDecision
	Configuration protocol.WorkflowConfigurationV1
}

// Enforce resolves the mode and, when required, the exact configuration, then
// applies it. Every failure path refuses; none of them falls back to legacy
// behavior, because a repository that asked for workflow evidence and cannot
// produce it has not authorized the mutation.
func (e *WorkflowEnforcer) Enforce(ctx context.Context, input workflowMutationInput) (workflowMutationOutcome, error) {
	if e == nil || e.Configurations == nil || e.Policies == nil {
		return workflowMutationOutcome{}, nil
	}
	resolved, err := e.Policies.ResolveRevision(ctx, input.Repository, input.Policy.EventID)
	if err != nil {
		return workflowMutationOutcome{}, &WorkflowEnforcementError{
			Reason: workflow.ReasonConfigUnavailable, Unresolved: true,
			Detail: fmt.Sprintf("pinned repository policy revision is unresolved: %v", err),
		}
	}
	if resolved.Policy.ResolvedWorkflowMode() != protocol.WorkflowModeRequired {
		// The repository has not activated workflow enforcement. Behavior is
		// byte-for-byte what it was before configuration existed.
		return workflowMutationOutcome{}, nil
	}

	decision, err := e.Configurations.ResolveCurrent(ctx, workflow.ResolutionRequest{
		Repository: input.Repository, Team: strings.TrimSpace(input.Current.TeamID), RequireComplete: true,
	})
	if err != nil {
		return workflowMutationOutcome{}, &WorkflowEnforcementError{
			Reason: workflow.ReasonConfigUnavailable, Unresolved: true, Detail: err.Error(),
		}
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
	case indexstore.AuthorizationDenied:
		return workflowMutationOutcome{}, &WorkflowEnforcementError{
			Reason: workflow.ReasonConfigRequired, Scope: decision.Scope,
			Detail: fmt.Sprintf("repository policy requires workflow evidence but %s has published no configuration", decision.Scope),
		}
	default:
		return workflowMutationOutcome{}, &WorkflowEnforcementError{
			Reason: workflow.ReasonConfigIncomplete, Unresolved: true, Scope: decision.Scope,
			Detail: fmt.Sprintf("workflow evidence is %s: %s %s", decision.Completeness, decision.Reason, decision.Detail),
		}
	}

	configuration := decision.Configuration()
	result := workflow.ValidateMutation(configuration, workflow.MutationRequest{
		Create: input.Create, Task: input.Current, DestinationStateID: input.Destination,
		DesiredStatus: input.DesiredStatus, DesiredCategory: input.DesiredCategory,
		Priority: input.Priority, Labels: input.Labels,
	}, input.Actor.context())
	if !result.Allowed() {
		return workflowMutationOutcome{}, &WorkflowEnforcementError{
			Reason: result.Reason, Detail: result.Detail, Decision: result,
			Unresolved: result.Outcome == workflow.OutcomeUnresolved,
			Scope:      decision.Scope, Workflow: decision.Record.Coordinate, EventID: decision.Record.EventID,
		}
	}
	return workflowMutationOutcome{
		Enforced: true, Coordinate: decision.Record.Coordinate, EventID: decision.Record.EventID,
		Decision: result, Configuration: configuration,
	}, nil
}

// enforceWorkflow applies the repository's active configuration to one prepared
// mutation and, when it applies, completes the mutation's own lifecycle
// statement from the configuration.
//
// Completing rather than trusting is the point: a client names a state, and the
// canonical status and category come from the pinned configuration, so a caller
// cannot assert a category the state does not carry.
func (l *RelayLedger) enforceWorkflow(ctx context.Context, request TaskMutationRequest, repository string, policy PolicyReference,
	current protocol.TaskStateV3, desired *beadspb.Issue, delta *TaskProtocolDelta, at time.Time) (workflowMutationOutcome, *TaskProtocolDelta, error) {
	outcome, delta, err := l.enforceWorkflowConfiguration(ctx, request, repository, policy, current, desired, delta, at)
	if err != nil {
		return outcome, delta, err
	}
	// Auto-assignment runs after the lifecycle decision and before the delta is
	// compiled into signed operations, so the cycle it adds travels as an
	// ordinary scalar write in the same mutation. Putting it anywhere later
	// would have made cycle membership a projection side effect that no reader
	// could verify from signed events.
	delta, err = l.applyCycleAutoAssignment(ctx, repository, current, outcome, delta, at)
	return outcome, delta, err
}

// applyCycleAutoAssignment appends the derived cycle_id write, or reports why
// nothing was derived.
//
// A skip is silent in the operation stream on purpose -- there is nothing to
// sign -- but an enabled rule that cannot reach settled evidence aborts the
// whole mutation rather than quietly leaving the task outside its cycle.
func (l *RelayLedger) applyCycleAutoAssignment(ctx context.Context, repository string, current protocol.TaskStateV3,
	outcome workflowMutationOutcome, delta *TaskProtocolDelta, at time.Time) (*TaskProtocolDelta, error) {
	if l == nil || l.CycleAutoAssignment == nil {
		return delta, nil
	}
	destination := autoAssignmentDestination(outcome, delta)
	if destination == "" {
		return delta, nil
	}
	decision, err := l.CycleAutoAssignment.Evaluate(ctx, cycle.AutoAssignmentRequest{
		Repository: repository, TaskID: current.ID, TeamID: current.TeamID,
		FromCategory: current.StatusCategory, ToCategory: destination,
		CurrentCycle: current.CycleID, ExplicitMembership: deltaWritesCycle(delta), At: at.UTC(),
	})
	if err != nil {
		return delta, err
	}
	if decision.Assign == "" {
		return delta, nil
	}
	value, err := json.Marshal(decision.Assign)
	if err != nil {
		return delta, err
	}
	if delta == nil {
		delta = &TaskProtocolDelta{}
	}
	delta.Scalars = append(delta.Scalars, protocol.TaskScalarMutation{
		Field: protocol.TaskFieldCycleID, Action: protocol.TaskScalarSet, Value: value,
	})
	return delta, nil
}

// autoAssignmentDestination reports the category this mutation moves the task
// into, taking the configuration's decision when one was enforced and the
// mutation's own lifecycle statement otherwise. A mutation that changes no
// lifecycle has no destination and the hook is not consulted.
func autoAssignmentDestination(outcome workflowMutationOutcome, delta *TaskProtocolDelta) protocol.StatusCategory {
	if outcome.Enforced && outcome.Decision.DestinationCategory != "" {
		return outcome.Decision.DestinationCategory
	}
	if delta != nil && delta.Lifecycle != nil {
		return delta.Lifecycle.StatusCategory
	}
	return ""
}

// deltaWritesCycle reports whether the caller's own mutation already states the
// task's cycle. An explicit statement always wins over a derived one.
func deltaWritesCycle(delta *TaskProtocolDelta) bool {
	if delta == nil {
		return false
	}
	for _, scalar := range delta.Scalars {
		if scalar.Field == protocol.TaskFieldCycleID {
			return true
		}
	}
	return false
}

func (l *RelayLedger) enforceWorkflowConfiguration(ctx context.Context, request TaskMutationRequest, repository string, policy PolicyReference,
	current protocol.TaskStateV3, desired *beadspb.Issue, delta *TaskProtocolDelta, at time.Time) (workflowMutationOutcome, *TaskProtocolDelta, error) {
	if l == nil || l.Workflow == nil {
		return workflowMutationOutcome{}, delta, nil
	}
	input := workflowMutationInput{
		Repository: repository, Policy: policy, Current: current, Actor: request.Actor,
		Create: current.ID == "",
	}
	if delta != nil && delta.Lifecycle != nil {
		input.Destination = strings.TrimSpace(delta.Lifecycle.WorkflowStateID)
		input.DesiredStatus = strings.TrimSpace(delta.Lifecycle.Status)
		input.DesiredCategory = delta.Lifecycle.StatusCategory
	}
	if desired != nil {
		if input.Destination == "" && input.DesiredStatus == "" {
			// The compatibility document always carries a status, including on
			// mutations that change something else entirely. Only a status that
			// differs from the current state's own projection is an assertion
			// about the workflow; anything else would make every edit look like
			// a transition request.
			status, category, err := v3Lifecycle(desired.Status)
			if err == nil && !strings.EqualFold(status, materializer.V2StatusFor(current.Status, current.StatusCategory)) {
				input.DesiredStatus, input.DesiredCategory = status, category
			}
		}
		if _, priority, present, err := priorityValues(current.Priority, desired.Priority); err == nil && present {
			value := priority
			input.Priority = &value
		}
		labels := append([]string(nil), desired.Labels...)
		input.Labels.CompatibilityLabels = &labels
	}
	for _, set := range deltaSets(delta) {
		if set.Field != protocol.TaskFieldLabelIDs {
			continue
		}
		if set.Set != nil {
			values := append([]string(nil), (*set.Set)...)
			input.Labels.Set = &values
		}
		input.Labels.Add = append(input.Labels.Add, set.Adds...)
		input.Labels.Remove = append(input.Labels.Remove, set.Removes...)
	}

	outcome, err := l.Workflow.Enforce(ctx, input)
	if err != nil || !outcome.Enforced {
		return workflowMutationOutcome{}, delta, err
	}
	if input.Create && (delta == nil || delta.Lifecycle == nil) && outcome.Decision.DestinationStateID != "" {
		// A task created in a workflow-required repository records the state it
		// starts in. Without it the task would carry only a legacy status, and
		// the next mutation would have no configured source to move from.
		if delta == nil {
			delta = &TaskProtocolDelta{}
		}
		delta.Lifecycle = &TaskLifecycleMutation{Action: materializer.LifecycleActionTransition}
	}
	if delta != nil && delta.Lifecycle != nil && outcome.Decision.DestinationStateID != "" {
		delta.Lifecycle.WorkflowStateID = outcome.Decision.DestinationStateID
		if strings.TrimSpace(delta.Lifecycle.Status) == "" {
			delta.Lifecycle.Status = outcome.Decision.DestinationStatus
		}
		if delta.Lifecycle.StatusCategory == "" {
			delta.Lifecycle.StatusCategory = outcome.Decision.DestinationCategory
		}
		if (outcome.Decision.StateChanged || input.Create) && desired != nil {
			category := outcome.Decision.DestinationCategory
			if category == protocol.StatusCompleted || category == protocol.StatusCanceled {
				// Closing runs review, quality, and close policy. A configured
				// state may not be a side door around them.
				return workflowMutationOutcome{}, delta, &WorkflowEnforcementError{
					Reason: workflow.ReasonTransitionDenied, Decision: outcome.Decision,
					Detail: fmt.Sprintf("state %q is %s; close the task through task/close so review and quality policy is enforced",
						outcome.Decision.DestinationStateID, category),
				}
			}
			// The compatibility document must describe the same state the V3
			// operation establishes, or the shadow-equivalence gate would refuse
			// a mutation the configuration allowed.
			status, statusErr := parseTaskStatusParam(materializer.V2StatusFor(delta.Lifecycle.Status, category))
			if statusErr != nil {
				return workflowMutationOutcome{}, delta, statusErr
			}
			desired.Status = status
			// Every transition into a started category re-stamps when work
			// started, and a state literally named "blocked" re-stamps when it
			// became blocked. The compatibility document has to say the same
			// thing, or the shadow-equivalence gate would refuse a transition
			// the configuration allowed.
			stamp := timestamppb.New(at.UTC().Truncate(time.Second))
			if category == protocol.StatusStarted {
				desired.StartedAt = stamp
			}
			if strings.EqualFold(delta.Lifecycle.Status, "blocked") {
				desired.BlockedAt = stamp
			}
		}
	}
	return outcome, delta, nil
}

func deltaSets(delta *TaskProtocolDelta) []protocol.TaskStringSetMutation {
	if delta == nil {
		return nil
	}
	return delta.Sets
}

// IndexstoreWorkflowPolicyModes adapts the coordination policy resolver to the
// narrow read enforcement needs.
type IndexstoreWorkflowPolicyModes struct {
	Resolver coordination.RepositoryPolicyResolver
}

func (m IndexstoreWorkflowPolicyModes) ResolveRevision(ctx context.Context, repository, eventID string) (coordination.ResolvedPolicy, error) {
	if m.Resolver == nil {
		return coordination.ResolvedPolicy{}, fmt.Errorf("repository policy resolver is unavailable")
	}
	return m.Resolver.ResolveRevision(ctx, repository, eventID)
}
