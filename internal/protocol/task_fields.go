package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// IsEpicIssueType reports whether the issue type denotes a hierarchy container.
func IsEpicIssueType(issueType string) bool {
	return strings.EqualFold(strings.TrimSpace(issueType), "epic")
}

// TaskMutationField is the closed rich-field vocabulary accepted by the V3
// task mutation compiler. Lifecycle-managed fields are named here so callers
// can describe the complete rich surface, but they are not direct scalar
// mutation targets.
type TaskMutationField string

// DisplayAliasMetadataKey certifies which member of TaskStateV3.Aliases is the
// authority-allocated stable display identifier.
const DisplayAliasMetadataKey = "manifest.display_alias"

const (
	TaskFieldEstimatePoints TaskMutationField = "estimate_points"
	TaskFieldDueAt          TaskMutationField = "due_at"
	TaskFieldDeferUntil     TaskMutationField = "defer_until"
	TaskFieldArchivedAt     TaskMutationField = "archived_at"
	TaskFieldDeletedAt      TaskMutationField = "deleted_at"
	TaskFieldRecoverUntil   TaskMutationField = "recover_until"
	TaskFieldExpiresAt      TaskMutationField = "expires_at"
	TaskFieldDesign         TaskMutationField = "design"
	TaskFieldTemplateID     TaskMutationField = "template_id"
	// TaskFieldRecurrenceRule and TaskFieldNextOccurrence are the recurrence
	// state a recurring task records about itself.
	//
	// TaskStateV3 has always carried both, and the materializer has always
	// applied them; nothing could write them, because they were absent from this
	// vocabulary. They are named here so a recurring instance can record the
	// canonical rule it came from and the next instant its series produces --
	// which is what keeps the answer to "when does this recur" in the task's own
	// signed state rather than in a worker's cursor, where losing the cursor
	// would lose the schedule.
	TaskFieldRecurrenceRule TaskMutationField = "recurrence_rule"
	TaskFieldNextOccurrence TaskMutationField = "next_occurrence"
	TaskFieldSkills         TaskMutationField = "skills"
	TaskFieldSpecIDs        TaskMutationField = "spec_ids"
	TaskFieldParentID       TaskMutationField = "parent_id"
	TaskFieldAliases        TaskMutationField = "aliases"
	TaskFieldDuplicateOf    TaskMutationField = "duplicate_of"
	TaskFieldSupersededBy   TaskMutationField = "superseded_by"
	TaskFieldPinned         TaskMutationField = "pinned"
	TaskFieldHooked         TaskMutationField = "hooked"
	TaskFieldStatus         TaskMutationField = "status"
	TaskFieldStatusCategory TaskMutationField = "status_category"
	// TaskFieldLabelIDs is the configured-label membership set. It is an
	// ordinary observed-remove string set: label groups constrain which batches
	// a coordinator will authorize, never how the set converges.
	TaskFieldLabelIDs TaskMutationField = "label_ids"
	// TaskFieldIntakeRequestRefs is the set of intake requests a task came
	// from. It is an ordinary observed-remove string set of intake coordinates,
	// so the link a triager creates by accepting a request is a signed
	// statement on the task itself rather than a row some projection keeps
	// about it -- which is what lets the task and the intake be read back
	// independently and still agree.
	TaskFieldIntakeRequestRefs TaskMutationField = "intake_request_refs"
	// TaskFieldProjectIDs is the task's project membership set. It is an
	// ordinary observed-remove string set whose values are stable project
	// coordinates, so a task belongs to a project by its own signed statement
	// and no project projection stores a member list to disagree with it.
	TaskFieldProjectIDs TaskMutationField = TaskMutationField(ProjectMembershipField)
	// TaskFieldCycleID is the task's cycle membership. It is a direct rich
	// scalar and not a set, unlike project membership: a task is in at most one
	// cycle, so two concurrent assignments are a genuine conflict for the task's
	// own last-writer rule to settle rather than a union that would put one task
	// in two cycles' velocity at once.
	TaskFieldCycleID TaskMutationField = TaskMutationField(CycleMembershipField)
)

// TaskScalarMutationAction is the closed direct-scalar mutation vocabulary.
type TaskScalarMutationAction string

const (
	TaskScalarSet   TaskScalarMutationAction = "set"
	TaskScalarClear TaskScalarMutationAction = "clear"
)

// TaskScalarMutation is one typed direct rich-scalar write or clear.
type TaskScalarMutation struct {
	Field  TaskMutationField        `json:"field"`
	Action TaskScalarMutationAction `json:"action"`
	Value  json.RawMessage          `json:"value,omitempty"`
}

