package developmentautomation

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const magicWordRuleVersion = "magic-words-v1"

// SuppressionCode is the closed, stable refusal vocabulary for magic-word
// lifecycle planning.
type SuppressionCode string

const (
	SuppressionNotMerged                 SuppressionCode = "not-merged"
	SuppressionNotDefaultBranch          SuppressionCode = "not-default-branch"
	SuppressionTaskUnresolved            SuppressionCode = "task-unresolved"
	SuppressionTaskTerminal              SuppressionCode = "task-terminal"
	SuppressionWorkflowIncomplete        SuppressionCode = "workflow-incomplete"
	SuppressionTransitionForbidden       SuppressionCode = "transition-forbidden"
	SuppressionGrantIneligible           SuppressionCode = "grant-ineligible"
	SuppressionCIIncomplete              SuppressionCode = "ci-incomplete"
	SuppressionCICollision               SuppressionCode = "ci-collision"
	SuppressionAssociation               SuppressionCode = "association-unresolved"
	SuppressionAssociationCollision      SuppressionCode = "association-collision"
	SuppressionTargetInvalid             SuppressionCode = "target-invalid"
	SuppressionNoTransition              SuppressionCode = "no-transition"
	SuppressionParentUnassociated        SuppressionCode = "parent-unassociated"
	SuppressionParentUnresolved          SuppressionCode = "parent-unresolved"
	SuppressionParentTerminal            SuppressionCode = "parent-terminal"
	SuppressionParentHierarchyIncomplete SuppressionCode = "parent-hierarchy-incomplete"
	SuppressionParentNoChildren          SuppressionCode = "parent-no-children"
	SuppressionParentChildrenOpen        SuppressionCode = "parent-children-open"
	SuppressionParentAlreadySuggested    SuppressionCode = "parent-already-suggested"
)

// ActionDecision contains exactly one planned action or one stable suppression.
type ActionDecision struct {
	Reference       string          `json:"reference,omitempty"`
	CanonicalTaskID string          `json:"canonical_task_id,omitempty"`
	Action          *PlannedAction  `json:"planned_action,omitempty"`
	Suppression     SuppressionCode `json:"suppression,omitempty"`
}

// MagicWordsConfig enables lifecycle directives and selects an exact completed
// state ID for workflow configurations that expose more than one enabled choice.
type MagicWordsConfig struct {
	Enabled               bool              `json:"enabled" yaml:"enabled"`
	TargetStateByWorkflow map[string]string `json:"magic_word_target_state,omitempty" yaml:"magic_word_target_state,omitempty"`
	ScopeRevision         string            `json:"-" yaml:"-"`
}

func (c *MagicWordsConfig) validate() error {
	if c.TargetStateByWorkflow == nil {
		c.TargetStateByWorkflow = map[string]string{}
		return nil
	}
	clean := make(map[string]string, len(c.TargetStateByWorkflow))
	for workflow, state := range c.TargetStateByWorkflow {
		workflow, state = strings.TrimSpace(workflow), strings.TrimSpace(state)
		if workflow == "" || state == "" {
			return errors.New("magic_words.magic_word_target_state requires non-empty workflow and state IDs")
		}
		if _, duplicate := clean[workflow]; duplicate {
			return fmt.Errorf("duplicate magic-word workflow target %q", workflow)
		}
		clean[workflow] = state
	}
	c.TargetStateByWorkflow = clean
	return nil
}

// MagicWordSnapshot is one complete local projection generation. Tasks,
// workflows, and grant evidence must all have been read in the same transaction.
type MagicWordSnapshot struct {
	Complete                 bool                                `json:"complete"`
	Generation               string                              `json:"generation"`
	Repository               string                              `json:"repository"`
	Tasks                    []TaskPlanningRecord                `json:"tasks"`
	Workflows                []WorkflowPlanningRecord            `json:"workflows"`
	Evidence                 RepositoryEvidence                  `json:"evidence"`
	ConfiguredCoordinator    string                              `json:"configured_coordinator,omitempty"`
	ConfiguredPrincipal      string                              `json:"configured_principal,omitempty"`
	ConfiguredGrantReference string                              `json:"configured_grant_reference,omitempty"`
	NotesByTask              map[string][]MaterializedParentNote `json:"notes_by_task,omitempty"`
	HierarchyByParent        map[string]ParentHierarchyEvidence  `json:"hierarchy_by_parent,omitempty"`
}

// MagicWordPlanner adapts the pure planner to the watcher. Snapshot must read
// all planning facts from one complete local transaction.
type MagicWordPlanner struct {
	References []TaskReference
	Config     MagicWordsConfig
	Snapshot   func(context.Context, Observation) (MagicWordSnapshot, error)
}

func (p *MagicWordPlanner) PlannerID() string { return "magic-words" }

func (p *MagicWordPlanner) RuleRevision() string { return magicWordRuleRevision(p.Config) }

