package protocol

import (
	"encoding/json"
	"testing"
)

func TestTaskMutationFieldVocabularyAndCanonicalScalars(t *testing.T) {
	for _, field := range []TaskMutationField{
		TaskFieldEstimatePoints, TaskFieldDueAt, TaskFieldDeferUntil,
		TaskFieldArchivedAt, TaskFieldDeletedAt, TaskFieldRecoverUntil,
		TaskFieldExpiresAt, TaskFieldDesign, TaskFieldSkills, TaskFieldSpecIDs,
		TaskFieldDuplicateOf, TaskFieldSupersededBy, TaskFieldPinned,
		TaskFieldHooked, TaskFieldStatus, TaskFieldStatusCategory, TaskFieldParentID, TaskFieldAliases,
	} {
		if !field.Valid() {
			t.Fatalf("field %q is not valid", field)
		}
	}
	for _, test := range []struct {
		name  string
		field TaskMutationField
		raw   string
		want  string
	}{
		{name: "estimate", field: TaskFieldEstimatePoints, raw: "12", want: "12"},
		{name: "due", field: TaskFieldDueAt, raw: "1700000000", want: "1700000000"},
		{name: "expires", field: TaskFieldExpiresAt, raw: "1800000000", want: "1800000000"},
		{name: "design", field: TaskFieldDesign, raw: `"proposal"`, want: `"proposal"`},
		{name: "parent", field: TaskFieldParentID, raw: `"epic-1"`, want: `"epic-1"`},
		{name: "pinned", field: TaskFieldPinned, raw: "true", want: "true"},
		{name: "hooked", field: TaskFieldHooked, raw: "false", want: "false"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := CanonicalTaskScalarMutation(TaskScalarMutation{
				Field: test.field, Action: TaskScalarSet, Value: json.RawMessage(test.raw),
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(got.Value) != test.want {
				t.Fatalf("canonical value = %s, want %s", got.Value, test.want)
			}
		})
	}
}

func TestCanonicalTaskAliasMutation(t *testing.T) {
	values := []string{"legacy", "bd-a1b2.1"}
	got, err := CanonicalTaskStringSetMutation(TaskStringSetMutation{Field: TaskFieldAliases, Set: &values})
	if err != nil || got.Set == nil || len(*got.Set) != 2 {
		t.Fatalf("canonical aliases=%#v err=%v", got, err)
	}
	for _, invalid := range []TaskStringSetMutation{
		{Field: TaskFieldAliases, Adds: []string{" bad"}},
		{Field: TaskFieldAliases, Adds: []string{"same", "same"}},
		{Field: TaskFieldDesign, Adds: []string{"x"}},
	} {
		if _, err := CanonicalTaskStringSetMutation(invalid); err == nil {
			t.Fatalf("invalid alias mutation accepted: %#v", invalid)
		}
	}
}

func TestTaskMutationScalarSchemaRejectsInvalidAndLifecycleFields(t *testing.T) {
	for _, test := range []TaskScalarMutation{
		{Field: TaskFieldEstimatePoints, Action: TaskScalarSet, Value: json.RawMessage(`-1`)},
		{Field: TaskFieldDueAt, Action: TaskScalarSet, Value: json.RawMessage(`1.5`)},
		{Field: TaskFieldPinned, Action: TaskScalarSet, Value: json.RawMessage(`"true"`)},
		{Field: TaskFieldSkills, Action: TaskScalarSet, Value: json.RawMessage(`"go"`)},
		{Field: TaskFieldDeferUntil, Action: TaskScalarSet, Value: json.RawMessage(`10`)},
		{Field: TaskMutationField("unknown"), Action: TaskScalarSet, Value: json.RawMessage(`1`)},
		{Field: TaskFieldDesign, Action: TaskScalarMutationAction("replace"), Value: json.RawMessage(`"x"`)},
		{Field: TaskFieldDesign, Action: TaskScalarClear, Value: json.RawMessage(`"x"`)},
	} {
		if _, err := CanonicalTaskScalarMutation(test); err == nil {
			t.Fatalf("invalid mutation was accepted: %#v", test)
		}
	}
	cleared, err := CanonicalTaskScalarMutation(TaskScalarMutation{Field: TaskFieldDesign, Action: TaskScalarClear})
	if err != nil || len(cleared.Value) != 0 {
		t.Fatalf("clear canonicalization = %#v, %v", cleared, err)
	}
}
