package mutationqueue_test

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/mutationqueue"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The queue must never carry its own allowlist. This test pins the delegation:
// the answer for every operation has to be the registry's answer.
func TestCheckEligibilityDelegatesToTheRegistry(t *testing.T) {
	cases := []struct {
		operation string
		params    map[string]any
	}{
		{"task-create", map[string]any{"repo_addr": testRepository, "task_id": "t-1", "title": "x"}},
		{"task-update", updateParams("t-1")},
		{"task-pin", map[string]any{"task_id": "t-1", "base_event_id": "rev-1"}},
		{"task-claim", map[string]any{"task_id": "t-1", "base_event_id": "rev-1"}},
		{"task-close", map[string]any{"task_id": "t-1", "base_event_id": "rev-1"}},
		{"memory-forget", map[string]any{"repo_addr": testRepository}},
		{"task-invented", map[string]any{}},
	}
	for _, testCase := range cases {
		queueErr := mutationqueue.CheckEligibility(testCase.operation, testCase.params)
		registryErr := taskfabric.QueueEligibilityForCLIOperation(testCase.operation, testCase.params)
		if (queueErr == nil) != (registryErr == nil) {
			t.Errorf("operation %q: queue=%v registry=%v", testCase.operation, queueErr, registryErr)
		}
		if queueErr != nil && !mutationqueue.IneligibleError(queueErr) {
			t.Errorf("operation %q refusal is not classified as ineligible: %v", testCase.operation, queueErr)
		}
	}
}

func TestIneligibleErrorIgnoresUnrelatedFailures(t *testing.T) {
	if mutationqueue.IneligibleError(nil) {
		t.Error("nil must not be an eligibility refusal")
	}
	if mutationqueue.IneligibleError(errors.New("relay unreachable")) {
		t.Error("an unrelated failure must not be an eligibility refusal")
	}
}

// The reconciliation target is read from the registry's mutation kind so the
// queue cannot invent a classification the method surface does not declare.
func TestResourceForUsesTheRegistryMutationKind(t *testing.T) {
	task, err := mutationqueue.ResourceFor("task-update", updateParams("task-7"))
	if err != nil {
		t.Fatalf("task resource: %v", err)
	}
	if task.Kind != string(taskfabric.MutationTask) || task.ResourceID != "task-7" {
		t.Fatalf("task resource = %+v", task)
	}
	if len(task.IndexKeys) != 1 || task.IndexKeys[0] != "task:task-7" {
		t.Fatalf("task index keys = %v", task.IndexKeys)
	}

	comment, err := mutationqueue.ResourceFor("task-comment-add", map[string]any{
		"task_id": "task-8", "base_event_id": "rev-1", "body": "note",
	})
	if err != nil {
		t.Fatalf("comment resource: %v", err)
	}
	if comment.Kind != string(taskfabric.MutationComment) || comment.ResourceID != "task-8" {
		t.Fatalf("comment resource = %+v", comment)
	}

	memory, err := mutationqueue.ResourceFor("memory-remember", map[string]any{
		"repo_addr": testRepository, "identifier": "fleet-policy",
	})
	if err != nil {
		t.Fatalf("memory resource: %v", err)
	}
	if memory.Kind != string(taskfabric.MutationMemory) || memory.ResourceID != "fleet-policy" {
		t.Fatalf("memory resource = %+v", memory)
	}
}

func TestResourceForFailsClosed(t *testing.T) {
	if _, err := mutationqueue.ResourceFor("task-invented", map[string]any{}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Error("an unknown operation must not resolve to a resource")
	}
	if _, err := mutationqueue.ResourceFor("task-update", map[string]any{"description": "x"}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Error("a task mutation without a task id must not resolve to a resource")
	}
	if _, err := mutationqueue.ResourceFor("queue-list", map[string]any{"repo_addr": testRepository}); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Error("a read-only method has no queueable resource")
	}
}
