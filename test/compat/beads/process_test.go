package beads

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The process tier certifies the operating-system boundary: argv, cwd, the
// child environment, stdin as a pipe, stdout and stderr as separate streams,
// and the exit status a shell observes.
//
// It runs the built binary named by MANIFEST_COMPAT_BD_BINARY. `make compat` builds the
// binaries and sets it; a bare `go test ./...` skips the tier rather than
// silently testing nothing, unless MANIFEST_COMPAT_REQUIRE_PROCESS is set, in
// which case a missing binary is a failure. That distinction matters: a CI job
// that skipped because its own build step was broken must not look green.

var updateProcess = flag.Bool("update-process", false, "author process-tier goldens from the current behavior")

const requireProcessEnv = "MANIFEST_COMPAT_REQUIRE_PROCESS"

func processBinary(t *testing.T) string {
	t.Helper()
	binary, err := ResolveBinary(os.Getenv(BinaryEnv))
	if err == nil {
		return binary
	}
	if strings.TrimSpace(os.Getenv(requireProcessEnv)) != "" {
		t.Fatalf("the process tier was required but %v", err)
	}
	t.Skipf("skipping the process tier: %v (run `make compat`)", err)
	return ""
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestBDCompatibilityProcessCorpus runs every process-tier scenario against the
// built binary.
func TestBDCompatibilityProcessCorpus(t *testing.T) {
	binary := processBinary(t)
	if *updateProcess {
		if err := EnsureUpdateAllowed(os.Getenv); err != nil {
			t.Fatal(err)
		}
	}

	scenarios, err := LoadCorpus(".")
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	executor, err := NewProcessExecutor(binary, filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatalf("build process executor: %v", err)
	}

	ran := 0
	for _, scenario := range scenarios {
		if scenario.Tier != TierProcess {
			continue
		}
		ran++
		t.Run(scenario.Name, func(t *testing.T) {
			result := Runner{}.Run(context.Background(), scenario, executor, RunOptions{
				CorpusRoot: ".",
				Factory:    NewWorkspaceBuilder(repositoryRoot(t)),
				Update:     *updateProcess,
			})
			if !result.Failed() {
				return
			}
			dir := ArtifactDir(os.Getenv)
			if err := WriteFailureArtifacts(dir, result); err != nil {
				t.Errorf("write failure artifacts: %v", err)
			}
			t.Fatalf("%s\nartifacts: %s", result.FailureSummary(), filepath.Join(dir, scenario.Name))
		})
	}
	if ran == 0 {
		t.Fatal("the corpus declares no process-tier scenario")
	}
}

// The compatibility work must not regress the invocation names that already
// exist. All three are built by the same target, so all three are smoked here.
func TestBuiltInvocationNamesRespondToHelp(t *testing.T) {
	binary := processBinary(t)
	directory := filepath.Dir(binary)

	for _, name := range []string{"manifest", "nostrig", "bd"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(directory, name)
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("%s was not built beside %s: %v", name, filepath.Base(binary), err)
			}
			command := exec.CommandContext(context.Background(), path, "--help")
			// A disposable HOME and no inherited configuration: --help must not
			// depend on a workspace.
			command.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
			command.Dir = t.TempDir()
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%s --help failed: %v\n%s", name, err, output)
			}
			if len(output) == 0 {
				t.Fatalf("%s --help produced no output", name)
			}
		})
	}
}

// A missing or unusable binary must be reported as a harness problem, never as
// a bd behavior: "exit 127" from a shell would otherwise be indistinguishable
// from a command that failed.
func TestResolveBinaryRejectsUnusablePaths(t *testing.T) {
	directory := t.TempDir()
	notExecutable := filepath.Join(directory, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"unset":          "",
		"missing":        filepath.Join(directory, "absent"),
		"a directory":    directory,
		"not executable": notExecutable,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ResolveBinary(path); err == nil {
				t.Fatal("expected the path to be rejected")
			}
		})
	}
}

// The child environment starts from an allowlist plus a disposable HOME, so a
// developer's ambient Manifest configuration cannot reach the process tier.
func TestChildEnvironmentIsAllowlistedAndDisposable(t *testing.T) {
	t.Setenv("MANIFEST_REPO_ADDR", "ambient-value-that-must-not-leak")
	t.Setenv("PATH", "/usr/bin")

	executor := &ProcessExecutor{Binary: "/bin/true", Home: "/tmp/disposable-home"}
	environment, err := executor.childEnvironment(Invocation{
		Env:   map[string]string{"MANIFEST_INDEX_DB": "/tmp/index.db"},
		Unset: []string{"TZ"},
	})
	if err != nil {
		t.Fatal(err)
	}

	values := map[string]string{}
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	if _, leaked := values["MANIFEST_REPO_ADDR"]; leaked {
		t.Error("ambient Manifest configuration reached the child")
	}
	if values["MANIFEST_INDEX_DB"] != "/tmp/index.db" {
		t.Errorf("declared configuration did not reach the child: %v", values)
	}
	if values["HOME"] != "/tmp/disposable-home" {
		t.Errorf("HOME = %q, want the disposable home", values["HOME"])
	}
	if values["PATH"] != "/usr/bin" {
		t.Errorf("PATH = %q, want the allowlisted value", values["PATH"])
	}
	if _, present := values["TZ"]; present {
		t.Error("a declared unset was not applied")
	}
	// Sorted output keeps a captured environment diffable.
	for index := 1; index < len(environment); index++ {
		if environment[index-1] > environment[index] {
			t.Fatalf("environment is not sorted: %v", environment)
		}
	}
}

