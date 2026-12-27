package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

func TestOutboxOperatorCommandsExposeBundleAndJournalProgress(t *testing.T) {
	dir := t.TempDir()
	outboxPath := filepath.Join(dir, "outbox.json")
	journalPath := filepath.Join(dir, "commands.json")
	now := time.Now().UTC().Truncate(time.Second)
	outboxJSON := fmt.Sprintf(`{"version":2,"entries":[],"bundles":[{"bundle_id":"bundle-1","enabled_stage":"checkpoint","created_at":%q,"updated_at":%q,"slots":[{"stage":"operation","ordinal":0,"event_id":"event-op","event_digest":"digest-op","quorum_reached":true},{"stage":"checkpoint","ordinal":0,"depends_on_stage":"operation","event_id":"event-checkpoint","event_digest":"digest-checkpoint","quorum_reached":false}]}]}`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err := os.WriteFile(outboxPath, []byte(outboxJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	journalJSON := fmt.Sprintf(`{"version":2,"commands":[{"event_id":"command-1","phase":"checkpoint_quorum","bundle_progress":{"bundle_id":"bundle-1","operations_quorum":1,"operations_total":1,"checkpoint_event_id":"event-checkpoint","checkpoint_quorum":true},"updated_at":%q}]}`, now.Format(time.RFC3339Nano))
	if err := os.WriteFile(journalPath, []byte(journalJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{args: []string{"outbox", "bundles", "--path", outboxPath}, want: []string{`"enabled_stage":"checkpoint"`, `"operations_quorum":true`, `"checkpoint_quorum":false`}},
		{args: []string{"outbox", "journal", "--journal-path", journalPath}, want: []string{`"phase":"checkpoint_quorum"`, `"bundle_id":"bundle-1"`, `"operations_quorum":1`}},
		{args: []string{"outbox", "status", "--path", outboxPath, "--journal-path", journalPath}, want: []string{`"retained_bundles":1`, `"recoverable_commands":1`, `"checkpoint_quorum":1`}},
	} {
		root := newRootCmd()
		var output bytes.Buffer
		root.SetOut(&output)
		root.SetArgs(tc.args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(output.String(), want) {
				t.Fatalf("%v output missing %s: %s", tc.args, want, output.String())
			}
		}
	}

	store, err := nip34.OpenOutbox(outboxPath)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := expandRetrySelectors(store, []string{"bundle-1", "standalone-event"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"event-op", "event-checkpoint", "standalone-event"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("bundle retry expansion=%v want=%v", ids, wantIDs)
	}
}

func TestAgentWorkflowCommandsAreRegistered(t *testing.T) {
	root := newRootCmd()
	task, _, err := root.Find([]string{"task"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, child := range task.Commands() {
		got = append(got, child.Name())
	}
	sort.Strings(got)
	want := []string{"archive", "assign", "block", "children", "claim", "close", "comment", "create", "defer", "delete", "diff", "duplicate", "duplicate-merge", "duplicates", "escalate", "escalations", "find-duplicates", "get", "history", "hook", "list", "note", "pin", "purge", "ready", "release", "reopen", "restore", "search", "show", "supersede", "unarchive", "undefer", "unhook", "unpin", "update", "watch"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("task commands=%v, want %v", got, want)
	}
	for _, path := range [][]string{{"queue", "list"}, {"queue", "claim-next"}, {"epic", "status"}, {"epic", "close-eligible"}, {"swarm", "validate"}} {
		if _, _, err := root.Find(path); err != nil {
			t.Fatalf("missing %v: %v", path, err)
		}
	}
}

func TestAgentCommandsExposeJSONWithoutSecretBearingFlags(t *testing.T) {
	root := newRootCmd()
	for _, path := range [][]string{
		{"task", "get"}, {"task", "show"}, {"task", "history"}, {"task", "diff"}, {"task", "search"}, {"task", "duplicates"}, {"task", "find-duplicates"}, {"task", "list"}, {"task", "children"}, {"task", "ready"}, {"task", "create"},
		{"task", "assign"}, {"task", "claim"}, {"task", "release"}, {"task", "update"}, {"task", "block"},
		{"task", "close"}, {"task", "defer"}, {"task", "undefer"}, {"task", "reopen"},
		{"task", "archive"}, {"task", "unarchive"}, {"task", "pin"}, {"task", "unpin"},
		{"task", "hook"}, {"task", "unhook"}, {"task", "duplicate"}, {"task", "duplicate-merge"},
		{"task", "delete"}, {"task", "restore"}, {"task", "purge"}, {"task", "supersede"}, {"task", "watch"},
		{"task", "comment", "add"}, {"task", "comment", "edit"}, {"task", "comment", "delete"}, {"task", "comment", "list"},
		{"task", "note", "add"}, {"task", "note", "list"},
		{"queue", "list"}, {"queue", "claim-next"}, {"epic", "status"}, {"epic", "close-eligible"}, {"swarm", "validate"},
	} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("find %v: %v", path, err)
		}
		if lookupFlag(cmd, "json") == nil {
			t.Errorf("%v does not expose --json", path)
		}
		for _, secret := range []string{"private-key", "signer-client-secret-key", "signer-bunker-url"} {
			if lookupFlag(cmd, secret) != nil {
				t.Errorf("%v exposes secret-bearing --%s", path, secret)
			}
		}
	}
}

func TestTaskBlockDryRunHasStableEnvelopeAndEvidence(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "block", "--json", "--task-id", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1), "--reason", "relay unavailable", "--evidence-id", "event:abc", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v\n%s", err, out.String())
	}
	if envelope.Schema != "nostrig.mutation.v1" || envelope.Operation != "task.block" || !envelope.DryRun {
		t.Fatalf("unexpected envelope: %#v", envelope)
	}
	if !reflect.DeepEqual(envelope.SubmittedEvidenceIDs, []string{"event:abc"}) || len(envelope.EvidenceIDs) != 0 || envelope.Event == nil {
		t.Fatalf("evidence/event missing: %#v", envelope)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/update" || request.Params["status"] != "blocked" || request.Params["blocker_description"] != "relay unavailable" {
		t.Fatalf("request=%#v", request)
	}
}

func TestTaskSupersedeDryRunUsesLinkedRevisionParams(t *testing.T) {
	cmd := newRootCmd()
	oldBase, replacementBase := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2)
	cmd.SetArgs([]string{"task", "supersede", "old-task", "--with", "new-task", "--base-event-id", oldBase, "--replacement-base-event-id", replacementBase, "--reason", "redesigned", "--recipient", fmt.Sprintf("%064x", 3), "--dry-run", "--json"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v\n%s", err, out.String())
	}
	if envelope.Operation != "task.supersede" || envelope.Event == nil {
		t.Fatalf("envelope=%#v", envelope)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/supersede" || request.Params["task_id"] != "old-task" || request.Params["replacement_task_id"] != "new-task" || request.Params["base_event_id"] != oldBase || request.Params["replacement_base_event_id"] != replacementBase {
		t.Fatalf("request=%#v", request)
	}
}

func TestTaskExecutionAndTypedDependencyDryRunUsesContextVMParams(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"task", "update", "--json", "--task-id", "task-1",
		"--base-event-id", fmt.Sprintf("%064x", 1),
		"--execution-attempt-id", "attempt-1", "--attempt-status", "completed",
		"--attempt-commit", "abc123", "--attempt-pr", "https://example.test/pr/1",
		"--attempt-evidence-id", "event:evidence",
		"--add-typed-dep", "parent-child:task-0",
		"--recipient", fmt.Sprintf("%064x", 2), "--dry-run",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v\n%s", err, out.String())
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/update" || request.Params["execution_attempt_id"] != "attempt-1" || request.Params["attempt_status"] != "completed" {
		t.Fatalf("request=%#v", request)
	}
	if values, ok := request.Params["attempt_commits"].([]any); !ok || len(values) != 1 || values[0] != "abc123" {
		t.Fatalf("attempt commits=%#v", request.Params["attempt_commits"])
	}
	deps, ok := request.Params["add_typed_dependencies"].([]any)
	if !ok || len(deps) != 1 {
		t.Fatalf("typed dependencies=%#v", request.Params["add_typed_dependencies"])
	}
	dep, ok := deps[0].(map[string]any)
	if !ok || dep["type"] != "parent-child" || dep["task_id"] != "task-0" {
		t.Fatalf("typed dependency=%#v", deps[0])
	}
}

func TestTaskRichUpdateDryRunUsesTypedParamsAndExplicitClears(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"task", "update", "--json", "--task-id", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1),
		"--type", "custom-type", "--estimate-points", "8", "--due-at", "2026-09-01T12:00:00Z", "--design", "proposal",
		"--set-skill", "go", "--set-skill", "nostr", "--add-spec-id", "spec-1", "--clear-expires-at",
		"--recipient", fmt.Sprintf("%064x", 2), "--dry-run",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/update" || request.Params["issue_type"] != "custom-type" || request.Params["estimate_points"] != float64(8) || request.Params["due_at"] != "2026-09-01T12:00:00Z" || request.Params["design"] != "proposal" {
		t.Fatalf("rich params=%#v", request.Params)
	}
	if got, ok := request.Params["set_skills"].([]any); !ok || !reflect.DeepEqual(got, []any{"go", "nostr"}) {
		t.Fatalf("set_skills=%#v", request.Params["set_skills"])
	}
	if got, ok := request.Params["clear_fields"].([]any); !ok || !reflect.DeepEqual(got, []any{"expires_at"}) {
		t.Fatalf("clear_fields=%#v", request.Params["clear_fields"])
	}
}