// TaskStringSetMutation describes explicit value-level changes to one rich
// observed-remove string set.
type TaskStringSetMutation struct {
	Field   TaskMutationField `json:"field"`
	Set     *[]string         `json:"set,omitempty"`
	Adds    []string          `json:"adds,omitempty"`
	Removes []string          `json:"removes,omitempty"`
}

func (field TaskMutationField) Valid() bool {
	switch field {
	case TaskFieldEstimatePoints, TaskFieldDueAt, TaskFieldDeferUntil,
		TaskFieldArchivedAt, TaskFieldDeletedAt, TaskFieldRecoverUntil,
		TaskFieldExpiresAt, TaskFieldDesign, TaskFieldTemplateID,
		TaskFieldRecurrenceRule, TaskFieldNextOccurrence, TaskFieldSkills, TaskFieldSpecIDs,
		TaskFieldParentID, TaskFieldAliases, TaskFieldDuplicateOf,
		TaskFieldSupersededBy, TaskFieldPinned, TaskFieldHooked,
		TaskFieldStatus, TaskFieldStatusCategory, TaskFieldLabelIDs, TaskFieldProjectIDs,
		TaskFieldIntakeRequestRefs, TaskFieldCycleID:
		return true
	default:
		return false
	}
}

// DirectRichScalar reports whether field may travel through field/set or
// field/clear in TaskProtocolDelta. Lifecycle fields must use a typed lifecycle
// or delete mutation instead.
func (field TaskMutationField) DirectRichScalar() bool {
	switch field {
	case TaskFieldEstimatePoints, TaskFieldDueAt, TaskFieldExpiresAt,
		TaskFieldDesign, TaskFieldTemplateID, TaskFieldRecurrenceRule, TaskFieldNextOccurrence,
		TaskFieldParentID, TaskFieldPinned, TaskFieldHooked,
		TaskFieldCycleID:
		return true
	default:
		return false
	}
}

func (field TaskMutationField) RichStringSet() bool {
	return field == TaskFieldSkills || field == TaskFieldSpecIDs || field == TaskFieldAliases ||
		field == TaskFieldLabelIDs || field == TaskFieldProjectIDs ||
		field == TaskFieldIntakeRequestRefs
}

func (field TaskMutationField) LifecycleManaged() bool {
	return field.Valid() && !field.DirectRichScalar() && !field.RichStringSet()
}

// CanonicalTaskScalarMutation validates the field/action/value shape and
// returns a defensive canonical copy suitable for deterministic compilation.
func CanonicalTaskScalarMutation(input TaskScalarMutation) (TaskScalarMutation, error) {
	if !input.Field.DirectRichScalar() {
		return TaskScalarMutation{}, fmt.Errorf("field %q is not a direct rich scalar", input.Field)
	}
	switch input.Action {
	case TaskScalarClear:
		if len(bytes.TrimSpace(input.Value)) != 0 && !bytes.Equal(bytes.TrimSpace(input.Value), []byte("null")) {
			return TaskScalarMutation{}, fmt.Errorf("clear field %q must not include a value", input.Field)
		}
		return TaskScalarMutation{Field: input.Field, Action: input.Action}, nil
	case TaskScalarSet:
		value, err := canonicalRichScalarValue(input.Field, input.Value)
		if err != nil {
			return TaskScalarMutation{}, err
		}
		return TaskScalarMutation{Field: input.Field, Action: input.Action, Value: value}, nil
	default:
		return TaskScalarMutation{}, fmt.Errorf("unknown scalar action %q", input.Action)
	}
}

