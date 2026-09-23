package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestRichTaskUpdateDeltaParsesFieldsSetsAndClears(t *testing.T) {
	delta, err := richTaskUpdateDelta(map[string]any{
		"estimate_points": json.Number("8"),
		"due_at":          "2026-09-01T12:00:00Z",
		"design":          "proposal",
		"clear_fields":    []any{"expires_at"},
		"set_skills":      []any{"go", "nostr"},
		"add_spec_ids":    []any{"spec-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if delta == nil || len(delta.Scalars) != 4 || len(delta.Sets) != 2 {
		t.Fatalf("rich delta = %#v", delta)
	}
	scalars := make(map[protocol.TaskMutationField]protocol.TaskScalarMutation, len(delta.Scalars))
	for _, mutation := range delta.Scalars {
		scalars[mutation.Field] = mutation
	}
	if string(scalars[protocol.TaskFieldEstimatePoints].Value) != "8" || scalars[protocol.TaskFieldExpiresAt].Action != protocol.TaskScalarClear {
		t.Fatalf("scalar delta = %#v", delta.Scalars)
	}
	if delta.Sets[0].Set == nil || len(*delta.Sets[0].Set) != 2 || delta.Sets[1].Adds[0] != "spec-1" {
		t.Fatalf("set delta = %#v", delta.Sets)
	}
}

func TestRichTaskUpdateDeltaRejectsAmbiguousOrMalformedInput(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"fractional estimate": {"estimate_points": json.Number("1.5")},
		"invalid date":        {"due_at": "tomorrow"},
		"duplicate value":     {"add_skills": []any{"go", "go"}},
		"replace and add":     {"set_skills": []any{"go"}, "add_skills": []any{"rust"}},
		"set and clear":       {"design": "proposal", "clear_fields": []any{"design"}},
		"unknown clear":       {"clear_fields": []any{"title"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := richTaskUpdateDelta(params); err == nil {
				t.Fatalf("accepted malformed params %#v", params)
			}
		})
	}
}

func TestRichLifecycleMethodsReachHandlerAsTypedDeltas(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	future := now.Add(time.Hour).Format(time.RFC3339)
	methods := []struct {
		method string
		params map[string]any
		check  func(*TaskProtocolDelta) bool
	}{
		{"task/defer", map[string]any{"defer_until": future}, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionDefer
		}},
		{"task/undefer", map[string]any{"status": "open"}, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionUndefer
		}},
		{"task/reopen", nil, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionReopen
		}},
		{"task/archive", nil, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionArchive
		}},
		{"task/unarchive", nil, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionUnarchive
		}},
		{"task/pin", nil, func(d *TaskProtocolDelta) bool { return scalarBoolMutation(d, protocol.TaskFieldPinned, true) }},
		{"task/unpin", nil, func(d *TaskProtocolDelta) bool { return scalarBoolMutation(d, protocol.TaskFieldPinned, false) }},
		{"task/hook", nil, func(d *TaskProtocolDelta) bool { return scalarBoolMutation(d, protocol.TaskFieldHooked, true) }},
		{"task/unhook", nil, func(d *TaskProtocolDelta) bool { return scalarBoolMutation(d, protocol.TaskFieldHooked, false) }},
		{"task/duplicate", map[string]any{"duplicate_of": "task-original"}, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == TaskLifecycleActionDuplicate && d.Lifecycle.RelatedTaskID == "task-original"
		}},
		{"task/duplicate-merge", map[string]any{"duplicate_of": "task-original"}, func(d *TaskProtocolDelta) bool {
			return d.Lifecycle != nil && d.Lifecycle.Action == materializer.LifecycleActionDuplicateMerge
		}},
		{"task/delete", map[string]any{"recover_until": future}, func(d *TaskProtocolDelta) bool {
			return d.Delete != nil && d.Delete.Action == TaskDeleteSoft && d.Delete.RecoverUntil != nil
		}},
		{"task/restore", nil, func(d *TaskProtocolDelta) bool { return d.Delete != nil && d.Delete.Action == TaskDeleteRestore }},
		{"task/purge", map[string]any{"reason": "retention elapsed"}, func(d *TaskProtocolDelta) bool { return d.Delete != nil && d.Delete.Action == TaskDeletePurge }},
	}
	for index, test := range methods {
		t.Run(test.method, func(t *testing.T) {
			base := testID(byte(index + 1)).Hex()
			ledger := &memoryLedger{
				tasks: map[string]*beadspb.Issue{
					"task-1":        {Id: "task-1", Title: "task", Status: beadspb.Status_STATUS_OPEN, Repository: "30617:owner:repo"},
					"task-original": {Id: "task-original", Title: "original", Status: beadspb.Status_STATUS_OPEN, Repository: "30617:owner:repo"},
				},
				taskEventIDs: map[string]string{"task-1": base}, queues: map[string][]string{},
			}
			handler := testHandler(ledger)
			if test.method == "task/purge" {
				handler.DualWrite = &DualWriteConfig{Mode: ModeDualWrite, MigrationAuthorization: materializer.AuthorizationDecision{
					Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation, materializer.CapabilityPurge, materializer.CapabilityCoordination},
				}}
			}
			params := map[string]any{"task_id": "task-1", "base_event_id": base}
			for key, value := range test.params {
				params[key] = value
			}
			event, err := nip34.BuildContextVMCommand(test.method, "server", params, now)
			if err != nil {
				t.Fatal(err)
			}
			event.ID, event.PubKey = testID(byte(index+40)), testPubKey(1)
			response, err := handler.HandleIntent(t.Context(), event, now)
			if err != nil {
				t.Fatal(err)
			}
			if ledger.lastProtocolDelta == nil || !test.check(ledger.lastProtocolDelta) {
				t.Fatalf("handler delta = %#v response=%s", ledger.lastProtocolDelta, response.Content)
			}
		})
	}
}

