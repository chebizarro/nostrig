package taskfabric_test

import (
	"errors"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// queueableOperations is the reviewed offline-queue surface. It is written out
// in full rather than derived from the registry so that adding a policy to a
// descriptor cannot silently widen what a disconnected client may hold locally:
// the widening has to be made here, deliberately, too.
var queueableOperations = map[string]taskfabric.OfflineQueuePolicy{
	"task-create":      taskfabric.OfflineQueueValidateParams,
	"task-update":      taskfabric.OfflineQueueValidateParams,
	"task-pin":         taskfabric.OfflineQueueAllowed,
	"task-unpin":       taskfabric.OfflineQueueAllowed,
	"task-hook":        taskfabric.OfflineQueueAllowed,
	"task-unhook":      taskfabric.OfflineQueueAllowed,
	"task-comment-add": taskfabric.OfflineQueueAllowed,
	"task-note-add":    taskfabric.OfflineQueueAllowed,
	"memory-remember":  taskfabric.OfflineQueueAllowed,
}

// Every registry row must state a policy. The zero value is invalid precisely
// so a newly added method cannot inherit queueability by omission.
func TestEveryMethodDeclaresAnOfflineQueuePolicy(t *testing.T) {
	descriptors := taskfabric.MethodDescriptors()
	if len(descriptors) == 0 {
		t.Fatal("expected a populated method registry")
	}
	for _, descriptor := range descriptors {
		switch descriptor.OfflineQueue {
		case taskfabric.OfflineQueueNever,
			taskfabric.OfflineQueueAllowed,
			taskfabric.OfflineQueueValidateParams:
		default:
			t.Errorf("method %q declares offline queue policy %q", descriptor.Name, descriptor.OfflineQueue)
		}
	}
}

// The queueable surface must be exactly the reviewed one, in both directions.
func TestOfflineQueueSurfaceMatchesTheReviewedTable(t *testing.T) {
	seen := map[string]bool{}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		expected, queueable := queueableOperations[descriptor.CLIOperation]
		if queueable {
			seen[descriptor.CLIOperation] = true
			if descriptor.OfflineQueue != expected {
				t.Errorf("operation %q policy = %q, want %q",
					descriptor.CLIOperation, descriptor.OfflineQueue, expected)
			}
			continue
		}
		if descriptor.OfflineQueue != taskfabric.OfflineQueueNever {
			t.Errorf("operation %q is not reviewed for queueing but declares %q",
				descriptor.CLIOperation, descriptor.OfflineQueue)
		}
	}
	for operation := range queueableOperations {
		if !seen[operation] {
			t.Errorf("reviewed queueable operation %q is not registered", operation)
		}
	}
}

// Authoritative operations must be refused before anything is stored. A locally
// accepted claim or status change would assert an authority decision that has
// not happened.
func TestOnlineOnlyOperationsAreRefused(t *testing.T) {
	for _, operation := range []string{
		"task-claim", "task-release", "task-assign", "task-close",
		"task-defer", "task-undefer", "task-reopen", "task-archive", "task-unarchive",
		"task-duplicate", "task-duplicate-merge", "task-delete", "task-restore",
		"task-purge", "task-supersede", "epic-close-eligible",
		"task-comment-edit", "task-comment-delete", "memory-forget",
		"queue-enqueue", "queue-claim-next", "queue-list",
		"formula-publish", "molecule-pour", "molecule-promote", "molecule-burn",
		"molecule-gate-respond", "beads-import-plan", "beads-import-apply",
		"beads-revert-plan", "beads-revert-apply", "task-quality-status",
		"memory-list", "memory-recall", "memory-prime",
	} {
		err := taskfabric.QueueEligibilityForCLIOperation(operation, map[string]any{"task_id": "t-1"})
		if err == nil {
			t.Errorf("operation %q must not be queueable offline", operation)
			continue
		}
		if !errors.Is(err, taskfabric.ErrQueueIneligible) {
			t.Errorf("operation %q refusal does not wrap ErrQueueIneligible: %v", operation, err)
		}
	}
}

// An operation the registry does not know must fail closed rather than fall
// through to a permissive default.
func TestUnknownOperationsFailClosed(t *testing.T) {
	for _, operation := range []string{"", "  ", "task/update", "task-invent", "task-update-offline"} {
		if err := taskfabric.QueueEligibilityForCLIOperation(operation, nil); err == nil {
			t.Errorf("unknown operation %q must be refused", operation)
		} else if !errors.Is(err, taskfabric.ErrQueueIneligible) {
			t.Errorf("unknown operation %q refusal does not wrap ErrQueueIneligible: %v", operation, err)
		}
	}
}

// Each settled task-update field must be individually queueable, so a partial
// edit is never blocked by an unrelated field's policy.
func TestQueueableTaskUpdateFields(t *testing.T) {
	for _, field := range []string{
		"title", "description", "priority", "epic", "notes",
		"set_labels", "add_labels", "remove_labels",
		"add_dependencies", "remove_dependencies",
		"add_typed_dependencies", "remove_typed_dependencies",
		"add_edges", "remove_edge_ids",
		"design", "due_at", "expires_at", "estimate_points",
		"set_skills", "add_skills", "remove_skills",
		"set_spec_ids", "add_spec_ids", "remove_spec_ids",
	} {
		params := map[string]any{
			"task_id": "t-1", "base_event_id": "rev-1", "repo_addr": "30617:pub:repo",
			field: "value",
		}
		if err := taskfabric.QueueEligibilityForCLIOperation("task-update", params); err != nil {
			t.Errorf("task-update field %q should be queueable: %v", field, err)
		}
	}
}