func TestTaskRichCreateDryRunUsesTypedParams(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"task", "create", "--json", "--task-id", "task-1", "--title", "Rich task", "--repo-addr", "30617:owner:repo",
		"--type", "epic", "--estimate-points", "5", "--expires-at", "2026-09-01T12:00:00Z", "--design", "proposal",
		"--skill", "go", "--spec-id", "spec-1", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/create" || request.Params["issue_type"] != "epic" || request.Params["estimate_points"] != float64(5) || request.Params["expires_at"] != "2026-09-01T12:00:00Z" {
		t.Fatalf("rich create request=%#v", request)
	}
	if got, ok := request.Params["set_skills"].([]any); !ok || !reflect.DeepEqual(got, []any{"go"}) {
		t.Fatalf("create skills=%#v", request.Params["set_skills"])
	}
}

func TestTaskLifecycleDryRunUsesCanonicalMethods(t *testing.T) {
	base := []string{"--json", "--task-id", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1), "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"}
	for _, test := range []struct {
		name   string
		extra  []string
		method string
		key    string
		value  any
	}{
		{"defer", []string{"--defer-until", "2026-09-01T12:00:00Z"}, "task/defer", "defer_until", "2026-09-01T12:00:00Z"},
		{"undefer", []string{"--status", "open"}, "task/undefer", "status", "open"},
		{"duplicate", []string{"--duplicate-of", "task-original"}, "task/duplicate", "duplicate_of", "task-original"},
		{"delete", []string{"--recover-until", "2026-09-01T12:00:00Z"}, "task/delete", "recover_until", "2026-09-01T12:00:00Z"},
		{"purge", []string{"--reason", "retention elapsed"}, "task/purge", "reason", "retention elapsed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd := newRootCmd()
			args := append([]string{"task", test.name}, base...)
			args = append(args, test.extra...)
			cmd.SetArgs(args)
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			var envelope mutationEnvelope
			if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			var request struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
				t.Fatal(err)
			}
			if request.Method != test.method || request.Params[test.key] != test.value {
				t.Fatalf("request=%#v", request)
			}
		})
	}
}

