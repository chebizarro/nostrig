package sqlcore

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestGuestVisibilityPredicateIsTaskOrProjectScopedAndFailClosed(t *testing.T) {
	record := indexstore.TaskRecord{
		Key:            indexstore.TaskKey{Repository: "repo", TaskID: "task-a"},
		CheckpointJSON: []byte(`{"task":{"project_ids":["project-a"]}}`),
	}
	for name, query := range map[string]indexstore.TaskQuery{
		"task":    {VisibilityRestricted: true, VisibleTaskIDs: []string{"task-a"}},
		"project": {VisibilityRestricted: true, VisibleProjectIDs: []string{"project-a"}},
	} {
		matched, err := taskMatchesScopes(record, query)
		if err != nil || !matched {
			t.Fatalf("%s visibility matched=%v err=%v", name, matched, err)
		}
	}
	for name, query := range map[string]indexstore.TaskQuery{
		"empty":         {VisibilityRestricted: true},
		"other-task":    {VisibilityRestricted: true, VisibleTaskIDs: []string{"task-b"}},
		"other-project": {VisibilityRestricted: true, VisibleProjectIDs: []string{"project-b"}},
	} {
		matched, err := taskMatchesScopes(record, query)
		if err != nil || matched {
			t.Fatalf("%s visibility matched=%v err=%v", name, matched, err)
		}
	}
	if !taskQueryNeedsScopeScan(indexstore.TaskQuery{VisibilityRestricted: true}) {
		t.Fatal("guest visibility must use the pre-pagination and count scan")
	}
}
