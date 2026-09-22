package protocol

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Workflow configuration is the team-configurable presentation of the fixed
// task vocabulary. It never introduces a second status-category vocabulary:
// every configured state maps to exactly one of the six frozen
// StatusCategory values, and every configured priority is one of the canonical
// numeric P0-P4 levels. Everything a configuration adds - display names, legal
// transition edges, actor requirements, and label groups - constrains an
// authorized mutation; none of it changes how a checkpoint materializes.
const SchemaWorkflowConfigurationV1 = "manifest.workflow-configuration.v1"

// WorkflowConfigurationEntityID is the fixed entity id of a workflow
// configuration. One scope holds exactly one current configuration, so the id
// is a constant rather than a caller-chosen name: two independently writable
// configurations for one scope would have no deterministic precedence.
const WorkflowConfigurationEntityID = "current"

// Frozen workflow bounds. A configuration is read on the mutation path, so it
// is deliberately small enough to hold, compare, and digest cheaply.
const (
	MaxWorkflowStates            = 64
	MaxWorkflowTransitions       = 512
	MaxWorkflowLabels            = 512
	MaxWorkflowLabelGroups       = 64
	MaxWorkflowLabelsPerGroup    = 128
	MaxWorkflowActorRequirements = 8
	MaxWorkflowIdentifierBytes   = MaxTeamPolicyIdentifierBytes
	MaxWorkflowDisplayNameBytes  = MaxTeamPolicyDisplayNameBytes
	// WorkflowPriorityLevels is the exact number of canonical priority levels.
	// A configuration renames P0-P4; it can neither add a level nor drop one,
	// because the stored value is a number and every number must render.
	WorkflowPriorityLevels = 5
	// MaxWorkflowPriorityValue is the highest canonical priority value.
	MaxWorkflowPriorityValue = WorkflowPriorityLevels - 1
)

// WorkflowActorRequirement is the closed vocabulary of additional actor
// conditions a transition edge may demand. Each value narrows: it is ANDed with
// the registry role check, the signed grant scopes, the local narrowing
// overlay, and the materializer's protected-transition capability. No value
// here can make a protected lifecycle action ordinary.
type WorkflowActorRequirement string

const (
	// WorkflowActorAnyAuthorized adds no condition beyond method authority.
	WorkflowActorAnyAuthorized WorkflowActorRequirement = "any-authorized"
	// WorkflowActorAssignedWorker requires the caller's effective worker
	// identity to be the task's current assignee.
	WorkflowActorAssignedWorker WorkflowActorRequirement = "assigned-worker"
	// WorkflowActorReviewer requires reviewer authority.
	WorkflowActorReviewer WorkflowActorRequirement = "reviewer"
	// WorkflowActorMaintainer requires maintainer-or-above authority.
	WorkflowActorMaintainer WorkflowActorRequirement = "maintainer"
	// WorkflowActorCoordinator requires the coordination capability the
	// immutable authorization decision carries.
	WorkflowActorCoordinator WorkflowActorRequirement = "coordinator"
)

var workflowActorRequirements = map[WorkflowActorRequirement]struct{}{
	WorkflowActorAnyAuthorized: {}, WorkflowActorAssignedWorker: {},
	WorkflowActorReviewer: {}, WorkflowActorMaintainer: {}, WorkflowActorCoordinator: {},
}

func (r WorkflowActorRequirement) Valid() bool {
	_, ok := workflowActorRequirements[r]
	return ok
}