type duplicateStateLedger struct {
	*memoryLedger
	states map[string]protocol.TaskStateV3
}

func (l *duplicateStateLedger) DuplicateTaskState(_ context.Context, _ string, taskID string) (protocol.TaskStateV3, bool, error) {
	state, found := l.states[taskID]
	return state, found, nil
}

func TestDuplicateTargetPreflightRejectsInvalidGraphEdges(t *testing.T) {
	const repository = "30617:owner:repo"
	deletedAt := int64(1)
	for _, test := range []struct {
		name       string
		targetID   string
		targetRepo string
		state      protocol.TaskStateV3
		reason     string
	}{
		{name: "self", targetID: "source", targetRepo: repository, reason: "duplicate_self_link"},
		{name: "missing", targetID: "missing", reason: "duplicate_target_not_found"},
		{name: "repository mismatch", targetID: "target", targetRepo: "30617:owner:other", reason: "duplicate_target_repository_mismatch"},
		{name: "soft deleted", targetID: "target", targetRepo: repository, state: protocol.TaskStateV3{ID: "target", Repository: repository, DeletedAt: &deletedAt}, reason: "duplicate_target_deleted"},
		{name: "purged", targetID: "target", targetRepo: repository, state: protocol.TaskStateV3{ID: "target", Repository: repository, Status: "purged"}, reason: "duplicate_target_deleted"},
		{name: "chain or cycle", targetID: "target", targetRepo: repository, state: protocol.TaskStateV3{ID: "target", Repository: repository, DuplicateOf: "canonical"}, reason: "duplicate_target_not_canonical"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tasks := map[string]*beadspb.Issue{"source": {Id: "source", Repository: repository}}
			states := map[string]protocol.TaskStateV3{}
			if test.targetRepo != "" {
				tasks[test.targetID] = &beadspb.Issue{Id: test.targetID, Repository: test.targetRepo}
			}
			if test.state.ID != "" {
				states[test.targetID] = test.state
			}
			ledger := &duplicateStateLedger{memoryLedger: &memoryLedger{tasks: tasks}, states: states}
			err := preflightDuplicateTarget(t.Context(), ledger, repository, "source", test.targetID)
			var conflict *ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != test.reason {
				t.Fatalf("err=%v conflict=%#v", err, conflict)
			}
		})
	}

	valid := &duplicateStateLedger{memoryLedger: &memoryLedger{tasks: map[string]*beadspb.Issue{
		"source": {Id: "source", Repository: repository}, "target": {Id: "target", Repository: repository},
	}}, states: map[string]protocol.TaskStateV3{"target": {ID: "target", Repository: repository, Status: "open"}}}
	if err := preflightDuplicateTarget(t.Context(), valid, repository, "source", "target"); err != nil {
		t.Fatalf("valid target err=%v", err)
	}
}