// TestTaskMutationsCarryStrictV3BaseThroughSharedModule pins the nostrig-k7zc
// fix: the native task CLI routes through cliapp.TaskParams, so a wholly-V3-only
// lifecycle mutation and a V3-only `task update` carry expected_frontier_digest
// when the strict base is cited, and a V2-only update does not -- exactly as the
// bd shim does. Before the fix these hand-rolled their params and could never
// send the digest, leaving the native CLI unprotected against a lost update.
func TestTaskMutationsCarryStrictV3BaseThroughSharedModule(t *testing.T) {
	base := fmt.Sprintf("%064x", 1)
	digest := fmt.Sprintf("%064x", 0xabc)
	recipient := fmt.Sprintf("%064x", 2)
	dispatch := func(t *testing.T, args ...string) map[string]any {
		t.Helper()
		cmd := newRootCmd()
		cmd.SetArgs(append(args, "--json", "--task-id", "task-1", "--base-event-id", base, "--recipient", recipient, "--dry-run"))
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var envelope mutationEnvelope
		if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
			t.Fatalf("decode envelope: %v\n%s", err, out.String())
		}
		var request struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
			t.Fatal(err)
		}
		return request.Params
	}

	t.Run("v3-only lifecycle carries the digest", func(t *testing.T) {
		params := dispatch(t, "task", "pin", "--expected-frontier-digest", digest)
		if params["expected_frontier_digest"] != digest {
			t.Fatalf("pin did not carry the strict-V3 base: %#v", params)
		}
	})
	t.Run("v3-only update carries the digest", func(t *testing.T) {
		params := dispatch(t, "task", "update", "--design", "proposal", "--expected-frontier-digest", digest)
		if params["expected_frontier_digest"] != digest {
			t.Fatalf("update --design did not carry the strict-V3 base: %#v", params)
		}
	})
	t.Run("v2-only update omits the digest even when cited", func(t *testing.T) {
		params := dispatch(t, "task", "update", "--status", "in_progress", "--expected-frontier-digest", digest)
		if _, present := params["expected_frontier_digest"]; present {
			t.Fatalf("a V2-only update must not send the strict-V3 base: %#v", params)
		}
	})
}

