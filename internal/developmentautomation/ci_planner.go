package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/workflow"
)

const ciPlannerVersion = "ci-transition-v1"

type CITransitionRule struct {
	RequiredContexts     []string     `json:"required_contexts" yaml:"required_contexts"`
	Conclusion           CIConclusion `json:"conclusion" yaml:"conclusion"`
	TargetStateID        string       `json:"target_state_id" yaml:"target_state_id"`
	RequireDefaultBranch bool         `json:"require_default_branch" yaml:"require_default_branch"`
	RequireMergedPR      bool         `json:"require_merged_pr" yaml:"require_merged_pr"`
}

func (r *CITransitionRule) validate() error {
	if len(r.RequiredContexts) == 0 {
		return errors.New("required_contexts is required")
	}
	seen := map[string]bool{}
	for _, value := range r.RequiredContexts {
		if value == "" || value != strings.TrimSpace(value) {
			return errors.New("required context names must be exact non-empty strings")
		}
		for _, ch := range value {
			if ch < 0x20 || ch == 0x7f {
				return errors.New("required context contains a control character")
			}
		}
		if seen[value] {
			return fmt.Errorf("duplicate required context %q", value)
		}
		seen[value] = true
	}
	sort.Strings(r.RequiredContexts)
	switch r.Conclusion {
	case CIConclusionSuccess, CIConclusionFailure, CIConclusionCancelled:
	default:
		return errors.New("conclusion must be success, failure, or cancelled")
	}
	r.TargetStateID = strings.TrimSpace(r.TargetStateID)
	if r.TargetStateID == "" {
		return errors.New("target_state_id is required")
	}
	return nil
}

func ciRuleRevision(rules []CITransitionRule, scope string) string {
	parts := []string{ciPlannerVersion, scope}
	for _, r := range rules {
		parts = append(parts, string(r.Conclusion), r.TargetStateID, fmt.Sprint(r.RequireDefaultBranch), fmt.Sprint(r.RequireMergedPR))
		parts = append(parts, r.RequiredContexts...)
	}
	return framedDigest(parts...)
}

type CIPlanner struct {
	Rules         []CITransitionRule
	ScopeRevision string
	Snapshot      func(context.Context, Observation) (MagicWordSnapshot, error)
}

func (p *CIPlanner) PlannerID() string    { return "ci-transitions" }
func (p *CIPlanner) RuleRevision() string { return ciRuleRevision(p.Rules, p.ScopeRevision) }
func (p *CIPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		return "", false, err
	}
	if len(landing.CI) == 0 {
		return "", false, nil
	}
	parts := []string{ciAggregateVersion, observation.Reference.Revision, landing.Repository, landing.CommitSHA}
	for _, rule := range p.Rules {
		a := AggregateCI(CICommit{Repository: landing.Repository, SHA: landing.CommitSHA}, rule.RequiredContexts, landing.CI)
		parts = append(parts, a.Digest)
	}
	return framedDigest(parts...), true, nil
}
func (p *CIPlanner) PlanDecisions(ctx context.Context, observation Observation) ([]ActionDecision, error) {
	if p == nil || p.Snapshot == nil {
		return nil, errors.New("CI planner snapshot provider is required")
	}
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		return nil, err
	}
	snapshot, err := p.Snapshot(ctx, observation)
	if err != nil {
		return nil, err
	}
	incomplete := false
	for _, rule := range p.Rules {
		aggregate := AggregateCI(CICommit{Repository: landing.Repository, SHA: landing.CommitSHA}, rule.RequiredContexts, landing.CI)
		if aggregate.Quarantined() {
			return []ActionDecision{{Suppression: SuppressionCICollision}}, nil
		}
		if !aggregate.Complete {
			incomplete = true
			continue
		}
		if aggregate.Conclusion != rule.Conclusion {
			continue
		}
		decision, err := PlanCITransition(ctx, observation, aggregate, snapshot, rule)
		if err != nil {
			return nil, err
		}
		return []ActionDecision{decision}, nil
	}
	if incomplete {
		return []ActionDecision{{Suppression: SuppressionCIIncomplete}}, nil
	}
	return nil, nil
}

