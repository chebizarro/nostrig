package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const parentSuggestionRuleVersion = "parent-suggestion-v1"

type ParentSuggestionsConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
}

type TerminalChildRevision struct {
	CanonicalTaskID    string `json:"canonical_task_id"`
	TerminalRevisionID string `json:"terminal_revision_id"`
}

type ParentSuggestionEvidence struct {
	Marker             string                  `json:"marker"`
	TriggerActionKey   string                  `json:"trigger_action_key"`
	TriggerOperationID string                  `json:"trigger_operation_id"`
	Children           []TerminalChildRevision `json:"children"`
	AnyCanceled        bool                    `json:"any_canceled"`
}

type MaterializedParentNote struct {
	OperationID string `json:"operation_id"`
	Body        string `json:"body"`
}

type ParentHierarchyEvidence struct {
	Complete       bool
	PendingParents int
	ChildIDs       []string
}

type ParentPlanningSnapshot struct {
	Complete                 bool
	Generation               string
	Repository               string
	ConfiguredCoordinator    string
	ConfiguredPrincipal      string
	ConfiguredGrantReference string
	TriggeredChild           TaskPlanningRecord
	TriggeredChildFound      bool
	TriggeredChildReadable   bool
	Parent                   TaskPlanningRecord
	ParentFound              bool
	ParentReadable           bool
	Children                 []TaskPlanningRecord
	ChildrenComplete         bool
	ChildrenReadable         bool
	PendingParents           int
	Notes                    []MaterializedParentNote
}

type ParentPlanner struct {
	Config        ParentSuggestionsConfig
	ScopeRevision string
	Snapshot      func(context.Context, ActionRecord) (ParentPlanningSnapshot, error)
}

func (p *ParentPlanner) PlannerID() string { return "parent-suggestions" }
func (p *ParentPlanner) RuleRevision() string {
	return framedDigest(parentSuggestionRuleVersion, fmt.Sprint(p.Config.Enabled), p.ScopeRevision)
}
func (p *ParentPlanner) TriggerDigest(record ActionRecord) (string, bool, error) {
	if record.State != ActionMaterialized || (record.Action.Method != "task/update" && record.Action.Method != "task/close") {
		return "", false, nil
	}
	return framedDigest(record.Action.ActionKey, record.MaterializedEventID, record.Action.Repository, fmt.Sprint(record.Action.Params["task_id"]), record.Action.Method, record.Action.TaskCheckpoint), true, nil
}
func (p *ParentPlanner) PlanMaterialized(ctx context.Context, record ActionRecord) ([]ActionDecision, error) {
	if p == nil || p.Snapshot == nil {
		return nil, errors.New("parent planner snapshot provider is required")
	}
	snapshot, err := p.Snapshot(ctx, record)
	if err != nil {
		return nil, err
	}
	decision, err := PlanParentSuggestion(ctx, record, snapshot)
	if err != nil {
		return nil, err
	}
	return []ActionDecision{decision}, nil
}