func canonicalRichScalarValue(field TaskMutationField, raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("set field %q requires a value", field)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("field %q value: %w", field, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("field %q value must contain one JSON value", field)
	}
	switch field {
	case TaskFieldEstimatePoints:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("field %q requires a non-negative int32", field)
		}
		integer, err := number.Int64()
		if err != nil || integer < 0 || integer > int64(^uint32(0)>>1) {
			return nil, fmt.Errorf("field %q requires a non-negative int32", field)
		}
		return json.Marshal(integer)
	case TaskFieldDueAt, TaskFieldExpiresAt:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("field %q requires Unix seconds", field)
		}
		integer, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("field %q requires Unix seconds", field)
		}
		return json.Marshal(integer)
	case TaskFieldDesign:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("field %q requires a string", field)
		}
		return json.Marshal(text)
	case TaskFieldTemplateID:
		text, ok := value.(string)
		if !ok || text == "" || text != strings.TrimSpace(text) || len(text) > MaxFormulaFieldBytes || strings.ContainsAny(text, "\x00\r\n") {
			return nil, fmt.Errorf("field %q requires a canonical non-empty identifier", field)
		}
		// A value that claims to be exact template provenance has to be exact
		// template provenance. The field is otherwise one opaque string -- the
		// formula subsystem already writes `formula@revision/step` into it, and
		// those legacy values stay readable -- so without this check anyone
		// could write a well-formed-looking reference to a revision that does
		// not exist and have every later reader treat it as proof.
		if IsTemplateTaskReferenceV1(text) {
			if _, _, err := ParseTemplateTaskReferenceV1(text); err != nil {
				return nil, fmt.Errorf("field %q: %w", field, err)
			}
		}
		return json.Marshal(text)
	case TaskFieldRecurrenceRule:
		// A rule is stored as one opaque string, so it is required to be the
		// one canonical spelling of a schedule this contract defines. Accepting
		// free text would let a task advertise a recurrence no reader could
		// recompute, which is exactly the state the field exists to prevent.
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("field %q requires a canonical recurrence rule", field)
		}
		if _, err := ParseRecurrenceRuleV1(text); err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
		return json.Marshal(text)
	case TaskFieldNextOccurrence:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("field %q requires Unix seconds", field)
		}
		integer, err := number.Int64()
		if err != nil || integer <= 0 {
			return nil, fmt.Errorf("field %q requires positive Unix seconds", field)
		}
		return json.Marshal(integer)
	case TaskFieldParentID:
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) != text || text == "" || len(text) > 256 || strings.ContainsAny(text, "\x00\r\n") {
			return nil, fmt.Errorf("field %q requires a canonical non-empty task ID of at most 256 bytes", field)
		}
		return json.Marshal(text)
	case TaskFieldPinned, TaskFieldHooked:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("field %q requires a boolean", field)
		}
		return json.Marshal(flag)
	case TaskFieldCycleID:
		// A membership value is a stable cycle coordinate, not a free string.
		// Admitting anything else would let a task claim membership in something
		// no reference could ever resolve, and no velocity record could count.
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("field %q requires a cycle coordinate", field)
		}
		if _, _, _, _, err := ParseCycleCoordinate(text); err != nil {
			return nil, fmt.Errorf("field %q requires a cycle coordinate: %w", field, err)
		}
		return json.Marshal(text)
	default:
		return nil, fmt.Errorf("field %q is not a direct rich scalar", field)
	}
}

// CanonicalTaskStringSetMutation validates one typed rich string-set mutation.
// Alias values are stable identifiers and therefore must already be trimmed,
// non-empty strings bounded to 256 bytes.
func CanonicalTaskStringSetMutation(input TaskStringSetMutation) (TaskStringSetMutation, error) {
	if !input.Field.RichStringSet() {
		return TaskStringSetMutation{}, fmt.Errorf("field %q is not a rich string set", input.Field)
	}
	output := input
	if input.Set != nil {
		copy := append([]string(nil), (*input.Set)...)
		output.Set = &copy
	}
	output.Adds = append([]string(nil), input.Adds...)
	output.Removes = append([]string(nil), input.Removes...)
	seen := make(map[string]struct{})
	validate := func(kind string, values []string) error {
		for _, value := range values {
			if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") || (input.Field == TaskFieldAliases && len(value) > 256) {
				return fmt.Errorf("set field %q has invalid %s value %q", input.Field, kind, value)
			}
			// A membership value is a stable project coordinate, not a free
			// string. Admitting anything else here would let a task claim
			// membership in something no reference could ever resolve.
			if input.Field == TaskFieldProjectIDs {
				if _, _, _, _, err := ParseProjectCoordinate(value); err != nil {
					return fmt.Errorf("set field %q %s value %q is not a project coordinate: %w", input.Field, kind, value, err)
				}
			}
			key := kind + "\x00" + value
			if _, exists := seen[key]; exists {
				return fmt.Errorf("set field %q contains duplicate %s value %q", input.Field, kind, value)
			}
			seen[key] = struct{}{}
		}
		return nil
	}
	if output.Set != nil {
		if err := validate("replacement", *output.Set); err != nil {
			return TaskStringSetMutation{}, err
		}
	}
	if err := validate("add", output.Adds); err != nil {
		return TaskStringSetMutation{}, err
	}
	if err := validate("remove", output.Removes); err != nil {
		return TaskStringSetMutation{}, err
	}
	return output, nil
}
