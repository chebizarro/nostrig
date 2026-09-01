package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// newQueueWorkspace creates a strict workspace and makes it the working
// directory, which is how every queue command discovers its state.
func newQueueWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	owner := gonostr.Generate().Public().Hex()
	if _, err := workspace.Initialize(root, workspace.Config{
		Schema:         workspace.SchemaV1,
		RepositoryAddr: "30617:" + owner + ":fleet-planning",
		Relays:         []string{"wss://relay.sharegap.net"},
		IndexPath:      workspace.DefaultIndexPath,
	}, workspace.InitOptions{InitializeIndex: func(string) error { return nil }}); err != nil {
		t.Fatalf("initialize workspace: %v", err)
	}
	t.Chdir(root)
	return root
}

func runManifest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs(args)
	err := root.Execute()
	return output.String(), err
}

func queueFilePath(root string) string {
	return filepath.Join(root, statepath.CanonicalDir, mutationqueue.QueueFileName)
}

func withLocalSigner(t *testing.T) {
	t.Helper()
	t.Setenv("MANIFEST_ENV", "development")
	t.Setenv("NOSTR_PRIVATE_KEY", gonostr.Generate().Hex())
	// The only configured relay is unroutable: a queued command must never
	// contact one, so any accidental publication fails loudly instead of
	// silently reaching a real relay.
	t.Setenv("NOSTR_RELAY", "wss://relay.invalid")
	t.Setenv("NOSTR_RELAYS", "wss://relay.invalid")
}

func TestMutationQueueCommandsAreRegistered(t *testing.T) {
	root := newRootCmd()
	queue, _, err := root.Find([]string{"queue"})
	if err != nil {
		t.Fatalf("find queue: %v", err)
	}
	registered := map[string]bool{}
	for _, sub := range queue.Commands() {
		registered[sub.Name()] = true
	}
	// The authoritative verbs keep their meaning; the offline verbs are added.
	for _, name := range []string{"enqueue", "dequeue", "list", "claim-next", "pending", "status", "flush", "rebase"} {
		if !registered[name] {
			t.Errorf("queue subcommand %q is not registered", name)
		}
	}
}

// The queue is workspace state, so a command outside a workspace must fail with
// a usage exit and create nothing.
func TestQueueCommandsRequireAWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{
		{"queue", "pending"},
		{"queue", "status"},
		{"queue", "flush"},
	} {
		if _, err := runManifest(t, args...); err == nil {
			t.Errorf("%v outside a workspace must fail", args)
		} else if code := commandErrorExitCode(err); code != exitUsage {
			t.Errorf("%v exit = %d, want %d", args, code, exitUsage)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, statepath.CanonicalDir)); !os.IsNotExist(err) {
		t.Fatalf("a refused queue command created workspace state: %v", err)
	}
}

