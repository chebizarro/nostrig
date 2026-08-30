package taskfabric

import (
	"encoding/json"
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
				tasks:        map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "task", Status: beadspb.Status_STATUS_OPEN, Repository: "30617:owner:repo"}},
				taskEventIDs: map[string]string{"task-1": base}, queues: map[string][]string{},
			}
			handler := testHandler(ledger)
			if test.method == "task/purge" {
				handler.DualWrite = &DualWriteConfig{Enabled: true, MigrationAuthorization: materializer.AuthorizationDecision{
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
			if _, err := handler.HandleIntent(t.Context(), event, now); err != nil {
				t.Fatal(err)
			}
			if ledger.lastProtocolDelta == nil || !test.check(ledger.lastProtocolDelta) {
				t.Fatalf("handler delta = %#v", ledger.lastProtocolDelta)
			}
		})
	}
}

func TestPurgeRequiresAllCapabilities(t *testing.T) {
	handler := &Handler{DualWrite: &DualWriteConfig{Enabled: true, MigrationAuthorization: materializer.AuthorizationDecision{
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