func PlanParentSuggestion(ctx context.Context, trigger ActionRecord, snapshot ParentPlanningSnapshot) (ActionDecision, error) {
	if err := ctx.Err(); err != nil {
		return ActionDecision{}, err
	}
	if trigger.State != ActionMaterialized || (trigger.Action.Method != "task/update" && trigger.Action.Method != "task/close") || !lowerHex(trigger.MaterializedEventID, 64) {
		return ActionDecision{}, errors.New("parent suggestion requires an exact materialized child lifecycle operation")
	}
	childID := strings.TrimSpace(fmt.Sprint(trigger.Action.Params["task_id"]))
	if !snapshot.Complete || strings.TrimSpace(snapshot.Generation) == "" || snapshot.Repository != trigger.Action.Repository {
		return ActionDecision{CanonicalTaskID: childID, Suppression: SuppressionParentHierarchyIncomplete}, nil
	}
	if !snapshot.TriggeredChildFound || !snapshot.TriggeredChildReadable || !snapshot.TriggeredChild.Complete || snapshot.TriggeredChild.State.ID != childID {
		return ActionDecision{CanonicalTaskID: childID, Suppression: SuppressionParentUnresolved}, nil
	}
	parentID, err := canonicalParentID(snapshot.TriggeredChild.State)
	if err != nil {
		return ActionDecision{}, err
	}
	if parentID == "" {
		return ActionDecision{CanonicalTaskID: childID, Suppression: SuppressionParentUnassociated}, nil
	}
	if !snapshot.ParentFound || !snapshot.ParentReadable || !snapshot.Parent.Complete || snapshot.Parent.State.ID != parentID {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentUnresolved}, nil
	}
	readScope := MagicWordSnapshot{Repository: snapshot.Repository, ConfiguredCoordinator: snapshot.ConfiguredCoordinator, ConfiguredPrincipal: snapshot.ConfiguredPrincipal, ConfiguredGrantReference: snapshot.ConfiguredGrantReference}
	if !grantEligibleForMethod(readScope, snapshot.Parent, taskEvidenceForMethod(readScope, snapshot.Parent, "task/get"), "task/get") {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
	}
	if !snapshot.Parent.State.StatusCategory.Valid() {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
	}
	if snapshot.Parent.State.DeletedAt != nil || snapshot.Parent.State.ArchivedAt != nil || taskTerminal(snapshot.Parent.State) {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentTerminal}, nil
	}
	if !snapshot.ChildrenComplete || !snapshot.ChildrenReadable || snapshot.PendingParents != 0 {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
	}
	if len(snapshot.Children) == 0 {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentNoChildren}, nil
	}
	seen := map[string]bool{}
	children := make([]TerminalChildRevision, 0, len(snapshot.Children))
	anyCanceled := false
	for _, child := range snapshot.Children {
		id := strings.TrimSpace(child.State.ID)
		if id == "" || seen[id] {
			return ActionDecision{}, errors.New("parent child set contains a missing or duplicate canonical task ID")
		}
		seen[id] = true
		linked, err := canonicalParentID(child.State)
		if err != nil || linked != parentID {
			if err != nil {
				return ActionDecision{}, err
			}
			return ActionDecision{}, errors.New("parent child set contains a mismatched parent link")
		}
		if !child.Complete || !grantEligibleForMethod(readScope, child, taskEvidenceForMethod(readScope, child, "task/get"), "task/get") {
			return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
		}
		if child.State.DeletedAt != nil {
			continue
		}
		if !child.State.StatusCategory.Valid() {
			return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
		}
		if !taskTerminal(child.State) {
			return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentChildrenOpen}, nil
		}
		if !lowerHex(child.Checkpoint, 64) {
			return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
		}
		if child.State.StatusCategory == protocol.StatusCanceled {
			anyCanceled = true
		}
		children = append(children, TerminalChildRevision{CanonicalTaskID: id, TerminalRevisionID: child.Checkpoint})
	}
	if len(children) == 0 {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentNoChildren}, nil
	}
	sort.Slice(children, func(i, j int) bool {
		if children[i].CanonicalTaskID != children[j].CanonicalTaskID {
			return children[i].CanonicalTaskID < children[j].CanonicalTaskID
		}
		return children[i].TerminalRevisionID < children[j].TerminalRevisionID
	})
	actionKey := parentSuggestionActionKey(snapshot.Repository, parentID, children)
	marker := "<!-- manifest-automation:v1 action=" + actionKey + " -->"
	for _, note := range snapshot.Notes {
		if strings.Contains(note.Body, marker) {
			return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentAlreadySuggested}, nil
		}
	}
	if !lowerHex(snapshot.Parent.Checkpoint, 64) {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionParentHierarchyIncomplete}, nil
	}
	evidence := taskEvidenceForMethod(readScope, snapshot.Parent, "task/note-add")
	if !grantEligibleForMethod(readScope, snapshot.Parent, evidence, "task/note-add") {
		return ActionDecision{CanonicalTaskID: parentID, Suppression: SuppressionGrantIneligible}, nil
	}
	body := parentSuggestionBody(anyCanceled, children, marker)
	action := PlannedAction{ActionKey: actionKey, Source: trigger.Action.Source, CLIOperation: "task-note-add", Method: "task/note-add", Repository: snapshot.Repository,
		Params: map[string]any{"repo_addr": snapshot.Repository, "task_id": parentID, "base_event_id": snapshot.Parent.Checkpoint, "body": body, "format": "plain"}, TaskCheckpoint: snapshot.Parent.Checkpoint,
		PolicyEventID: evidence.PolicyEventID, GrantReference: evidence.GrantReference,
		ParentSuggestion: &ParentSuggestionEvidence{Marker: marker, TriggerActionKey: trigger.Action.ActionKey, TriggerOperationID: trigger.MaterializedEventID, Children: append([]TerminalChildRevision(nil), children...), AnyCanceled: anyCanceled}}
	return ActionDecision{CanonicalTaskID: parentID, Action: &action}, nil
}