func TestTaskDuplicateCLICompatibilitySpellings(t *testing.T) {
	baseEventID, recipient := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2)
	run := func(t *testing.T, name string, args ...string) map[string]any {
		t.Helper()
		cmd := newRootCmd()
		all := append([]string{"task", name}, args...)
		all = append(all, "--json", "--base-event-id", baseEventID, "--recipient", recipient, "--dry-run")
		cmd.SetArgs(all)
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var envelope mutationEnvelope
		if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		var request struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
			t.Fatal(err)
		}
		if request.Method != "task/"+name || request.Params["task_id"] != "source" || request.Params["duplicate_of"] != "target" {
			t.Fatalf("request=%#v", request)
		}
		return request.Params
	}

	for _, name := range []string{"duplicate", "duplicate-merge"} {
		t.Run(name+" preferred", func(t *testing.T) { run(t, name, "source", "--of", "task:target") })
		t.Run(name+" legacy", func(t *testing.T) { run(t, name, "--task-id", "source", "--duplicate-of", "target") })
		t.Run(name+" matching aliases", func(t *testing.T) {
			run(t, name, "source", "--of", "target", "--duplicate-of", "task:target")
		})
	}

	for name, args := range map[string][]string{
		"conflicting targets": {"task", "duplicate", "source", "--of", "target-a", "--duplicate-of", "target-b"},
		"conflicting sources": {"task", "duplicate", "source-a", "--task-id", "source-b", "--of", "target"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := newRootCmd()
			cmd.SetArgs(append(args, "--base-event-id", baseEventID, "--recipient", recipient, "--dry-run"))
			if err := cmd.Execute(); commandErrorExitCode(err) != exitUsage {
				t.Fatalf("exit=%d err=%v", commandErrorExitCode(err), err)
			}
		})
	}

	cmd, _, err := newRootCmd().Find([]string{"task", "duplicate"})
	if err != nil {
		t.Fatal(err)
	}
	if flag := cmd.Flags().Lookup("duplicate-of"); flag == nil || !strings.Contains(flag.Usage, "Deprecated") {
		t.Fatalf("legacy flag is not visibly deprecated: %#v", flag)
	}
}

