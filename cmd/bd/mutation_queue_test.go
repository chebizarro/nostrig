package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

// queueWorkspace builds a strict workspace whose index is the shared fixture.
//
// Queueing is durable local state, so it needs a real .manifest workspace to
// live in; the bare environment-configured directory the other bd tests use is
// deliberately not enough.
func queueWorkspace(t *testing.T) string {
	t.Helper()
	root := bdWorkspaceDir(t)
	fixture, err := bdfixture.Seed(context.Background(),
		filepath.Join(root, "index.db"), bdfixture.SharedSeedSpec(true))
	if err != nil {
		t.Fatalf("seed index: %v", err)
	}
	if err := fixture.RejectionError(); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Initialize(root, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: fixture.Repository,
		Relays: []string{bdfixture.DefaultRelay}, IndexPath: "index.db",
	}, workspace.InitOptions{InitializeIndex: func(string) error { return nil }}); err != nil {
		t.Fatalf("initialize workspace: %v", err)
	}
	for key, value := range fixture.Env {
		t.Setenv(key, value)
	}
	chdir(t, root)
	return root
}

// injectQueueSigner installs the deterministic identity and the disconnected
// coordinator, so a queued mutation signs real bytes without a secret in the
// environment and without any relay being reachable.
func injectQueueSigner(t *testing.T) *offlineQueueBackend {
	t.Helper()
	backend, err := newOfflineQueueBackend()
	if err != nil {
		t.Fatalf("build backend: %v", err)
	}
	previous := runtimeDependencies
	runtimeDependencies = backend.dependencies
	t.Cleanup(func() { runtimeDependencies = previous })
	return backend
}

func queueFile(root string) string {
	return filepath.Join(root, ".manifest", mutationqueue.QueueFileName)
}

func readQueue(t *testing.T, root string) mutationqueue.Document {
	t.Helper()
	store, err := mutationqueue.Open(root)
	if err != nil {
		t.Fatalf("open queue: %v", err)
	}
	entries, err := store.List(context.Background(), mutationqueue.Filter{})
	if err != nil {
		t.Fatalf("list queue: %v", err)
	}
	return mutationqueue.Document{Schema: mutationqueue.SchemaV1, Entries: entries}
}

// An eligible mutation issued with --queue is signed, committed locally, and
// reports the identity an operator flushes later. Nothing is published, and the
// index and the Beads projection are untouched.
func TestQueuedMutationsCommitWithoutPublishing(t *testing.T) {
	root := queueWorkspace(t)
	backend := injectQueueSigner(t)
	before, err := os.ReadFile(filepath.Join(root, "index.db"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}

	for _, testCase := range []struct {
		name string
		argv []string
	}{
		{"create", []string{"--json", "--queue", "--recipient", bdTestRecipient, "create", "Queued task"}},
		{"comment add", []string{"--json", "--queue", "--recipient", bdTestRecipient,
			"comment", "add", "bd-a3f8", "queued body"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			result := run(t, testCase.argv...)
			if result.exit != bdcompat.ExitSuccess {
				t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
			}
			data := decodeResult(t, result.stdout)
			if data["queued"] != true {
				t.Fatalf("queued = %v, want true (%v)", data["queued"], data)
			}
			queueID, _ := data["queue_id"].(string)
			if len(queueID) != 64 {
				t.Fatalf("queue_id = %q, want a request event identifier", queueID)
			}
			if data["queue_state"] != string(mutationqueue.StatePending) {
				t.Fatalf("queue_state = %v", data["queue_state"])
			}
			if data["acknowledged"] == true || data["ambiguous"] == true {
				t.Fatal("a queued mutation must not claim publication")
			}
			if _, present := data["published_event_id"]; present {
				t.Fatal("nothing was published, so no published event may be reported")
			}
		})
	}

	if backend.attempts != nil && len(backend.attempts) != 0 {
		t.Fatalf("queueing contacted the coordinator %d time(s)", len(backend.attempts))
	}
	document := readQueue(t, root)
	if len(document.Entries) != 2 {
		t.Fatalf("queued %d entries, want 2", len(document.Entries))
	}
	for _, entry := range document.Entries {
		if entry.State != mutationqueue.StatePending {
			t.Errorf("entry %s state = %s", entry.QueueID, entry.State)
		}
	}
	after, err := os.ReadFile(filepath.Join(root, "index.db"))
	if err != nil {
		t.Fatalf("re-read index: %v", err)
	}
	if string(before) != string(after) {
		t.Error("queueing must not write the local index")
	}
	if _, err := os.Stat(filepath.Join(root, ".beads", "issues.jsonl")); !os.IsNotExist(err) {
		t.Errorf("queueing must not create a Beads projection: %v", err)
	}
}

// A queued memory carries its own signed operation event, so the stored request
// is complete and a later flush republishes it rather than re-signing.
func TestQueuedMemoryRememberIsAccepted(t *testing.T) {
	root := queueWorkspace(t)
	injectQueueSigner(t)
	result := run(t, "--json", "--queue", "--recipient", bdTestRecipient,
		"remember", "queued memory", "--key", "offline-note", "--sensitivity", "internal",
		"--policy", bdTestPolicyCoordinate, "--policy-event-id", bdTestPolicyEventID)
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if data["queued"] != true || data["queue_state"] != string(mutationqueue.StatePending) {
		t.Fatalf("queued memory result = %v", data)
	}
	document := readQueue(t, root)
	if len(document.Entries) != 1 || document.Entries[0].CLIOperation != "memory-remember" {
		t.Fatalf("queued entries = %+v", document.Entries)
	}
}

// Text mode reports the queue identity an operator needs, and says plainly that
// the mutation was queued rather than acknowledged.
func TestQueuedTextOutputNamesTheEntry(t *testing.T) {
	queueWorkspace(t)
	injectQueueSigner(t)
	result := run(t, "--queue", "--recipient", bdTestRecipient, "create", "Queued task")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	rows := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(result.stdout), "\n") {
		name, value, _ := strings.Cut(line, "\t")
		rows[name] = value
	}
	if rows["queued"] != "yes" || len(rows["queue_id"]) != 64 || rows["queue_state"] != "pending" {
		t.Fatalf("queued text output = %q", result.stdout)
	}
}

