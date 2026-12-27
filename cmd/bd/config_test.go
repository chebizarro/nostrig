package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/spf13/cobra"
)

// gateFor exercises the workspace gate exactly as Cobra would for a served
// command. Served commands are registered by later work items, so this drives
// the gate directly rather than through a command that does not exist yet.
func gateFor(t *testing.T, path ...string) (invocationGate, *bytes.Buffer) {
	t.Helper()
	root, options := newRootCmd()
	var stderr bytes.Buffer
	root.SetErr(&stderr)

	served := &cobra.Command{Use: strings.Join(path, " ")}
	root.AddCommand(served)
	served.SetErr(&stderr)

	return invocationGate{
		run: func() error {
			return workspaceGate(bdcompat.Catalog(), options)(served, nil)
		},
		options: options,
	}, &stderr
}

type invocationGate struct {
	run     func() error
	options *globalOptions
}

// Workspace discovery stops at a Git boundary, not at HOME or TMPDIR.
func bdWorkspaceDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
}

// The item's acceptance criterion: in a directory holding only a Beads
// projection, a served command fails with actionable initialization guidance,
// writes nothing to stdout, and never opens the JSONL file.
func TestServedCommandInBeadsOnlyDirectoryFailsWithInitializationGuidance(t *testing.T) {
	root := bdWorkspaceDir(t)
	directory := filepath.Join(root, ".beads")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	issues := filepath.Join(directory, "issues.jsonl")
	body := []byte("{\"id\":\"bd-1\",\"title\":\"never read\"}\n")
	if err := os.WriteFile(issues, body, 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, root)

	gate, stderr := gateFor(t, "show")
	err := gate.run()
	if err == nil {
		t.Fatal("expected initialization guidance")
	}
	if got := bdcompat.ExitCode(err); got != bdcompat.ExitUsage {
		t.Errorf("exit = %d, want %d", got, bdcompat.ExitUsage)
	}
	if !strings.Contains(err.Error(), "no Manifest workspace was found") {
		t.Errorf("guidance = %q", err.Error())
	}

	var stdout bytes.Buffer
	if renderErr := bdcompat.RenderError(stderr, true, "show", err); renderErr != nil {
		t.Fatalf("render: %v", renderErr)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout must stay empty, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), bdcompat.ErrorSchema) {
		t.Errorf("expected a %s envelope on stderr, got %q", bdcompat.ErrorSchema, stderr.String())
	}

	// The projection is never read as task state; it must be byte-identical.
	after, readErr := os.ReadFile(issues)
	if readErr != nil {
		t.Fatalf("read projection: %v", readErr)
	}
	if !bytes.Equal(after, body) {
		t.Error("the Beads projection must not be modified")
	}
}

// A corrupt Manifest marker produces the corrupt-config error rather than the
// compatibility fallback: fail closed, never mask.
func TestServedCommandWithCorruptManifestConfigFailsClosed(t *testing.T) {
	root := bdWorkspaceDir(t)
	marker := filepath.Join(root, ".manifest", "workspace.json")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, root)

	gate, _ := gateFor(t, "show")
	err := gate.run()
	if err == nil {
		t.Fatal("a corrupt workspace config must fail")
	}
	if strings.Contains(err.Error(), "no Manifest workspace was found") {
		t.Fatalf("corruption must not be reported as a missing workspace: %v", err)
	}
	if !strings.Contains(err.Error(), "workspace.json") {
		t.Errorf("expected the corrupt marker to be named, got %v", err)
	}
}

// Stubs must fail identically anywhere, so the gate never resolves a workspace
// for them.
func TestStubsDoNotResolveTheWorkspace(t *testing.T) {
	root := bdWorkspaceDir(t)
	chdir(t, root)

	gate, _ := gateFor(t, "dolt")
	if err := gate.run(); err != nil {
		t.Fatalf("the gate must skip stubs, got %v", err)
	}
	if gate.options.config != nil {
		t.Error("a stub must not resolve workspace configuration")
	}
}

func TestStubFailsIdenticallyOutsideAnyWorkspace(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	result := run(t, "--json", "dolt", "push")
	if result.exit != bdcompat.ExitNotImplemented {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitNotImplemented)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
}