func TestTaskRichUpdateRejectsConflictingFlagsLocally(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "update", "--task-id", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1), "--set-skill", "go", "--add-skill", "rust", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting rich flags error=%v", err)
	}
}

func TestQueueClaimNextDryRunUsesRevisionAndLease(t *testing.T) {
	cmd := newRootCmd()
	queueRevision := fmt.Sprintf("%064x", 3)
	cmd.SetArgs([]string{"queue", "claim-next", "--json", "--repo-addr", "30617:owner:repo", "--base-event-id", queueRevision, "--lease-seconds", "90", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Operation != "queue.claim-next" || envelope.Event == nil {
		t.Fatalf("envelope=%#v", envelope)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "queue/claim-next" || request.Params["base_event_id"] != queueRevision || request.Params["lease_seconds"] != float64(90) {
		t.Fatalf("params=%#v", request.Params)
	}
}

func TestTaskReleaseDryRunUsesCanonicalMethodAndLease(t *testing.T) {
	cmd := newRootCmd()
	taskRevision := fmt.Sprintf("%064x", 4)
	cmd.SetArgs([]string{"task", "release", "--json", "--task-id", "task-1", "--lease-id", "lease-1", "--base-event-id", taskRevision, "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if envelope.Operation != "task.release" || envelope.Event == nil || json.Unmarshal([]byte(envelope.Event.Content), &request) != nil ||
		request.Method != "task/release" || request.Params["lease_id"] != "lease-1" || request.Params["base_event_id"] != taskRevision {
		t.Fatalf("release envelope=%#v request=%#v", envelope, request)
	}
}

func TestReadyIssuesRequiresClosedDependenciesAndNoAssignee(t *testing.T) {
	issues := []*beadspb.Issue{
		{Id: "closed", Status: beadspb.Status_STATUS_CLOSED},
		{Id: "ready", Status: beadspb.Status_STATUS_OPEN, DependsOn: []string{"closed"}},
		{Id: "blocked-by-open", Status: beadspb.Status_STATUS_OPEN, DependsOn: []string{"missing"}},
		{Id: "typed-blocked", Status: beadspb.Status_STATUS_OPEN, Dependencies: []*beadspb.Dependency{{IssueId: "typed-blocked", DependsOnId: "missing", Type: "blocked-by"}}},
		{Id: "nonblocking-relation", Status: beadspb.Status_STATUS_OPEN, Dependencies: []*beadspb.Dependency{{IssueId: "nonblocking-relation", DependsOnId: "missing", Type: "parent-child"}}},
		{Id: "assigned", Status: beadspb.Status_STATUS_OPEN, Assignee: "agent"},
	}
	got := readyIssues(issues)
	if len(got) != 2 || got[0].Id != "ready" || got[1].Id != "nonblocking-relation" {
		t.Fatalf("ready=%#v", got)
	}
}

func TestReadyIssuesExcludesStructuralContainers(t *testing.T) {
	open := beadspb.Status_STATUS_OPEN
	issues := []*beadspb.Issue{
		{Id: "epic", Status: open, IssueType: "epic"},
		{Id: "empty-epic", Status: open, IssueType: "epic"},
		{Id: "legacy-parent", Status: open},
		{Id: "closed-parent", Status: open},
		{Id: "child", Status: open, Epic: "epic"},
		{Id: "legacy-child", Status: open, Epic: "legacy-parent"},
		{Id: "closed-child", Status: beadspb.Status_STATUS_CLOSED, Epic: "closed-parent"},
		{Id: "standalone", Status: open},
	}
	var ids []string
	for _, issue := range readyIssues(issues) {
		ids = append(ids, issue.Id)
	}
	if want := []string{"closed-parent", "child", "legacy-child", "standalone"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ready = %v, want %v", ids, want)
	}
}

func TestTaskMutationRejectsEmptyRevisionLocally(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "claim", "--json", "--task-id", "task-1", "--base-event-id=", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	err := cmd.Execute()
	if err == nil || commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v exit=%d", err, commandErrorExitCode(err))
	}
	if out.Len() != 0 {
		t.Fatalf("invalid command emitted a mutation: %s", out.String())
	}
}

func TestCommandErrorExitCodesAreStable(t *testing.T) {
	if got := commandErrorExitCode(exitError(exitConflict, assertError("conflict"))); got != exitConflict {
		t.Fatalf("conflict exit=%d", got)
	}
	if got := commandErrorExitCode(assertError("task x not found")); got != exitNotFound {
		t.Fatalf("not-found exit=%d", got)
	}
}

func TestTaskReadyExplainRequiresProvenIndexEvidence(t *testing.T) {
	t.Setenv("MANIFEST_INDEX_DB", "")
	t.Setenv("MANIFEST_DEPENDENCY_POLICY", "")
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "ready", "--json", "--explain"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	err := cmd.Execute()
	if err == nil || commandErrorExitCode(err) != exitIncomplete || !strings.Contains(err.Error(), "legacy relay V2 state cannot prove full V3 readiness") {
		t.Fatalf("err=%v exit=%d", err, commandErrorExitCode(err))
	}
	if out.Len() != 0 {
		t.Fatalf("legacy explain emitted output: %s", out.String())
	}
}

func TestTaskExpandedEdgeFlagsUseProtocolNativeContextVMParams(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"task", "update", "--json", "--task-id", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1),
		"--add-edge", `{"target":"external:forge:build","type":"until","gate_mode":"timer","metadata":{"not_before":100}}`,
		"--remove-edge", "edge-old", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Params map[string]any `json:"params"`
	}
	if envelope.Event == nil || json.Unmarshal([]byte(envelope.Event.Content), &request) != nil {
		t.Fatalf("missing request event: %#v", envelope)
	}
	adds, ok := request.Params["add_edges"].([]any)
	if !ok || len(adds) != 1 {
		t.Fatalf("add_edges=%#v", request.Params["add_edges"])
	}
	edge, ok := adds[0].(map[string]any)
	if !ok || edge["target"] != "external:forge:build" || edge["type"] != "until" || edge["gate_mode"] != "timer" {
		t.Fatalf("edge=%#v", adds[0])
	}
	metadata, ok := edge["metadata"].(map[string]any)
	if !ok || metadata["not_before"] != float64(100) {
		t.Fatalf("metadata=%#v", edge["metadata"])
	}
	removes, ok := request.Params["remove_edge_ids"].([]any)
	if !ok || len(removes) != 1 || removes[0] != "edge-old" {
		t.Fatalf("remove_edge_ids=%#v", request.Params["remove_edge_ids"])
	}
}

func TestTaskCreateExpandedEdgeFlagUsesSameAddEdgesShape(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"task", "create", "--json", "--task-id", "task-new", "--title", "new",
		"--repo-addr", cliDependencyRepository,
		"--add-edge", `{"edge_id":"edge-1","target":"task-existing","type":"tracks","metadata":{}}`,
		"--recipient", fmt.Sprintf("%064x", 2), "--dry-run",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Params map[string]any `json:"params"`
	}
	if envelope.Event == nil || json.Unmarshal([]byte(envelope.Event.Content), &request) != nil {
		t.Fatal("missing create request")
	}
	adds, ok := request.Params["add_edges"].([]any)
	if !ok || len(adds) != 1 || adds[0].(map[string]any)["edge_id"] != "edge-1" {
		t.Fatalf("create add_edges=%#v", request.Params["add_edges"])
	}
}

func TestIndexBackedTaskReadyExplainIsDeterministicAndProofBound(t *testing.T) {
	policyPath := writeCLIDependencyPolicy(t)
	at := "2026-08-30T12:00:00Z"
	var expected string
	for _, reverse := range []bool{false, true} {
		database := filepath.Join(t.TempDir(), "index.db")
		seedCLIReadinessIndex(t, database, reverse, false)
		output := runCLIReadyExplain(t, database, policyPath, at)
		var envelope taskReadyExplainEnvelope
		if err := json.Unmarshal([]byte(output), &envelope); err != nil {
			t.Fatalf("decode explain: %v\n%s", err, output)
		}
		if envelope.Schema != "nostrig.task-ready-explain.v1" || envelope.Repository != cliDependencyRepository ||
			envelope.GenerationID != "generation-1" || envelope.SnapshotToken == "" || envelope.PolicyRevision == "" ||
			envelope.EvaluatedAt.Format(time.RFC3339) != at || envelope.Completeness != indexstore.CompletenessComplete {
			t.Fatalf("proof envelope=%#v", envelope)
		}
		if envelope.ReadyCount != 1 || len(envelope.Ready) != 1 || envelope.Ready[0].Task.ID != "ready" || envelope.Ready[0].Revision == "" || envelope.Ready[0].EventID != "" {
			t.Fatalf("ready records=%#v", envelope.Ready)
		}
		if envelope.ExcludedCount != 2 || len(envelope.Excluded) != 2 {
			t.Fatalf("excluded=%#v", envelope.Excluded)
		}
		for _, excluded := range envelope.Excluded {
			if len(excluded.Reasons) == 0 {
				t.Fatalf("excluded task lacks reason: %#v", excluded)
			}
		}
		if expected == "" {
			expected = output
		} else if output != expected {
			t.Fatalf("insertion permutation changed explain bytes\n%s\n%s", expected, output)
		}
	}
}

func TestIndexBackedTaskReadyPreservesV1EnvelopeWithoutExplain(t *testing.T) {
	policyPath := writeCLIDependencyPolicy(t)
	database := filepath.Join(t.TempDir(), "index.db")
	seedCLIReadinessIndex(t, database, false, false)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "ready", "--json", "--repo-addr", cliDependencyRepository, "--index-db", database, "--dependency-policy", policyPath, "--at", "2026-08-30T12:00:00Z"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope taskListEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.task-ready.v1" || envelope.Count != 1 || len(envelope.Tasks) != 1 || envelope.Tasks[0].Revision == "" || envelope.Tasks[0].EventID != "" {
		t.Fatalf("V1 envelope changed: %#v", envelope)
	}
}