// Cancellation must surface as an execution failure. Normalizing a timeout into
// an exit code would let an infrastructure problem masquerade as a pass.
func TestCancelledProcessIsReportedAsAnExecutionFailure(t *testing.T) {
	executor, err := NewProcessExecutor(mustLookPath(t, "sleep"), filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	capture, err := executor.Execute(ctx, Invocation{StepID: "sleep", Argv: []string{"30"}, Dir: t.TempDir()})
	if err == nil {
		t.Fatal("a cancelled process must be reported as an execution failure")
	}
	if capture.ExecError == "" {
		t.Error("the capture must record why execution failed")
	}
	if capture.ExitCode != 0 {
		t.Errorf("a cancelled process must not report a bd exit code, got %d", capture.ExitCode)
	}
}

// A non-zero exit is an outcome, not an execution failure: bd reports its
// contract through exit codes and the runner has to see them.
func TestNonZeroExitIsCapturedNotTreatedAsFailure(t *testing.T) {
	executor, err := NewProcessExecutor(mustLookPath(t, "false"), filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	capture, err := executor.Execute(context.Background(), Invocation{StepID: "false", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("a non-zero exit must not be an execution error: %v", err)
	}
	if capture.ExitCode == 0 {
		t.Error("the non-zero exit status was not captured")
	}
}

// Streams must stay separate and stdin must arrive byte for byte.
func TestStreamsAndStdinCrossTheProcessBoundaryIntact(t *testing.T) {
	executor, err := NewProcessExecutor(mustLookPath(t, "sh"), filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	capture, err := executor.Execute(context.Background(), Invocation{
		StepID: "streams", Dir: t.TempDir(),
		Argv:  []string{"-c", "cat; echo diagnostic >&2"},
		Stdin: []byte("piped payload\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(capture.Stdout) != "piped payload\n" {
		t.Errorf("stdout = %q, want the piped stdin echoed back", capture.Stdout)
	}
	if string(capture.Stderr) != "diagnostic\n" {
		t.Errorf("stderr = %q, want only the diagnostic", capture.Stderr)
	}
}

func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s is unavailable: %v", name, err)
	}
	return path
}

// The child environment is validated before launch, not diagnosed afterwards.
//
// The live tier hands the child a real signing key through this path, so an
// unusable value must be reported as a harness configuration error rather than
// as whatever the operating system happens to do with it: silently dropping
// the variable would make bd run unsigned and fail with a product diagnostic
// that named the wrong cause.
func TestChildEnvironmentIsValidatedBeforeLaunch(t *testing.T) {
	executor := &ProcessExecutor{Binary: "/bin/true", Home: t.TempDir()}
	cases := map[string]Invocation{
		"unsafe name":        {StepID: "probe", Env: map[string]string{"manifest_index_db": "/tmp/index.db"}},
		"embedded NUL":       {StepID: "probe", Env: map[string]string{"MANIFEST_INDEX_DB": "/tmp/index\x00.db"}},
		"embedded newline":   {StepID: "probe", Env: map[string]string{"MANIFEST_INDEX_DB": "/tmp/index\n.db"}},
		"name with an equal": {StepID: "probe", Env: map[string]string{"MANIFEST=INDEX": "value"}},
	}
	for name, invocation := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := executor.childEnvironment(invocation); err == nil {
				t.Fatal("an unusable child environment must be refused")
			}
			capture, err := executor.Execute(context.Background(), invocation)
			if err == nil {
				t.Fatal("Execute must refuse the invocation rather than launching it")
			}
			if capture.StepID != "probe" {
				t.Errorf("a refused capture must still name its step, got %q", capture.StepID)
			}
			if len(capture.EnvSet) != 0 {
				t.Errorf("a refused capture must record no environment, got %v", capture.EnvSet)
			}
		})
	}
}

// The executor never records the environment it applied. The runner redacts and
// records it, so a live signing key cannot reach a retained artifact even if a
// future executor change forgot to think about it.
func TestExecuteRecordsNoEnvironmentOfItsOwn(t *testing.T) {
	executor := &ProcessExecutor{Binary: "/bin/echo", Home: t.TempDir()}
	capture, err := executor.Execute(context.Background(), Invocation{
		StepID: "probe", Argv: []string{"ok"}, Dir: t.TempDir(),
		Env: map[string]string{"NOSTR_PRIVATE_KEY": "0123456789abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(capture.EnvSet) != 0 || len(capture.EnvUnset) != 0 {
		t.Fatalf("the executor recorded an environment: set=%v unset=%v", capture.EnvSet, capture.EnvUnset)
	}
	if strings.Contains(string(capture.Stdout)+string(capture.Stderr), "0123456789abcdef") {
		t.Error("the captured streams carry the signing key")
	}
}
