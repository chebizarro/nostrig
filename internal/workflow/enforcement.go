package workflow

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Reason is the stable machine-readable outcome of workflow enforcement. The
// vocabulary is closed so a client can branch on it and an operator can grep
// for it; the human detail beside it is never load-bearing.
type Reason string

const (
	ReasonConfigRequired        Reason = "workflow_config_required"
	ReasonConfigUnavailable     Reason = "workflow_config_unavailable"
	ReasonConfigIncomplete      Reason = "workflow_config_incomplete"
	ReasonConfigStale           Reason = "workflow_config_stale"
	ReasonStateUnknown          Reason = "workflow_state_unknown"
	ReasonStateDisabled         Reason = "workflow_state_disabled"
	ReasonCategoryMismatch      Reason = "workflow_category_mismatch"
	ReasonTransitionDenied      Reason = "workflow_transition_denied"
	ReasonActorDenied           Reason = "workflow_actor_denied"
	ReasonPriorityInvalid       Reason = "workflow_priority_invalid"
	ReasonLabelUnknown          Reason = "workflow_label_unknown"
	ReasonLabelGroupExclusive   Reason = "workflow_label_group_exclusive"
	ReasonLabelGroupRequiredOne Reason = "workflow_label_group_required"
)

// Outcome is the closed decision vocabulary. Unresolved means the evidence does
// not support a verdict, which is never an allow.
type Outcome string

const (
	OutcomeAllow      Outcome = "allow"
	OutcomeDeny       Outcome = "deny"
	OutcomeUnresolved Outcome = "unresolved"
)

// ActorContext is the already-resolved authority of the caller. Enforcement
// never resolves authority itself: it intersects what the configuration
// requires with what the surrounding authorization layers already proved.
type ActorContext struct {
	Caller           string                             `json:"caller"`
	RootPrincipal    string                             `json:"root_principal,omitempty"`
	Roles            []string                           `json:"roles,omitempty"`
	WorkerIdentity   string                             `json:"worker_identity,omitempty"`
	ReviewerIdentity string                             `json:"reviewer_identity,omitempty"`
	Capabilities     []materializer.AuthorityCapability `json:"capabilities,omitempty"`
}

func (a ActorContext) hasRole(names ...string) bool {
	for _, role := range a.Roles {
		lowered := strings.ToLower(strings.TrimSpace(role))
		for _, name := range names {
			if lowered == name {
				return true
			}
		}
	}
	return false
}

func (a ActorContext) hasCapability(capability materializer.AuthorityCapability) bool {
	for _, held := range a.Capabilities {
		if held == capability {
			return true
		}
	}
	return false
}

// LabelDelta is the complete requested change to a task's label membership.
// Replacement and add/remove are alternatives, and the decision is taken on the
// final set rather than on the individual operations, so a valid replacement is
// never refused because of the order its parts are applied in.
type LabelDelta struct {
	// Set replaces the whole label-ID set when non-nil.
	Set    *[]string `json:"set,omitempty"`
	Add    []string  `json:"add,omitempty"`
	Remove []string  `json:"remove,omitempty"`
	// CompatibilityLabels is the V2/bd label set the same mutation requests. It
	// is translated through each configured label's immutable compatibility
	// spelling, so the bd surface obeys the same groups as the native one.
	CompatibilityLabels *[]string `json:"compatibility_labels,omitempty"`
}

func (d LabelDelta) empty() bool {
	return d.Set == nil && len(d.Add) == 0 && len(d.Remove) == 0 && d.CompatibilityLabels == nil
}

// MutationRequest is one proposed task mutation, already reduced to the state a
// configuration has an opinion about.
type MutationRequest struct {
	Create bool                 `json:"create"`
	Task   protocol.TaskStateV3 `json:"task"`
	// DestinationStateID names a configured state directly. When empty, the
	// destination is derived from the requested status/category.
	DestinationStateID string                  `json:"destination_state_id,omitempty"`
	DesiredStatus      string                  `json:"desired_status,omitempty"`
	DesiredCategory    protocol.StatusCategory `json:"desired_category,omitempty"`
	// Priority is the priority the mutation assigns, if any.
	Priority *int32     `json:"priority,omitempty"`
	Labels   LabelDelta `json:"labels"`
}