func TestTaskReadyExplainEmptyCollectionsAreArrays(t *testing.T) {
	policyPath := writeCLIDependencyPolicy(t)
	database := filepath.Join(t.TempDir(), "index.db")
	seedCLIReadinessIndex(t, database, false, true)
	output := runCLIReadyExplain(t, database, policyPath, "2026-08-30T12:00:00Z")
	for _, field := range []string{`"ready":[]`, `"excluded":[]`, `"gaps":[]`} {
		if !strings.Contains(output, field) {
			t.Fatalf("empty collection %s is unstable: %s", field, output)
		}
	}
}

const cliDependencyRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo"

func writeCLIDependencyPolicy(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dependency-policy.json")
	body := `{
	"schema":"manifest.dependency-policy.v1",
	"repository":"` + cliDependencyRepository + `",
	"relations":[{"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]}],
	"ready_status_categories":["backlog","started","triage","unstarted"],
	"canceled_target_satisfies":false,
	"require_review_gate":false,
	"require_quality_gate":false,
	"require_claim_resolver":false
}`
	if _, err := dependency.DecodePolicy([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLIReadyExplain(t testing.TB, database, policyPath, at string) string {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "ready", "--json", "--explain", "--repo-addr", cliDependencyRepository, "--index-db", database, "--dependency-policy", policyPath, "--at", at})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func seedCLIReadinessIndex(t testing.TB, path string, reverse, empty bool) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	records := []indexstore.TaskRecord{}
	if !empty {
		records = []indexstore.TaskRecord{
			cliTaskRecord(t, "ready", "Ready task", protocol.StatusUnstarted, "", nil),
			cliTaskRecord(t, "blocked", "Blocked task", protocol.StatusUnstarted, "", []protocol.TaskDependency{{EdgeID: "edge-block", Source: "blocked", Target: "target", Type: "blocks"}}),
			cliTaskRecord(t, "target", "Open target", protocol.StatusStarted, "worker", nil),
		}
		if reverse {
			for left, right := 0, len(records)-1; left < right; left, right = left+1, right-1 {
				records[left], records[right] = records[right], records[left]
			}
		}
	}
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: cliDependencyRepository, GenerationID: "generation-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("input")), StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		for _, record := range records {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		key := indexstore.CursorKey{Repository: cliDependencyRepository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("filter"))}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ScanGeneration: "scan-1", Cursor: indexstore.RelayCursor{Key: key}, ObservedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, cliDependencyRepository, "generation-1", "")
	}); err != nil {
		t.Fatal(err)
	}
}