func PlanCITransition(ctx context.Context, observation Observation, aggregate CIAggregate, snapshot MagicWordSnapshot, rule CITransitionRule) (ActionDecision, error) {
	if err := ctx.Err(); err != nil {
		return ActionDecision{}, err
	}
	if aggregate.Quarantined() {
		return ActionDecision{Suppression: SuppressionCICollision}, nil
	}
	if !aggregate.Complete || aggregate.Conclusion != rule.Conclusion {
		return ActionDecision{Suppression: SuppressionCIIncomplete}, nil
	}
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		return ActionDecision{}, err
	}
	if rule.RequireDefaultBranch && !landing.DefaultBranchLanded {
		return ActionDecision{Suppression: SuppressionNotDefaultBranch}, nil
	}
	if rule.RequireMergedPR && (landing.PullRequest == nil || !landing.PullRequest.Merged || landing.PullRequest.MergedAt.IsZero()) && (landing.NIP34 == nil || !landing.NIP34.PullRequest || !landing.NIP34.Merged) {
		return ActionDecision{Suppression: SuppressionNotMerged}, nil
	}
	taskID, collision := associateCITask(landing, snapshot)
	if collision {
		return ActionDecision{Suppression: SuppressionAssociationCollision}, nil
	}
	if taskID == "" {
		return ActionDecision{Suppression: SuppressionAssociation}, nil
	}
	task, ok := resolvePlanningTask(snapshot, taskID)
	if !ok {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionTaskUnresolved}, nil
	}
	if taskTerminal(task.State) {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionTaskTerminal}, nil
	}
	record, code := resolvePlanningWorkflowRecord(snapshot, task)
	if code != "" {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: code}, nil
	}
	var target protocol.WorkflowStateDefinition
	found := false
	for _, state := range record.Configuration.States {
		if state.ID == rule.TargetStateID {
			target, found = state, true
			break
		}
	}
	if !found || target.Disabled || target.Category == protocol.StatusCanceled {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionTargetInvalid}, nil
	}
	if task.State.WorkflowStateID == target.ID && task.State.StatusCategory == target.Category {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionNoTransition}, nil
	}
	method, cli := "task/update", "task-update"
	if target.Category == protocol.StatusCompleted {
		method, cli = "task/close", "task-close"
	}
	evidence := taskEvidenceForMethod(snapshot, task, method)
	if !grantEligibleForMethod(snapshot, task, evidence, method) {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionGrantIneligible}, nil
	}
	decision := workflow.ValidateMutation(record.Configuration, workflow.MutationRequest{Task: task.State, DestinationStateID: target.ID}, workflow.ActorContext{Caller: evidence.GrantPrincipal, RootPrincipal: evidence.GrantPrincipal, Roles: append([]string(nil), evidence.GrantRoles...), WorkerIdentity: evidence.WorkerIdentity, ReviewerIdentity: evidence.ReviewerIdentity})
	if !decision.Allowed() {
		return ActionDecision{CanonicalTaskID: taskID, Suppression: SuppressionTransitionForbidden}, nil
	}
	params := map[string]any{"repo_addr": snapshot.Repository, "task_id": taskID, "base_event_id": task.Checkpoint, "workflow_state_id": target.ID}
	reason := ""
	if method == "task/close" {
		reason = boundedCIReason(landing, aggregate)
		params["close_reason"] = reason
	}
	key := "ci:" + framedDigest(ciPlannerVersion, aggregate.Digest, snapshot.Repository, taskID, task.Checkpoint, record.Coordinate, record.EventID, target.ID, method, evidence.PolicyEventID, evidence.GrantReference)
	action := PlannedAction{ActionKey: key, Source: observation.Reference, CLIOperation: cli, Method: method, Repository: snapshot.Repository, Params: params, TaskCheckpoint: task.Checkpoint, Workflow: record.Coordinate, WorkflowEventID: record.EventID, PolicyEventID: evidence.PolicyEventID, GrantReference: evidence.GrantReference, ExpectedLifecycle: &ExpectedLifecycleResult{WorkflowStateID: target.ID, Status: target.Name, StatusCategory: string(target.Category), Reason: reason}, CI: &CIActionEvidence{CommitSHA: aggregate.Commit.SHA, Digest: aggregate.Digest, Conclusion: aggregate.Conclusion, Observations: append([]CIObservation(nil), aggregate.Observations...)}}
	return ActionDecision{CanonicalTaskID: taskID, Action: &action}, nil
}

