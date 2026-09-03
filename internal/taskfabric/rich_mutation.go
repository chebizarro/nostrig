package taskfabric

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Re-export the protocol payload shapes at the taskfabric compiler boundary.
type TaskScalarMutation = protocol.TaskScalarMutation
type TaskStringSetMutation = protocol.TaskStringSetMutation

const (
	TaskScalarSet   = protocol.TaskScalarSet
	TaskScalarClear = protocol.TaskScalarClear
)

// TaskLifecycleMutation is the typed lifecycle section of TaskProtocolDelta.
type TaskLifecycleMutation struct {
	Action          materializer.LifecycleAction `json:"action"`
	Status          string                       `json:"status,omitempty"`
	StatusCategory  protocol.StatusCategory      `json:"status_category,omitempty"`
	WorkflowStateID string                       `json:"workflow_state_id,omitempty"`
	Reason          string                       `json:"reason,omitempty"`
	DeferUntil      *int64                       `json:"defer_until,omitempty"`
	RelatedTaskID   string                       `json:"related_task_id,omitempty"`
}

// TaskDeleteAction is the closed recoverable-delete mutation vocabulary.
type TaskDeleteAction string

const TaskLifecycleActionDuplicate materializer.LifecycleAction = "duplicate"

const (
	TaskDeleteSoft    TaskDeleteAction = "soft"
	TaskDeleteRestore TaskDeleteAction = "restore"
	TaskDeletePurge   TaskDeleteAction = "purge"
)

// TaskDeleteMutation is the typed delete section of TaskProtocolDelta.
type TaskDeleteMutation struct {
	Action       TaskDeleteAction `json:"action"`
	Reason       string           `json:"reason,omitempty"`
	RecoverUntil *int64           `json:"recover_until,omitempty"`
}

// TaskProtocolDelta carries V3-only mutation intent beside the intentionally
// lossy V2 desired issue. It is compiler input, not durable publication state.
type TaskProtocolDelta struct {
	Scalars   []protocol.TaskScalarMutation    `json:"scalars,omitempty"`
	Sets      []protocol.TaskStringSetMutation `json:"sets,omitempty"`
	Lifecycle *TaskLifecycleMutation           `json:"lifecycle,omitempty"`
	Delete    *TaskDeleteMutation              `json:"delete,omitempty"`
}

func (delta *TaskProtocolDelta) Empty() bool {
	return delta == nil || (len(delta.Scalars) == 0 && len(delta.Sets) == 0 && delta.Lifecycle == nil && delta.Delete == nil)
}