// The acceptance shape: --queue commits locally with no relay in sight, prints
// the queue id, and the entry is then inspectable.
func TestTaskUpdateQueuesOfflineAndIsInspectable(t *testing.T) {
	root := newQueueWorkspace(t)
	withLocalSigner(t)
	recipient := gonostr.Generate().Public().Hex()
	base := strings.Repeat("a", 64)

	output, err := runManifest(t, "task", "update", "--task-id", "task-1", "--base-event-id", base,
		"--description", "written while disconnected",
		"--recipient", recipient, "--queue", "--json")
	if err != nil {
		t.Fatalf("queued update: %v (%s)", err, output)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode envelope: %v (%s)", err, output)
	}
	if !envelope.Queued || envelope.QueueID == "" || envelope.QueueState != string(mutationqueue.StatePending) {
		t.Fatalf("queued envelope = %+v", envelope)
	}
	if envelope.Acknowledged || envelope.Ambiguous {
		t.Fatal("a queued mutation must not claim publication")
	}
	if _, err := os.Stat(queueFilePath(root)); err != nil {
		t.Fatalf("queue file was not committed: %v", err)
	}

	statusOutput, err := runManifest(t, "queue", "status", "--json")
	if err != nil {
		t.Fatalf("queue status: %v", err)
	}
	var status queueStatusEnvelope
	if err := json.Unmarshal([]byte(statusOutput), &status); err != nil {
		t.Fatalf("decode status: %v (%s)", err, statusOutput)
	}
	if status.Schema != queueStatusSchema || status.Count != 1 {
		t.Fatalf("status envelope = %+v", status)
	}
	if status.Entries[0].QueueID != envelope.QueueID || status.Entries[0].State != string(mutationqueue.StatePending) {
		t.Fatalf("status entry = %+v", status.Entries[0])
	}
	if status.Entries[0].BaseEventID != base {
		t.Fatalf("status entry lost its causal parent: %+v", status.Entries[0])
	}

	// Inspection must never render request content, signed bytes, or endpoints.
	for _, forbidden := range []string{
		"written while disconnected", "\"content\"", "\"sig\"", "inner_event", "gift_wrap", "wss://", "nsec",
	} {
		if strings.Contains(statusOutput, forbidden) {
			t.Fatalf("queue status leaked %q: %s", forbidden, statusOutput)
		}
	}

	pendingOutput, err := runManifest(t, "queue", "pending")
	if err != nil {
		t.Fatalf("queue pending: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(pendingOutput), "\n")
	if lines[0] != "queue_id\tstate\toperation\tresource_id\tcreated_at\tattempts\terror_code" {
		t.Fatalf("pending header = %q", lines[0])
	}
	if len(lines) != 2 || !strings.HasPrefix(lines[1], envelope.QueueID+"\tpending\ttask-update\ttask-1\t") {
		t.Fatalf("pending rows = %q", pendingOutput)
	}
}

// Text mode reports the queue identity an operator needs to flush later.
func TestQueuedTextOutputNamesTheQueueEntry(t *testing.T) {
	newQueueWorkspace(t)
	withLocalSigner(t)
	recipient := gonostr.Generate().Public().Hex()

	output, err := runManifest(t, "task", "note", "add", "--task-id", "task-1",
		"--base-event-id", strings.Repeat("b", 64), "--body", "offline note",
		"--repo-addr", "30617:"+recipient+":fleet-planning", "--recipient", recipient, "--queue")
	if err != nil {
		t.Fatalf("queued note: %v (%s)", err, output)
	}
	fields := strings.Split(strings.TrimSpace(output), "\t")
	if len(fields) != 4 || fields[2] != "queued" {
		t.Fatalf("queued text output = %q", output)
	}
	if len(fields[3]) != 64 {
		t.Fatalf("queued text output does not name a queue id: %q", output)
	}
}

// Authoritative operations refuse --queue deterministically and leave no state.
func TestQueueFlagRefusesOnlineOnlyOperations(t *testing.T) {
	root := newQueueWorkspace(t)
	withLocalSigner(t)
	recipient := gonostr.Generate().Public().Hex()
	repo := "30617:" + recipient + ":fleet-planning"
	revision := strings.Repeat("c", 64)

	for _, args := range [][]string{
		{"task", "claim", "--task-id", "task-1", "--base-event-id", revision, "--repo-addr", repo, "--recipient", recipient, "--queue"},
		{"task", "close", "--task-id", "task-1", "--base-event-id", revision, "--repo-addr", repo, "--recipient", recipient, "--queue"},
		{"task", "update", "--task-id", "task-1", "--base-event-id", revision, "--status", "closed", "--recipient", recipient, "--queue"},
	} {
		output, err := runManifest(t, args...)
		if err == nil {
			t.Errorf("%v must refuse offline queueing (%s)", args[:2], output)
			continue
		}
		if code := commandErrorExitCode(err); code != exitUsage {
			t.Errorf("%v exit = %d, want %d", args[:2], code, exitUsage)
		}
		if strings.TrimSpace(output) != "" {
			t.Errorf("%v wrote output on refusal: %q", args[:2], output)
		}
	}
	if _, err := os.Stat(queueFilePath(root)); !os.IsNotExist(err) {
		t.Fatalf("a refused --queue command created queue state: %v", err)
	}
}

// --queue is explicit about staying offline, so combining it with modes that
// only mean something online is a usage error.
func TestQueueFlagRefusesIncompatibleModes(t *testing.T) {
	root := newQueueWorkspace(t)
	withLocalSigner(t)
	recipient := gonostr.Generate().Public().Hex()

	for _, extra := range []string{"--dry-run", "--no-wait"} {
		_, err := runManifest(t, "task", "update", "--task-id", "task-1",
			"--base-event-id", strings.Repeat("d", 64), "--description", "x",
			"--recipient", recipient, "--queue", extra)
		if err == nil {
			t.Errorf("--queue %s must be refused", extra)
			continue
		}
		if code := commandErrorExitCode(err); code != exitUsage {
			t.Errorf("--queue %s exit = %d, want %d", extra, code, exitUsage)
		}
	}
	if _, err := os.Stat(queueFilePath(root)); !os.IsNotExist(err) {
		t.Fatalf("a refused flag combination created queue state: %v", err)
	}
}

// Rebase is only meaningful for a frozen entry that carries a revision.
func TestQueueRebaseRequiresAFrozenEntry(t *testing.T) {
	newQueueWorkspace(t)
	withLocalSigner(t)
	recipient := gonostr.Generate().Public().Hex()

	output, err := runManifest(t, "task", "update", "--task-id", "task-1",
		"--base-event-id", strings.Repeat("e", 64), "--description", "x",
		"--recipient", recipient, "--queue", "--json")
	if err != nil {
		t.Fatalf("queued update: %v (%s)", err, output)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}

	if _, err := runManifest(t, "queue", "rebase", envelope.QueueID); err == nil {
		t.Fatal("rebase without --base-event-id must fail")
	} else if code := commandErrorExitCode(err); code != exitUsage {
		t.Fatalf("missing revision exit = %d, want %d", code, exitUsage)
	}
	_, err = runManifest(t, "queue", "rebase", envelope.QueueID, "--base-event-id", strings.Repeat("f", 64))
	if err == nil {
		t.Fatal("rebasing a pending entry must fail")
	}
	if code := commandErrorExitCode(err); code != exitUsage {
		t.Fatalf("pending rebase exit = %d, want %d", code, exitUsage)
	}
}

// An unknown queue id is a not-found outcome, not an internal failure.
func TestQueueStatusReportsUnknownEntries(t *testing.T) {
	newQueueWorkspace(t)
	_, err := runManifest(t, "queue", "status", strings.Repeat("9", 64))
	if err == nil {
		t.Fatal("an unknown queue id must fail")
	}
	if code := commandErrorExitCode(err); code != exitNotFound {
		t.Fatalf("unknown queue id exit = %d, want %d", code, exitNotFound)
	}
}