func boundedCIReason(landing LandingObservation, aggregate CIAggregate) string {
	providers := make([]string, 0)
	seen := map[string]bool{}
	for _, observation := range aggregate.Observations {
		if !seen[observation.Provider] {
			seen[observation.Provider] = true
			providers = append(providers, observation.Provider)
		}
	}
	sort.Strings(providers)
	identifier := "commit " + landing.CommitSHA
	if landing.PullRequest != nil {
		identifier = fmt.Sprintf("PR #%d", landing.PullRequest.Number)
	} else if landing.NIP34 != nil && landing.NIP34.PullRequest {
		identifier = "NIP-34 PR " + landing.NIP34.RootEventID
	}
	value := fmt.Sprintf("CI %s from %s for %s at merge %s", aggregate.Conclusion, strings.Join(providers, "+"), identifier, landing.CommitSHA)
	const limit = 240
	if len(value) > limit {
		value = value[:limit]
	}
	return value
}

func associateCITask(landing LandingObservation, snapshot MagicWordSnapshot) (string, bool) {
	body := landing.CommitMessage
	branch := ""
	if landing.PullRequest != nil {
		body, branch = landing.PullRequest.Body, landing.PullRequest.HeadBranch
	}
	if landing.NIP34 != nil && landing.NIP34.AssociationTrusted {
		if landing.NIP34.AssociationCollision {
			return "", true
		}
		if landing.NIP34.Body != "" {
			if body != "" && body != landing.NIP34.Body {
				return "", true
			}
			body = landing.NIP34.Body
		}
		if landing.NIP34.BranchName != "" {
			if branch != "" && branch != landing.NIP34.BranchName {
				return "", true
			}
			branch = landing.NIP34.BranchName
		}
	}
	catalog := newReferenceCatalog(func() []TaskReference {
		out := make([]TaskReference, 0, len(snapshot.Tasks))
		for _, task := range snapshot.Tasks {
			out = append(out, task.Reference)
		}
		return out
	}())
	ids := map[string]bool{}
	for _, raw := range parseMagicWordReferences(body) {
		resolved, ok := catalog.resolve(raw.Reference)
		if !ok {
			return "", true
		}
		ids[resolved.CanonicalTaskID] = true
	}
	if strings.HasPrefix(branch, generatedBranchPrefix) {
		parsed, err := ParseGeneratedBranch(branch)
		if err != nil {
			return "", true
		}
		matches := []string{}
		for _, task := range snapshot.Tasks {
			if branchIdentity8(snapshot.Repository, task.Reference.CanonicalTaskID) == parsed.Identity8 {
				matches = append(matches, task.Reference.CanonicalTaskID)
			}
		}
		if len(matches) != 1 {
			return "", true
		}
		ids[matches[0]] = true
	}
	if len(ids) != 1 {
		return "", len(ids) > 1
	}
	for id := range ids {
		return id, false
	}
	return "", false
}

func taskEvidenceForMethod(snapshot MagicWordSnapshot, task TaskPlanningRecord, method string) RepositoryEvidence {
	if task.EvidenceByMethod != nil {
		if evidence, ok := task.EvidenceByMethod[method]; ok {
			return evidence
		}
	}
	return taskEvidence(snapshot, task)
}

func grantEligibleForMethod(snapshot MagicWordSnapshot, task TaskPlanningRecord, evidence RepositoryEvidence, method string) bool {
	if !evidence.Complete || (method == "task/update" || method == "task/close") && !evidence.WorkflowRequired || evidence.Repository != snapshot.Repository || !strings.EqualFold(evidence.GrantState, "ACTIVE") || !contains(evidence.GrantMethods, method) || !contains(evidence.GrantRepositories, snapshot.Repository) || evidence.GrantReference != snapshot.ConfiguredGrantReference || strings.ToLower(evidence.GrantPrincipal) != strings.ToLower(snapshot.ConfiguredPrincipal) || strings.ToLower(evidence.Coordinator) != strings.ToLower(snapshot.ConfiguredCoordinator) {
		return false
	}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Name != method {
			continue
		}
		for _, held := range evidence.GrantRoles {
			for _, allowed := range descriptor.AllowedRoles {
				if held == string(allowed) {
					if allowed == taskfabric.RoleWorker {
						assignee := strings.TrimSpace(task.State.Assignee)
						return assignee != "" && (assignee == evidence.WorkerIdentity || assignee == evidence.GrantPrincipal)
					}
					return true
				}
			}
		}
	}
	return false
}