// WorkflowActorRequirements returns the complete sorted vocabulary so consumers
// and documentation can be checked against it rather than a hand-kept copy.
func WorkflowActorRequirements() []WorkflowActorRequirement {
	out := make([]WorkflowActorRequirement, 0, len(workflowActorRequirements))
	for requirement := range workflowActorRequirements {
		out = append(out, requirement)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// WorkflowStateDefinition is one configured workflow state. Its ID is the
// stable identity checkpoints record in TaskStateV3.WorkflowStateID; its
// Category is the frozen category the same checkpoint derives. Both are
// immutable across revisions so a later revision cannot silently restate what
// existing task data meant.
type WorkflowStateDefinition struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Category StatusCategory `json:"category"`
	Disabled bool           `json:"disabled,omitempty"`
}

// WorkflowPriorityDefinition is the display metadata of one canonical priority
// level. Value is the stored number; Name and Alias are presentation only and
// are never accepted as mutation input.
type WorkflowPriorityDefinition struct {
	Value int32  `json:"value"`
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
}

// WorkflowLabelDefinition is one configured label. CompatibilityLabel is the
// immutable V2/bd string this label mirrors into the compatibility label set,
// so a configured label and its legacy spelling can never diverge.
type WorkflowLabelDefinition struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	CompatibilityLabel string `json:"compatibility_label"`
	Disabled           bool   `json:"disabled,omitempty"`
}

// WorkflowLabelGroup declares a mutually exclusive set of labels. Groups are
// disjoint: a label that belonged to two groups could be required by one and
// excluded by the other, and no batch could satisfy both.
type WorkflowLabelGroup struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	LabelIDs    []string `json:"label_ids"`
	RequiredOne bool     `json:"required_one,omitempty"`
}

// WorkflowTransition is one legal edge of the configured state graph. Actors is
// an OR within the configuration: any listed requirement may be satisfied.
type WorkflowTransition struct {
	FromStateID string                     `json:"from_state_id"`
	ToStateID   string                     `json:"to_state_id"`
	Actors      []WorkflowActorRequirement `json:"actors"`
}

// WorkflowConfigurationV1 is the typed payload of a kind-30910
// workflow-configuration entity.
//
// Repository is the anchor repository whose policy revision authorizes the
// configuration. Team, when present, is the exact team coordinate this
// configuration governs; a configuration is scoped either to a repository or to
// one team, never merged across both.
type WorkflowConfigurationV1 struct {
	Schema          string                       `json:"schema"`
	Repository      string                       `json:"repository"`
	Team            string                       `json:"team,omitempty"`
	Policy          string                       `json:"policy"`
	PolicyEventID   string                       `json:"policy_event_id"`
	PreviousEventID string                       `json:"previous_event_id,omitempty"`
	InitialStateID  string                       `json:"initial_state_id"`
	States          []WorkflowStateDefinition    `json:"states"`
	Priorities      []WorkflowPriorityDefinition `json:"priorities"`
	Labels          []WorkflowLabelDefinition    `json:"labels,omitempty"`
	LabelGroups     []WorkflowLabelGroup         `json:"label_groups,omitempty"`
	Transitions     []WorkflowTransition         `json:"transitions,omitempty"`
}

// WorkflowConfigurationScope returns the canonical entity scope for a
// repository/team pair. A task naming a team is governed by that team's
// configuration; a task naming no team is governed by its repository's. There
// is exactly one scope per task, so no precedence rule is needed and no merge
// is possible.
func WorkflowConfigurationScope(repository, team string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("workflow repository: %w", err)
	}
	if strings.TrimSpace(team) == "" {
		return repository, nil
	}
	anchor, err := TeamAnchorRepository(team)
	if err != nil {
		return "", fmt.Errorf("workflow team: %w", err)
	}
	if anchor != repository {
		return "", fmt.Errorf("workflow team is not anchored in repository %s", repository)
	}
	return team, nil
}

// WorkflowConfigurationAnchor decomposes a workflow scope into the repository
// it is anchored in and the team it governs, if any.
func WorkflowConfigurationAnchor(scope string) (repository, team string, err error) {
	kind, err := coordinateKind(scope)
	if err != nil {
		return "", "", fmt.Errorf("workflow scope: %w", err)
	}
	switch kind {
	case KindRepositoryAnnouncement:
		return scope, "", nil
	case KindCollaborationEntity:
		anchor, anchorErr := TeamAnchorRepository(scope)
		if anchorErr != nil {
			return "", "", fmt.Errorf("workflow scope: %w", anchorErr)
		}
		return anchor, scope, nil
	default:
		return "", "", fmt.Errorf("workflow scope must be a repository or team coordinate")
	}
}