func (p *MagicWordPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		return "", false, err
	}
	body := landing.CommitMessage
	if landing.PullRequest != nil {
		body = landing.PullRequest.Body
	}
	if landing.NIP34 != nil && landing.NIP34.Body != "" {
		body = landing.NIP34.Body
	}
	if len(parseMagicWordReferences(body)) == 0 {
		return "", false, nil
	}
	return observation.Reference.Revision, true, nil
}

func (p *MagicWordPlanner) PlanDecisions(ctx context.Context, observation Observation) ([]ActionDecision, error) {
	if p == nil || p.Snapshot == nil {
		return nil, errors.New("magic-word planner snapshot provider is required")
	}
	snapshot, err := p.Snapshot(ctx, observation)
	if err != nil {
		return nil, err
	}
	references := p.References
	if len(references) == 0 {
		references = make([]TaskReference, 0, len(snapshot.Tasks))
		for _, task := range snapshot.Tasks {
			references = append(references, task.Reference)
		}
	}
	return PlanMagicWordActions(ctx, observation, references, snapshot, p.Config)
}

// PlanMagicWordActions is pure. It neither signs nor publishes and plans only
// facts already proven to have landed on the configured default branch.
func PlanMagicWordActions(ctx context.Context, observation Observation, refs []TaskReference, snapshot MagicWordSnapshot, config MagicWordsConfig) ([]ActionDecision, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		return nil, fmt.Errorf("decode landing observation: %w", err)
	}
	body, gate := directiveBody(landing)
	rawDirectives := parseMagicWordReferences(body)
	if len(rawDirectives) == 0 {
		return nil, nil
	}
	catalog := newReferenceCatalog(refs)
	seenResolved, seenUnresolved := map[string]bool{}, map[string]bool{}
	decisions := make([]ActionDecision, 0, len(rawDirectives))
	for _, raw := range rawDirectives {
		resolved, ok := catalog.resolve(raw.Reference)
		if !ok {
			key := asciiLower(raw.Reference)
			if !seenUnresolved[key] {
				seenUnresolved[key] = true
				decisions = append(decisions, ActionDecision{Reference: raw.Reference, Suppression: SuppressionTaskUnresolved})
			}
			continue
		}
		if seenResolved[resolved.CanonicalTaskID] {
			continue
		}
		seenResolved[resolved.CanonicalTaskID] = true
		decision := ActionDecision{Reference: resolved.Reference, CanonicalTaskID: resolved.CanonicalTaskID}
		if !config.Enabled {
			decision.Suppression = SuppressionGrantIneligible
		} else if gate != "" {
			decision.Suppression = gate
		} else if !snapshot.Complete || strings.TrimSpace(snapshot.Generation) == "" || snapshot.Repository != landingRepository(snapshot, landing) {
			decision.Suppression = SuppressionWorkflowIncomplete
		} else if task, ok := resolvePlanningTask(snapshot, resolved.CanonicalTaskID); !ok {
			decision.Suppression = SuppressionTaskUnresolved
		} else if taskTerminal(task.State) {
			decision.Suppression = SuppressionTaskTerminal
		} else if !grantEligible(snapshot, task) {
			decision.Suppression = SuppressionGrantIneligible
		} else if workflowRecord, target, code := resolvePlanningWorkflow(snapshot, task, config); code != "" {
			decision.Suppression = code
		} else {
			action := plannedMagicWordAction(observation, landing, snapshot, task, workflowRecord, target.ID, config)
			decision.Action = &action
		}
		decisions = append(decisions, decision)
	}
	return decisions, nil
}

func asciiLower(value string) string {
	bytes := []byte(value)
	for i := range bytes {
		if bytes[i] >= 'A' && bytes[i] <= 'Z' {
			bytes[i] += 'a' - 'A'
		}
	}
	return string(bytes)
}

func landingRepository(snapshot MagicWordSnapshot, landing LandingObservation) string {
	if strings.TrimSpace(landing.Repository) != "" {
		return strings.TrimSpace(landing.Repository)
	}
	return snapshot.Repository
}

func directiveBody(landing LandingObservation) (string, SuppressionCode) {
	if landing.PullRequest != nil {
		if !landing.PullRequest.Merged || landing.PullRequest.MergedAt.IsZero() {
			return landing.PullRequest.Body, SuppressionNotMerged
		}
		if !landing.DefaultBranchLanded || landing.PullRequest.BaseBranch != landing.DefaultBranch {
			return landing.PullRequest.Body, SuppressionNotDefaultBranch
		}
		return landing.PullRequest.Body, ""
	}
	if landing.NIP34 != nil && landing.NIP34.RootEventID != "" {
		if landing.NIP34.PullRequest && !landing.NIP34.Merged {
			return landing.NIP34.Body, SuppressionNotMerged
		}
		if !landing.DefaultBranchLanded {
			return landing.NIP34.Body, SuppressionNotDefaultBranch
		}
		return landing.NIP34.Body, ""
	}
	if !landing.DefaultBranchLanded {
		return landing.CommitMessage, SuppressionNotDefaultBranch
	}
	return landing.CommitMessage, ""
}