// MutationDecision is the immutable outcome of enforcement.
type MutationDecision struct {
	Outcome             Outcome                           `json:"outcome"`
	Reason              Reason                            `json:"reason,omitempty"`
	Detail              string                            `json:"detail,omitempty"`
	SourceStateID       string                            `json:"source_state_id,omitempty"`
	DestinationStateID  string                            `json:"destination_state_id,omitempty"`
	DestinationStatus   string                            `json:"destination_status,omitempty"`
	DestinationCategory protocol.StatusCategory           `json:"destination_category,omitempty"`
	MatchedActor        protocol.WorkflowActorRequirement `json:"matched_actor,omitempty"`
	StateChanged        bool                              `json:"state_changed"`
	FinalLabelIDs       []string                          `json:"final_label_ids,omitempty"`
	LegalDestinations   []string                          `json:"legal_destinations,omitempty"`
}

// Allowed reports whether the mutation may proceed.
func (d MutationDecision) Allowed() bool { return d.Outcome == OutcomeAllow }

func deny(reason Reason, format string, args ...any) MutationDecision {
	return MutationDecision{Outcome: OutcomeDeny, Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// ValidateMutation is the whole configured policy for one task mutation. It is
// pure: the same configuration, request, and actor always produce the same
// decision, and nothing here reads state or resolves authority.
func ValidateMutation(configuration protocol.WorkflowConfigurationV1, request MutationRequest, actor ActorContext) MutationDecision {
	source, decision := resolveSourceState(configuration, request)
	if decision.Outcome != "" {
		return decision
	}
	destination, changed, decision := resolveDestinationState(configuration, request, source)
	if decision.Outcome != "" {
		return decision
	}
	result := MutationDecision{
		Outcome: OutcomeAllow, SourceStateID: source.ID, DestinationStateID: destination.ID,
		DestinationStatus: destination.Name, DestinationCategory: destination.Category, StateChanged: changed,
		LegalDestinations: legalDestinations(configuration, source.ID),
	}
	if changed {
		if !request.Create {
			transition, found := configuration.WorkflowTransition(source.ID, destination.ID)
			if !found {
				return withEvidence(result, deny(ReasonTransitionDenied,
					"no configured transition from %q to %q", source.ID, destination.ID))
			}
			matched, ok := matchActor(transition, request, actor)
			if !ok {
				return withEvidence(result, deny(ReasonActorDenied,
					"caller satisfies none of the actor requirements for %q -> %q: %s",
					source.ID, destination.ID, strings.Join(actorRequirementStrings(transition.Actors), ", ")))
			}
			result.MatchedActor = matched
		}
		if destination.Disabled {
			return withEvidence(result, deny(ReasonStateDisabled, "state %q is disabled", destination.ID))
		}
	}
	if decision := validatePriority(configuration, request); decision.Outcome != "" {
		return withEvidence(result, decision)
	}
	final, decision := ApplyAndValidateLabelDelta(configuration, request)
	if decision.Outcome != "" {
		return withEvidence(result, decision)
	}
	result.FinalLabelIDs = final
	return result
}

// ValidateInitialState resolves the state a newly created task starts in.
//
// An explicit state is taken as stated and its category must agree. Otherwise
// the request's status is matched against the configuration when it names a
// configured state, and anything else -- including the compatibility model's
// default "open" -- lands in the configured initial state. A lossy legacy
// default is not an assertion about the workflow, so it is not treated as one.
func ValidateInitialState(configuration protocol.WorkflowConfigurationV1, request MutationRequest) (protocol.WorkflowStateDefinition, MutationDecision) {
	if id := strings.TrimSpace(request.DestinationStateID); id != "" {
		state, found := configuration.WorkflowState(id)
		if !found {
			return state, deny(ReasonStateUnknown, "state %q is not configured", id)
		}
		if state.Disabled {
			return state, deny(ReasonStateDisabled, "state %q is disabled", id)
		}
		if decision := requireCategoryAgreement(state, request); decision.Outcome != "" {
			return state, decision
		}
		return state, MutationDecision{}
	}
	if named := strings.TrimSpace(request.DesiredStatus); named != "" {
		if state, decision := matchStateByStatus(configuration, named, ""); decision.Outcome == "" {
			if state.Disabled {
				return state, deny(ReasonStateDisabled, "state %q is disabled", state.ID)
			}
			return state, MutationDecision{}
		}
	}
	state, found := configuration.WorkflowState(configuration.InitialStateID)
	if !found {
		return state, deny(ReasonStateUnknown, "initial state %q is not configured", configuration.InitialStateID)
	}
	if state.Disabled {
		return state, deny(ReasonStateDisabled, "initial state %q is disabled", state.ID)
	}
	return state, MutationDecision{}
}

// ValidateTransition reports whether an edge exists and the actor may take it.
func ValidateTransition(configuration protocol.WorkflowConfigurationV1, from, to string, request MutationRequest, actor ActorContext) MutationDecision {
	transition, found := configuration.WorkflowTransition(from, to)
	if !found {
		return deny(ReasonTransitionDenied, "no configured transition from %q to %q", from, to)
	}
	matched, ok := matchActor(transition, request, actor)
	if !ok {
		return deny(ReasonActorDenied, "caller satisfies none of the actor requirements for %q -> %q", from, to)
	}
	return MutationDecision{Outcome: OutcomeAllow, MatchedActor: matched}
}

// ValidatePriority enforces that an assigned priority is one the configuration
// presents. Stored priorities remain the canonical numeric levels; aliases are
// display metadata and are never accepted here.
func ValidatePriority(configuration protocol.WorkflowConfigurationV1, priority *int32) MutationDecision {
	return validatePriority(configuration, MutationRequest{Priority: priority})
}

func validatePriority(configuration protocol.WorkflowConfigurationV1, request MutationRequest) MutationDecision {
	if request.Priority == nil {
		return MutationDecision{}
	}
	value := *request.Priority
	for _, level := range configuration.Priorities {
		if level.Value == value {
			return MutationDecision{}
		}
	}
	return deny(ReasonPriorityInvalid, "priority %d is not one of the configured P0-P%d levels", value, protocol.MaxWorkflowPriorityValue)
}

// ApplyAndValidateLabelDelta applies the whole requested batch to the task's
// current labels and validates the result against the configured groups.
//
// Labels outside the configuration are carried through untouched: a repository
// that adopts a workflow does not thereby retire every label its tasks already
// have. Adding a configured-but-disabled label, or breaking a group, is
// refused.
func ApplyAndValidateLabelDelta(configuration protocol.WorkflowConfigurationV1, request MutationRequest) ([]string, MutationDecision) {
	current := map[string]struct{}{}
	for _, id := range request.Task.LabelIDs {
		current[id] = struct{}{}
	}
	delta := request.Labels
	if delta.Set != nil {
		current = map[string]struct{}{}
		for _, id := range *delta.Set {
			current[id] = struct{}{}
		}
	}
	if delta.CompatibilityLabels != nil {
		// The V2 surface names labels by their compatibility spelling. Only
		// configured labels are translated; anything else is outside the
		// configured vocabulary and is left to the ordinary label set.
		translated := map[string]struct{}{}
		for _, spelling := range *delta.CompatibilityLabels {
			for _, label := range configuration.Labels {
				if strings.EqualFold(label.CompatibilityLabel, spelling) {
					translated[label.ID] = struct{}{}
				}
			}
		}
		for _, label := range configuration.Labels {
			delete(current, label.ID)
		}
		for id := range translated {
			current[id] = struct{}{}
		}
	}
	for _, id := range delta.Remove {
		delete(current, id)
	}
	for _, id := range delta.Add {
		current[id] = struct{}{}
	}

	final := make([]string, 0, len(current))
	for id := range current {
		final = append(final, id)
	}
	sort.Strings(final)

	added := map[string]struct{}{}
	for _, id := range final {
		if _, held := existing(request.Task.LabelIDs, id); !held {
			added[id] = struct{}{}
		}
	}
	for id := range added {
		label, found := configuration.WorkflowLabel(id)
		if !found {
			if configuredLabelSpace(configuration) {
				return nil, deny(ReasonLabelUnknown, "label %q is not configured", id)
			}
			continue
		}
		if label.Disabled {
			return nil, deny(ReasonLabelUnknown, "label %q is disabled", id)
		}
	}
	for _, group := range configuration.LabelGroups {
		selected := []string{}
		for _, id := range group.LabelIDs {
			if _, held := existing(final, id); held {
				selected = append(selected, id)
			}
		}
		if len(selected) > 1 {
			return nil, deny(ReasonLabelGroupExclusive, "label group %q permits one label, requested %s", group.ID, strings.Join(selected, ", "))
		}
		if group.RequiredOne && len(selected) == 0 {
			return nil, deny(ReasonLabelGroupRequiredOne, "label group %q requires exactly one label", group.ID)
		}
	}
	return final, MutationDecision{}
}

// CompatibilityLabels renders a final label-ID set as its immutable V2/bd
// spellings, so the compatibility projection and the configured set cannot
// diverge.
func CompatibilityLabels(configuration protocol.WorkflowConfigurationV1, labelIDs []string) []string {
	out := make([]string, 0, len(labelIDs))
	for _, id := range labelIDs {
		if label, found := configuration.WorkflowLabel(id); found {
			out = append(out, label.CompatibilityLabel)
		}
	}
	sort.Strings(out)
	return out
}

func resolveSourceState(configuration protocol.WorkflowConfigurationV1, request MutationRequest) (protocol.WorkflowStateDefinition, MutationDecision) {
	if request.Create {
		state, found := configuration.WorkflowState(configuration.InitialStateID)
		if !found {
			return state, deny(ReasonStateUnknown, "initial state %q is not configured", configuration.InitialStateID)
		}
		return state, MutationDecision{}
	}
	if id := strings.TrimSpace(request.Task.WorkflowStateID); id != "" {
		state, found := configuration.WorkflowState(id)
		if !found {
			return state, deny(ReasonStateUnknown, "task records state %q, which this configuration does not define", id)
		}
		return state, MutationDecision{}
	}
	// A task that predates the configuration records only a raw status and a
	// category. It is mapped when exactly one configured state matches; an
	// ambiguous mapping is refused rather than guessed.
	state, decision := matchStateByStatus(configuration, request.Task.Status, request.Task.StatusCategory)
	if decision.Outcome != "" {
		return state, decision
	}
	return state, MutationDecision{}
}

func resolveDestinationState(configuration protocol.WorkflowConfigurationV1, request MutationRequest, source protocol.WorkflowStateDefinition) (protocol.WorkflowStateDefinition, bool, MutationDecision) {
	if request.Create {
		state, decision := ValidateInitialState(configuration, request)
		return state, false, decision
	}
	if id := strings.TrimSpace(request.DestinationStateID); id != "" {
		state, found := configuration.WorkflowState(id)
		if !found {
			return state, false, deny(ReasonStateUnknown, "state %q is not configured", id)
		}
		if decision := requireCategoryAgreement(state, request); decision.Outcome != "" {
			return state, false, decision
		}
		return state, state.ID != source.ID, MutationDecision{}
	}
	if strings.TrimSpace(request.DesiredStatus) == "" && request.DesiredCategory == "" {
		return source, false, MutationDecision{}
	}
	if strings.EqualFold(request.DesiredStatus, source.Name) || request.DesiredStatus == source.ID {
		if request.DesiredCategory != "" && request.DesiredCategory != source.Category {
			return source, false, deny(ReasonCategoryMismatch,
				"status %q is state %q, whose category is %q, not %q", request.DesiredStatus, source.ID, source.Category, request.DesiredCategory)
		}
		return source, false, MutationDecision{}
	}
	state, decision := matchStateByStatus(configuration, request.DesiredStatus, request.DesiredCategory)
	if decision.Outcome != "" {
		return state, false, decision
	}
	if decision := requireCategoryAgreement(state, request); decision.Outcome != "" {
		return state, false, decision
	}
	return state, state.ID != source.ID, MutationDecision{}
}

// matchStateByStatus maps a raw status onto exactly one configured state.
func matchStateByStatus(configuration protocol.WorkflowConfigurationV1, status string, category protocol.StatusCategory) (protocol.WorkflowStateDefinition, MutationDecision) {
	trimmed := strings.TrimSpace(status)
	matches := []protocol.WorkflowStateDefinition{}
	for _, state := range configuration.States {
		if state.ID == trimmed || strings.EqualFold(state.Name, trimmed) {
			matches = append(matches, state)
		}
	}
	if len(matches) == 1 {
		return matches[0], MutationDecision{}
	}
	if len(matches) > 1 {
		return protocol.WorkflowStateDefinition{}, deny(ReasonStateUnknown, "status %q matches more than one configured state", status)
	}
	if category == "" {
		return protocol.WorkflowStateDefinition{}, deny(ReasonStateUnknown, "status %q is not a configured state", status)
	}
	for _, state := range configuration.States {
		if state.Category == category && !state.Disabled {
			matches = append(matches, state)
		}
	}
	if len(matches) != 1 {
		return protocol.WorkflowStateDefinition{}, deny(ReasonStateUnknown,
			"status %q maps to category %q, which %d configured states share", status, category, len(matches))
	}
	return matches[0], MutationDecision{}
}

// requireCategoryAgreement refuses a request that names a category the
// configured state does not carry. A caller cannot relabel a state's category
// by asserting a different one in the same mutation.
func requireCategoryAgreement(state protocol.WorkflowStateDefinition, request MutationRequest) MutationDecision {
	if request.DesiredCategory == "" || request.DesiredCategory == state.Category {
		return MutationDecision{}
	}
	return deny(ReasonCategoryMismatch, "state %q has category %q, not %q", state.ID, state.Category, request.DesiredCategory)
}

func matchActor(transition protocol.WorkflowTransition, request MutationRequest, actor ActorContext) (protocol.WorkflowActorRequirement, bool) {
	for _, requirement := range transition.Actors {
		switch requirement {
		case protocol.WorkflowActorAnyAuthorized:
			return requirement, true
		case protocol.WorkflowActorAssignedWorker:
			assignee := strings.TrimSpace(request.Task.Assignee)
			if assignee == "" {
				continue
			}
			if assignee == strings.TrimSpace(actor.WorkerIdentity) || assignee == strings.TrimSpace(actor.Caller) ||
				assignee == strings.TrimSpace(actor.RootPrincipal) {
				return requirement, true
			}
		case protocol.WorkflowActorReviewer:
			if actor.hasRole("reviewer", "admin", "operator") {
				return requirement, true
			}
		case protocol.WorkflowActorMaintainer:
			if actor.hasRole("maintainer", "admin", "operator") {
				return requirement, true
			}
		case protocol.WorkflowActorCoordinator:
			if actor.hasCapability(materializer.CapabilityCoordination) {
				return requirement, true
			}
		}
	}
	return "", false
}

func legalDestinations(configuration protocol.WorkflowConfigurationV1, from string) []string {
	out := []string{}
	for _, transition := range configuration.Transitions {
		if transition.FromStateID == from {
			out = append(out, transition.ToStateID)
		}
	}
	sort.Strings(out)
	return out
}

func actorRequirementStrings(values []protocol.WorkflowActorRequirement) []string {
	out := make([]string, len(values))
	for index, value := range values {
		out[index] = string(value)
	}
	return out
}

// configuredLabelSpace reports whether the configuration defines any labels at
// all. A configuration that defines none says nothing about labels, so it must
// not refuse them.
func configuredLabelSpace(configuration protocol.WorkflowConfigurationV1) bool {
	return len(configuration.Labels) != 0
}

func existing(values []string, needle string) (int, bool) {
	for index, value := range values {
		if value == needle {
			return index, true
		}
	}
	return 0, false
}

// withEvidence keeps the resolved source/destination evidence on a refusal, so
// a denial explains what it was deciding about.
func withEvidence(evidence MutationDecision, decision MutationDecision) MutationDecision {
	decision.SourceStateID = evidence.SourceStateID
	decision.DestinationStateID = evidence.DestinationStateID
	decision.DestinationStatus = evidence.DestinationStatus
	decision.DestinationCategory = evidence.DestinationCategory
	decision.StateChanged = evidence.StateChanged
	decision.LegalDestinations = evidence.LegalDestinations
	return decision
}