// Authority-bearing and unreviewed fields must be refused, and the refusal must
// name the offending field so an operator is not left guessing.
func TestRefusedTaskUpdateFields(t *testing.T) {
	for _, field := range []string{
		"status", "assignee", "status_reason", "blocker_description", "evidence_ids",
		"checkpoint_summary", "checkpoint_id", "checkpoint_status", "checkpoint_evidence_ids",
		"request_validation", "reviewer", "review_requirements",
		"execution_attempt_id", "attempt_status", "attempt_status_reason", "attempt_branch",
		"attempt_commits", "attempt_pull_requests", "attempt_evidence_ids",
		"agent_session_status", "feature_id", "nip34_event_id", "nip34_kind",
		"totally_unknown_field",
	} {
		params := map[string]any{"task_id": "t-1", "base_event_id": "rev-1", field: "value"}
		err := taskfabric.QueueEligibilityForCLIOperation("task-update", params)
		if err == nil {
			t.Errorf("task-update field %q must be refused offline", field)
			continue
		}
		var refusal *taskfabric.QueueEligibilityError
		if !errors.As(err, &refusal) {
			t.Errorf("field %q refusal is not a QueueEligibilityError: %v", field, err)
			continue
		}
		if refusal.Field != field {
			t.Errorf("refusal for %q names field %q", field, refusal.Field)
		}
	}
}

// Routing parameters address a mutation; they are not the mutation. An update
// carrying only routing has nothing to queue.
func TestTaskUpdateRequiresAQueueableChange(t *testing.T) {
	params := map[string]any{"task_id": "t-1", "base_event_id": "rev-1", "repo_addr": "30617:pub:repo"}
	if err := taskfabric.QueueEligibilityForCLIOperation("task-update", params); err == nil {
		t.Fatal("an update with no changed field must be refused")
	}
}

// clear_fields must be held to the same surface as a set: clearing a field a
// client may not set would be an equivalent bypass.
func TestClearFieldsAreValidatedAgainstTheSameSurface(t *testing.T) {
	base := func(value any) map[string]any {
		return map[string]any{"task_id": "t-1", "base_event_id": "rev-1", "clear_fields": value}
	}
	if err := taskfabric.QueueEligibilityForCLIOperation("task-update", base([]string{"design", "due_at"})); err != nil {
		t.Fatalf("clearing reviewed fields should be queueable: %v", err)
	}
	if err := taskfabric.QueueEligibilityForCLIOperation("task-update", base([]any{"expires_at"})); err != nil {
		t.Fatalf("clearing via []any should be queueable: %v", err)
	}
	for _, value := range []any{
		[]string{"status"},
		[]any{"assignee"},
		[]any{"unknown_field"},
		[]string{},
		[]any{42},
		map[string]any{"design": true},
		[]string{"clear_fields"},
	} {
		if err := taskfabric.QueueEligibilityForCLIOperation("task-update", base(value)); err == nil {
			t.Errorf("clear_fields %#v must be refused", value)
		}
	}
}

// A queued create must never presume a display identity or certification the
// coordinator has not granted.
func TestTaskCreateRefusesDisplayAllocation(t *testing.T) {
	allowed := map[string]any{
		"repo_addr": "30617:pub:repo", "task_id": "t-1", "title": "offline task",
		"description": "body", "priority": "2", "parent": "t-0", "epic": "t-0",
	}
	if err := taskfabric.QueueEligibilityForCLIOperation("task-create", allowed); err != nil {
		t.Fatalf("a plain create should be queueable: %v", err)
	}
	for _, field := range []string{
		"alias", "provisional_alias", "display_prefix", "allocation_id",
		"allocate_display_id", "allocate_display_ids", "root_alias",
		"certification_id", "certify",
	} {
		params := map[string]any{"repo_addr": "30617:pub:repo", "task_id": "t-1", "title": "x", field: "value"}
		if err := taskfabric.QueueEligibilityForCLIOperation("task-create", params); err == nil {
			t.Errorf("task-create must refuse %q offline", field)
		}
	}
}

// An always-allowed operation accepts its parameters without a field policy.
func TestAllowedOperationsAcceptTheirParameters(t *testing.T) {
	for _, operation := range []string{"task-pin", "task-unpin", "task-hook", "task-unhook", "task-comment-add", "task-note-add"} {
		params := map[string]any{"task_id": "t-1", "base_event_id": "rev-1", "body": "note"}
		if err := taskfabric.QueueEligibilityForCLIOperation(operation, params); err != nil {
			t.Errorf("operation %q should be queueable: %v", operation, err)
		}
	}
	if err := taskfabric.QueueEligibilityForCLIOperation("memory-remember", map[string]any{
		"repo_addr": "30617:pub:repo", "operation_event": map[string]any{},
	}); err != nil {
		t.Errorf("memory-remember should be queueable: %v", err)
	}
}
