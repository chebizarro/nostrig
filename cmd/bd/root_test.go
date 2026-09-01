package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var errStub = errors.New("hygiene findings present")

var updateFixtures = flag.Bool("update-fixtures", false, "rewrite cmd/bd testdata invocation fixtures")

// run executes bd exactly as the process entrypoint does, returning what each
// stream received plus the mapped exit code.
type invocation struct {
	stdout string
	stderr string
	exit   int
	err    error
}

func run(t *testing.T, args ...string) invocation {
	t.Helper()
	return runWithStdin(t, "", args...)
}

// runWithStdin is run with piped standard input, for the commands that read a
// stream (import, and the interchange round trip).
func runWithStdin(t *testing.T, stdin string, args ...string) invocation {
	t.Helper()
	root, options := newRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)

	err := root.ExecuteContext(context.Background())
	if err != nil {
		if renderErr := bdcompat.RenderError(&stderr, options.json, root.CommandPath(), err); renderErr != nil {
			t.Fatalf("render error: %v", renderErr)
		}
	}
	return invocation{stdout: stdout.String(), stderr: stderr.String(), exit: bdcompat.ExitCode(err), err: err}
}

// packageDir is captured before any test changes the working directory, so
// fixture paths stay stable for tests that run inside a temporary workspace.
var packageDir = func() string {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return dir
}()

func fixture(t *testing.T, name, actual string) {
	t.Helper()
	path := filepath.Join(packageDir, "testdata", "invocations", name)
	if *updateFixtures {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(actual), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v (rerun with -update-fixtures)", path, err)
	}
	if string(want) != actual {
		t.Errorf("fixture %s mismatch\n--- want ---\n%s\n--- got ---\n%s", path, want, actual)
	}
}

func TestHelpIsStableAndSucceeds(t *testing.T) {
	result := run(t, "--help")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d, want 0 (stderr %q)", result.exit, result.stderr)
	}
	if result.stderr != "" {
		t.Errorf("help must not write stderr, got %q", result.stderr)
	}
	fixture(t, "help.txt", result.stdout)
}

// A recognized command without a landed backend fails deterministically: no
// stdout, one diagnostic, and the distinct not-implemented exit code.
func TestStubJSONDiagnosticIsDeterministic(t *testing.T) {
	result := run(t, "--json", "dolt", "push", "origin")
	if result.exit != bdcompat.ExitNotImplemented {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitNotImplemented)
	}
	if result.stdout != "" {
		t.Fatalf("a stub must never write stdout, got %q", result.stdout)
	}
	fixture(t, "dolt-error.json", result.stderr)

	var envelope bdcompat.ErrorEnvelope
	if err := json.Unmarshal([]byte(result.stderr), &envelope); err != nil {
		t.Fatalf("stderr must be one error envelope: %v", err)
	}
	if envelope.Schema != bdcompat.ErrorSchema {
		t.Errorf("schema = %q", envelope.Schema)
	}
	if !strings.Contains(envelope.Error.Message, "N/A") {
		t.Errorf("dolt must be reported as N/A, got %q", envelope.Error.Message)
	}
}

func TestStubTextDiagnosticGoesToStderrOnly(t *testing.T) {
	result := run(t, "squash")
	if result.exit != bdcompat.ExitNotImplemented {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitNotImplemented)
	}
	if result.stdout != "" {
		t.Fatalf("stdout must stay empty, got %q", result.stdout)
	}
	if !strings.Contains(result.stderr, "not implemented") {
		t.Errorf("expected a not-implemented diagnostic, got %q", result.stderr)
	}
	if !strings.Contains(result.stderr, "remediation") {
		t.Errorf("expected a remediation pointer, got %q", result.stderr)
	}
}

func TestEveryCatalogedStubIsRegisteredAndFailsWithExitNine(t *testing.T) {
	for _, spec := range bdcompat.Catalog().Stubs() {
		t.Run(spec.Name(), func(t *testing.T) {
			result := run(t, spec.Path...)
			if result.exit != bdcompat.ExitNotImplemented {
				t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitNotImplemented, result.stderr)
			}
			if result.stdout != "" {
				t.Errorf("stdout must stay empty, got %q", result.stdout)
			}
			if !strings.Contains(result.stderr, spec.StubDiagnostic) {
				t.Errorf("diagnostic %q missing from stderr %q", spec.StubDiagnostic, result.stderr)
			}
		})
	}
}

