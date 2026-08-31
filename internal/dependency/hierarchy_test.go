package dependency

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestValidateScalarHierarchy(t *testing.T) {
	valid := map[string]protocol.TaskStateV3{
		"root":  {ID: "root", IssueType: "epic"},
		"child": {ID: "child", ParentID: "root"},
	}
	if err := validateScalarHierarchy(valid); err != nil {
		t.Fatal(err)
	}
	missing := map[string]protocol.TaskStateV3{"child": {ID: "child", ParentID: "missing"}}
	if err := validateScalarHierarchy(missing); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("missing parent error=%v", err)
	}
	nonEpic := map[string]protocol.TaskStateV3{
		"root": {ID: "root", IssueType: "task"}, "child": {ID: "child", ParentID: "root"},
	}
	if err := validateScalarHierarchy(nonEpic); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("non-epic parent error=%v", err)
	}
	cycle := map[string]protocol.TaskStateV3{
		"a": {ID: "a", IssueType: "epic", ParentID: "b"},
		"b": {ID: "b", IssueType: "epic", ParentID: "a"},
	}
	if err := validateScalarHierarchy(cycle); !errors.Is(err, indexstore.ErrHierarchyCycle) {
		t.Fatalf("cycle error=%v", err)
	}
}