func cliTaskRecord(t testing.TB, taskID, title string, category protocol.StatusCategory, assignee string, edges []protocol.TaskDependency) indexstore.TaskRecord {
	t.Helper()
	frontier := []string{}
	checkpoint := protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: cliDependencyRepository,
		Policy: "policy", PolicyEventID: "policy-event", ProtocolVersion: "v3", MaterializerVersion: "m1",
		Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), CompatibilityRevision: "compatibility",
		Task: protocol.TaskStateV3{
			ID: taskID, Title: title, Status: "custom-status", StatusCategory: category,
			Assignee: assignee, Repository: cliDependencyRepository, Dependencies: edges,
		},
	}
	checkpointJSON, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.TaskKey{Repository: cliDependencyRepository, TaskID: taskID}
	dependencies := make([]indexstore.DependencyRecord, 0, len(edges))
	for _, edge := range edges {
		edgeJSON, err := json.Marshal(edge)
		if err != nil {
			t.Fatal(err)
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: edgeJSON})
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: key, ProjectionGeneration: "generation-1", CheckpointJSON: checkpointJSON,
		ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`), Frontier: frontier, Dependencies: dependencies,
		MaterializerCompleteness: indexstore.CompletenessComplete, ProtocolVersion: "v3", MaterializerVersion: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

type assertError string

func (e assertError) Error() string { return string(e) }

func lookupFlag(cmd *cobra.Command, name string) *pflag.Flag {
	if flag := cmd.Flags().Lookup(name); flag != nil {
		return flag
	}
	return cmd.InheritedFlags().Lookup(name)
}

// TestNativeAndBdcompatExitCodesAgree verifies the native Manifest exit table
// and the bdcompat compatibility exit table use identical numeric codes where
// they overlap. They are maintained separately by design because the bdcompat
// table is frozen while the native table is owned by Manifest, but a drift
// between the overlapping entries would make a coordinator refusal mean one
// thing to one and another to the other.
func TestNativeAndBdcompatExitCodesAgree(t *testing.T) {
	pairs := []struct {
		native int
		compat int
		name   string
	}{
		{exitGeneral, bdcompat.ExitInternal, "internal/general"},
		{exitUsage, bdcompat.ExitUsage, "usage"},
		{exitConflict, bdcompat.ExitConflict, "conflict"},
		{exitNotFound, bdcompat.ExitNotFound, "not_found"},
		{exitTimeout, bdcompat.ExitTimeout, "timeout"},
		{exitRejected, bdcompat.ExitRejected, "rejected"},
		{exitIncomplete, bdcompat.ExitIncomplete, "incomplete"},
		{exitHygiene, bdcompat.ExitHygiene, "hygiene"},
	}
	for _, p := range pairs {
		if p.native != p.compat {
			t.Errorf("exit code %s: native=%d compat=%d — tables have drifted", p.name, p.native, p.compat)
		}
	}
}
