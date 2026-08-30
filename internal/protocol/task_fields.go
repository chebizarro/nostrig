package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// TaskMutationField is the closed rich-field vocabulary accepted by the V3
// task mutation compiler. Lifecycle-managed fields are named here so callers
// can describe the complete rich surface, but they are not direct scalar
// mutation targets.
type TaskMutationField string

const (
	TaskFieldEstimatePoints TaskMutationField = "estimate_points"
	TaskFieldDueAt          TaskMutationField = "due_at"
	TaskFieldDeferUntil     TaskMutationField = "defer_until"
	TaskFieldArchivedAt     TaskMutationField = "archived_at"
	TaskFieldDeletedAt      TaskMutationField = "deleted_at"
	TaskFieldRecoverUntil   TaskMutationField = "recover_until"
	TaskFieldExpiresAt      TaskMutationField = "expires_at"
	TaskFieldDesign         TaskMutationField = "design"
	TaskFieldSkills         TaskMutationField = "skills"
	TaskFieldSpecIDs        TaskMutationField = "spec_ids"
	TaskFieldDuplicateOf    TaskMutationField = "duplicate_of"
	TaskFieldSupersededBy   TaskMutationField = "superseded_by"
	TaskFieldPinned         TaskMutationField = "pinned"
	TaskFieldHooked         TaskMutationField = "hooked"
	TaskFieldStatus         TaskMutationField = "status"
	TaskFieldStatusCategory TaskMutationField = "status_category"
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
		TaskFieldExpiresAt, TaskFieldDesign, TaskFieldSkills, TaskFieldSpecIDs,
		TaskFieldDuplicateOf, TaskFieldSupersededBy, TaskFieldPinned,
		TaskFieldHooked, TaskFieldStatus, TaskFieldStatusCategory:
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
		TaskFieldDesign, TaskFieldPinned, TaskFieldHooked:
		return true
	default:
		return false
	}
}

func (field TaskMutationField) RichStringSet() bool {
	return field == TaskFieldSkills || field == TaskFieldSpecIDs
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
	case TaskFieldPinned, TaskFieldHooked:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("field %q requires a boolean", field)
		}
		return json.Marshal(flag)
	default:
		return nil, fmt.Errorf("field %q is not a direct rich scalar", field)
	}
}