// WorkflowConfigurationDValue builds workflow:<encoded-scope>:current.
func WorkflowConfigurationDValue(scope string) (string, error) {
	if _, _, err := WorkflowConfigurationAnchor(scope); err != nil {
		return "", err
	}
	return EntityDValue(EntityWorkflowConfiguration, scope, WorkflowConfigurationEntityID)
}

// WorkflowConfigurationCoordinate builds the addressable kind-30910 coordinate
// of one author's workflow configuration for a scope.
func WorkflowConfigurationCoordinate(author, scope string) (string, error) {
	if _, _, err := WorkflowConfigurationAnchor(scope); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityWorkflowConfiguration, author, scope, WorkflowConfigurationEntityID)
}

// ParseWorkflowConfigurationCoordinate decomposes a workflow-configuration
// coordinate into its scope, anchor repository, and governed team.
func ParseWorkflowConfigurationCoordinate(coordinate string) (scope, repository, team string, err error) {
	_, scope, id, err := parseEntityCoordinate(coordinate, EntityWorkflowConfiguration)
	if err != nil {
		return "", "", "", err
	}
	if id != WorkflowConfigurationEntityID {
		return "", "", "", fmt.Errorf("workflow configuration coordinate id must be %q", WorkflowConfigurationEntityID)
	}
	repository, team, err = WorkflowConfigurationAnchor(scope)
	if err != nil {
		return "", "", "", err
	}
	return scope, repository, team, nil
}

// CanonicalWorkflowConfigurationV1 validates a configuration and returns its
// canonical form: every collection sorted by its stable identity and every
// empty collection normalized to absent.
func CanonicalWorkflowConfigurationV1(input WorkflowConfigurationV1) (WorkflowConfigurationV1, error) {
	payload := input
	if payload.Schema != SchemaWorkflowConfigurationV1 {
		return WorkflowConfigurationV1{}, fmt.Errorf("workflow configuration schema must be %s", SchemaWorkflowConfigurationV1)
	}
	if _, err := WorkflowConfigurationScope(payload.Repository, payload.Team); err != nil {
		return WorkflowConfigurationV1{}, err
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return WorkflowConfigurationV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return WorkflowConfigurationV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return WorkflowConfigurationV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}

	states, err := canonicalWorkflowStates(payload.States)
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	payload.States = states

	priorities, err := canonicalWorkflowPriorities(payload.Priorities)
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	payload.Priorities = priorities

	labels, err := canonicalWorkflowLabels(payload.Labels)
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	payload.Labels = labels

	groups, err := canonicalWorkflowLabelGroups(payload.LabelGroups, labels)
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	payload.LabelGroups = groups

	transitions, err := canonicalWorkflowTransitions(payload.Transitions, states)
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	payload.Transitions = transitions

	state, found := workflowState(states, payload.InitialStateID)
	if !found {
		return WorkflowConfigurationV1{}, fmt.Errorf("initial_state_id %q is not a configured state", payload.InitialStateID)
	}
	if state.Disabled {
		return WorkflowConfigurationV1{}, fmt.Errorf("initial_state_id %q is disabled", payload.InitialStateID)
	}
	return payload, nil
}

// ValidateWorkflowConfiguration reports whether a configuration is valid and
// already canonically ordered. The wire form is required to be canonical so one
// configuration has one encoding, and so a projection digest means the same
// thing to every reader.
func ValidateWorkflowConfiguration(payload WorkflowConfigurationV1) error {
	canonical, err := CanonicalWorkflowConfigurationV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("workflow configuration is not canonically ordered")
	}
	return nil
}