func normalizeTaskProtocolDelta(input *TaskProtocolDelta) (*TaskProtocolDelta, error) {
	if input == nil {
		return nil, nil
	}
	output := &TaskProtocolDelta{}

	scalars := make(map[protocol.TaskMutationField]protocol.TaskScalarMutation, len(input.Scalars))
	for _, scalar := range input.Scalars {
		canonical, err := protocol.CanonicalTaskScalarMutation(scalar)
		if err != nil {
			return nil, err
		}
		if previous, exists := scalars[canonical.Field]; exists {
			if previous.Action != canonical.Action || !bytes.Equal(previous.Value, canonical.Value) {
				return nil, fmt.Errorf("field %q has conflicting scalar mutations", canonical.Field)
			}
			continue
		}
		scalars[canonical.Field] = canonical
	}
	fields := make([]protocol.TaskMutationField, 0, len(scalars))
	for field := range scalars {
		fields = append(fields, field)
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i] < fields[j] })
	for _, field := range fields {
		output.Scalars = append(output.Scalars, scalars[field])
	}

	type setValues struct {
		set     map[string]struct{}
		replace bool
		adds    map[string]struct{}
		removes map[string]struct{}
	}
	sets := make(map[protocol.TaskMutationField]*setValues, len(input.Sets))
	for _, mutation := range input.Sets {
		canonical, err := protocol.CanonicalTaskStringSetMutation(mutation)
		if err != nil {
			return nil, err
		}
		mutation = canonical
		values := sets[mutation.Field]
		if values == nil {
			values = &setValues{adds: make(map[string]struct{}), removes: make(map[string]struct{})}
			sets[mutation.Field] = values
		}
		if mutation.Set != nil {
			if values.replace || len(values.adds) != 0 || len(values.removes) != 0 || len(mutation.Adds) != 0 || len(mutation.Removes) != 0 {
				return nil, fmt.Errorf("set field %q has conflicting replacement and add/remove mutations", mutation.Field)
			}
			values.replace = true
			values.set = make(map[string]struct{}, len(*mutation.Set))
			for _, value := range *mutation.Set {
				if value == "" {
					return nil, fmt.Errorf("set field %q requires non-empty replacement values", mutation.Field)
				}
				if _, exists := values.set[value]; exists {
					return nil, fmt.Errorf("set field %q contains duplicate value %q", mutation.Field, value)
				}
				values.set[value] = struct{}{}
			}
			continue
		}
		if values.replace {
			return nil, fmt.Errorf("set field %q has conflicting replacement and add/remove mutations", mutation.Field)
		}
		for _, item := range []struct {
			name   string
			input  []string
			values map[string]struct{}
		}{{"add", mutation.Adds, values.adds}, {"remove", mutation.Removes, values.removes}} {
			for _, value := range item.input {
				if value == "" {
					return nil, fmt.Errorf("set field %q requires non-empty %s values", mutation.Field, item.name)
				}
				if _, exists := item.values[value]; exists {
					return nil, fmt.Errorf("set field %q contains duplicate %s value %q", mutation.Field, item.name, value)
				}
				item.values[value] = struct{}{}
			}
		}
	}
	setFields := make([]protocol.TaskMutationField, 0, len(sets))
	for field := range sets {
		setFields = append(setFields, field)
	}
	sort.Slice(setFields, func(i, j int) bool { return setFields[i] < setFields[j] })
	for _, field := range setFields {
		values := sets[field]
		for value := range values.adds {
			if _, removes := values.removes[value]; removes {
				return nil, fmt.Errorf("set field %q both adds and removes %q", field, value)
			}
		}
		mutation := protocol.TaskStringSetMutation{Field: field}
		if values.replace {
			replacement := make([]string, 0, len(values.set))
			for value := range values.set {
				replacement = append(replacement, value)
			}
			sort.Strings(replacement)
			mutation.Set = &replacement
		}
		for value := range values.adds {
			mutation.Adds = append(mutation.Adds, value)
		}
		for value := range values.removes {
			mutation.Removes = append(mutation.Removes, value)
		}
		sort.Strings(mutation.Adds)
		sort.Strings(mutation.Removes)
		if mutation.Set != nil || len(mutation.Adds) != 0 || len(mutation.Removes) != 0 {
			output.Sets = append(output.Sets, mutation)
		}
	}

	if input.Lifecycle != nil {
		copy := *input.Lifecycle
		copy.DeferUntil = cloneMutationInt64(input.Lifecycle.DeferUntil)
		switch copy.Action {
		case materializer.LifecycleActionTransition, materializer.LifecycleActionDefer,
			materializer.LifecycleActionUndefer, materializer.LifecycleActionReopen,
			materializer.LifecycleActionArchive, materializer.LifecycleActionUnarchive,
			TaskLifecycleActionDuplicate, materializer.LifecycleActionDuplicateMerge, materializer.LifecycleActionSupersede:
		default:
			return nil, fmt.Errorf("unknown lifecycle action %q", copy.Action)
		}
		output.Lifecycle = &copy
	}
	if input.Delete != nil {
		copy := *input.Delete
		copy.RecoverUntil = cloneMutationInt64(input.Delete.RecoverUntil)
		switch copy.Action {
		case TaskDeleteSoft, TaskDeleteRestore, TaskDeletePurge:
		default:
			return nil, fmt.Errorf("unknown delete action %q", copy.Action)
		}
		if copy.Action != TaskDeleteSoft && copy.RecoverUntil != nil {
			return nil, fmt.Errorf("delete action %q cannot set recover_until", copy.Action)
		}
		if copy.Action == TaskDeletePurge && strings.TrimSpace(copy.Reason) == "" {
			return nil, fmt.Errorf("purge requires a reason")
		}
		output.Delete = &copy
	}
	if output.Empty() {
		return nil, nil
	}
	return output, nil
}