// An operation whose outcome only the authority can decide refuses offline
// queueing, and the refusal writes nothing at all.
func TestQueueRefusesOnlineOnlyOperations(t *testing.T) {
	root := queueWorkspace(t)
	injectQueueSigner(t)
	for _, argv := range [][]string{
		{"--json", "--queue", "--recipient", bdTestRecipient, "claim", "bd-a3f8"},
		{"--json", "--queue", "--recipient", bdTestRecipient, "close", "bd-a3f8"},
		{"--json", "--queue", "--recipient", bdTestRecipient, "delete", "bd-a3f8"},
		{"--json", "--queue", "--recipient", bdTestRecipient, "purge", "bd-a3f8", "--reason", "cleanup"},
	} {
		result := run(t, argv...)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("%v exit = %d, want %d (stderr %q)", argv[4:], result.exit, bdcompat.ExitUsage, result.stderr)
			continue
		}
		if result.stdout != "" {
			t.Errorf("%v wrote stdout on refusal: %q", argv[4:], result.stdout)
		}
		if !strings.Contains(result.stderr, "queue_ineligible") {
			t.Errorf("%v refusal does not name the queue policy: %q", argv[4:], result.stderr)
		}
	}
	if _, err := os.Stat(queueFile(root)); !os.IsNotExist(err) {
		t.Fatalf("a refused mutation created queue state: %v", err)
	}
}

// Queueing is durable workspace state. Without a workspace it must say so and
// point at initialization rather than writing somewhere arbitrary.
func TestQueueRequiresAManifestWorkspace(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.run(t, "--json", "--queue", "--recipient", bdTestRecipient, "create", "Queued task")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if !strings.Contains(result.stderr, "queue_workspace_required") {
		t.Fatalf("stderr should name the missing workspace, got %q", result.stderr)
	}
}

// --queue is one compatibility flag with one meaning. A command that defined
// its own would silently change what the flag does for that command only.
func TestQueueFlagIsGlobalAndUnshadowed(t *testing.T) {
	root, options := newRootCmd()
	if options == nil {
		t.Fatal("root options are required")
	}
	persistent := root.PersistentFlags().Lookup("queue")
	if persistent == nil || persistent.Value.Type() != "bool" {
		t.Fatal("--queue must be a persistent boolean compatibility flag")
	}
	var shadows []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd != root {
			if local := cmd.Flags().Lookup("queue"); local != nil && local != persistent {
				shadows = append(shadows, cmd.CommandPath())
			}
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
	if len(shadows) != 0 {
		t.Fatalf("these commands shadow --queue with their own flag: %v", shadows)
	}
}