// ValidateWorkflowRevisionSuccession enforces the cross-revision invariants a
// new configuration must satisfy against the revision it replaces.
//
// State identities and their categories, and label identities and their
// compatibility spellings, are immutable and may not be removed: existing
// checkpoints already record them, so redefining or dropping one would change
// what settled task data means. Retiring a state or label is expressed by
// disabling it.
func ValidateWorkflowRevisionSuccession(previous, next WorkflowConfigurationV1) error {
	if previous.Repository != next.Repository || previous.Team != next.Team {
		return fmt.Errorf("workflow revision changes its scope")
	}
	for _, state := range previous.States {
		successor, found := workflowState(next.States, state.ID)
		if !found {
			return fmt.Errorf("workflow revision removes state %q; disable it instead", state.ID)
		}
		if successor.Category != state.Category {
			return fmt.Errorf("workflow revision changes the category of state %q", state.ID)
		}
	}
	for _, label := range previous.Labels {
		successor, found := workflowLabel(next.Labels, label.ID)
		if !found {
			return fmt.Errorf("workflow revision removes label %q; disable it instead", label.ID)
		}
		if successor.CompatibilityLabel != label.CompatibilityLabel {
			return fmt.Errorf("workflow revision changes the compatibility label of %q", label.ID)
		}
	}
	return nil
}

// WorkflowGovernedOperation reports whether an operation asserts state a
// workflow configuration governs: its lifecycle, its status or priority, or its
// label membership.
//
// It is defined once, here, because two independent readers must agree on it:
// the coordinator decides which operations to pin, and the index decides which
// operations require a pin. A predicate that drifted between them would either
// refuse work nothing governs or admit work nothing certified.
func WorkflowGovernedOperation(operation OperationName, field string) bool {
	switch operation {
	case OpLifecycleTransition:
		return true
	case OpFieldSet, OpFieldClear:
		switch TaskMutationField(field) {
		case TaskFieldStatus, TaskFieldStatusCategory:
			return true
		}
		return field == "priority" || field == "workflow_state_id"
	case OpSetAdd, OpSetRemove:
		return field == "labels" || field == string(TaskFieldLabelIDs)
	default:
		return false
	}
}

// WorkflowState returns the configured state with the given ID.
func (c WorkflowConfigurationV1) WorkflowState(id string) (WorkflowStateDefinition, bool) {
	return workflowState(c.States, id)
}

// WorkflowLabel returns the configured label with the given ID.
func (c WorkflowConfigurationV1) WorkflowLabel(id string) (WorkflowLabelDefinition, bool) {
	return workflowLabel(c.Labels, id)
}

// WorkflowTransition returns the configured edge between two states.
func (c WorkflowConfigurationV1) WorkflowTransition(from, to string) (WorkflowTransition, bool) {
	for _, transition := range c.Transitions {
		if transition.FromStateID == from && transition.ToStateID == to {
			return transition, true
		}
	}
	return WorkflowTransition{}, false
}

// Scope returns the canonical entity scope of this configuration.
func (c WorkflowConfigurationV1) Scope() (string, error) {
	return WorkflowConfigurationScope(c.Repository, c.Team)
}

// BuildWorkflowConfigurationEntity constructs the kind-30910 workflow entity.
// Its generic scope is the repository or team coordinate and its generic id is
// always "current", so d is workflow:<encoded-scope>:current.
func BuildWorkflowConfigurationEntity(payload WorkflowConfigurationV1) (CollaborationEntity, error) {
	canonical, err := CanonicalWorkflowConfigurationV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	scope, err := canonical.Scope()
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityWorkflowConfiguration, scope, WorkflowConfigurationEntityID, canonical)
}