func cloneTaskProtocolDelta(input *TaskProtocolDelta) *TaskProtocolDelta {
	if input == nil {
		return nil
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var output TaskProtocolDelta
	if json.Unmarshal(raw, &output) != nil {
		return nil
	}
	return &output
}

func cloneMutationInt64(input *int64) *int64 {
	if input == nil {
		return nil
	}
	copy := *input
	return &copy
}

func (mutation TaskLifecycleMutation) payload() materializer.LifecycleTransitionPayload {
	return materializer.LifecycleTransitionPayload{
		Action: mutation.Action, Status: mutation.Status, StatusCategory: mutation.StatusCategory,
		WorkflowStateID: mutation.WorkflowStateID, Reason: mutation.Reason,
		DeferUntil: cloneMutationInt64(mutation.DeferUntil), RelatedTaskID: mutation.RelatedTaskID,
	}
}

type richOperationPlan struct {
	scalars   []protocol.Operation
	removes   []protocol.Operation
	adds      []protocol.Operation
	lifecycle *protocol.Operation
	delete    *protocol.Operation
}

func compileRichOperationPlan(
	intent TaskMutationIntent,
	delta *TaskProtocolDelta,
	base func(protocol.OperationName) protocol.Operation,
	liveAdds []liveSetAdd,
) (richOperationPlan, error) {
	plan := richOperationPlan{}
	if delta != nil {
		for _, mutation := range delta.Scalars {
			current, present, err := currentRichScalar(intent.Current, mutation.Field)
			if err != nil {
				return richOperationPlan{}, err
			}
			switch mutation.Action {
			case protocol.TaskScalarClear:
				if !present {
					continue
				}
				op := base(protocol.OpFieldClear)
				op.Field = string(mutation.Field)
				// A cycle departure names the cycle being left, so it stays
				// discoverable by that cycle. The compiler supplies it because
				// only the compiler knows the task's current membership.
				if mutation.Field == protocol.TaskFieldCycleID {
					op.Targets = []string{intent.Current.CycleID}
				}
				plan.scalars = append(plan.scalars, op)
			case protocol.TaskScalarSet:
				if present && bytes.Equal(current, mutation.Value) || !present && richScalarZeroEqual(mutation.Field, mutation.Value) {
					continue
				}
				op := base(protocol.OpFieldSet)
				op.Field = string(mutation.Field)
				op.Value = append(json.RawMessage(nil), mutation.Value...)
				if mutation.Field == protocol.TaskFieldCycleID {
					var coordinate string
					if err := json.Unmarshal(mutation.Value, &coordinate); err != nil {
						return richOperationPlan{}, fmt.Errorf("cycle membership value: %w", err)
					}
					op.Targets = []string{coordinate}
				}
				plan.scalars = append(plan.scalars, op)
			}
		}

		for _, mutation := range delta.Sets {
			current := currentRichSet(intent.Current, mutation.Field)
			removes := append([]string(nil), mutation.Removes...)
			if mutation.Set != nil {
				desired := stringSet(*mutation.Set)
				for value := range current {
					if _, keep := desired[value]; !keep {
						removes = append(removes, value)
					}
				}
				sort.Strings(removes)
			}
			for _, value := range removes {
				if _, exists := current[value]; !exists {
					continue
				}
				matches := observedSetAdds(liveAdds, string(mutation.Field), value)
				if len(matches) == 0 {
					return richOperationPlan{}, fmt.Errorf("cannot remove %s value %q without replay-basis add provenance", mutation.Field, value)
				}
				for _, match := range matches {
					op := base(protocol.OpSetRemove)
					op.Field = string(mutation.Field)
					op.ElementID = match.ElementID
					op.ObservedAdds = append([]string(nil), match.Dots...)
					// Project membership names its project in the target as well
					// as the element id: the element id is what the OR-set
					// converges on, and the target is what a relay indexes.
					// Without it the protocol refuses the operation outright.
					if mutation.Field == protocol.TaskFieldProjectIDs {
						op.Targets = []string{value}
					}
					plan.removes = append(plan.removes, op)
				}
			}
		}
		for _, mutation := range delta.Sets {
			current := currentRichSet(intent.Current, mutation.Field)
			adds := append([]string(nil), mutation.Adds...)
			if mutation.Set != nil {
				adds = append([]string(nil), (*mutation.Set)...)
			}
			for _, value := range adds {
				if _, exists := current[value]; exists {
					continue
				}
				op := base(protocol.OpSetAdd)
				op.Field = string(mutation.Field)
				op.ElementID = stableMutationID("set", intent.CommandID, string(mutation.Field), value)
				op.Value, _ = json.Marshal(value)
				if mutation.Field == protocol.TaskFieldProjectIDs {
					// The element id, the target, and the value must all be the
					// same coordinate; see the removal above.
					op.ElementID = value
					op.Targets = []string{value}
				}
				plan.adds = append(plan.adds, op)
			}
		}

		if delta.Lifecycle != nil {
			operation, err := compileTypedLifecycle(intent, *delta.Lifecycle, base)
			if err != nil {
				return richOperationPlan{}, err
			}
			plan.lifecycle = operation
		}
	}

	deleteMutation := (*TaskDeleteMutation)(nil)
	if delta != nil {
		deleteMutation = delta.Delete
	}
	if intent.Delete {
		if deleteMutation != nil {
			return richOperationPlan{}, fmt.Errorf("legacy and typed delete intents cannot be combined")
		}
		deleteMutation = &TaskDeleteMutation{
			Action: TaskDeleteSoft, Reason: intent.DeleteReason, RecoverUntil: cloneMutationInt64(intent.RecoverUntil),
		}
	}
	if deleteMutation != nil {
		operation, err := compileTypedDelete(intent, *deleteMutation, base)
		if err != nil {
			return richOperationPlan{}, err
		}
		plan.delete = operation
	}
	return plan, nil
}

func currentRichScalar(state protocol.TaskStateV3, field protocol.TaskMutationField) (json.RawMessage, bool, error) {
	var value any
	present := false
	switch field {
	case protocol.TaskFieldEstimatePoints:
		if state.EstimatePoints != nil {
			value, present = *state.EstimatePoints, true
		}
	case protocol.TaskFieldDueAt:
		if state.DueAt != nil {
			value, present = *state.DueAt, true
		}
	case protocol.TaskFieldExpiresAt:
		if state.ExpiresAt != nil {
			value, present = *state.ExpiresAt, true
		}
	case protocol.TaskFieldDesign:
		value, present = state.Design, state.Design != ""
	case protocol.TaskFieldTemplateID:
		value, present = state.TemplateID, state.TemplateID != ""
	case protocol.TaskFieldRecurrenceRule:
		value, present = state.RecurrenceRule, state.RecurrenceRule != ""
	case protocol.TaskFieldNextOccurrence:
		if state.NextOccurrence != nil {
			value, present = *state.NextOccurrence, true
		}
	case protocol.TaskFieldParentID:
		value, present = state.ParentID, state.ParentID != ""
	case protocol.TaskFieldPinned:
		value, present = state.Pinned, state.Pinned
	case protocol.TaskFieldHooked:
		value, present = state.Hooked, state.Hooked
	case protocol.TaskFieldCycleID:
		value, present = state.CycleID, state.CycleID != ""
	default:
		return nil, false, fmt.Errorf("field %q is not a direct rich scalar", field)
	}
	if !present {
		return nil, false, nil
	}
	raw, err := json.Marshal(value)
	return raw, true, err
}

func stringSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func currentRichSet(state protocol.TaskStateV3, field protocol.TaskMutationField) map[string]struct{} {
	values := []string(nil)
	switch field {
	case protocol.TaskFieldSkills:
		values = state.Skills
	case protocol.TaskFieldSpecIDs:
		values = state.SpecIDs
	case protocol.TaskFieldAliases:
		values = state.Aliases
	case protocol.TaskFieldLabelIDs:
		values = state.LabelIDs
	case protocol.TaskFieldProjectIDs:
		values = state.ProjectIDs
	}
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func compileTypedLifecycle(
	intent TaskMutationIntent,
	mutation TaskLifecycleMutation,
	base func(protocol.OperationName) protocol.Operation,
) (*protocol.Operation, error) {
	if err := validateTypedLifecycle(intent, mutation); err != nil {
		return nil, err
	}
	current := intent.Current
	sameDestination := current.Status == mutation.Status && current.StatusCategory == mutation.StatusCategory &&
		current.StatusReason == mutation.Reason && current.WorkflowStateID == mutation.WorkflowStateID
	switch mutation.Action {
	case materializer.LifecycleActionTransition:
		if sameDestination {
			return nil, nil
		}
	case materializer.LifecycleActionDefer:
		if sameDestination && int64PointersEqual(current.DeferUntil, mutation.DeferUntil) {
			return nil, nil
		}
	case materializer.LifecycleActionUndefer:
		if sameDestination && current.DeferUntil == nil {
			return nil, nil
		}
	case materializer.LifecycleActionReopen:
		if sameDestination && current.ClosedAt == nil && current.DeferUntil == nil {
			return nil, nil
		}
	case materializer.LifecycleActionArchive:
		if current.ArchivedAt != nil {
			return nil, nil
		}
	case materializer.LifecycleActionUnarchive:
		if current.ArchivedAt == nil {
			return nil, nil
		}
	case TaskLifecycleActionDuplicate:
		if current.DuplicateOf != "" && current.DuplicateOf != mutation.RelatedTaskID {
			return nil, &ConflictError{Resource: "task", Reason: "duplicate_target_conflict", Status: current.DuplicateOf}
		}
		if current.DuplicateOf == mutation.RelatedTaskID {
			return nil, nil
		}
		value, _ := json.Marshal(mutation.RelatedTaskID)
		op := base(protocol.OpFieldSet)
		op.Field, op.Value = string(protocol.TaskFieldDuplicateOf), value
		return &op, nil
	case materializer.LifecycleActionDuplicateMerge:
		if current.DuplicateOf != "" && current.DuplicateOf != mutation.RelatedTaskID {
			return nil, &ConflictError{Resource: "task", Reason: "duplicate_target_conflict", Status: current.DuplicateOf}
		}
		if current.DuplicateOf == mutation.RelatedTaskID && current.Status == "duplicate" {
			return nil, nil
		}
	case materializer.LifecycleActionSupersede:
		if current.SupersededBy != "" && current.SupersededBy != mutation.RelatedTaskID {
			return nil, &ConflictError{Resource: "task", Reason: "supersede_target_conflict", Status: current.SupersededBy}
		}
		if current.SupersededBy == mutation.RelatedTaskID && current.Status == "superseded" {
			return nil, nil
		}
	}
	payload, _ := json.Marshal(mutation.payload())
	op := base(protocol.OpLifecycleTransition)
	op.Value = payload
	return &op, nil
}

func validateTypedLifecycle(intent TaskMutationIntent, mutation TaskLifecycleMutation) error {
	requireDestination := func() error {
		if strings.TrimSpace(mutation.Status) == "" || !mutation.StatusCategory.Valid() {
			return fmt.Errorf("lifecycle action %q requires status and status_category", mutation.Action)
		}
		return nil
	}
	switch mutation.Action {
	case materializer.LifecycleActionTransition:
		if err := requireDestination(); err != nil {
			return err
		}
		if mutation.DeferUntil != nil || mutation.RelatedTaskID != "" {
			return fmt.Errorf("transition does not accept defer_until or related_task_id")
		}
	case materializer.LifecycleActionDefer:
		if err := requireDestination(); err != nil {
			return err
		}
		if mutation.Status != "deferred" || mutation.StatusCategory != protocol.StatusBacklog ||
			mutation.DeferUntil == nil || *mutation.DeferUntil <= intent.At.Unix() || mutation.RelatedTaskID != "" {
			return fmt.Errorf("defer requires deferred/backlog, a future defer_until, and no related_task_id")
		}
	case materializer.LifecycleActionUndefer, materializer.LifecycleActionReopen:
		if err := requireDestination(); err != nil {
			return err
		}
		if mutation.StatusCategory == protocol.StatusCompleted || mutation.StatusCategory == protocol.StatusCanceled || mutation.Status == "deferred" || mutation.DeferUntil != nil || mutation.RelatedTaskID != "" {
			return fmt.Errorf("lifecycle action %q requires a non-terminal, non-deferred destination and no auxiliary fields", mutation.Action)
		}
	case materializer.LifecycleActionArchive, materializer.LifecycleActionUnarchive:
		if mutation.Status != "" || mutation.StatusCategory != "" || mutation.WorkflowStateID != "" || mutation.DeferUntil != nil || mutation.RelatedTaskID != "" {
			return fmt.Errorf("lifecycle action %q does not accept destination or related fields", mutation.Action)
		}
	case TaskLifecycleActionDuplicate:
		if mutation.Status != "" || mutation.StatusCategory != "" || mutation.WorkflowStateID != "" || mutation.DeferUntil != nil || strings.TrimSpace(mutation.RelatedTaskID) == "" {
			return fmt.Errorf("duplicate requires only related_task_id")
		}
	case materializer.LifecycleActionDuplicateMerge:
		if mutation.Status != "duplicate" || mutation.StatusCategory != protocol.StatusCanceled || strings.TrimSpace(mutation.RelatedTaskID) == "" || mutation.DeferUntil != nil {
			return fmt.Errorf("duplicate-merge requires duplicate/canceled, related_task_id, and no defer_until")
		}
	case materializer.LifecycleActionSupersede:
		if mutation.Status != "superseded" || mutation.StatusCategory != protocol.StatusCanceled || strings.TrimSpace(mutation.RelatedTaskID) == "" || mutation.DeferUntil != nil {
			return fmt.Errorf("supersede requires superseded/canceled, related_task_id, and no defer_until")
		}
	default:
		return fmt.Errorf("unknown lifecycle action %q", mutation.Action)
	}
	return nil
}

func compileTypedDelete(
	intent TaskMutationIntent,
	mutation TaskDeleteMutation,
	base func(protocol.OperationName) protocol.Operation,
) (*protocol.Operation, error) {
	var name protocol.OperationName
	var payload any
	switch mutation.Action {
	case TaskDeleteSoft:
		if intent.Current.DeletedAt != nil {
			return nil, nil
		}
		if mutation.RecoverUntil != nil && *mutation.RecoverUntil <= intent.At.Unix() {
			return nil, fmt.Errorf("soft delete recovery deadline must be in the future")
		}
		name = protocol.OpDeleteSoft
		payload = materializer.DeleteSoftPayload{Reason: mutation.Reason, RecoverUntil: cloneMutationInt64(mutation.RecoverUntil)}
	case TaskDeleteRestore:
		if intent.Current.DeletedAt == nil {
			return nil, nil
		}
		name = protocol.OpDeleteRestore
		payload = materializer.DeleteRestorePayload{Reason: mutation.Reason}
	case TaskDeletePurge:
		if strings.EqualFold(intent.Current.Status, "purged") {
			return nil, nil
		}
		name = protocol.OpDeletePurgeMarker
		payload = materializer.PurgeMarkerPayload{Reason: mutation.Reason}
	default:
		return nil, fmt.Errorf("unknown delete action %q", mutation.Action)
	}
	raw, _ := json.Marshal(payload)
	op := base(name)
	op.Value = raw
	return &op, nil
}

func richScalarZeroEqual(field protocol.TaskMutationField, value json.RawMessage) bool {
	switch field {
	case protocol.TaskFieldDesign:
		return bytes.Equal(value, json.RawMessage(`""`))
	case protocol.TaskFieldPinned, protocol.TaskFieldHooked:
		return bytes.Equal(value, json.RawMessage(`false`))
	default:
		return false
	}
}

func int64PointersEqual(left, right *int64) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}