func taskEvidence(snapshot MagicWordSnapshot, task TaskPlanningRecord) RepositoryEvidence {
	if strings.TrimSpace(task.Evidence.Repository) != "" {
		return task.Evidence
	}
	return snapshot.Evidence
}

func grantEligible(snapshot MagicWordSnapshot, task TaskPlanningRecord) bool {
	evidence, repository := taskEvidence(snapshot, task), snapshot.Repository
	if !evidence.Complete || !evidence.WorkflowRequired || evidence.Repository != repository || !strings.EqualFold(strings.TrimSpace(evidence.GrantState), "ACTIVE") ||
		strings.TrimSpace(evidence.GrantReference) == "" || strings.TrimSpace(evidence.GrantPrincipal) == "" ||
		!contains(evidence.GrantMethods, "task/close") || !contains(evidence.GrantRepositories, repository) {
		return false
	}
	if snapshot.ConfiguredCoordinator != "" && strings.ToLower(strings.TrimSpace(evidence.Coordinator)) != strings.ToLower(strings.TrimSpace(snapshot.ConfiguredCoordinator)) {
		return false
	}
	if snapshot.ConfiguredPrincipal != "" && strings.ToLower(strings.TrimSpace(evidence.GrantPrincipal)) != strings.ToLower(strings.TrimSpace(snapshot.ConfiguredPrincipal)) {
		return false
	}
	if snapshot.ConfiguredGrantReference != "" && evidence.GrantReference != snapshot.ConfiguredGrantReference {
		return false
	}
	workerAllowed := false
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Name != "task/close" {
			continue
		}
		for _, held := range evidence.GrantRoles {
			for _, allowed := range descriptor.AllowedRoles {
				if strings.TrimSpace(held) != string(allowed) {
					continue
				}
				if allowed != taskfabric.RoleWorker {
					return true
				}
				workerAllowed = true
			}
		}
	}
	if !workerAllowed {
		return false
	}
	assignee := strings.TrimSpace(task.State.Assignee)
	return assignee != "" && (assignee == strings.TrimSpace(evidence.WorkerIdentity) || assignee == strings.TrimSpace(evidence.GrantPrincipal))
}

func plannedMagicWordAction(observation Observation, landing LandingObservation, snapshot MagicWordSnapshot, task TaskPlanningRecord, workflowRecord WorkflowPlanningRecord, target string, config MagicWordsConfig) PlannedAction {
	ruleRevision := magicWordRuleRevision(config)
	evidence := taskEvidence(snapshot, task)
	key := magicWordActionKey(ruleRevision, string(observation.LogicalKey), task.State.ID, observation.Reference.Revision, workflowRecord.EventID, target, task.Checkpoint, evidence.PolicyEventID, evidence.GrantReference)
	params := map[string]any{
		"repo_addr": snapshot.Repository, "task_id": task.State.ID, "base_event_id": task.Checkpoint,
		"workflow_state_id": target, "close_reason": boundedCloseReason(landing),
	}
	return PlannedAction{ActionKey: key, Source: observation.Reference, CLIOperation: "task-close", Method: "task/close", Repository: snapshot.Repository,
		Params: params, TaskCheckpoint: task.Checkpoint, Workflow: workflowRecord.Coordinate, WorkflowEventID: workflowRecord.EventID,
		PolicyEventID: evidence.PolicyEventID, GrantReference: evidence.GrantReference}
}

func magicWordRuleRevision(config MagicWordsConfig) string {
	keys := make([]string, 0, len(config.TargetStateByWorkflow))
	for key := range config.TargetStateByWorkflow {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := []string{magicWordRuleVersion, fmt.Sprint(config.Enabled), config.ScopeRevision}
	for _, key := range keys {
		parts = append(parts, key, config.TargetStateByWorkflow[key])
	}
	return framedDigest(parts...)
}

func magicWordActionKey(parts ...string) string { return "magic:" + framedDigest(parts...) }
func framedDigest(parts ...string) string {
	h := sha256.New()
	var frame [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(frame[:], uint64(len([]byte(part))))
		_, _ = h.Write(frame[:])
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func boundedCloseReason(landing LandingObservation) string {
	provider, identifier := "source", "commit "+landing.CommitSHA
	if landing.Provider == "gitea" {
		provider = "Gitea/Forgejo"
	} else if landing.Provider == "nip34" {
		provider = "NIP-34"
	}
	if landing.PullRequest != nil {
		provider, identifier = "Gitea/Forgejo", fmt.Sprintf("PR #%d", landing.PullRequest.Number)
	} else if landing.NIP34 != nil && landing.NIP34.RootEventID != "" {
		provider, identifier = "NIP-34", "event "+landing.NIP34.RootEventID
	}
	value := fmt.Sprintf("Completed by %s %s at merge %s", provider, identifier, landing.CommitSHA)
	const limit = 240
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