func validateParentSuggestionAction(action PlannedAction) error {
	evidence := action.ParentSuggestion
	if action.Method != "task/note-add" || action.CLIOperation != "task-note-add" || evidence == nil {
		return errors.New("parent suggestion must use task/note-add")
	}
	if action.Workflow != "" || action.WorkflowEventID != "" || action.ExpectedLifecycle != nil || action.CI != nil || len(evidence.Children) == 0 {
		return errors.New("parent suggestion contains incompatible automation evidence")
	}
	parentID := strings.TrimSpace(fmt.Sprint(action.Params["task_id"]))
	children := append([]TerminalChildRevision(nil), evidence.Children...)
	for i, child := range children {
		if strings.TrimSpace(child.CanonicalTaskID) == "" || !lowerHex(child.TerminalRevisionID, 64) || i > 0 && children[i-1].CanonicalTaskID >= child.CanonicalTaskID {
			return errors.New("parent suggestion child evidence is not canonical")
		}
	}
	key := parentSuggestionActionKey(action.Repository, parentID, children)
	marker := "<!-- manifest-automation:v1 action=" + key + " -->"
	body := parentSuggestionBody(evidence.AnyCanceled, children, marker)
	if action.ActionKey != key || evidence.Marker != marker || fmt.Sprint(action.Params["repo_addr"]) != action.Repository || fmt.Sprint(action.Params["base_event_id"]) != action.TaskCheckpoint || fmt.Sprint(action.Params["body"]) != body || fmt.Sprint(action.Params["format"]) != "plain" {
		return errors.New("parent suggestion action does not match its evidence")
	}
	return nil
}

func canonicalParentID(task protocol.TaskStateV3) (string, error) {
	parent, legacy := strings.TrimSpace(task.ParentID), strings.TrimSpace(task.Epic)
	if parent != "" && legacy != "" && parent != legacy {
		return "", errors.New("task parent identifiers disagree")
	}
	if parent != "" {
		return parent, nil
	}
	return legacy, nil
}

func parentSuggestionActionKey(repository, parentID string, children []TerminalChildRevision) string {
	parts := []string{parentSuggestionRuleVersion, repository, parentID}
	for _, child := range children {
		parts = append(parts, child.CanonicalTaskID, child.TerminalRevisionID)
	}
	return "parent:" + framedDigest(parts...)
}

func parentSuggestionBody(anyCanceled bool, children []TerminalChildRevision, marker string) string {
	heading := "All nondeleted children are completed. Suggest completing this parent."
	if anyCanceled {
		heading = "At least one nondeleted child is canceled. Suggest reviewing this parent."
	}
	var b strings.Builder
	b.WriteString(heading)
	b.WriteString("\n\nTerminal child evidence:\n")
	for _, child := range children {
		fmt.Fprintf(&b, "- %s %s\n", child.CanonicalTaskID, child.TerminalRevisionID)
	}
	b.WriteString(marker)
	return b.String()
}