// DecodeWorkflowConfiguration strictly decodes a workflow-configuration entity
// and proves that its generic identity agrees with its typed payload.
func DecodeWorkflowConfiguration(entity CollaborationEntity) (WorkflowConfigurationV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return WorkflowConfigurationV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityWorkflowConfiguration {
		return WorkflowConfigurationV1{}, fmt.Errorf("entity is not a workflow configuration")
	}
	var payload WorkflowConfigurationV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return WorkflowConfigurationV1{}, fmt.Errorf("decode workflow configuration: %w", err)
	}
	if err := ValidateWorkflowConfiguration(payload); err != nil {
		return WorkflowConfigurationV1{}, err
	}
	scope, err := payload.Scope()
	if err != nil {
		return WorkflowConfigurationV1{}, err
	}
	if entity.Scope != scope || entity.ID != WorkflowConfigurationEntityID {
		return WorkflowConfigurationV1{}, fmt.Errorf("workflow configuration entity identity does not match data")
	}
	return payload, nil
}

func canonicalWorkflowStates(input []WorkflowStateDefinition) ([]WorkflowStateDefinition, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("states must not be empty")
	}
	if len(input) > MaxWorkflowStates {
		return nil, fmt.Errorf("states must contain at most %d entries", MaxWorkflowStates)
	}
	states := append([]WorkflowStateDefinition(nil), input...)
	sort.SliceStable(states, func(i, j int) bool { return states[i].ID < states[j].ID })
	names := make(map[string]struct{}, len(states))
	for index, state := range states {
		if !workflowIdentifier(state.ID) {
			return nil, fmt.Errorf("state id %q must be a canonical lowercase identifier no longer than %d bytes", state.ID, MaxWorkflowIdentifierBytes)
		}
		if index > 0 && states[index-1].ID == state.ID {
			return nil, fmt.Errorf("duplicate state id %q", state.ID)
		}
		if !workflowDisplayName(state.Name) {
			return nil, fmt.Errorf("state %q name must be canonical non-empty UTF-8 no longer than %d bytes", state.ID, MaxWorkflowDisplayNameBytes)
		}
		if !state.Category.Valid() {
			return nil, fmt.Errorf("state %q category %q is not one of the fixed status categories", state.ID, state.Category)
		}
		folded := strings.ToLower(state.Name)
		if _, duplicate := names[folded]; duplicate {
			return nil, fmt.Errorf("duplicate state name %q", state.Name)
		}
		names[folded] = struct{}{}
	}
	return states, nil
}

func canonicalWorkflowPriorities(input []WorkflowPriorityDefinition) ([]WorkflowPriorityDefinition, error) {
	if len(input) != WorkflowPriorityLevels {
		return nil, fmt.Errorf("priorities must define exactly %d levels", WorkflowPriorityLevels)
	}
	priorities := append([]WorkflowPriorityDefinition(nil), input...)
	sort.SliceStable(priorities, func(i, j int) bool { return priorities[i].Value < priorities[j].Value })
	display := make(map[string]struct{}, 2*len(priorities))
	for index, priority := range priorities {
		if int(priority.Value) != index {
			return nil, fmt.Errorf("priorities must cover P0-P%d exactly once", MaxWorkflowPriorityValue)
		}
		if !workflowDisplayName(priority.Name) {
			return nil, fmt.Errorf("priority %d name must be canonical non-empty UTF-8 no longer than %d bytes", priority.Value, MaxWorkflowDisplayNameBytes)
		}
		if priority.Alias != "" && !workflowIdentifier(priority.Alias) {
			return nil, fmt.Errorf("priority %d alias must be a canonical lowercase identifier", priority.Value)
		}
		for _, value := range []string{priority.Name, priority.Alias} {
			if value == "" {
				continue
			}
			folded := strings.ToLower(value)
			if _, duplicate := display[folded]; duplicate {
				return nil, fmt.Errorf("duplicate priority name or alias %q", value)
			}
			display[folded] = struct{}{}
		}
	}
	return priorities, nil
}