type duplicatePreparingLedger struct {
	*duplicateStateLedger
	prepareCalls int
}

func (l *duplicatePreparingLedger) PrepareTaskMutation(context.Context, TaskMutationRequest, TaskMutation) (*MutationBundle, error) {
	l.prepareCalls++
	return nil, errors.New("unexpected duplicate mutation preparation")
}

func (l *duplicatePreparingLedger) PrepareQueueMutation(context.Context, QueueMutationRequest, QueueMutation) (*MutationBundle, error) {
	return nil, errors.New("unexpected queue mutation preparation")
}

func TestDuplicateTargetPreflightRunsBeforeMutationPreparation(t *testing.T) {
	const repository = "30617:owner:repo"
	for _, method := range []string{"task/duplicate", "task/duplicate-merge"} {
		t.Run(method, func(t *testing.T) {
			base := testID(1).Hex()
			ledger := &duplicatePreparingLedger{duplicateStateLedger: &duplicateStateLedger{
				memoryLedger: &memoryLedger{tasks: map[string]*beadspb.Issue{
					"source": {Id: "source", Repository: repository},
					"target": {Id: "target", Repository: repository},
				}, taskEventIDs: map[string]string{"source": base}},
				states: map[string]protocol.TaskStateV3{"target": {ID: "target", Repository: repository, DuplicateOf: "canonical"}},
			}}
			handler := testHandler(ledger)
			event, err := nip34.BuildContextVMCommand(method, "server", map[string]any{
				"task_id": "source", "base_event_id": base, "duplicate_of": "target", "repo_addr": repository,
			}, time.Unix(1_700_000_000, 0).UTC())
			if err != nil {
				t.Fatal(err)
			}
			event.ID, event.PubKey = testID(90), testPubKey(1)
			_, err = handler.PrepareIntent(t.Context(), event, time.Unix(1_700_000_000, 0).UTC())
			var conflict *ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != "duplicate_target_not_canonical" {
				t.Fatalf("err=%v conflict=%#v", err, conflict)
			}
			if ledger.prepareCalls != 0 {
				t.Fatalf("invalid target crossed preparation boundary: calls=%d", ledger.prepareCalls)
			}
		})
	}
}

func TestPurgeRequiresAllCapabilities(t *testing.T) {
	handler := &Handler{DualWrite: &DualWriteConfig{Mode: ModeDualWrite, MigrationAuthorization: materializer.AuthorizationDecision{
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation, materializer.CapabilityPurge},
	}}}
	if err := requirePurgeAuthorization(handler); err == nil || !strings.Contains(err.Error(), string(materializer.CapabilityCoordination)) {
		t.Fatalf("incomplete purge capability error = %v", err)
	}
	handler.DualWrite.MigrationAuthorization.Capabilities = append(handler.DualWrite.MigrationAuthorization.Capabilities, materializer.CapabilityCoordination)
	if err := requirePurgeAuthorization(handler); err != nil {
		t.Fatalf("complete purge authorization rejected: %v", err)
	}
}

func scalarBoolMutation(delta *TaskProtocolDelta, field protocol.TaskMutationField, value bool) bool {
	if delta == nil || len(delta.Scalars) != 1 || delta.Scalars[0].Field != field {
		return false
	}
	return string(delta.Scalars[0].Value) == map[bool]string{true: "true", false: "false"}[value]
}