// registeredCommandPaths walks the built tree and returns every catalog key a
// leaf command is reachable at.
func registeredCommandPaths(t *testing.T) map[string]bool {
	t.Helper()
	root, _ := newRootCmd()
	paths := map[string]bool{}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, child := range cmd.Commands() {
			if child.Name() == "help" || child.Name() == "completion" {
				continue
			}
			if len(child.Commands()) == 0 {
				paths[commandPathOf(child)] = true
			}
			walk(child)
		}
	}
	walk(root)
	return paths
}

// Every registered command must be cataloged. A command served by a path the
// disposition matrix does not describe would be behavior with no contract.
func TestRegisteredCommandsAreCataloged(t *testing.T) {
	catalog := bdcompat.Catalog()
	for path := range registeredCommandPaths(t) {
		if _, ok := catalog.Lookup(strings.Split(path, " ")...); !ok {
			t.Errorf("registered command %q has no catalog disposition", path)
		}
	}
}

// The read surface this work item lands must all be reachable.
func TestReadSurfaceIsRegistered(t *testing.T) {
	registered := registeredCommandPaths(t)
	for _, path := range []string{
		"show", "list", "search", "count", "ready",
		"dep tree", "dep cycles",
		"history", "diff", "duplicates", "find-duplicates",
		"stale", "orphans", "lint", "doctor", "stats", "preflight",
	} {
		if !registered[path] {
			t.Errorf("read command %q is not registered", path)
		}
	}
}

// Mutation commands land in a later work item; until then they must surface as
// unknown commands rather than as silent successes.
func TestMutationCommandsAreNotYetRegistered(t *testing.T) {
	for _, name := range []string{"create", "update", "claim", "close", "remember"} {
		result := run(t, name)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("%s exit = %d, want %d until its work item lands", name, result.exit, bdcompat.ExitUsage)
		}
		if result.stdout != "" {
			t.Errorf("%s must not write stdout, got %q", name, result.stdout)
		}
	}
}

// A wrong argument count is a usage error, not an internal failure.
func TestArgumentCountMismatchIsAUsageError(t *testing.T) {
	for _, args := range [][]string{{"show"}, {"show", "a", "b"}, {"list", "unexpected"}} {
		result := run(t, args...)
		if result.exit != bdcompat.ExitUsage {
			t.Errorf("bd %v exit = %d, want %d (stderr %q)", args, result.exit, bdcompat.ExitUsage, result.stderr)
		}
		if result.stdout != "" {
			t.Errorf("bd %v must not write stdout, got %q", args, result.stdout)
		}
	}
}

func TestUnknownCommandIsAUsageError(t *testing.T) {
	result := run(t, "frobnicate")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d", result.exit, bdcompat.ExitUsage)
	}
	if !strings.Contains(result.stderr, "unknown command") {
		t.Errorf("stderr = %q", result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

func TestUnknownSubcommandOfAStubGroupIsAUsageError(t *testing.T) {
	result := run(t, "mol", "frobnicate")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

func TestUnknownFlagIsAUsageError(t *testing.T) {
	result := run(t, "--not-a-flag")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

func TestGlobalFlagsAreAcceptedAndCarryNoSecrets(t *testing.T) {
	root, options := newRootCmd()
	flags := root.PersistentFlags()
	for _, name := range []string{"json", "repo", "repo-addr", "index-db", "relay", "recipient", "timeout", "allow-incomplete"} {
		if flags.Lookup(name) == nil {
			t.Errorf("missing global flag --%s", name)
		}
	}
	// No private key, bunker secret, or client-secret flag may exist: signing
	// identity comes from the existing signer reference mechanism.
	flags.VisitAll(func(f *pflag.Flag) {
		lowered := strings.ToLower(f.Name)
		for _, forbidden := range []string{"secret", "nsec", "private-key", "privkey"} {
			if strings.Contains(lowered, forbidden) {
				t.Errorf("bd must not expose a %q flag", f.Name)
			}
		}
	})
	if options.timeout <= 0 {
		t.Errorf("default timeout = %v, want a positive duration", options.timeout)
	}
}

func TestCommandPathOfStripsTheBinaryName(t *testing.T) {
	root, _ := newRootCmd()
	for _, command := range root.Commands() {
		if command.Name() != "mol" {
			continue
		}
		for _, sub := range command.Commands() {
			if got := commandPathOf(sub); got != "mol "+sub.Name() {
				t.Errorf("commandPathOf = %q, want %q", got, "mol "+sub.Name())
			}
		}
	}
}

func TestExitCodeMappingMatchesTheSharedClassification(t *testing.T) {
	// The shell's exit table is derived from shared classification, so a new
	// application outcome cannot silently become exit 1.
	if bdcompat.ExitCode(cliapp.Hygiene("findings", errStub)) != bdcompat.ExitHygiene {
		t.Error("hygiene failures must keep their distinct exit code")
	}
}