func canonicalWorkflowLabels(input []WorkflowLabelDefinition) ([]WorkflowLabelDefinition, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxWorkflowLabels {
		return nil, fmt.Errorf("labels must contain at most %d entries", MaxWorkflowLabels)
	}
	labels := append([]WorkflowLabelDefinition(nil), input...)
	sort.SliceStable(labels, func(i, j int) bool { return labels[i].ID < labels[j].ID })
	names := make(map[string]struct{}, len(labels))
	compatibility := make(map[string]struct{}, len(labels))
	for index, label := range labels {
		if !workflowIdentifier(label.ID) {
			return nil, fmt.Errorf("label id %q must be a canonical lowercase identifier", label.ID)
		}
		if index > 0 && labels[index-1].ID == label.ID {
			return nil, fmt.Errorf("duplicate label id %q", label.ID)
		}
		if !workflowDisplayName(label.Name) {
			return nil, fmt.Errorf("label %q name must be canonical non-empty UTF-8", label.ID)
		}
		if !workflowDisplayName(label.CompatibilityLabel) || strings.ContainsAny(label.CompatibilityLabel, " ,") {
			return nil, fmt.Errorf("label %q compatibility_label must be a canonical single-token label", label.ID)
		}
		folded := strings.ToLower(label.Name)
		if _, duplicate := names[folded]; duplicate {
			return nil, fmt.Errorf("duplicate label name %q", label.Name)
		}
		names[folded] = struct{}{}
		foldedCompatibility := strings.ToLower(label.CompatibilityLabel)
		if _, duplicate := compatibility[foldedCompatibility]; duplicate {
			return nil, fmt.Errorf("duplicate compatibility label %q", label.CompatibilityLabel)
		}
		compatibility[foldedCompatibility] = struct{}{}
	}
	return labels, nil
}

func canonicalWorkflowLabelGroups(input []WorkflowLabelGroup, labels []WorkflowLabelDefinition) ([]WorkflowLabelGroup, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxWorkflowLabelGroups {
		return nil, fmt.Errorf("label_groups must contain at most %d entries", MaxWorkflowLabelGroups)
	}
	groups := append([]WorkflowLabelGroup(nil), input...)
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	names := make(map[string]struct{}, len(groups))
	claimed := make(map[string]string, len(labels))
	for index := range groups {
		group := groups[index]
		if !workflowIdentifier(group.ID) {
			return nil, fmt.Errorf("label group id %q must be a canonical lowercase identifier", group.ID)
		}
		if index > 0 && groups[index-1].ID == group.ID {
			return nil, fmt.Errorf("duplicate label group id %q", group.ID)
		}
		if !workflowDisplayName(group.Name) {
			return nil, fmt.Errorf("label group %q name must be canonical non-empty UTF-8", group.ID)
		}
		folded := strings.ToLower(group.Name)
		if _, duplicate := names[folded]; duplicate {
			return nil, fmt.Errorf("duplicate label group name %q", group.Name)
		}
		names[folded] = struct{}{}
		if len(group.LabelIDs) == 0 {
			return nil, fmt.Errorf("label group %q must contain at least one label", group.ID)
		}
		if len(group.LabelIDs) > MaxWorkflowLabelsPerGroup {
			return nil, fmt.Errorf("label group %q must contain at most %d labels", group.ID, MaxWorkflowLabelsPerGroup)
		}
		members := append([]string(nil), group.LabelIDs...)
		sort.Strings(members)
		enabled := 0
		for position, id := range members {
			if position > 0 && members[position-1] == id {
				return nil, fmt.Errorf("label group %q contains duplicate label %q", group.ID, id)
			}
			label, found := workflowLabel(labels, id)
			if !found {
				return nil, fmt.Errorf("label group %q references unknown label %q", group.ID, id)
			}
			if owner, taken := claimed[id]; taken {
				return nil, fmt.Errorf("label %q belongs to both group %q and group %q", id, owner, group.ID)
			}
			claimed[id] = group.ID
			if !label.Disabled {
				enabled++
			}
		}
		if group.RequiredOne && enabled == 0 {
			return nil, fmt.Errorf("label group %q requires one label but every member is disabled", group.ID)
		}
		group.LabelIDs = members
		groups[index] = group
	}
	return groups, nil
}

func canonicalWorkflowTransitions(input []WorkflowTransition, states []WorkflowStateDefinition) ([]WorkflowTransition, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxWorkflowTransitions {
		return nil, fmt.Errorf("transitions must contain at most %d entries", MaxWorkflowTransitions)
	}
	transitions := append([]WorkflowTransition(nil), input...)
	sort.SliceStable(transitions, func(i, j int) bool {
		if transitions[i].FromStateID != transitions[j].FromStateID {
			return transitions[i].FromStateID < transitions[j].FromStateID
		}
		return transitions[i].ToStateID < transitions[j].ToStateID
	})
	for index := range transitions {
		transition := transitions[index]
		if _, found := workflowState(states, transition.FromStateID); !found {
			return nil, fmt.Errorf("transition references unknown source state %q", transition.FromStateID)
		}
		target, found := workflowState(states, transition.ToStateID)
		if !found {
			return nil, fmt.Errorf("transition references unknown destination state %q", transition.ToStateID)
		}
		if transition.FromStateID == transition.ToStateID {
			return nil, fmt.Errorf("transition %q -> %q is a self-loop", transition.FromStateID, transition.ToStateID)
		}
		if target.Disabled {
			return nil, fmt.Errorf("transition targets disabled state %q", transition.ToStateID)
		}
		if index > 0 && transitions[index-1].FromStateID == transition.FromStateID && transitions[index-1].ToStateID == transition.ToStateID {
			return nil, fmt.Errorf("duplicate transition %q -> %q", transition.FromStateID, transition.ToStateID)
		}
		if len(transition.Actors) == 0 {
			return nil, fmt.Errorf("transition %q -> %q must name at least one actor requirement", transition.FromStateID, transition.ToStateID)
		}
		if len(transition.Actors) > MaxWorkflowActorRequirements {
			return nil, fmt.Errorf("transition %q -> %q names more than %d actor requirements", transition.FromStateID, transition.ToStateID, MaxWorkflowActorRequirements)
		}
		actors := append([]WorkflowActorRequirement(nil), transition.Actors...)
		sort.Slice(actors, func(i, j int) bool { return actors[i] < actors[j] })
		for position, actor := range actors {
			if !actor.Valid() {
				return nil, fmt.Errorf("transition %q -> %q names unknown actor requirement %q", transition.FromStateID, transition.ToStateID, actor)
			}
			if position > 0 && actors[position-1] == actor {
				return nil, fmt.Errorf("transition %q -> %q repeats actor requirement %q", transition.FromStateID, transition.ToStateID, actor)
			}
		}
		transition.Actors = actors
		transitions[index] = transition
	}
	return transitions, nil
}

func workflowState(states []WorkflowStateDefinition, id string) (WorkflowStateDefinition, bool) {
	for _, state := range states {
		if state.ID == id {
			return state, true
		}
	}
	return WorkflowStateDefinition{}, false
}

func workflowLabel(labels []WorkflowLabelDefinition, id string) (WorkflowLabelDefinition, bool) {
	for _, label := range labels {
		if label.ID == id {
			return label, true
		}
	}
	return WorkflowLabelDefinition{}, false
}

// workflowIdentifier and workflowDisplayName deliberately reuse the team-policy
// identifier and display-name rules: a workflow scope nests a team coordinate,
// so the two vocabularies have to agree on what a canonical name is.
func workflowIdentifier(value string) bool { return teamPolicyIdentifier(value) }

func workflowDisplayName(value string) bool { return teamPolicyDisplayName(value) }
